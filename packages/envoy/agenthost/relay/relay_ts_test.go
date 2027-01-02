package relay

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/clock/clocktest"
)

type peer struct {
	conn    *websocket.Conn
	auth    string
	proof   string
	heard   chan wireRequest
	ended   chan struct{}
	end     error
	writeMu sync.Mutex
}

func (p *peer) write(frame any) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	return p.conn.WriteJSON(frame)
}

func (p *peer) send(t *testing.T, frame any) {
	t.Helper()
	if err := p.write(frame); err != nil {
		t.Fatalf("the listener could not send %v: %v", frame, err)
	}
}

func (p *peer) sendText(t *testing.T, text string) {
	t.Helper()
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if err := p.conn.WriteMessage(websocket.TextMessage, []byte(text)); err != nil {
		t.Fatalf("the listener could not send %q: %v", text, err)
	}
}

func (p *peer) pong(data string) error {
	return p.conn.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(time.Second))
}

func (p *peer) close(t *testing.T, code int, reason string) {
	t.Helper()
	if err := p.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second)); err != nil {
		t.Fatalf("the listener could not close %d %s: %v", code, reason, err)
	}
}

func (p *peer) expect(t *testing.T, op, subject string, sid int64) {
	t.Helper()
	got := receive(t, p.heard)
	if got.Op != op || got.Subject != subject || got.SID == nil || *got.SID != sid {
		t.Fatalf("the listener heard %s, want %s %d %q", shown(got), op, sid, subject)
	}
}

func (p *peer) quiet(t *testing.T, what string) {
	t.Helper()
	select {
	case got := <-p.heard:
		t.Fatalf("%s: the listener heard %s", what, shown(got))
	default:
	}
}

func shown(req wireRequest) string {
	sid := "with no sid"
	if req.SID != nil {
		sid = "sid " + strconv.FormatInt(*req.SID, 10)
	}
	return fmt.Sprintf("%s %s %q (%d bytes of data)", req.Op, sid, req.Subject, len(req.Data))
}

type listener struct {
	server *httptest.Server
	peers  chan *peer
	opened atomic.Int32
}

func newListener(t *testing.T, answer func(*peer, wireRequest) (refused bool), ping func(*peer, string) error) *listener {
	t.Helper()
	l := &listener{peers: make(chan *peer, 64)}
	l.server = relayServer(t, false, func(conn *websocket.Conn, req *http.Request) {
		l.opened.Add(1)
		p := &peer{
			conn: conn, auth: req.Header.Get("Authorization"), proof: req.Header.Get("DPoP"),
			heard: make(chan wireRequest, 1024), ended: make(chan struct{}),
		}
		defer close(p.ended)
		if ping != nil {
			conn.SetPingHandler(func(data string) error { return ping(p, data) })
		}
		l.peers <- p
		held := map[int64]bool{}
		for {
			var got wireRequest
			if p.end = conn.ReadJSON(&got); p.end != nil {
				return
			}
			p.heard <- got
			if answer != nil && answer(p, got) {
				continue
			}
			if got.SID != nil && got.Op == "sub" && held[*got.SID] {
				_ = p.write(map[string]any{"op": "err", "sid": *got.SID, "code": "bad_frame"})
				_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "bad_frame"), time.Now().Add(time.Second))
				continue
			}
			if got.SID != nil && got.Op == "sub" {
				held[*got.SID] = true
			}
			if got.SID != nil && got.Op == "unsub" {
				delete(held, *got.SID)
			}
		}
	})
	return l
}

func (l *listener) next(t *testing.T) *peer {
	t.Helper()
	return receive(t, l.peers)
}

func (l *listener) none(t *testing.T, what string) {
	t.Helper()
	select {
	case <-l.peers:
		t.Fatalf("%s: the relay opened a socket", what)
	default:
	}
}

type ask struct {
	status int
	auth   string
	arms   int
}

type gate struct {
	server *httptest.Server
	status atomic.Int32
	asked  chan ask
	clock  atomic.Pointer[clocktest.Fake]
}

func newGate(t *testing.T, behind *httptest.Server) *gate {
	t.Helper()
	target, err := url.Parse(behind.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	g := &gate{asked: make(chan ask, 64)}
	g.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		a := ask{status: int(g.status.Load()), auth: req.Header.Get("Authorization")}
		if c := g.clock.Load(); c != nil {
			a.arms = c.Arms()
		}
		if a.status == 0 {
			a.status = http.StatusSwitchingProtocols
		}
		g.asked <- a
		if a.status != http.StatusSwitchingProtocols {
			http.Error(w, "refused while the test says so", a.status)
			return
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(g.server.Close)
	return g
}

func (g *gate) next(t *testing.T, status int, auth string) {
	t.Helper()
	g.nextArms(t, status, auth)
}

func (g *gate) nextArms(t *testing.T, status int, auth string) (arms int) {
	t.Helper()
	got := receive(t, g.asked)
	if got.status != status || got.auth != auth {
		t.Fatalf("the upgrade was answered %d and presented %q, want %d and %q", got.status, got.auth, status, auth)
	}
	return got.arms
}

func waitOutAfter(t *testing.T, c *clocktest.Fake, arms int, wait time.Duration, none func(what string)) {
	t.Helper()
	at := c.Now().Add(wait)
	c.AwaitArmedWhere(t, fmt.Sprintf("the wait before the relay opens again, armed after the upgrade's bound and due %s from now", wait), func(armed []time.Time) bool {
		return c.Arms() > arms && len(armed) == 1 && armed[0].Equal(at)
	})
	none("before its wait of " + wait.String() + " ended")
	c.Advance(wait)
}

func (g *gate) none(t *testing.T, what string) {
	t.Helper()
	select {
	case got := <-g.asked:
		t.Fatalf("%s: the relay asked for an upgrade, answered %d", what, got.status)
	default:
	}
}

type trades struct {
	refuse atomic.Int32
	asked  atomic.Int32
	minted atomic.Int32
}

func refusingBroker(t *testing.T) (*cipherclient.Client, *trades) {
	t.Helper()
	tr := &trades{}
	return brokerServing(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		tr.asked.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch status := int(tr.refuse.Load()); status {
		case 0:
			fmt.Fprintf(w, `{"access_token":"fixture-relay-%d","token_type":"DPoP","expires_in":3600}`, tr.minted.Add(1))
		case http.StatusBadRequest:
			w.WriteHeader(status)
			fmt.Fprint(w, `{"error":"invalid_grant","error_description":"the test refuses this trade"}`)
		default:
			w.WriteHeader(status)
			fmt.Fprint(w, `{"error":"temporarily_unavailable","error_description":"the test answers no trade"}`)
		}
	})), tr
}

