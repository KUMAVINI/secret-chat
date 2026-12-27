//go:build e2e

// Package e2e runs two copies of the real program against stand-ins for
// Tailscale's servers and uses them the way two people would:
//
//	go test -tags e2e ./e2e
package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

const (
	apiToken = "tskey-api-NotARealTokenOnlyForTests0123456789abcdefghij"
	authKey  = "tskey-auth-NotARealKeyOnlyForTests0123456789abcdefghijkl"
)

var appExe string

func TestMain(m *testing.M) {
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "e2e-app-")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		appExe = filepath.Join(dir, "SecretChat.exe")
		tags, err := exec.Command("go", "run", "../tools/tags").Output()
		if err != nil {
			panic(err)
		}
		build := exec.Command("go", "build", "-tags", string(tags)+",e2e", "-ldflags", "-H windowsgui", "-o", appExe, "..")
		if out, err := build.CombinedOutput(); err != nil {
			panic(fmt.Sprintf("%v\n%s", err, out))
		}
		return m.Run()
	}())
}

// servers are the stand-ins for Tailscale: the coordination server, a relay and
// the admin API.
type servers struct {
	control, api     string
	others           atomic.Value // []string, devices that are not ours
	created, deleted atomic.Int32
}

func startServers(t *testing.T) *servers {
	t.Helper()
	s := &servers{}
	s.others.Store([]string(nil))
	control := &testcontrol.Server{
		DERPMap:        integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"),
		RequireAuthKey: authKey,
		Logf:           logger.Discard,
	}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	t.Cleanup(control.HTTPTestServer.Close)
	s.control = control.HTTPTestServer.URL

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v2/tailnet/-/devices", func(w http.ResponseWriter, r *http.Request) {
		type device struct {
			Hostname string `json:"hostname"`
		}
		list := []device{{"sc-11223344"}}
		for _, o := range s.others.Load().([]string) {
			list = append(list, device{o})
		}
		json.NewEncoder(w).Encode(map[string]any{"devices": list})
	})
	mux.HandleFunc("POST /api/v2/tailnet/-/keys", func(w http.ResponseWriter, r *http.Request) {
		n := s.created.Add(1)
		json.NewEncoder(w).Encode(map[string]any{"id": fmt.Sprint("k", n), "key": authKey})
	})
	mux.HandleFunc("DELETE /api/v2/tailnet/-/keys/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.deleted.Add(1)
	})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(api.Close)
	s.api = api.URL
	return s
}

// people opens both windows.
func people(t *testing.T, s *servers) (host, guest *window) {
	t.Helper()
	host, guest = open(t, "host", s.control, s.api), open(t, "guest", s.control, s.api)
	host.write("#name", "민수")
	guest.write("#name", "지영")
	return host, guest
}

// invite opens the host's first room and returns the code.
func invite(host *window) string {
	host.t.Helper()
	host.click("#open")
	host.phase("token")
	host.write("#token", apiToken)
	host.click("#save")
	host.phase("waiting")
	return host.text("#invite")
}

// meet brings both into the chat.
func meet(host, guest *window, code string) {
	host.t.Helper()
	guest.write("#code", code)
	guest.click("#join")
	guest.phase("asking")
	host.phase("request")
	host.click("#approve")
	host.phase("chat")
	guest.phase("chat")
}

// lastFrom waits until the newest message on the page is the given one.
func lastFrom(w *window, class, text string) {
	w.t.Helper()
	quoted, _ := json.Marshal(text)
	w.until(fmt.Sprintf(`(() => { const l = document.querySelector('#log li:last-child'); return !!l && l.className === %q && l.querySelector('p').textContent === %s })()`, class, quoted))
}

func delivered(w *window) {
	w.t.Helper()
	w.until(`[...document.querySelectorAll('#log .mine .status')].every((s) => s.textContent === '도착')`)
}

const newestInView = `(() => { const l = $('log'); return l.scrollHeight - l.scrollTop - l.clientHeight < 2 })()`

