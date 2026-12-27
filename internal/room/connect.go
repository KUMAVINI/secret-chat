package room

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"sync/atomic"
	"time"
)

const (
	helloLimit     = 20 * time.Second // to finish the handshake and say hello
	maxWrongTokens = 5
)

var (
	ErrWrongHost  = errors.New("whoever answered is not the host of this room")
	ErrTooManyTry = errors.New("too many attempts with a wrong code")
	errWrongToken = errors.New("wrong token")
)

// Host is the identity of one room. It is made for the room and forgotten with it.
type Host struct {
	cert  tls.Certificate
	hash  [sha256.Size]byte
	token [16]byte
}

func NewHost() (*Host, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	// Guests recognise the key by its hash from the invite code. The other
	// fields only have to be there.
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "room"},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     time.Now().Add(7 * 24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	h := &Host{
		cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv, Leaf: leaf},
		hash: sha256.Sum256(leaf.RawSubjectPublicKeyInfo),
	}
	rand.Read(h.token[:])
	return h, nil
}

// CertHash and Token go into the invite code.
func (h *Host) CertHash() [sha256.Size]byte { return h.hash }
func (h *Host) Token() [16]byte             { return h.token }

// Wait listens until someone shows up who holds the invite code, and returns
// the session with them. They still need Approve. The listener is closed in any
// case: a room takes one guest.
func (h *Host) Wait(ctx context.Context, ln net.Listener) (*Session, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	context.AfterFunc(ctx, func() { ln.Close() })

	guests := make(chan *Session)
	failed := make(chan error, 1)
	var wrong atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				failed <- err
				return
			}
			go func() {
				s, err := h.greet(ctx, conn)
				if err != nil {
					conn.Close()
					if errors.Is(err, errWrongToken) && wrong.Add(1) >= maxWrongTokens {
						cancel(ErrTooManyTry)
					}
					return
				}
				select {
				case guests <- s:
				case <-ctx.Done(): // someone else was first
					s.Close()
				}
			}()
		}
	}()

	select {
	case s := <-guests:
		return s, nil
	case err := <-failed:
		if ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		return nil, err
	}
}

func (h *Host) greet(ctx context.Context, conn net.Conn) (*Session, error) {
	conn.SetDeadline(time.Now().Add(helloLimit))
	tc := tls.Server(conn, &tls.Config{
		MinVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{h.cert},
		SessionTicketsDisabled: true,
	})
	if err := tc.HandshakeContext(ctx); err != nil {
		return nil, err
	}
	f, err := readFrame(tc)
	if err != nil {
		return nil, err
	}
	if f.T != "hello" || subtle.ConstantTimeCompare(f.Token, h.token[:]) != 1 {
		return nil, errWrongToken
	}
	conn.SetDeadline(time.Time{})
	return newSession(tc, false, CleanName(f.Name))
}

// Join uses conn, which leads to the address in the invite, to ask the host to
// be let in. The answer arrives as an Approved or Denied event.
func Join(ctx context.Context, conn net.Conn, inv Invite, name string) (*Session, error) {
	conn.SetDeadline(time.Now().Add(helloLimit))
	tc := tls.Client(conn, &tls.Config{
		MinVersion: tls.VersionTLS13,
		ServerName: "room",
		// There is no certificate authority here. VerifyConnection checks
		// that the host has the very key named in the invite code.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return ErrWrongHost
			}
			got := sha256.Sum256(cs.PeerCertificates[0].RawSubjectPublicKeyInfo)
			if subtle.ConstantTimeCompare(got[:], inv.CertHash[:]) != 1 {
				return ErrWrongHost
			}
			return nil
		},
	})
	if err := tc.HandshakeContext(ctx); err != nil {
		conn.Close()
		return nil, err
	}
	if err := writeFrame(tc, frame{T: "hello", Token: inv.Token[:], Name: CleanName(name)}); err != nil {
		conn.Close()
		return nil, err
	}
	conn.SetDeadline(time.Time{})
	s, err := newSession(tc, true, "")
	if err != nil {
		conn.Close()
		return nil, err
	}
	return s, nil
}