func brokerServing(t *testing.T, trade http.Handler) *cipherclient.Client {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	broker := httptest.NewServer(trade)
	t.Cleanup(broker.Close)
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker.URL), Key: key, Subject: brokerIdentity{},
		Session: testSession, NoLauncherCredential: true, HTTP: broker.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

type trace struct {
	mu  sync.Mutex
	all []string
}

func (tr *trace) add(line string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.all = append(tr.all, line)
}

func (tr *trace) list() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return slices.Clone(tr.all)
}

func fakeClock(r *Relay) *clocktest.Fake {
	c := clocktest.New(time.Now())
	r.clock = c
	return c
}

func onlyArmed(t *testing.T, c *clocktest.Fake, what string, after time.Duration) {
	t.Helper()
	at := c.Now().Add(after)
	c.AwaitArmedWhere(t, fmt.Sprintf("%s, alone on the relay's clock and due %s from now", what, after), func(armed []time.Time) bool {
		return len(armed) == 1 && armed[0].Equal(at)
	})
}

func settle(t *testing.T, c *clocktest.Fake) {
	t.Helper()
	onlyArmed(t, c, "the open socket's first ping", pingInterval)
	c.Advance(time.Millisecond)
}

func waitOut(t *testing.T, c *clocktest.Fake, wait time.Duration, none func(what string)) {
	t.Helper()
	onlyArmed(t, c, "the wait before the relay opens again", wait)
	none("before its wait of " + wait.String() + " ended")
	c.Advance(wait)
}

func waitClosed(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(7 * time.Second):
		t.Fatalf("%s did not happen", what)
	}
}

func delivery(data string) map[string]any {
	return map[string]any{
		"op": "msg", "sid": deliverySID, "subject": testDeliver, "reply": testReply,
		"headers": map[string][]string{"Envoy-Subject": {"notifications.agent.ses_relay"}}, "data": []byte(data),
	}
}

func token(n int) string { return "DPoP fixture-relay-" + strconv.Itoa(n) }

var reopenCases = []struct {
	name  string
	after int
	err   error
	waits []time.Duration
}{
	{"closed 4401", 0, &CloseError{Code: 4401}, []time.Duration{0, 0, 0}},
	{"closed 1012", 0, &CloseError{Code: 1012}, []time.Duration{0, 0, 0}},
	{"closed 4403", 0, &CloseError{Code: 4403}, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}},
	{"closed 1013", 0, &CloseError{Code: 1013}, []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second}},
	{"closed 1001", 0, &CloseError{Code: 1001}, []time.Duration{0, time.Second, 2 * time.Second}},
	{"closed 1006", 0, &CloseError{Code: 1006}, []time.Duration{0, time.Second, 2 * time.Second}},
	{"closed 1008", 0, &CloseError{Code: 1008}, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}},
	{"refused 401", 0, &UpgradeError{Status: 401}, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}},
	{"refused 403 after a 4401", 4401, &UpgradeError{Status: 403}, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}},
	{"refused 503 after a 1013", 1013, &UpgradeError{Status: 503}, []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second}},
	{"refused 503 after a 1012", 1012, &UpgradeError{Status: 503}, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}},
	{"refused 429", 0, &UpgradeError{Status: 429}, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}},
	{"never answered after a 1012", 1012, fmt.Errorf("failed to WebSocket dial: %w", context.DeadlineExceeded), []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}},
	{"a trade the broker refused", 0, &tradeError{errors.New("the secrets broker refused this machine's identity: HTTP 400 invalid_grant")}, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}},
	{"a trade the broker did not answer", 0, &tradeError{io.ErrUnexpectedEOF}, []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second}},
}

func TestEachEndWaitsAsItsRunSaysDoublingWithEachEndOfThatRun(t *testing.T) {
	t.Parallel()
	for _, c := range reopenCases {
		retry := reconnect{lastClose: c.after}
		var got []time.Duration
		for range c.waits {
			got = append(got, retry.delay(c.err))
		}
		if !slices.Equal(got, c.waits) {
			t.Errorf("%s: the waits are %v, want %v", c.name, got, c.waits)
		}
	}
}

func TestNoWaitPassesAMinuteHoweverLongItsRunGoesOn(t *testing.T) {
	t.Parallel()
	for _, c := range reopenCases {
		retry := reconnect{lastClose: c.after}
		var last time.Duration
		for range 21 {
			last = retry.delay(c.err)
			if last > time.Minute {
				t.Fatalf("%s: a wait of %v passes a minute", c.name, last)
			}
		}
		want := time.Minute
		if c.waits[2] == 0 {
			want = 0
		}
		if last != want {
			t.Errorf("%s: the 21st wait is %v, want %v", c.name, last, want)
		}
	}
}

