package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"secretchat/internal/room"
	"secretchat/internal/tailnet"
	"secretchat/internal/vault"
)

const (
	roomPort    = 7447
	inviteTTL   = time.Hour
	startLimit  = 60 * time.Second // to get into the network
	tokenPrefix = "tskey-api-"
)

// What the window shows. Exactly one at a time.
const (
	phaseHome    = "home"
	phaseToken   = "token"   // host: needs an access token first
	phaseWarn    = "warn"    // host: the account has other devices
	phaseOpening = "opening" // host: getting into the network
	phaseWaiting = "waiting" // host: invite is ready, nobody here yet
	phaseRequest = "request" // host: someone wants to come in
	phaseJoining = "joining" // guest: getting into the network
	phaseAsking  = "asking"  // guest: waiting for the host's approval
	phaseChat    = "chat"
	phaseOver    = "over"
)

// State is all the window needs to know, apart from the messages.
type State struct {
	Phase    string   `json:"phase"`
	Hosting  bool     `json:"hosting"`
	HasToken bool     `json:"hasToken"`
	Invite   string   `json:"invite"`
	Until    int64    `json:"until"` // when the invite expires, in Unix milliseconds
	Peer     string   `json:"peer"`
	Verify   string   `json:"verify"`
	Others   []string `json:"others"`
	Notice   string   `json:"notice"` // something the user should read
}

// App is what the window can call. Every exported method is reachable from it.
type App struct {
	vault   vault.Vault
	apiBase string // empty means Tailscale's own
	control string // empty means Tailscale's own

	// The way to the window and to Windows.
	emit       func(event string, data any)
	flash      func()
	copySecret func(string) error
	openURL    func(string)

	mu    sync.Mutex
	st    State
	cur   *visit         // nil if no room is open or being opened
	tasks sync.WaitGroup // visits, including those that are still cleaning up
}

// visit is one stay in one room, from the click on the button to the end.
type visit struct {
	ctx     context.Context
	cancel  context.CancelFunc
	name    string
	sess    *room.Session // guarded by App.mu
	cleanup []func()
}

func newApp(v vault.Vault) *App {
	a := &App{
		vault:      v,
		emit:       func(string, any) {},
		flash:      func() {},
		copySecret: func(string) error { return nil },
		openURL:    func(string) {},
	}
	a.st = a.home("")
	return a
}

func (a *App) home(notice string) State {
	token, _ := a.vault.Load()
	return State{Phase: phaseHome, HasToken: token != "", Notice: notice}
}

// State returns what to show right now.
func (a *App) State() State {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.st
}

// begin starts a visit in the background. run returns what to show at its end.
// Only one visit can be active, so a second click does nothing.
func (a *App) begin(name string, first State, run func(*visit) State) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cur != nil {
		return
	}
	v := &visit{name: name}
	v.ctx, v.cancel = context.WithCancel(context.Background())
	a.cur = v
	a.show(first)
	a.tasks.Go(func() {
		end := run(v)
		v.cancel()
		a.mu.Lock()
		if a.cur == v {
			a.cur = nil
			a.show(end)
		}
		a.mu.Unlock()
		// Leaving the network takes seconds. The window need not wait for it.
		for _, f := range slices.Backward(v.cleanup) {
			f()
		}
	})
}

// show must be called with a.mu held, so that the window gets states in order.
func (a *App) show(st State) {
	a.st = st
	a.emit("state", st)
}

// during runs f if the user is still in this visit.
func (a *App) during(v *visit, f func()) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cur != v {
		return false
	}
	f()
	return true
}

// SaveToken checks the host's access token, stores it and opens the room.
func (a *App) SaveToken(token, name string) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, tokenPrefix) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.cur == nil {
			a.show(State{Phase: phaseToken, Notice: "'" + tokenPrefix + "'로 시작하는 액세스 토큰을 넣어 주세요. 같은 페이지의 '인증 키(auth key)'와는 다른 것입니다."})
		}
		return
	}
	a.begin(name, State{Phase: phaseOpening, Hosting: true}, func(v *visit) State {
		api := tailnet.API{Token: token, Base: a.apiBase}
		if _, err := api.OtherDevices(v.ctx); err != nil {
			return a.failed(err, true)
		}
		if err := a.vault.Save(token); err != nil {
			return a.failed(err, true)
		}
		return a.host(v, false)
	})
}

// ForgetToken deletes the stored access token from this PC.
func (a *App) ForgetToken() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cur != nil {
		return
	}
	notice := "이 PC에서 토큰을 지웠습니다. Tailscale 관리 페이지에서도 폐기하면 완전히 무효가 됩니다."
	if err := a.vault.Delete(); err != nil {
		notice = explain(err, true)
	}
	a.show(a.home(notice))
}

// Open opens a room. acceptRisk is set once the host has read the warning about
// other devices in the account.
func (a *App) Open(name string, acceptRisk bool) {
	if token, err := a.vault.Load(); err != nil || token == "" {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.cur == nil {
			a.show(State{Phase: phaseToken})
		}
		return
	}
	a.begin(name, State{Phase: phaseOpening, Hosting: true}, func(v *visit) State {
		return a.host(v, acceptRisk)
	})
}

