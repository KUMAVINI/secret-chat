//go:build e2e

package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/coder/websocket"
	"golang.org/x/sys/windows"
)

// window is one running copy of the app, driven through the browser's
// debugging interface.
type window struct {
	t     *testing.T
	name  string
	temp  string // its %TEMP%
	vault string
	app   *exec.Cmd
	ended chan struct{}
	conn  *websocket.Conn
	id    int
}

func open(t *testing.T, name, control, api string) *window {
	t.Helper()
	w := &window{t: t, name: name, temp: filepath.Join(t.TempDir(), "temp"), vault: filepath.Join(t.TempDir(), "vault")}
	if err := os.MkdirAll(w.temp, 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	w.start(
		"TEMP="+w.temp, "TMP="+w.temp,
		"SC_E2E_VAULT="+w.vault, "SC_E2E_CONTROL="+control, "SC_E2E_API="+api,
		fmt.Sprintf(`SC_E2E_BROWSER=--remote-debugging-port=%d --disable-backgrounding-occluded-windows --log-net-log="%s"`, port, w.netLog()),
	)
	w.attach(port)
	w.until(`document.querySelector('section[data-phase="home"]:not([hidden])') !== null`)
	return w
}

func (w *window) start(extra ...string) {
	w.t.Helper()
	// What the app prints goes to a file, to be shown if it ends by itself.
	out, err := os.Create(filepath.Join(filepath.Dir(w.temp), "output.txt"))
	if err != nil {
		w.t.Fatal(err)
	}
	defer out.Close()
	user, err := ordinaryUser()
	if err != nil {
		w.t.Fatal(err)
	}
	w.app = exec.Command(appExe)
	w.app.Env = append(os.Environ(), extra...)
	w.app.Stdout, w.app.Stderr = out, out
	w.app.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(user)}
	if err := w.app.Start(); err != nil {
		w.t.Fatal(err)
	}
	w.ended = make(chan struct{})
	go func() {
		w.app.Wait()
		close(w.ended)
	}()
	w.t.Cleanup(w.kill)
}

// ordinaryUser returns a token without administrator rights for the app to run
// with, or 0 if the test has no such rights itself. The app must not need them.
func ordinaryUser() (windows.Token, error) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return 0, nil
	}
	var own, limited windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &own); err != nil {
		return 0, err
	}
	defer own.Close()
	const luaToken = 0x4
	if r, _, err := windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken").Call(
		uintptr(own), luaToken, 0, 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(&limited))); r == 0 {
		return 0, err
	}
	medium, err := windows.CreateWellKnownSid(windows.WinMediumLabelSid)
	if err != nil {
		return 0, err
	}
	label := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: medium, Attributes: windows.SE_GROUP_INTEGRITY}}
	return limited, windows.SetTokenInformation(limited, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&label)), label.Size())
}

// netLog is where the browser writes down all it does on the network.
func (w *window) netLog() string { return filepath.Join(filepath.Dir(w.temp), "net.json") }