func TestTheTokensEndsShareOneRunOfWaitsTheBrokersAnotherAndEachOtherCloseItsOwn(t *testing.T) {
	t.Parallel()
	var retry reconnect
	for _, step := range []struct {
		name string
		err  error
		want time.Duration
	}{
		{"a close 4403", &CloseError{Code: 4403}, time.Second},
		{"an upgrade refused 401", &UpgradeError{Status: 401}, 2 * time.Second},
		{"an upgrade refused 403", &UpgradeError{Status: 403}, 4 * time.Second},
		{"a close 1013 after the token's run", &CloseError{Code: 1013}, 5 * time.Second},
		{"an upgrade refused 503 after the 1013", &UpgradeError{Status: 503}, 10 * time.Second},
		{"a trade the broker did not answer", &tradeError{io.ErrUnexpectedEOF}, 20 * time.Second},
		{"a close 1008", &CloseError{Code: 1008}, time.Second},
		{"a close 1011", &CloseError{Code: 1011}, time.Second},
		{"a second close 1008", &CloseError{Code: 1008}, 2 * time.Second},
		{"a second close 1011", &CloseError{Code: 1011}, 2 * time.Second},
		{"an upgrade refused 429", &UpgradeError{Status: 429}, time.Second},
		{"an upgrade never answered", fmt.Errorf("failed to WebSocket dial: %w", context.DeadlineExceeded), 2 * time.Second},
		{"a trade the broker refused", &tradeError{errors.New("HTTP 400 invalid_grant")}, 4 * time.Second},
		{"an upgrade refused 503 after a 1011", &UpgradeError{Status: 503}, 8 * time.Second},
		{"a close 4403 again", &CloseError{Code: 4403}, 8 * time.Second},
	} {
		if got := retry.delay(step.err); got != step.want {
			t.Fatalf("after %s the wait is %v, want %v", step.name, got, step.want)
		}
	}
}

func TestAClose4401ReopensAtOnceWithAFreshTokenAndTakesItsSubjectAgain(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	r := newRelay(t, l.server)
	fakeClock(r)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	runRelay(t, r)
	first := l.next(t)
	first.expect(t, "sub", testDeliver, deliverySID)
	flushRelay(t, r)
	first.close(t, 4401, "credential_expired")
	second := l.next(t)
	second.expect(t, "sub", testDeliver, deliverySID)
	if first.auth != token(1) || second.auth != token(2) {
		t.Fatalf("the opens presented %q and then %q, want %q and then a fresh %q", first.auth, second.auth, token(1), token(2))
	}
	flushRelay(t, r)
}

func TestAClose4403ReopensWithAFreshTokenAfterOneSecondThenTwo(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	r := newRelay(t, l.server)
	c := fakeClock(r)
	runRelay(t, r)
	none := func(what string) { l.none(t, what) }
	var auths []string
	for _, wait := range []time.Duration{time.Second, 2 * time.Second} {
		p := l.next(t)
		auths = append(auths, p.auth)
		settle(t, c)
		p.close(t, 4403, "credential_refused")
		waitOut(t, c, wait, none)
	}
	auths = append(auths, l.next(t).auth)
	if want := []string{token(1), token(2), token(3)}; !slices.Equal(auths, want) {
		t.Fatalf("the opens presented %q, want %q", auths, want)
	}
}

func TestAClose1013ReopensAfterFiveSecondsThenTenOnTheTokenItHolds(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	r := newRelay(t, l.server)
	c := fakeClock(r)
	runRelay(t, r)
	none := func(what string) { l.none(t, what) }
	var auths []string
	for _, wait := range []time.Duration{5 * time.Second, 10 * time.Second} {
		p := l.next(t)
		auths = append(auths, p.auth)
		settle(t, c)
		p.close(t, 1013, "broker_unavailable")
		waitOut(t, c, wait, none)
	}
	auths = append(auths, l.next(t).auth)
	if want := []string{token(1), token(1), token(1)}; !slices.Equal(auths, want) {
		t.Fatalf("the opens presented %q, want the token it holds, %q", auths, want)
	}
}

func TestClosesWith4401And1012ReopenAtOnceHoweverOftenTheyCome(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	r := newRelay(t, l.server)
	fakeClock(r)
	runRelay(t, r)
	p := l.next(t)
	auths := []string{p.auth}
	for _, code := range []int{4401, 1012, 4401, 1012} {
		p.close(t, code, "closed by the test")
		p = l.next(t)
		auths = append(auths, p.auth)
	}
	if want := []string{token(1), token(2), token(2), token(3), token(3)}; !slices.Equal(auths, want) {
		t.Fatalf("the opens presented %q, want %q: a fresh token after each 4401 and the token it holds after each 1012", auths, want)
	}
	flushRelay(t, r)
}

func TestAClose1001ReopensAtOnceThenAfterOneSecondWhileItRepeats(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	r := newRelay(t, l.server)
	c := fakeClock(r)
	runRelay(t, r)
	first := l.next(t)
	first.close(t, 1001, "going_away")
	second := l.next(t)
	settle(t, c)
	second.close(t, 1001, "going_away")
	waitOut(t, c, time.Second, func(what string) { l.none(t, what) })
	third := l.next(t)
	if auths := []string{first.auth, second.auth, third.auth}; !slices.Equal(auths, []string{token(1), token(1), token(1)}) {
		t.Fatalf("the opens presented %q, want the token it holds each time", auths)
	}
}

