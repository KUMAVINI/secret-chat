// Package tailnet puts this app, and only this app, into a Tailscale network.
// It needs no administrator rights and no installed VPN, and it does not touch
// a Tailscale that is already running on the PC.
package tailnet

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"tailscale.com/ipn/store/mem"
	"tailscale.com/tsnet"
)

const (
	defaultControl = "https://controlplane.tailscale.com"
	dirPrefix      = "secretchat-node-"
	findHostLimit  = 25 * time.Second
)

var (
	ErrKeyRejected = errors.New("the network refused the key")
	ErrTimeout     = errors.New("the network did not answer in time")
	ErrNoHost      = errors.New("the host is not in the network")
)

// Node is this app's own, temporary membership in the network.
type Node struct {
	srv  *tsnet.Server
	dir  string
	addr netip.Addr
}

// Start joins the network with a one-time key. control is the address of the
// coordination server, empty for Tailscale's own.
func Start(ctx context.Context, authKey, control string) (*Node, error) {
	if control == "" {
		control = defaultControl
	}
	dir, err := os.MkdirTemp("", dirPrefix)
	if err != nil {
		return nil, err
	}
	var id [4]byte
	rand.Read(id[:])
	quiet := func(string, ...any) {}
	n := &Node{dir: dir, srv: &tsnet.Server{
		Dir:        dir,
		Store:      new(mem.Store), // keys never reach the disk
		Ephemeral:  true,           // the network forgets this device when it leaves
		Hostname:   NodePrefix + hex.EncodeToString(id[:]),
		AuthKey:    authKey,
		ControlURL: control,
		Logf:       quiet,
		UserLogf:   quiet,
	}}
	st, err := n.srv.Up(ctx)
	if err != nil {
		timedOut := ctx.Err() != nil
		n.Close()
		switch {
		case timedOut && errors.Is(ctx.Err(), context.DeadlineExceeded):
			return nil, ErrTimeout
		case timedOut:
			return nil, ctx.Err()
		case strings.Contains(err.Error(), "backend: "):
			return nil, ErrKeyRejected
		}
		return nil, err
	}
	n.addr = st.TailscaleIPs[0]
	return n, nil
}

// Addr is this app's address inside the network.
func (n *Node) Addr() netip.Addr { return n.addr }

// Listen accepts connections from inside the network only.
func (n *Node) Listen(port uint16) (net.Listener, error) {
	return n.srv.Listen("tcp", netip.AddrPortFrom(n.addr, port).String())
}

// Dial connects to another device in the network. It never falls back to the
// PC's normal network: if dst is not a member, it returns ErrNoHost.
func (n *Node) Dial(ctx context.Context, dst netip.AddrPort) (net.Conn, error) {
	if err := n.awaitPeer(ctx, dst.Addr()); err != nil {
		return nil, err
	}
	return n.srv.Dial(ctx, "tcp", dst.String())
}

func (n *Node) awaitPeer(ctx context.Context, ip netip.Addr) error {
	lc, err := n.srv.LocalClient()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeoutCause(ctx, findHostLimit, ErrNoHost)
	defer cancel()
	for {
		if st, err := lc.Status(ctx); err == nil {
			for _, p := range st.Peer {
				if slices.Contains(p.TailscaleIPs, ip) {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// Close leaves the network, which removes the device from the account, and
// deletes the working folder. It can take a few seconds.
func (n *Node) Close() {
	n.srv.Close()
	os.RemoveAll(n.dir)
}
