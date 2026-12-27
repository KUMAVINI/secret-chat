package room

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

const testKey = "tskey-auth-NotARealKeyOnlyForTests0123456789abcdefghijkl"

func next(t *testing.T, s *Session) Event {
	t.Helper()
	select {
	case e, ok := <-s.Events():
		if !ok {
			t.Fatal("session ended, expected an event")
		}
		return e
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5 seconds")
	}
	panic("unreachable")
}

func ended(t *testing.T, s *Session) {
	t.Helper()
	select {
	case e, ok := <-s.Events():
		if ok {
			t.Fatalf("got event %+v, expected the session to end", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("session still open after 5 seconds")
	}
}

type waited struct {
	s   *Session
	err error
}

// open starts a room on this PC and returns its invite and the result of Wait.
func open(t *testing.T, ctx context.Context) (Invite, <-chan waited) {
	t.Helper()
	h, err := NewHost()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	ch := make(chan waited, 1)
	go func() {
		s, err := h.Wait(ctx, ln)
		ch <- waited{s, err}
	}()
	return Invite{
		AuthKey:  testKey,
		Addr:     netip.MustParseAddrPort(ln.Addr().String()),
		CertHash: h.CertHash(),
		Token:    h.Token(),
	}, ch
}

func join(t *testing.T, inv Invite, name string) (*Session, error) {
	t.Helper()
	conn, err := net.Dial("tcp", inv.Addr.String())
	if err != nil {
		return nil, err
	}
	return Join(context.Background(), conn, inv, name)
}

// pair returns an approved host and guest session.
func pair(t *testing.T) (host, guest *Session) {
	t.Helper()
	inv, ch := open(t, context.Background())
	guest, err := join(t, inv, "손님")
	if err != nil {
		t.Fatal(err)
	}
	w := <-ch
	if w.err != nil {
		t.Fatal(w.err)
	}
	t.Cleanup(func() { guest.Close(); w.s.Close() })
	if err := w.s.Approve("방장"); err != nil {
		t.Fatal(err)
	}
	if e := next(t, guest); e.Kind != Approved || e.Name != "방장" {
		t.Fatalf("got %+v, want approval by 방장", e)
	}
	return w.s, guest
}

// pairOver returns an approved host and guest session on the given connection.
func pairOver(t *testing.T, hostConn, guestConn net.Conn) (host, guest *Session) {
	t.Helper()
	h, err := NewHost()
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan waited, 1)
	go func() {
		s, err := h.greet(context.Background(), hostConn)
		ch <- waited{s, err}
	}()
	guest, err = Join(context.Background(), guestConn, Invite{CertHash: h.CertHash(), Token: h.Token()}, "손님")
	if err != nil {
		t.Fatal(err)
	}
	w := <-ch
	if w.err != nil {
		t.Fatal(w.err)
	}
	t.Cleanup(func() { guest.Close(); w.s.Close() })
	if err := w.s.Approve("방장"); err != nil {
		t.Fatal(err)
	}
	if e := next(t, guest); e.Kind != Approved {
		t.Fatalf("got %+v, want approval", e)
	}
	return w.s, guest
}

func TestInviteRoundTrip(t *testing.T) {
	for _, addr := range []string{"100.101.102.103:7447", "[fd7a:115c:a1e0::1]:7447"} {
		in := Invite{AuthKey: testKey, Addr: netip.MustParseAddrPort(addr)}
		in.CertHash[0], in.CertHash[31], in.Token[0], in.Token[15] = 1, 2, 3, 4
		code := in.Encode()
		out, err := ParseInvite(code)
		if err != nil || out != in {
			t.Fatalf("got %+v, %v; want %+v", out, err, in)
		}
		// The way a messenger may hand it over.
		wrapped := "  " + code[:60] + "\r\n" + code[60:] + "\u200b\n"
		if out, err := ParseInvite(wrapped); err != nil || out != in {
			t.Fatalf("wrapped code: got %+v, %v", out, err)
		}
	}
}

func TestInviteRejectsDamage(t *testing.T) {
	in := Invite{AuthKey: testKey, Addr: netip.MustParseAddrPort("100.64.0.1:7447")}
	code := in.Encode()
	for i := range code {
		if _, err := ParseInvite(code[:i]); err == nil {
			t.Fatalf("accepted a code cut off after %d characters", i)
		}
		c := byte('A')
		if code[i] == c {
			c = 'B'
		}
		if out, err := ParseInvite(code[:i] + string(c) + code[i+1:]); err == nil && out == in {
			t.Fatalf("changing character %d went unnoticed", i)
		} else if err == nil {
			t.Fatalf("accepted a code with character %d changed", i)
		}
	}
	for _, s := range []string{"", "안녕하세요", "https://example.com", strings.Repeat("A", 5000)} {
		if _, err := ParseInvite(s); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
	in.AuthKey = "tskey-client-NotARealKey" // would give far more than one visit
	if _, err := ParseInvite(in.Encode()); err == nil {
		t.Fatal("accepted a key that is not an auth key")
	}
}

func TestFramesHideLength(t *testing.T) {
	size := func(f frame) int {
		var b bytes.Buffer
		if err := writeFrame(&b, f); err != nil {
			t.Fatal(err)
		}
		got, err := readFrame(&b)
		if err != nil || got.T != f.T || got.Text != f.Text || b.Len() != 0 {
			t.Fatalf("frame did not survive: %+v, %v, %d bytes left", got, err, b.Len())
		}
		var again bytes.Buffer
		writeFrame(&again, f)
		return again.Len()
	}
	ping, short, long := size(frame{T: "ping"}), size(frame{T: "msg", Text: "ㅇ"}), size(frame{T: "msg", ID: 9, Text: strings.Repeat("가", 140)})
	if ping != short || short != long || ping != blockSize {
		t.Fatalf("sizes differ: ping %d, short %d, long %d", ping, short, long)
	}
	size(frame{T: "msg", Text: strings.Repeat("<", MaxText)}) // the longest a message gets
}

func TestReadFrameRejectsGarbage(t *testing.T) {
	for _, b := range [][]byte{
		{0, 0, 0, 0},
		{0xff, 0xff, 0xff, 0xff},
		append([]byte{0, 0, 0, 3}, make([]byte, blockSize)...),
	} {
		if _, err := readFrame(bytes.NewReader(b)); err == nil {
			t.Fatalf("accepted % x", b[:4])
		}
	}
}

func TestChat(t *testing.T) {
	host, guest := pair(t)
	if host.Name() != "손님" {
		t.Fatalf("host sees the name %q", host.Name())
	}
	if host.Verify() != guest.Verify() || len(host.Verify()) != 19 {
		t.Fatalf("numbers differ: %q and %q", host.Verify(), guest.Verify())
	}
	for _, c := range []struct {
		from, to *Session
		text     string
	}{
		{host, guest, "안녕 👋"},
		{guest, host, "줄\n바꿈 <script>alert(1)</script>"},
		{host, guest, strings.Repeat("가", MaxText)},
	} {
		id, err := c.from.Send(c.text)
		if err != nil {
			t.Fatal(err)
		}
		if e := next(t, c.to); e.Kind != Message || e.Text != c.text {
			t.Fatalf("got %+v", e)
		}
		if e := next(t, c.from); e.Kind != Delivered || e.ID != id {
			t.Fatalf("got %+v, want delivery of %d", e, id)
		}
	}
	if _, err := host.Send(strings.Repeat("가", MaxText+1)); !errors.Is(err, ErrTooLong) {
		t.Fatalf("got %v", err)
	}
	if _, err := host.Send(" \n "); !errors.Is(err, ErrEmpty) {
		t.Fatalf("got %v", err)
	}
	host.Close()
	if e := next(t, guest); e.Kind != Left {
		t.Fatalf("got %+v, want Left", e)
	}
	ended(t, guest)
	ended(t, host)
}

// Both sides write as fast as they can. Nothing may get lost, reordered or
// stuck, not even on a line that holds nothing back: there, a side that stops
// reading while it writes blocks the other side at once.
func TestChatBothWaysAtOnce(t *testing.T) {
	a, b := net.Pipe()
	host, guest := pairOver(t, a, b)
	const n = 300
	var wg sync.WaitGroup
	for _, s := range []*Session{host, guest} {
		wg.Go(func() {
			for i := range uint64(n) {
				if id, err := s.Send(strings.Repeat("x", 900)); err != nil || id != i+1 {
					t.Errorf("message %d was sent as number %d: %v", i+1, id, err)
					return
				}
			}
		})
		wg.Go(func() {
			var msgs, arrived uint64
			for msgs < n || arrived < n {
				e, ok := <-s.Events()
				switch {
				case !ok || e.Kind == Lost:
					t.Errorf("connection lost after %d messages, %d of ours arrived", msgs, arrived)
					return
				case e.Kind == Message:
					if msgs++; e.ID != msgs {
						t.Errorf("message %d arrived as number %d", e.ID, msgs)
					}
				case e.Kind == Delivered:
					if e.ID <= arrived {
						t.Errorf("%d reported as arrived after %d", e.ID, arrived)
					}
					arrived = e.ID
				}
			}
		})
	}
	wg.Wait()
}

// lateConn hands on what it is given only after a while. When it is closed,
// whatever is still on the way is gone, as it is when a PC leaves the VPN.
type lateConn struct {
	net.Conn
	queue chan parcel
	gone  chan struct{}
	once  sync.Once
}

type parcel struct {
	due  time.Time
	data []byte
}

func newLateConn(c net.Conn, delay time.Duration) *lateConn {
	l := &lateConn{Conn: c, queue: make(chan parcel, 100), gone: make(chan struct{})}
	go func() {
		for {
			select {
			case p := <-l.queue:
				time.Sleep(time.Until(p.due.Add(delay)))
				select {
				case <-l.gone:
					return
				default:
					l.Conn.Write(p.data)
				}
			case <-l.gone:
				return
			}
		}
	}()
	return l
}

func (l *lateConn) Write(b []byte) (int, error) {
	l.queue <- parcel{time.Now(), bytes.Clone(b)}
	return len(b), nil
}

func (l *lateConn) Close() error {
	l.once.Do(func() { close(l.gone) })
	return l.Conn.Close()
}

// Whoever says something and leaves at once is still heard.
func TestLastWordsArrive(t *testing.T) {
	a, b := net.Pipe()
	host, guest := pairOver(t, newLateConn(a, 150*time.Millisecond), b)
	if _, err := host.Send("잘 가"); err != nil {
		t.Fatal(err)
	}
	go host.Close()
	if e := next(t, guest); e.Kind != Message || e.Text != "잘 가" {
		t.Fatalf("got %+v, want the last message", e)
	}
	if e := next(t, guest); e.Kind != Left {
		t.Fatalf("got %+v, want Left", e)
	}
}

// A side that does not hang up must not keep the other one from leaving.
func TestLeaveSilentPeer(t *testing.T) {
	a, b := net.Pipe()
	host, _ := pairOver(t, a, b)
	began := time.Now()
	if _, err := host.Send("들려?"); err != nil { // nobody takes this message
		t.Fatal(err)
	}
	host.Close()
	if d := time.Since(began); d > 5*time.Second {
		t.Fatalf("leaving took %v", d)
	}
}
func TestDenied(t *testing.T) {
	inv, ch := open(t, context.Background())
	guest, err := join(t, inv, "x")
	if err != nil {
		t.Fatal(err)
	}
	w := <-ch
	w.s.Deny()
	if e := next(t, guest); e.Kind != Denied {
		t.Fatalf("got %+v, want Denied", e)
	}
	ended(t, guest)
}

func TestNothingBeforeApproval(t *testing.T) {
	inv, ch := open(t, context.Background())
	guest, err := join(t, inv, "x")
	if err != nil {
		t.Fatal(err)
	}
	host := (<-ch).s
	if _, err := guest.Send("몰래"); !errors.Is(err, ErrNotOpen) {
		t.Fatalf("guest could send before approval: %v", err)
	}
	if _, err := host.Send("몰래"); !errors.Is(err, ErrNotOpen) {
		t.Fatalf("host could send before approval: %v", err)
	}
	// A changed app that sends anyway is cut off and its text is not shown.
	if err := guest.write(frame{T: "msg", ID: 1, Text: "몰래"}); err != nil {
		t.Fatal(err)
	}
	if e := next(t, host); e.Kind != Lost {
		t.Fatalf("got %+v, want Lost", e)
	}
	ended(t, host)
}

func TestGuestGivesUpWhileWaiting(t *testing.T) {
	inv, ch := open(t, context.Background())
	guest, err := join(t, inv, "x")
	if err != nil {
		t.Fatal(err)
	}
	host := (<-ch).s
	guest.Close()
	if e := next(t, host); e.Kind != Left {
		t.Fatalf("got %+v, want Left", e)
	}
}

func TestOnlyOneGuest(t *testing.T) {
	inv, ch := open(t, context.Background())
	first, err := join(t, inv, "x")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	<-ch
	if s, err := join(t, inv, "y"); err == nil {
		if e, ok := <-s.Events(); ok && e.Kind != Lost && e.Kind != Left {
			t.Fatalf("a second guest got %+v", e)
		}
	}
}

func TestImpostorHost(t *testing.T) {
	inv, _ := open(t, context.Background())
	inv.CertHash[0] ^= 1
	if _, err := join(t, inv, "x"); !errors.Is(err, ErrWrongHost) {
		t.Fatalf("got %v, want ErrWrongHost", err)
	}
}

func TestWrongTokensCloseRoom(t *testing.T) {
	inv, ch := open(t, context.Background())
	bad := inv
	bad.Token[0] ^= 1
	for range maxWrongTokens {
		s, err := join(t, bad, "x")
		if err != nil {
			t.Fatal(err)
		}
		if e := next(t, s); e.Kind != Lost {
			t.Fatalf("got %+v with a wrong token", e)
		}
	}
	select {
	case w := <-ch:
		if !errors.Is(w.err, ErrTooManyTry) {
			t.Fatalf("got %v, want ErrTooManyTry", w.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("room still open")
	}
}

// Silent or noisy strangers must not keep the real guest out.
func TestStrangersDoNotBlock(t *testing.T) {
	inv, ch := open(t, context.Background())
	for i := range 3 {
		c, err := net.Dial("tcp", inv.Addr.String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if i > 0 {
			io.WriteString(c, "GET / HTTP/1.1\r\n\r\n")
		}
	}
	guest, err := join(t, inv, "x")
	if err != nil {
		t.Fatal(err)
	}
	defer guest.Close()
	if w := <-ch; w.err != nil {
		t.Fatal(w.err)
	}
}

func TestOldTLSRefused(t *testing.T) {
	inv, _ := open(t, context.Background())
	c, err := tls.Dial("tcp", inv.Addr.String(), &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12})
	if err == nil {
		c.Close()
		t.Fatal("the room accepted TLS 1.2")
	}
}

func TestWaitStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	_, ch := open(t, ctx)
	cancel()
	select {
	case w := <-ch:
		if !errors.Is(w.err, context.Canceled) {
			t.Fatalf("got %v", w.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not stop")
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"  민수 ":                 "민수",
		"a\nb\tc":               "a b c",
		"관리자\u202e\u200b":       "관리자",
		"":                      "",
		strings.Repeat("가", 50): strings.Repeat("가", 20),
		"\xff\xfe":              "",
		"방장 (확인됨)\r\n1234":      "방장 (확인됨) 1234",
	} {
		if got := CleanName(in); got != want {
			t.Errorf("CleanName(%q) = %q, want %q", in, got, want)
		}
	}
}