func TestAClose1008ReopensAfterOneSecondThenTwoOnTheTokenItHolds(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	r := newRelay(t, l.server)
	c := fakeClock(r)
	runRelay(t, r)
	none := func(what string) { l.none(t, what) }
	var auths []string
	for _, wait := range []time.Duration{time.Second, 2 * time.Second} {
		p := l.next(t)
		auths = append(auths, p.auth)
		settle(t, c)
		p.close(t, websocket.ClosePolicyViolation, "bad_frame")
		waitOut(t, c, wait, none)
	}
	auths = append(auths, l.next(t).auth)
	if want := []string{token(1), token(1), token(1)}; !slices.Equal(auths, want) {
		t.Fatalf("the opens presented %q, want the token it holds, %q", auths, want)
	}
}

func TestAfterA1013UpgradesRefused503WaitFiveSecondsDoublingOnTheTokenItHolds(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	g := newGate(t, l.server)
	r := newRelay(t, g.server)
	c := fakeClock(r)
	g.clock.Store(c)
	runRelay(t, r)
	none := func(what string) { g.none(t, what) }
	g.next(t, http.StatusSwitchingProtocols, token(1))
	first := l.next(t)
	settle(t, c)
	g.status.Store(http.StatusServiceUnavailable)
	first.close(t, 1013, "broker_unavailable")
	waitOut(t, c, 5*time.Second, none)
	g.next(t, http.StatusServiceUnavailable, token(1))
	waitOut(t, c, 10*time.Second, none)
	arms := g.nextArms(t, http.StatusServiceUnavailable, token(1))
	g.status.Store(0)
	waitOutAfter(t, c, arms, 20*time.Second, none)
	g.next(t, http.StatusSwitchingProtocols, token(1))
	if second := l.next(t); second.auth != token(1) {
		t.Fatalf("the socket opened again with %q, want the token it holds", second.auth)
	}
}

func TestAnUpgradeRefused401TradesAFreshTokenAndOneRefused429OpensAgainOnTheTokenItHolds(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	g := newGate(t, l.server)
	r := newRelay(t, g.server)
	c := fakeClock(r)
	runRelay(t, r)
	none := func(what string) { g.none(t, what) }
	g.next(t, http.StatusSwitchingProtocols, token(1))
	first := l.next(t)
	settle(t, c)
	g.status.Store(http.StatusTooManyRequests)
	first.close(t, 1012, "listener_stopping")
	g.next(t, http.StatusTooManyRequests, token(1))
	waitOut(t, c, time.Second, none)
	g.next(t, http.StatusTooManyRequests, token(1))
	g.status.Store(http.StatusUnauthorized)
	waitOut(t, c, 2*time.Second, none)
	g.next(t, http.StatusUnauthorized, token(1))
	waitOut(t, c, time.Second, none)
	g.next(t, http.StatusUnauthorized, token(2))
	g.status.Store(0)
	waitOut(t, c, 2*time.Second, none)
	g.next(t, http.StatusSwitchingProtocols, token(3))
	if second := l.next(t); second.auth != token(3) {
		t.Fatalf("the socket opened again with %q, want the token traded after the second 401, %q", second.auth, token(3))
	}
}

func TestAnUpgradeRefused403TradesAFreshTokenAndWaitsOneSecondThenTwoAsAfter4403(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	g := newGate(t, l.server)
	r := newRelay(t, g.server)
	c := fakeClock(r)
	runRelay(t, r)
	none := func(what string) { g.none(t, what) }
	g.next(t, http.StatusSwitchingProtocols, token(1))
	first := l.next(t)
	settle(t, c)
	g.status.Store(http.StatusForbidden)
	first.close(t, 1012, "listener_stopping")
	g.next(t, http.StatusForbidden, token(1))
	waitOut(t, c, time.Second, none)
	g.next(t, http.StatusForbidden, token(2))
	g.status.Store(0)
	waitOut(t, c, 2*time.Second, none)
	g.next(t, http.StatusSwitchingProtocols, token(3))
	if second := l.next(t); second.auth != token(3) {
		t.Fatalf("the socket opened again with %q, want the token traded after the second 403, %q", second.auth, token(3))
	}
}

func TestEveryOpenPresentsAProofOfItsOwnThatNamesTheUpgradeAndTheTokenItCarries(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	r := newRelay(t, l.server)
	fakeClock(r)
	runRelay(t, r)
	first := l.next(t)
	first.close(t, 1012, "listener_stopping")
	second := l.next(t)
	second.close(t, 4401, "credential_expired")
	third := l.next(t)
	opens := []*peer{first, second, third}
	if auths := []string{first.auth, second.auth, third.auth}; !slices.Equal(auths, []string{token(1), token(1), token(2)}) {
		t.Fatalf("the opens presented %q, want the token it holds after 1012 and a fresh one after 4401", auths)
	}
	seen := map[string]bool{}
	for i, p := range opens {
		if seen[p.proof] {
			t.Fatalf("open %d presented the proof of an earlier open", i+1)
		}
		seen[p.proof] = true
		checkProof(t, p.proof, strings.TrimPrefix(p.auth, "DPoP "), l.server.URL+"/v1/sessions/ses_relay/relay", &r.broker.Key().PublicKey)
	}
}

