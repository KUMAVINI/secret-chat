package tailnet

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"secretchat/internal/room"

	"tailscale.com/net/netns"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

const goodKey = "tskey-auth-NotARealKeyOnlyForTests0123456789abcdefghijkl"

// The stand-in servers bring a part of Tailscale with them that the app does not
// have. It writes into a node's folder even after that has been deleted, so the
// tests get a temp folder of their own.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "tailnet-test-")
	if err != nil {
		panic(err)
	}
	os.Setenv("TMP", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// startControl runs a stand-in for Tailscale's servers on this PC. The nodes
// that connect to it are real: real WireGuard, real packets.
func startControl(t *testing.T) string {
	t.Helper()
	netns.SetEnabled(false) // allow the nodes to use 127.0.0.1
	t.Cleanup(func() { netns.SetEnabled(true) })
	control := &testcontrol.Server{
		DERPMap:        integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"),
		MagicDNSDomain: "test.ts.net",
		RequireAuthKey: goodKey,
		Logf:           logger.Discard,
	}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	t.Cleanup(control.HTTPTestServer.Close)
	return control.HTTPTestServer.URL
}

func expect(t *testing.T, s *room.Session, kind room.EventKind, text string) {
	t.Helper()
	select {
	case e := <-s.Events():
		if e.Kind != kind || e.Text != text {
			t.Fatalf("got %+v, want kind %v, text %q", e, kind, text)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("nothing arrived, want kind %v", kind)
	}
}

func TestChatThroughVPN(t *testing.T) {
	control := startControl(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	began := time.Now()
	var host, guest *Node
	var wg sync.WaitGroup
	for _, n := range []**Node{&host, &guest} {
		wg.Go(func() {
			var err error
			if *n, err = Start(ctx, goodKey, control); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}
	t.Logf("both nodes up after %v: host %v, guest %v", time.Since(began).Round(time.Millisecond), host.Addr(), guest.Addr())

	h, err := room.NewHost()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := host.Listen(7447)
	if err != nil {
		t.Fatal(err)
	}
	joined := make(chan *room.Session, 1)
	go func() {
		s, err := h.Wait(ctx, ln)
		if err != nil {
			t.Error(err)
		}
		joined <- s
	}()

	code := room.Invite{
		AuthKey:  goodKey,
		Addr:     netip.AddrPortFrom(host.Addr(), 7447),
		CertHash: h.CertHash(),
		Token:    h.Token(),
	}.Encode()
	inv, err := room.ParseInvite(code)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := guest.Dial(ctx, inv.Addr)
	if err != nil {
		t.Fatal(err)
	}
	gs, err := room.Join(ctx, conn, inv, "손님")
	if err != nil {
		t.Fatal(err)
	}
	hs := <-joined
	if hs == nil {
		t.FailNow()
	}
	if hs.Verify() != gs.Verify() {
		t.Fatalf("numbers differ: %q and %q", hs.Verify(), gs.Verify())
	}
	hs.Approve("방장")
	expect(t, gs, room.Approved, "")

	hs.Send("들려?")
	expect(t, gs, room.Message, "들려?")
	expect(t, hs, room.Delivered, "")
	gs.Send("응, 잘 들려")
	expect(t, hs, room.Message, "응, 잘 들려")
	expect(t, gs, room.Delivered, "")
	t.Logf("first messages exchanged after %v", time.Since(began).Round(time.Millisecond))

	hs.Close()
	expect(t, gs, room.Left, "")

	for _, n := range []*Node{host, guest} {
		wg.Go(n.Close)
	}
	wg.Wait()
	for _, n := range []*Node{host, guest} {
		if _, err := os.Stat(n.dir); !os.IsNotExist(err) {
			t.Errorf("working folder %s is still there: %v", n.dir, err)
		}
	}
}

func TestRejectedKey(t *testing.T) {
	control := startControl(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	began := time.Now()
	n, err := Start(ctx, "tskey-auth-NotARealKeyAlreadyUsed", control)
	if err == nil {
		n.Close()
	}
	if !errors.Is(err, ErrKeyRejected) {
		t.Fatalf("got %v after %v, want ErrKeyRejected", err, time.Since(began))
	}
	t.Logf("refused after %v", time.Since(began).Round(time.Millisecond))
}

// Tailscale's real server turns down a key that does not exist, and we notice.
// It runs only if SC_REAL is set, because it goes out to the internet.
func TestRealServerRefusesKey(t *testing.T) {
	if os.Getenv("SC_REAL") == "" {
		t.Skip("SC_REAL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	began := time.Now()
	n, err := Start(ctx, "tskey-auth-NotARealKeyAtAll", "")
	if err == nil {
		n.Close()
	}
	if !errors.Is(err, ErrKeyRejected) {
		t.Fatalf("got %v after %v, want ErrKeyRejected", err, time.Since(began))
	}
	t.Logf("refused after %v", time.Since(began).Round(time.Millisecond))
}

func TestDialOnlyMembers(t *testing.T) {
	control := startControl(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	n, err := Start(ctx, goodKey, control)
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	// Something does listen here, but outside the VPN.
	outside := httptest.NewServer(http.NotFoundHandler())
	defer outside.Close()
	short, cancel := context.WithTimeoutCause(ctx, 2*time.Second, ErrNoHost)
	defer cancel()
	c, err := n.Dial(short, netip.MustParseAddrPort(outside.Listener.Addr().String()))
	if err == nil {
		c.Close()
		t.Fatal("reached an address outside the VPN")
	}
	if !errors.Is(err, ErrNoHost) {
		t.Fatalf("got %v, want ErrNoHost", err)
	}
}

func TestAPI(t *testing.T) {
	var gotBody map[string]any
	var deleted string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v2/tailnet/-/devices", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"devices":[{"hostname":"sc-0a1b2c3d","name":"sc-0a1b2c3d.x.ts.net"},{"hostname":"NAS"},{"hostname":"my-pc"}]}`))
	})
	mux.HandleFunc("POST /api/v2/tailnet/-/keys", func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&gotBody)
		w.Write([]byte(`{"id":"k123","key":"` + goodKey + `"}`))
	})
	mux.HandleFunc("DELETE /api/v2/tailnet/-/keys/{id}", func(w http.ResponseWriter, r *http.Request) {
		deleted = r.PathValue("id")
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer tskey-api-good":
			mux.ServeHTTP(w, r)
		case "Bearer tskey-api-weak":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	api := API{Token: "tskey-api-good", Base: srv.URL}

	others, err := api.OtherDevices(ctx)
	if err != nil || !reflect.DeepEqual(others, []string{"NAS", "my-pc"}) {
		t.Fatalf("got %v, %v", others, err)
	}
	k, err := api.CreateKey(ctx, "secret chat", time.Hour)
	if err != nil || k.ID != "k123" || k.Secret != goodKey {
		t.Fatalf("got %+v, %v", k, err)
	}
	want := map[string]any{
		"description":   "secret chat",
		"expirySeconds": 3600.0,
		"capabilities": map[string]any{"devices": map[string]any{"create": map[string]any{
			"reusable": false, "ephemeral": true, "preauthorized": true,
		}}},
	}
	if !reflect.DeepEqual(gotBody, want) {
		t.Fatalf("sent %v, want %v", gotBody, want)
	}
	if err := api.DeleteKey(ctx, "k123"); err != nil || deleted != "k123" {
		t.Fatalf("deleted %q, %v", deleted, err)
	}
	api.Token = "tskey-api-old"
	if _, err := api.OtherDevices(ctx); !errors.Is(err, ErrBadToken) {
		t.Fatalf("got %v", err)
	}
	api.Token = "tskey-api-weak"
	if _, err := api.OtherDevices(ctx); !errors.Is(err, ErrForbidden) {
		t.Fatalf("got %v", err)
	}
}