// converse goes through everything up to the end of a long talk.
func converse(t *testing.T, s *servers) (host, guest *window, marker, code string) {
	t.Helper()
	s.others.Store([]string{"거실-NAS", "WORK-PC"})
	host, guest = people(t, s)
	host.shot("1-home")

	// The host's first time: a wrong kind of token, a wrong token, the right one.
	host.click("#open")
	host.phase("token")
	host.write("#token", authKey)
	host.click("#save")
	host.until(`document.querySelector('[data-phase="token"] .notice').textContent.includes('tskey-api-')`)
	host.click("#token")
	eval[any](host, `document.getElementById('token').select()`)
	host.call("Input.insertText", map[string]any{"text": "tskey-api-wrong"}, nil)
	host.click("#save")
	host.until(`state.phase === 'token' && state.notice.includes('만료')`)
	host.shot("2-token")
	host.write("#token", apiToken)
	host.enter(false)

	// The account has other devices.
	host.phase("warn")
	if got := host.text("#others"); got != "거실-NAS\nWORK-PC" {
		t.Errorf("other devices shown: %q", got)
	}
	host.shot("3-warn")
	host.click("#risk")
	host.phase("waiting")
	host.shot("4-waiting")
	code = host.text("#invite")

	// A damaged code is noticed before anything is sent anywhere.
	guest.write("#code", code[:40])
	guest.click("#join")
	guest.until(`state.phase === 'home' && state.notice.includes('초대 코드가 올바르지')`)
	guest.shot("5-bad-code")
	eval[any](guest, `document.getElementById('code').value = ''`)
	guest.write("#code", code)
	guest.click("#join")
	guest.phase("asking")
	host.phase("request")
	guest.shot("6-asking")
	host.shot("7-request")
	if h, g := host.text(`[data-phase="request"] .verify`), guest.text(`[data-phase="asking"] .verify`); h != g || len(h) != 19 {
		t.Errorf("numbers differ: %q and %q", h, g)
	}
	if got := host.text(`[data-phase="request"] h1`); got != "지영 님이 들어오려고 합니다" {
		t.Errorf("request shows %q", got)
	}
	host.click("#approve")
	host.phase("chat")
	guest.phase("chat")
	if h, g := host.text("header .peer"), guest.text("header .peer"); h != "지영" || g != "민수" {
		t.Errorf("host talks to %q, guest to %q", h, g)
	}

	// Talking. The marker is searched for on the page later.
	marker = fmt.Sprintf("비밀문장-%d", time.Now().UnixNano())
	guest.write("#text", "안녕! "+marker)
	guest.enter(false)
	lastFrom(host, "theirs", "안녕! "+marker)
	delivered(guest)
	host.write("#text", "첫 줄")
	host.enter(true)
	host.call("Input.insertText", map[string]any{"text": "둘째 줄 " + marker}, nil)
	host.click("#compose button")
	lastFrom(guest, "theirs", "첫 줄\n둘째 줄 "+marker)
	delivered(host)

	// Markup stays text.
	const markup = `<img src=x onerror="document.title='뚫림'"><b>굵게</b>`
	guest.write("#text", markup)
	guest.enter(false)
	lastFrom(host, "theirs", markup)
	if n := eval[int](host, `document.querySelectorAll('#log img, #log b').length`); n != 0 {
		t.Errorf("%d elements were made from a message", n)
	}

	// Enter that completes a Korean syllable does not send.
	guest.write("#text", "한")
	eval[any](guest, `document.getElementById('text').dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', isComposing: true, bubbles: true, cancelable: true}))`)
	if got := eval[string](guest, `document.getElementById('text').value`); got != "한" {
		t.Errorf("the text field holds %q", got)
	}
	guest.call("Input.insertText", map[string]any{"text": "글"}, nil)
	guest.enter(false)
	lastFrom(host, "theirs", "한글")

	// A long talk, both ways, in order.
	for i := range 12 {
		from, to := host, guest
		if i%2 == 1 {
			from, to = guest, host
		}
		msg := fmt.Sprintf("%d번째 메시지입니다. %s", i, strings.Repeat("길게 말해 볼게요. ", i%5))
		from.write("#text", msg)
		from.enter(false)
		lastFrom(to, "theirs", strings.TrimSpace(msg))
	}
	delivered(host)
	delivered(guest)

	host.theme("light")
	host.shot("8-chat-light")
	guest.theme("dark")
	guest.shot("9-chat-dark")
	// Both send a lot at once.
	const burst = 60
	for _, w := range []*window{host, guest} {
		eval[any](w, fmt.Sprintf(`for (let i = 0; i < %d; i++) { $('text').value = '%s ' + i; $('compose').requestSubmit(); }`, burst, w.name))
	}
	for _, w := range []*window{host, guest} {
		for _, from := range []struct{ name, class string }{{"host", "theirs"}, {"guest", "theirs"}} {
			if from.name == w.name {
				from.class = "mine"
			}
			w.until(fmt.Sprintf(`(() => {
				const got = [...document.querySelectorAll('#log .%s p')].map((p) => p.textContent).filter((t) => t.startsWith('%s '));
				return got.length === %d && got.every((t, i) => t === '%s ' + i) })()`, from.class, from.name, burst, from.name))
		}
		delivered(w)
	}
	host.until(newestInView)

	// The text field grows with the text, and the log makes room for it.
	host.write("#text", "1\n2\n3\n4\n5\n6")
	host.until(`$('text').clientHeight > 100 && ` + newestInView)
	host.shot("9b-long-text")

	// Whoever reads older messages is not pulled away from them.
	eval[any](guest, `$('log').scrollTop = 0`)
	guest.until(`!atEnd`)
	host.click("#compose button")
	lastFrom(guest, "theirs", "1\n2\n3\n4\n5\n6")
	guest.until(`$('log').scrollTop === 0`)

	return host, guest, marker, code
}