func (a *App) host(v *visit, acceptRisk bool) State {
	token, err := a.vault.Load()
	if err != nil {
		return a.failed(err, true)
	}
	api := tailnet.API{Token: token, Base: a.apiBase}
	others, err := api.OtherDevices(v.ctx)
	if err != nil {
		return a.failed(err, true)
	}
	if len(others) > 0 && !acceptRisk {
		return State{Phase: phaseWarn, Hosting: true, HasToken: true, Others: others}
	}

	own, err := api.CreateKey(v.ctx, "secret chat host", inviteTTL)
	if err != nil {
		return a.failed(err, true)
	}
	node, err := a.enter(v, own.Secret)
	if err != nil {
		return a.failed(err, true)
	}
	ln, err := node.Listen(roomPort)
	if err != nil {
		return a.failed(err, true)
	}
	h, err := room.NewHost()
	if err != nil {
		return a.failed(err, true)
	}
	key, err := api.CreateKey(v.ctx, "secret chat guest", inviteTTL)
	if err != nil {
		return a.failed(err, true)
	}
	v.cleanup = append(v.cleanup, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		api.DeleteKey(ctx, key.ID) // it may still be unused
	})

	invite := room.Invite{
		AuthKey:  key.Secret,
		Addr:     netip.AddrPortFrom(node.Addr(), roomPort),
		CertHash: h.CertHash(),
		Token:    h.Token(),
	}.Encode()
	a.during(v, func() {
		a.show(State{Phase: phaseWaiting, Hosting: true, Invite: invite, Until: time.Now().Add(inviteTTL).UnixMilli()})
	})

	ctx, cancel := context.WithTimeout(v.ctx, inviteTTL)
	defer cancel()
	sess, err := h.Wait(ctx, ln)
	if errors.Is(err, context.DeadlineExceeded) {
		return a.home("1시간 동안 아무도 들어오지 않아 방을 닫았습니다.")
	}
	if err != nil {
		return a.failed(err, true)
	}
	a.during(v, func() {
		v.sess = sess
		name := sess.Name()
		if name == "" {
			name = "이름을 적지 않은 사람"
		}
		a.show(State{Phase: phaseRequest, Hosting: true, Peer: name, Verify: sess.Verify()})
		a.flash()
	})
	return a.talk(v, sess)
}

// Join enters a room with an invite code.
func (a *App) Join(name, code string) {
	inv, err := room.ParseInvite(code)
	if err != nil {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.cur == nil {
			a.show(a.home(explain(err, false)))
		}
		return
	}
	a.begin(name, State{Phase: phaseJoining}, func(v *visit) State {
		node, err := a.enter(v, inv.AuthKey)
		if err != nil {
			return a.failed(err, false)
		}
		conn, err := node.Dial(v.ctx, inv.Addr)
		if err != nil {
			return a.failed(err, false)
		}
		sess, err := room.Join(v.ctx, conn, inv, v.name)
		if err != nil {
			return a.failed(err, false)
		}
		a.during(v, func() {
			v.sess = sess
			a.show(State{Phase: phaseAsking, Verify: sess.Verify()})
		})
		return a.talk(v, sess)
	})
}

// enter joins the network and makes sure the visit leaves it again.
func (a *App) enter(v *visit, key string) (*tailnet.Node, error) {
	ctx, cancel := context.WithTimeout(v.ctx, startLimit)
	defer cancel()
	node, err := tailnet.Start(ctx, key, a.control)
	if err != nil {
		return nil, err
	}
	v.cleanup = append(v.cleanup, node.Close)
	return node, nil
}

// talk passes on what happens in the session until it ends.
func (a *App) talk(v *visit, sess *room.Session) State {
	defer sess.Close()
	over := func(why string) State {
		st := a.State()
		return State{Phase: phaseOver, Hosting: st.Hosting, Peer: st.Peer, Notice: why}
	}
	for {
		var e room.Event
		select {
		case <-v.ctx.Done():
			return a.home("")
		case got, ok := <-sess.Events():
			if !ok {
				return over("연결이 끊어졌습니다.")
			}
			e = got
		}
		switch e.Kind {
		case room.Approved:
			a.during(v, func() {
				st := a.st
				st.Phase, st.Peer = phaseChat, e.Name
				if st.Peer == "" {
					st.Peer = "방장"
				}
				a.show(st)
				a.flash()
			})
		case room.Message:
			a.during(v, func() {
				a.emit("message", e.Text)
				a.flash()
			})
		case room.Delivered:
			a.during(v, func() { a.emit("delivered", e.ID) })
		case room.Denied:
			return over("방장이 입장을 거절했습니다.")
		case room.Left:
			return over("상대가 방을 나갔습니다.")
		case room.Lost:
			return over("연결이 끊어졌습니다.")
		}
	}
}