func checkProof(t *testing.T, proof, accessToken, htu string, key *ecdsa.PublicKey) {
	t.Helper()
	signed, err := jose.ParseSigned(proof, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 {
		t.Fatalf("the proof %q is no single ES256 signature: %v", proof, err)
	}
	header := signed.Signatures[0].Protected
	if typ, _ := header.ExtraHeaders[jose.HeaderType].(string); typ != "dpop+jwt" || header.JSONWebKey == nil {
		t.Fatalf("the proof's header has the typ %q and the key %v, want dpop+jwt and an embedded key", typ, header.JSONWebKey)
	}
	embedded, err := header.JSONWebKey.Thumbprint(crypto.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	held, err := (&jose.JSONWebKey{Key: key}).Thumbprint(crypto.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(embedded, held) {
		t.Fatal("the proof embeds another key than the broker client's")
	}
	payload, err := signed.Verify(header.JSONWebKey)
	if err != nil {
		t.Fatalf("the proof does not verify with the key it embeds: %v", err)
	}
	var claims struct {
		HTM string `json:"htm"`
		HTU string `json:"htu"`
		ATH string `json:"ath"`
		JTI string `json:"jti"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(accessToken))
	if ath := base64.RawURLEncoding.EncodeToString(sum[:]); claims.HTM != http.MethodGet || claims.HTU != htu || claims.ATH != ath || claims.JTI == "" {
		t.Fatalf("the proof names %s %s with ath %q and jti %q, want GET %s with ath %q and a jti", claims.HTM, claims.HTU, claims.ATH, claims.JTI, htu, ath)
	}
}

func TestAFrameThatIsNoJSONOrAMsgNotWellFormedForTheSubscriptionIsDroppedAndLaterFramesGoOn(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	r := newRelay(t, l.server)
	fakeClock(r)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	runRelay(t, r)
	p := l.next(t)
	p.expect(t, "sub", testDeliver, deliverySID)
	flushRelay(t, r)
	p.sendText(t, `{"op":"msg", this is no JSON`)
	for _, drop := range []func(map[string]any){
		func(m map[string]any) { m["headers"] = map[string]any{"Envoy-Subject": nil} },
		func(m map[string]any) { delete(m, "headers") },
		func(m map[string]any) { m["headers"] = map[string]any{"Envoy-Subject": []any{1}} },
		func(m map[string]any) { delete(m, "data") },
		func(m map[string]any) { m["data"] = "%%% no base64" },
		func(m map[string]any) { m["sid"] = deliverySID + 1 },
		func(m map[string]any) { m["subject"] = DeliverySubject("ses_other") },
		func(m map[string]any) { m["op"] = "what" },
	} {
		frame := delivery("dropped")
		drop(frame)
		p.send(t, frame)
	}
	p.send(t, map[string]any{
		"op": "msg", "sid": deliverySID, "subject": testDeliver, "reply": testReply, "data": []byte{0, 1},
		"headers": map[string][]string{"Envoy-Subject": {"notifications.agent.ses_relay", "second"}, "envoy-stream-seq": {"7"}},
	})
	got := receive(t, r.Frames())
	if !bytes.Equal(got.Data, []byte{0, 1}) || got.Reply != testReply ||
		!slices.Equal(got.Header["Envoy-Subject"], []string{"notifications.agent.ses_relay", "second"}) ||
		!slices.Equal(got.Header["envoy-stream-seq"], []string{"7"}) || len(got.Header) != 2 {
		t.Fatalf("the first frame handed over is %+v, want the well-formed one, its headers in their order and case", got)
	}
	flushRelay(t, r)
	if opened := l.opened.Load(); opened != 1 {
		t.Fatalf("the dropped frames opened %d sockets, want the one", opened)
	}
}

func TestSubscriptionsTheListenerRefusesEndAloneAndTheDeliveryGoesOn(t *testing.T) {
	t.Parallel()
	const control, input = "agentstream.ses_relay.control", "agentstream.ses_relay.input"
	l := newListener(t, func(p *peer, req wireRequest) bool {
		codes := map[string]string{control: "subject_not_granted", input: "subscription_limit"}
		if code, refused := codes[req.Subject]; refused && req.Op == "sub" {
			_ = p.write(map[string]any{"op": "err", "sid": *req.SID, "code": code})
			return true
		}
		return false
	}, nil)
	r := newRelay(t, l.server)
	fakeClock(r)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	runRelay(t, r)
	p := l.next(t)
	p.expect(t, "sub", testDeliver, deliverySID)
	flushRelay(t, r)
	for _, want := range []RefusalError{{Code: "subject_not_granted", Subject: control}, {Code: "subscription_limit", Subject: input}} {
		var refusal *RefusalError
		if err := r.Subscribe(want.Subject); !errors.As(err, &refusal) || *refusal != want {
			t.Fatalf("Subscribe(%q) = %v, want the listener's refusal %s", want.Subject, err, want.Code)
		}
		p.expect(t, "sub", want.Subject, deliverySID+1)
	}
	p.send(t, delivery("still delivered"))
	if got := string(receive(t, r.Frames()).Data); got != "still delivered" {
		t.Fatalf("the delivery after the refusals carried %q", got)
	}
	flushRelay(t, r)
	if opened := l.opened.Load(); opened != 1 || !r.Connected() {
		t.Fatalf("after the refusals %d sockets opened and Connected is %t, want the one socket still open", opened, r.Connected())
	}
}

func TestTheListenersRefusalOfTheSessionsOwnSubjectIsAnsweredAndThatSubjectIsNotSentAgain(t *testing.T) {
	t.Parallel()
	l := newListener(t, func(p *peer, req wireRequest) bool {
		if req.Op == "sub" && req.Subject == testDeliver {
			_ = p.write(map[string]any{"op": "err", "sid": *req.SID, "code": "subject_not_granted"})
			return true
		}
		return false
	}, nil)
	r := newRelay(t, l.server)
	fakeClock(r)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	runRelay(t, r)
	first := l.next(t)
	first.expect(t, "sub", testDeliver, deliverySID)
	flushRelay(t, r)
	if opened := l.opened.Load(); opened != 1 || !r.Connected() {
		t.Fatalf("after the refusal of the saved subscription %d sockets opened and Connected is %t, want the one socket open", opened, r.Connected())
	}
	first.close(t, 1012, "listener_stopping")
	second := l.next(t)
	flushRelay(t, r)
	second.quiet(t, "the socket opened after the refusal")
	var refusal *RefusalError
	if err := r.Subscribe(testDeliver); !errors.As(err, &refusal) || refusal.Code != "subject_not_granted" || refusal.Subject != testDeliver {
		t.Fatalf("Subscribe(%q) on an open socket = %v, want the listener's refusal", testDeliver, err)
	}
	second.expect(t, "sub", testDeliver, deliverySID)
	second.close(t, 1012, "listener_stopping")
	third := l.next(t)
	flushRelay(t, r)
	third.quiet(t, "the socket opened after the second refusal")
}

func TestAFirstOpenThatFailsHoldsFlushUntilASocketOpensWhilePublishNamesTheFailure(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	g := newGate(t, l.server)
	g.status.Store(http.StatusTooManyRequests)
	r := newRelay(t, g.server)
	c := fakeClock(r)
	runRelay(t, r)
	g.next(t, http.StatusTooManyRequests, token(1))
	onlyArmed(t, c, "the wait after the refused first upgrade", time.Second)
	var upgrade *UpgradeError
	if err := r.Publish(testReply, []byte("done")); !errors.As(err, &upgrade) || upgrade.Status != http.StatusTooManyRequests {
		t.Fatalf("Publish before any socket opened = %v, want the refused upgrade", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	flushed := make(chan error, 1)
	go func() { flushed <- r.Flush(ctx) }()
	select {
	case err := <-flushed:
		t.Fatalf("Flush returned %v while no socket had opened", err)
	case <-time.After(100 * time.Millisecond):
	}
	g.status.Store(0)
	c.Advance(time.Second)
	g.next(t, http.StatusSwitchingProtocols, token(1))
	l.next(t)
	if err := receive(t, flushed); err != nil {
		t.Fatalf("Flush once the socket opened = %v", err)
	}
	if !r.Connected() {
		t.Fatal("the relay is not connected once the socket opened")
	}
}

func TestARefusedTradeIsNamedAndTheSocketOpensOnceTheBrokerTrades(t *testing.T) {
	t.Parallel()
	broker, tr := refusingBroker(t)
	tr.refuse.Store(http.StatusBadRequest)
	l := newListener(t, nil, nil)
	r, err := New(relaySettings(t, l.server.URL), testSession, broker)
	if err != nil {
		t.Fatal(err)
	}
	c := fakeClock(r)
	runRelay(t, r)
	none := func(what string) { l.none(t, what) }
	onlyArmed(t, c, "the wait after the first refused trade", time.Second)
	var trade *tradeError
	if err := r.Publish(testReply, []byte("done")); !errors.As(err, &trade) || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("Publish while the broker refuses = %v, want the refused trade", err)
	}
	waitOut(t, c, time.Second, none)
	waitOut(t, c, 2*time.Second, none)
	onlyArmed(t, c, "the wait after the third refused trade", 4*time.Second)
	tr.refuse.Store(0)
	waitOut(t, c, 4*time.Second, none)
	if p := l.next(t); p.auth != token(1) {
		t.Fatalf("the socket opened with %q, want the first token the broker traded", p.auth)
	}
	if asked, minted := tr.asked.Load(), tr.minted.Load(); asked != 4 || minted != 1 {
		t.Fatalf("the broker was asked %d times and traded %d tokens, want 3 refusals and 1 trade", asked, minted)
	}
}

func TestATradeTheBrokerDoesNotAnswerWaitsAsTheBrokersRunFiveSecondsThenTen(t *testing.T) {
	t.Parallel()
	broker, tr := refusingBroker(t)
	tr.refuse.Store(http.StatusServiceUnavailable)
	l := newListener(t, nil, nil)
	r, err := New(relaySettings(t, l.server.URL), testSession, broker)
	if err != nil {
		t.Fatal(err)
	}
	c := fakeClock(r)
	runRelay(t, r)
	none := func(what string) { l.none(t, what) }
	waitOut(t, c, 5*time.Second, none)
	onlyArmed(t, c, "the wait after the second trade the broker did not answer", 10*time.Second)
	tr.refuse.Store(0)
	waitOut(t, c, 10*time.Second, none)
	if p := l.next(t); p.auth != token(1) {
		t.Fatalf("the socket opened with %q, want the first token the broker traded", p.auth)
	}
}

func TestASocketThePathDropsWithNoCloseFrameReopensAtOnceAndTakesItsSubjectAgain(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	r := newRelay(t, l.server)
	fakeClock(r)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	runRelay(t, r)
	first := l.next(t)
	first.expect(t, "sub", testDeliver, deliverySID)
	flushRelay(t, r)
	if err := first.conn.UnderlyingConn().Close(); err != nil {
		t.Fatal(err)
	}
	second := l.next(t)
	second.expect(t, "sub", testDeliver, deliverySID)
	if second.auth != first.auth {
		t.Fatalf("the reopen after the drop presented %q, want the token it holds, %q", second.auth, first.auth)
	}
	flushRelay(t, r)
}

func TestASocketThatAnswersNoPingForItsTwentySecondsEndsAs1006AndOpensAgainAtOnce(t *testing.T) {
	t.Parallel()
	var deaf atomic.Bool
	pings := make(chan string, 16)
	l := newListener(t, nil, func(p *peer, data string) error {
		if deaf.Load() {
			pings <- data
			return nil
		}
		return p.pong(data)
	})
	r := newRelay(t, l.server)
	c := fakeClock(r)
	runRelay(t, r)
	first := l.next(t)
	onlyArmed(t, c, "the open socket's first ping", pingInterval)
	deaf.Store(true)
	c.Advance(pingInterval)
	receive(t, pings)
	c.AwaitArmedAt(t, "the ping's wait for its pong", c.Now().Add(pongLimit))
	c.Advance(pongLimit - time.Millisecond)
	select {
	case <-first.ended:
		t.Fatal("the socket ended before its ping had waited 20 s for the pong")
	case <-time.After(50 * time.Millisecond):
	}
	l.none(t, "before the ping had waited 20 s")
	deaf.Store(false)
	c.Advance(time.Millisecond)
	second := l.next(t)
	waitClosed(t, "the end of the socket that answered no ping", first.ended)
	if second.auth != first.auth {
		t.Fatalf("the reopen presented %q, want the token it holds, %q", second.auth, first.auth)
	}
	flushRelay(t, r)
}

func TestAFlushAnswersOnceTheListenerHasHandledEverySubSentBeforeIt(t *testing.T) {
	t.Parallel()
	var handled atomic.Bool
	l := newListener(t, func(_ *peer, req wireRequest) bool {
		if req.Op == "sub" {
			time.Sleep(200 * time.Millisecond)
			handled.Store(true)
		}
		return false
	}, nil)
	r := newRelay(t, l.server)
	fakeClock(r)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	runRelay(t, r)
	flushRelay(t, r)
	if !handled.Load() {
		t.Fatal("Flush answered before the listener had handled the saved subscription")
	}
}

func TestConnectedIsFalseUntilTheListenerHasTakenTheSavedSubscriptionOnANewSocket(t *testing.T) {
	t.Parallel()
	var handled atomic.Bool
	l := newListener(t, func(_ *peer, req wireRequest) bool {
		if req.Op == "sub" {
			time.Sleep(200 * time.Millisecond)
			handled.Store(true)
		}
		return false
	}, nil)
	r := newRelay(t, l.server)
	fakeClock(r)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	runRelay(t, r)
	l.next(t)
	for giveUp := time.Now().Add(7 * time.Second); !r.Connected(); time.Sleep(time.Millisecond) {
		if time.Now().After(giveUp) {
			t.Fatal("the relay never reported connected")
		}
	}
	if !handled.Load() {
		t.Fatal("Connected reported true before the listener had taken the saved delivery subscription")
	}
}

func TestAHostThatReadsNoFramesNeverEndsTheSocketAndGetsEveryFrameInOrder(t *testing.T) {
	t.Parallel()
	const sent = 200
	l := newListener(t, nil, nil)
	r := newRelay(t, l.server)
	fakeClock(r)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	runRelay(t, r)
	p := l.next(t)
	p.expect(t, "sub", testDeliver, deliverySID)
	for i := range sent {
		p.send(t, delivery(strconv.Itoa(i)))
	}
	flushRelay(t, r)
	l.none(t, "while the host read no frame")
	for i := range sent {
		if got := string(receive(t, r.Frames()).Data); got != strconv.Itoa(i) {
			t.Fatalf("frame %d carried %q", i, got)
		}
	}
	flushRelay(t, r)
	if opened := l.opened.Load(); opened != 1 {
		t.Fatalf("a host that read no frames for a while saw %d sockets opened, want one", opened)
	}
}

func TestRunsEndTakesBackTheDeliveryWaitsForThePongAndCloses1000(t *testing.T) {
	t.Parallel()
	var draining atomic.Bool
	var events trace
	pinged := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseAll)
	l := newListener(t, func(_ *peer, req wireRequest) bool {
		events.add(shown(req))
		if req.Op == "unsub" {
			draining.Store(true)
		}
		return false
	}, func(p *peer, data string) error {
		if !draining.Load() {
			return p.pong(data)
		}
		events.add("ping")
		pinged <- struct{}{}
		<-release
		events.add("pong")
		return p.pong(data)
	})
	r := newRelay(t, l.server)
	fakeClock(r)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- r.Run(ctx) }()
	p := l.next(t)
	flushRelay(t, r)
	cancel()
	ended := time.Now()
	receive(t, pinged)
	select {
	case err := <-ran:
		t.Fatalf("Run returned %v before the listener answered the ping after the unsub", err)
	case <-time.After(200 * time.Millisecond):
	}
	releaseAll()
	if err := receive(t, ran); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run after its context ended = %v, want context.Canceled", err)
	}
	if took := time.Since(ended); took > 2*time.Second {
		t.Fatalf("Run returned %s after its context ended, want at most 2 s", took)
	}
	waitClosed(t, "the listener's end of the socket", p.ended)
	sid := int64(deliverySID)
	sub := shown(wireRequest{Op: "sub", SID: &sid, Subject: testDeliver})
	unsub := shown(wireRequest{Op: "unsub", SID: &sid, Subject: testDeliver})
	if got, want := events.list(), []string{sub, unsub, "ping", "pong"}; !slices.Equal(got, want) {
		t.Fatalf("the listener heard %q, want %q", got, want)
	}
	var closed *websocket.CloseError
	if !errors.As(p.end, &closed) || closed.Code != websocket.CloseNormalClosure || closed.Text != "the session closed its relay socket" {
		t.Fatalf("the socket ended with %v, want a close 1000 the session closed its relay socket", p.end)
	}
	select {
	case f, open := <-r.Frames():
		if open {
			t.Fatalf("Frames handed over %+v after Run returned", f)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("Frames did not close when Run returned")
	}
	if r.Connected() {
		t.Fatal("the relay reports connected after Run returned")
	}
}

func TestRunsEndSendsNoUnsubWithoutTheDeliveryAndWaitsForThePongNoLongerThanItsBound(t *testing.T) {
	t.Parallel()
	var deaf atomic.Bool
	pinged := make(chan struct{}, 1)
	var events trace
	l := newListener(t, func(_ *peer, req wireRequest) bool {
		events.add(shown(req))
		return false
	}, func(p *peer, data string) error {
		if deaf.Load() {
			pinged <- struct{}{}
			return nil
		}
		return p.pong(data)
	})
	r := newRelay(t, l.server)
	c := fakeClock(r)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- r.Run(ctx) }()
	p := l.next(t)
	flushRelay(t, r)
	deaf.Store(true)
	cancel()
	ended := time.Now()
	receive(t, pinged)
	c.Advance(drainLimit)
	if err := receive(t, ran); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run after its context ended = %v, want context.Canceled", err)
	}
	if took := time.Since(ended); took > 2*time.Second {
		t.Fatalf("Run returned %s after its context ended, want at most 2 s", took)
	}
	waitClosed(t, "the listener's end of the socket", p.ended)
	if got := events.list(); len(got) != 0 {
		t.Fatalf("the listener heard %q from a relay that held no subscription", got)
	}
	var closed *websocket.CloseError
	if !errors.As(p.end, &closed) || closed.Code != websocket.CloseNormalClosure {
		t.Fatalf("the socket ended with %v, want a close 1000", p.end)
	}
}

func TestRunsEndWhileALivenessPingWaitsForItsPongReturnsWithinTwoSeconds(t *testing.T) {
	t.Parallel()
	var deaf atomic.Bool
	pinged := make(chan struct{}, 1)
	l := newListener(t, nil, func(p *peer, data string) error {
		if deaf.Load() {
			pinged <- struct{}{}
			return nil
		}
		return p.pong(data)
	})
	r := newRelay(t, l.server)
	c := fakeClock(r)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- r.Run(ctx) }()
	l.next(t)
	onlyArmed(t, c, "the open socket's first ping", pingInterval)
	deaf.Store(true)
	c.Advance(pingInterval)
	receive(t, pinged)
	c.AwaitArmedAt(t, "the liveness ping's wait for its pong", c.Now().Add(pongLimit))
	deaf.Store(false)
	cancel()
	select {
	case err := <-ran:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run after its context ended = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Errorf("Run did not return within 2 s of its context's end while a liveness ping waited for its pong; the wait ends only at the ping's 20 s bound")
		c.Advance(pongLimit)
		receive(t, ran)
	}
}

func TestASocketOpenForAMinuteOnTheRelaysClockStartsEachRunOfWaitsAgain(t *testing.T) {
	t.Parallel()
	pings := make(chan string, 64)
	l := newListener(t, nil, func(p *peer, data string) error {
		pings <- data
		return p.pong(data)
	})
	r := newRelay(t, l.server)
	c := fakeClock(r)
	runRelay(t, r)
	none := func(what string) { l.none(t, what) }
	first := l.next(t)
	settle(t, c)
	first.close(t, websocket.ClosePolicyViolation, "bad_frame")
	waitOut(t, c, time.Second, none)
	second := l.next(t)
	for range int(stableAfter / pingInterval) {
		onlyArmed(t, c, "the open socket's next ping", pingInterval)
		c.Advance(pingInterval)
		receive(t, pings)
	}
	onlyArmed(t, c, "the ping after the socket's first minute", pingInterval)
	second.close(t, websocket.ClosePolicyViolation, "bad_frame")
	waitOut(t, c, time.Second, none)
	third := l.next(t)
	settle(t, c)
	third.close(t, websocket.ClosePolicyViolation, "bad_frame")
	waitOut(t, c, 2*time.Second, none)
	l.next(t)
}

func TestPublishWithNoOpenSocketSendsNothingAndAnswersWhy(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	r := newRelay(t, l.server)
	c := fakeClock(r)
	if err := r.Publish(testReply, []byte("done")); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("Publish before Run = %v, want ErrDisconnected", err)
	}
	runRelay(t, r)
	p := l.next(t)
	settle(t, c)
	p.close(t, 4403, "credential_refused")
	onlyArmed(t, c, "the wait after the 4403", time.Second)
	var closed *CloseError
	if err := r.Publish(testReply, []byte("done")); !errors.As(err, &closed) || closed.Code != 4403 {
		t.Fatalf("Publish while the relay waits to open again = %v, want the 4403 close", err)
	}
	waitClosed(t, "the listener's end of the socket", p.ended)
	p.quiet(t, "Publish with no open socket")
}

func TestASubscribeMadeWhileTheSocketOpensIsSentOnceOnIt(t *testing.T) {
	t.Parallel()
	l := newListener(t, nil, nil)
	r := newRelay(t, l.server)
	fakeClock(r)
	runRelay(t, r)
	p := l.next(t)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	p.expect(t, "sub", testDeliver, deliverySID)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	flushRelay(t, r)
	p.quiet(t, "after the subscription was sent")
	if opened := l.opened.Load(); opened != 1 {
		t.Fatalf("%d sockets opened, want one", opened)
	}
}
