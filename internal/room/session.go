package room

import (
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxText = 4000 // characters in one message
	maxName = 20

	pingEvery  = 10 * time.Second
	idleLimit  = 35 * time.Second // three missed pings
	writeLimit = 10 * time.Second
	leaveLimit = 2 * time.Second // for the other side to read our goodbye
)

var (
	ErrNotOpen = errors.New("the chat is not open")
	ErrTooLong = errors.New("the message is too long")
	ErrEmpty   = errors.New("the message is empty")
)

type EventKind int

const (
	Approved  EventKind = iota // guest only: the host let us in, Name is the host's name
	Denied                     // guest only: the host turned us away
	Message                    // Text arrived
	Delivered                  // all our messages up to ID reached the other side
	Left                       // the other side closed the room
	Lost                       // the connection broke
)

type Event struct {
	Kind EventKind
	ID   uint64
	Name string
	Text string
}

// Session is the encrypted channel between the two apps. It exists from the
// moment the guest has proven to hold the invite code. Messages flow only after
// the host has approved.
type Session struct {
	conn   *tls.Conn
	guest  bool
	name   string // the guest's name, as told to the host
	verify string
	events chan Event
	open   atomic.Bool

	writeMu sync.Mutex
	sent    atomic.Uint64 // number of our newest message, set with writeMu held

	received atomic.Uint64 // number of their newest message
	ackDue   chan struct{} // received has grown

	leaving   chan struct{} // closed when this side wants to go
	leaveOnce sync.Once
	done      chan struct{} // closed when nothing more will be read
}

func newSession(conn *tls.Conn, guest bool, name string) (*Session, error) {
	verify, err := verifyCode(conn.ConnectionState())
	if err != nil {
		return nil, err
	}
	s := &Session{
		conn:    conn,
		guest:   guest,
		name:    name,
		verify:  verify,
		events:  make(chan Event),
		ackDue:  make(chan struct{}, 1),
		leaving: make(chan struct{}),
		done:    make(chan struct{}),
	}
	go s.read()
	go s.answer()
	return s, nil
}

// verifyCode turns the secret of this very connection into a number. It is the
// same on both sides only if nobody sits in between. 16 digits are too many to
// find a matching pair of connections while the guest is waiting.
func verifyCode(cs tls.ConnectionState) (string, error) {
	b, err := cs.ExportKeyingMaterial("EXPORTER-SecretChat-verify", nil, 8)
	if err != nil {
		return "", err
	}
	d := fmt.Sprintf("%016d", binary.BigEndian.Uint64(b)%1e16)
	return d[:4] + " " + d[4:8] + " " + d[8:12] + " " + d[12:], nil
}

// Name is what the guest calls themselves. Only the host's session has it.
func (s *Session) Name() string { return s.name }

// Verify is the number both people can compare, for example by phone.
func (s *Session) Verify() string { return s.verify }

// Events delivers what happens in the room. It is closed when the session ends.
func (s *Session) Events() <-chan Event { return s.events }

// Approve lets the guest in. Host only.
func (s *Session) Approve(hostName string) error {
	if s.guest {
		return errProtocol
	}
	// Open first: the guest may answer before write returns.
	s.open.Store(true)
	return s.write(frame{T: "welcome", Name: CleanName(hostName)})
}

// Deny turns the guest away and ends the session. Host only.
func (s *Session) Deny() {
	s.leave(frame{T: "deny"})
}

// Close tells the other side goodbye and ends the session.
func (s *Session) Close() {
	s.leave(frame{T: "bye"})
}

func (s *Session) leave(last frame) {
	s.leaveOnce.Do(func() {
		close(s.leaving)
		s.conn.SetWriteDeadline(time.Now().Add(leaveLimit)) // for a write that is stuck
		if s.write(last) == nil {
			// The other side hangs up when it has read this. If we were gone
			// before, our last messages could get lost on the way.
			select {
			case <-s.done:
			case <-time.After(leaveLimit):
			}
		}
		s.hangUp()
	})
}