// Approve lets the person who is asking into the room.
func (a *App) Approve() {
	a.mu.Lock()
	if a.cur == nil || a.st.Phase != phaseRequest {
		a.mu.Unlock()
		return
	}
	sess, name := a.cur.sess, a.cur.name
	st := a.st
	st.Phase = phaseChat
	a.show(st) // first, because the guest's first message may follow at once
	a.mu.Unlock()
	if name = room.CleanName(name); name == "" {
		name = "방장"
	}
	sess.Approve(name) // if this fails, the session reports the loss itself
}

// Deny turns them away. The invite is used up, so the room closes.
func (a *App) Deny() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cur == nil || a.st.Phase != phaseRequest {
		return
	}
	v := a.cur
	a.cur = nil
	a.show(a.home("거절하고 방을 닫았습니다. 쓰인 초대 코드는 다시 쓸 수 없으니, 방을 새로 만들어 새 코드를 보내 주세요."))
	a.tasks.Go(func() {
		v.sess.Deny()
		v.cancel()
	})
}

// Send sends a message and returns its number. "delivered" reports the number up
// to which all have arrived.
func (a *App) Send(text string) (uint64, error) {
	a.mu.Lock()
	var sess *room.Session
	if a.cur != nil && a.st.Phase == phaseChat {
		sess = a.cur.sess
	}
	a.mu.Unlock()
	if sess == nil {
		return 0, errors.New("대화가 끝났습니다.")
	}
	id, err := sess.Send(text)
	switch {
	case errors.Is(err, room.ErrTooLong):
		return 0, fmt.Errorf("한 번에 %d자까지 보낼 수 있습니다.", room.MaxText)
	case errors.Is(err, room.ErrEmpty):
		return 0, errors.New("보낼 내용이 없습니다.")
	case err != nil:
		return 0, errors.New("보내지 못했습니다.")
	}
	return id, nil
}

// CopyInvite puts the invite code on the clipboard, but not in its history.
func (a *App) CopyInvite() error {
	if code := a.State().Invite; code == "" || a.copySecret(code) != nil {
		return errors.New("복사하지 못했습니다. 다시 눌러 주세요.")
	}
	return nil
}

// OpenKeysPage shows the page where the host makes an access token.
func (a *App) OpenKeysPage() {
	a.openURL("https://login.tailscale.com/admin/settings/keys")
}

// ChangeToken asks for another access token.
func (a *App) ChangeToken() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cur == nil {
		a.show(State{Phase: phaseToken})
	}
}

// Leave closes the room, or gives up opening or joining one, and goes back to
// the start.
func (a *App) Leave() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cur != nil {
		a.cur.cancel()
		a.cur = nil
	}
	a.show(a.home(""))
}

// shutdown leaves the room and waits until the network has forgotten this PC.
func (a *App) shutdown() {
	a.Leave()
	done := make(chan struct{})
	go func() {
		a.tasks.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(12 * time.Second):
	}
}

// failed decides where to go after an error and what to tell the user.
func (a *App) failed(err error, hosting bool) State {
	if errors.Is(err, tailnet.ErrBadToken) || errors.Is(err, tailnet.ErrForbidden) {
		return State{Phase: phaseToken, Hosting: true, Notice: explain(err, hosting)}
	}
	return a.home(explain(err, hosting))
}

func explain(err error, hosting bool) string {
	switch {
	case errors.Is(err, context.Canceled):
		return ""
	case errors.Is(err, room.ErrBadInvite):
		return "초대 코드가 올바르지 않습니다. 처음부터 끝까지 빠짐없이 복사했는지 확인해 주세요."
	case errors.Is(err, room.ErrInviteVersion):
		return "초대 코드를 만든 앱과 버전이 다릅니다. 두 사람 모두 같은 버전을 써 주세요."
	case errors.Is(err, room.ErrWrongHost):
		return "응답한 상대가 이 방의 방장이 아니어서 연결을 끊었습니다. 방장에게 직접 확인해 주세요."
	case errors.Is(err, room.ErrTooManyTry):
		return "틀린 코드로 들어오려는 시도가 이어져 방을 닫았습니다."
	case errors.Is(err, tailnet.ErrKeyRejected) && !hosting:
		return "이미 썼거나 만료된 초대 코드입니다. 방장에게 새 코드를 받아 주세요."
	case errors.Is(err, tailnet.ErrKeyRejected):
		return "Tailscale이 접속을 거부했습니다. 잠시 뒤에 다시 시도해 주세요."
	case errors.Is(err, tailnet.ErrNoHost):
		return "방장을 찾을 수 없습니다. 방이 이미 닫혔을 수 있습니다."
	case errors.Is(err, tailnet.ErrBadToken):
		return "토큰이 맞지 않거나 만료되었습니다. 새 토큰을 만들어 넣어 주세요."
	case errors.Is(err, tailnet.ErrForbidden):
		return "이 토큰에는 권한이 없습니다. 계정 소유자나 관리자가 만든 토큰이 필요합니다."
	case errors.Is(err, tailnet.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return "네트워크가 응답하지 않습니다. 인터넷 연결을 확인하고 다시 시도해 주세요."
	}
	return "문제가 생겼습니다: " + err.Error()
}