func TestConversation(t *testing.T) {
	t.Parallel()
	s := startServers(t)
	host, guest, marker, code := converse(t, s)

	// The guest leaves. The host can still read, then clears.
	guest.click("#quit")
	guest.phase("home")
	host.phase("over")
	if got := host.text("#ended .notice"); got != "상대가 방을 나갔습니다." {
		t.Errorf("the host reads %q", got)
	}
	host.until(newestInView)
	host.shot("10-over")
	for _, w := range []*window{host, guest} {
		if w == host {
			w.click("#ended .leave")
			w.phase("home")
		}
		if body := eval[string](w, `document.documentElement.textContent + document.getElementById('text').value + document.getElementById('code').value`); strings.Contains(body, marker) || strings.Contains(body, code) {
			t.Errorf("%s: the page still holds the conversation or the code", w.name)
		}
	}

	quit(t, host, guest)
	if c, d := s.created.Load(), s.deleted.Load(); c != 2 || d != 1 {
		t.Errorf("%d keys made and %d revoked, want 2 and 1", c, d)
	}
}

// Both PCs lose power in the middle of the talk. Although nobody could clean up,
// there is nothing readable on either disk.
func TestNothingOnDisk(t *testing.T) {
	t.Parallel()
	host, guest, marker, code := converse(t, startServers(t))
	host.write("#text", "아직 쓰는 중 "+marker)
	host.kill()
	guest.kill()
	for _, w := range []*window{host, guest} {
		w.nothingOnDisk(marker, code, apiToken, authKey, "번째 메시지입니다", "민수", "지영")
	}
}

// quit closes both windows and checks that nothing is left of them, and that
// their browsers never went online.
func quit(t *testing.T, windows ...*window) {
	t.Helper()
	began := time.Now()
	for _, w := range windows {
		eval[any](w, `setTimeout(() => window.runtime.Quit(), 0)`)
	}
	for _, w := range windows {
		if !w.exited(20 * time.Second) {
			t.Errorf("%s: still running %v after closing", w.name, time.Since(began).Round(time.Second))
			continue
		}
		left, _ := filepath.Glob(filepath.Join(w.temp, "*"))
		if len(left) > 0 {
			t.Errorf("%s: left behind: %v", w.name, left)
		}
		w.stayedOffline()
	}
	t.Logf("closed after %v", time.Since(began).Round(time.Millisecond))
}

// nothingOnDisk looks through every file the app and its browser have left
// after being killed, and fails if one contains a text. It tries the encodings
// that Windows and browsers use.
func (w *window) nothingOnDisk(texts ...string) {
	w.t.Helper()
	var needles [][]byte
	for _, s := range texts {
		var wide []byte
		for _, u := range utf16.Encode([]rune(s)) {
			wide = append(wide, byte(u), byte(u>>8))
		}
		needles = append(needles, []byte(s), wide)
	}
	files := 0
	for _, dir := range []string{w.temp, w.vault} {
		filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			// The browser needs a moment to notice that the app is gone.
			data, err := os.ReadFile(path)
			for try := 0; err != nil && !os.IsNotExist(err) && try < 100; try++ {
				time.Sleep(100 * time.Millisecond)
				data, err = os.ReadFile(path)
			}
			if err != nil && !os.IsNotExist(err) {
				w.t.Errorf("%s: could not look into a file: %v", w.name, err)
			}
			files++
			for i, n := range needles {
				if bytes.Contains(data, n) {
					w.t.Errorf("%s: %q can be read in %s", w.name, texts[i/2], path)
				}
			}
			return nil
		})
	}
	w.t.Logf("%s: searched %d files", w.name, files)
	if files < 10 {
		w.t.Errorf("%s: only %d files, the search looked in the wrong place", w.name, files)
	}
}

func TestDenied(t *testing.T) {
	t.Parallel()
	s := startServers(t)
	host, guest := people(t, s)
	code := invite(host)
	guest.write("#code", code)
	guest.click("#join")
	guest.phase("asking")
	host.phase("request")
	host.click("#deny")
	host.phase("home")
	guest.phase("over")
	guest.shot("denied")
	if got := guest.text(`[data-phase="over"] .notice`); got != "방장이 입장을 거절했습니다." {
		t.Errorf("the guest reads %q", got)
	}

	// Opening again works, without the token page this time, and giving up too.
	host.click("#open")
	host.phase("waiting")
	if again := host.text("#invite"); again == code {
		t.Error("the new room has the old code")
	}
	host.click(`[data-phase="waiting"] .leave`)
	host.phase("home")

	// The token can be removed.
	host.click("#forget")
	host.until(`document.getElementById('forget').hidden`)
	if left, _ := filepath.Glob(filepath.Join(host.vault, "*")); len(left) > 0 {
		t.Errorf("the token is still stored: %v", left)
	}
	guest.click(`[data-phase="over"] .leave`)
	guest.phase("home")
	quit(t, host, guest)
}

// The host's PC dies in the middle of the talk. The guest finds out.
func TestHostDisappears(t *testing.T) {
	t.Parallel()
	s := startServers(t)
	host, guest := people(t, s)
	meet(host, guest, invite(host))
	host.write("#text", "잠깐만")
	host.enter(false)
	lastFrom(guest, "theirs", "잠깐만")
	host.kill()
	began := time.Now()
	guest.within(50*time.Second, `state.phase === 'over' && state.notice === '연결이 끊어졌습니다.'`)
	t.Logf("the guest noticed after %v", time.Since(began).Round(time.Second))
	quit(t, guest)
}