// hangUp cuts the connection at once. Closing the TLS layer instead would wait
// for a goodbye of its own, and ours is the "bye" frame.
func (s *Session) hangUp() {
	s.conn.NetConn().Close()
}

// Send sends one message and returns its number, counted from 1. A Delivered
// event with this or a higher number follows once it has arrived.
func (s *Session) Send(text string) (uint64, error) {
	text = strings.TrimRight(strings.ToValidUTF8(text, ""), " \t\r\n")
	switch {
	case strings.TrimSpace(text) == "":
		return 0, ErrEmpty
	case utf8.RuneCountInString(text) > MaxText:
		return 0, ErrTooLong
	case !s.open.Load():
		return 0, ErrNotOpen
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	id := s.sent.Add(1)
	if err := s.writeLocked(frame{T: "msg", ID: id, Text: text}); err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Session) write(f frame) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.writeLocked(f)
}

func (s *Session) writeLocked(f frame) error {
	limit := writeLimit
	if s.isLeaving() {
		limit = leaveLimit
	}
	s.conn.SetWriteDeadline(time.Now().Add(limit))
	if err := writeFrame(s.conn, f); err != nil {
		// A TLS connection is unusable after a failed write. Without it the
		// reader reports the loss.
		s.hangUp()
		return err
	}
	return nil
}

// answer sends what the user does not: that messages have arrived, and that we
// are still here. The reader must not do it, because it must never wait for a
// write. If both sides did, each would wait for the other to read.
func (s *Session) answer() {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	var acked uint64
	for {
		f := frame{T: "ping"}
		select {
		case <-t.C:
		case <-s.ackDue:
			id := s.received.Load()
			if id == acked { // was already in the last one
				continue
			}
			acked = id
			f = frame{T: "ack", ID: id}
		case <-s.done:
			return
		}
		if s.write(f) != nil {
			return
		}
	}
}

func (s *Session) read() {
	defer close(s.events)
	defer close(s.done)
	// end hangs up first: that tells the other side that we have read it all.
	end := func(e Event) {
		s.hangUp()
		s.emit(e)
	}
	for {
		s.conn.SetReadDeadline(time.Now().Add(idleLimit))
		f, err := readFrame(s.conn)
		if err != nil {
			end(Event{Kind: Lost})
			return
		}
		switch f.T {
		case "msg", "ack":
			if !s.open.Load() || utf8.RuneCountInString(f.Text) > MaxText || f.T == "ack" && f.ID > s.sent.Load() {
				end(Event{Kind: Lost}) // for example, nobody talks before the host approves
				return
			}
			if f.T == "ack" {
				s.emit(Event{Kind: Delivered, ID: f.ID})
			} else if s.emit(Event{Kind: Message, ID: f.ID, Text: f.Text}) {
				s.received.Store(f.ID)
				select {
				case s.ackDue <- struct{}{}:
				default: // answer has not picked up the last one yet
				}
			}
		case "welcome":
			if s.guest && !s.open.Swap(true) {
				s.emit(Event{Kind: Approved, Name: CleanName(f.Name)})
			}
		case "deny":
			if s.guest && !s.open.Load() {
				end(Event{Kind: Denied})
				return
			}
		case "bye":
			end(Event{Kind: Left})
			return
		}
	}
}

func (s *Session) isLeaving() bool {
	select {
	case <-s.leaving:
		return true
	default:
		return false
	}
}

// emit hands an event to whoever reads Events, unless this side is leaving.
func (s *Session) emit(e Event) bool {
	if s.isLeaving() {
		return false
	}
	select {
	case s.events <- e:
		return true
	case <-s.leaving:
		return false
	}
}

// CleanName makes a name safe to show: one line, no invisible characters that
// could make it look like something else, and not too long.
func CleanName(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == utf8.RuneError || unicode.Is(unicode.Cf, r):
			return -1
		case unicode.IsControl(r):
			return ' '
		}
		return r
	}, s)
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > maxName {
		r = r[:maxName]
	}
	return strings.TrimSpace(string(r))
}