// stayedOffline fails if the browser behind the window has tried to reach
// anyone. The app itself is not in this log.
func (w *window) stayedOffline() {
	w.t.Helper()
	data, err := os.ReadFile(w.netLog())
	if err != nil {
		w.t.Fatal(err)
	}
	var log struct {
		Constants struct{ LogEventTypes map[string]int }
		Events    []struct {
			Type   int
			Params json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &log); err != nil {
		w.t.Fatalf("%s: network log: %v", w.name, err)
	}
	types := log.Constants.LogEventTypes
	seen := map[int]int{}
	for _, e := range log.Events {
		seen[e.Type]++
		switch e.Type {
		case types["TCP_CONNECT_ATTEMPT"], types["UDP_BYTES_SENT"]:
			w.t.Errorf("%s: the browser went online: %s", w.name, e.Params)
		}
	}
	asked := seen[types["HOST_RESOLVER_MANAGER_REQUEST"]]
	w.t.Logf("%s: network log with %d events, the browser asked for a server %d times", w.name, len(log.Events), asked)
	if types["TCP_CONNECT_ATTEMPT"] == 0 || types["UDP_BYTES_SENT"] == 0 || seen[types["URL_REQUEST_START_JOB"]] == 0 {
		w.t.Errorf("%s: the network log is not what this test expects", w.name)
	}
}

func (w *window) kill() {
	w.app.Process.Kill()
	w.exited(5 * time.Second)
}

// exited waits for the app to end.
func (w *window) exited(limit time.Duration) bool {
	select {
	case <-w.ended:
		return true
	case <-time.After(limit):
		return false
	}
}
func (w *window) attach(port int) {
	w.t.Helper()
	seen := "nothing"
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		if w.exited(0) {
			out, _ := os.ReadFile(filepath.Join(filepath.Dir(w.temp), "output.txt"))
			w.t.Fatalf("%s: the app ended: %v\n%s", w.name, w.app.ProcessState, out)
		}
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json/list", port))
		if err != nil {
			seen = err.Error()
			continue
		}
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		seen = string(data)
		var pages []struct{ Type, URL, WebSocketDebuggerURL string }
		json.Unmarshal(data, &pages)
		for _, p := range pages {
			if p.Type == "page" && strings.Contains(p.URL, "wails.localhost") {
				c, _, err := websocket.Dial(context.Background(), p.WebSocketDebuggerURL, nil)
				if err != nil {
					w.t.Fatal(err)
				}
				c.SetReadLimit(64 << 20)
				w.conn = c
				w.t.Cleanup(func() { c.CloseNow() })
				// The window never gets the real focus, the page should act as if.
				w.call("Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}, nil)
				return
			}
		}
	}
	files, _ := filepath.Glob(filepath.Join(w.temp, "*", "*"))
	w.t.Fatalf("%s: the window did not appear; the browser says: %s\nits files: %v", w.name, seen, files)
}

func (w *window) call(method string, params, out any) {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	w.id++
	msg, _ := json.Marshal(map[string]any{"id": w.id, "method": method, "params": params})
	if err := w.conn.Write(ctx, websocket.MessageText, msg); err != nil {
		w.t.Fatalf("%s: %s: %v", w.name, method, err)
	}
	for {
		_, data, err := w.conn.Read(ctx)
		if err != nil {
			w.t.Fatalf("%s: %s: %v", w.name, method, err)
		}
		var r struct {
			ID     int
			Result json.RawMessage
			Error  *struct{ Message string }
		}
		json.Unmarshal(data, &r)
		if r.ID != w.id {
			continue
		}
		if r.Error != nil {
			w.t.Fatalf("%s: %s: %s", w.name, method, r.Error.Message)
		}
		if out != nil {
			if err := json.Unmarshal(r.Result, out); err != nil {
				w.t.Fatal(err)
			}
		}
		return
	}
}

// eval runs JavaScript in the window and returns its value.
func eval[T any](w *window, js string) T {
	w.t.Helper()
	var r struct {
		Result           struct{ Value T }
		ExceptionDetails *struct {
			Exception struct{ Description string }
		}
	}
	w.call("Runtime.evaluate", map[string]any{"expression": js, "awaitPromise": true, "returnByValue": true}, &r)
	if r.ExceptionDetails != nil {
		w.t.Fatalf("%s: %s\n%s", w.name, js, r.ExceptionDetails.Exception.Description)
	}
	return r.Result.Value
}

func (w *window) until(js string) {
	w.t.Helper()
	w.within(30*time.Second, js)
}

func (w *window) within(limit time.Duration, js string) {
	w.t.Helper()
	deadline := time.Now().Add(limit)
	for !eval[bool](w, js) {
		if time.Now().After(deadline) {
			w.shot("failed")
			w.t.Fatalf("%s: still not true after %v: %s\nthe window shows:\n%s", w.name, limit, js, eval[string](w, "document.body.innerText"))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// phase waits until the window shows the given page. It gives up early if the
// app went back to the start with a complaint.
func (w *window) phase(p string) {
	w.t.Helper()
	began := time.Now()
	complaining := began
	for {
		st := eval[struct{ Phase, Notice string }](w, "state")
		if st.Phase == p {
			return
		}
		// Right after a click the page may still show what it said before.
		if st.Phase != "home" || st.Notice == "" {
			complaining = time.Now()
		}
		if time.Since(complaining) > 3*time.Second || time.Since(began) > 30*time.Second {
			w.shot("failed")
			w.t.Fatalf("%s: wanted the page %q, got %q: %s", w.name, p, st.Phase, st.Notice)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (w *window) text(selector string) string {
	w.t.Helper()
	return eval[string](w, fmt.Sprintf("document.querySelector(%q).innerText", selector))
}

// click presses the mouse in the middle of an element, as a person would. It
// fails if the element is out of sight or covered.
func (w *window) click(selector string) {
	w.t.Helper()
	at := eval[[]float64](w, fmt.Sprintf(`(() => {
		const e = document.querySelector(%q);
		e.scrollIntoView({block: 'nearest'});
		const r = e.getBoundingClientRect(), x = r.x + r.width / 2, y = r.y + r.height / 2;
		const hit = document.elementFromPoint(x, y);
		return hit && (hit === e || e.contains(hit)) ? [x, y] : [];
	})()`, selector))
	if len(at) != 2 {
		w.shot("failed")
		w.t.Fatalf("%s: cannot click %s", w.name, selector)
	}
	for _, kind := range []string{"mousePressed", "mouseReleased"} {
		w.call("Input.dispatchMouseEvent", map[string]any{"type": kind, "x": at[0], "y": at[1], "button": "left", "clickCount": 1}, nil)
	}
}

// write types into an element.
func (w *window) write(selector, text string) {
	w.t.Helper()
	w.click(selector)
	w.call("Input.insertText", map[string]any{"text": text}, nil)
}

func (w *window) enter(shift bool) {
	w.t.Helper()
	mod := 0
	if shift {
		mod = 8
	}
	for _, kind := range []string{"keyDown", "keyUp"} {
		p := map[string]any{"type": kind, "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13, "modifiers": mod}
		if kind == "keyDown" {
			p["text"] = "\r"
		}
		w.call("Input.dispatchKeyEvent", p, nil)
	}
}

// shot saves a picture of the window if SC_SHOTS names a folder.
func (w *window) shot(what string) {
	w.t.Helper()
	dir := os.Getenv("SC_SHOTS")
	if dir == "" {
		return
	}
	var r struct{ Data string }
	w.call("Page.captureScreenshot", map[string]any{"format": "png"}, &r)
	png, _ := base64.StdEncoding.DecodeString(r.Data)
	name := strings.ReplaceAll(w.t.Name(), "/", "-") + "-" + w.name + "-" + what + ".png"
	if err := os.WriteFile(filepath.Join(dir, name), png, 0o600); err != nil {
		w.t.Error(err)
	}
}

// theme switches between the light and the dark look.
func (w *window) theme(t string) {
	w.t.Helper()
	w.call("Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{{"name": "prefers-color-scheme", "value": t}}}, nil)
}
