package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cmd/envoy-probe/probe/mailtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testsocks5"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/roundtrip"
)

const (
	nativeID        = "ses_probe_state_native"
	nativeProcess   = "process-1"
	nativeBeat      = 90 * time.Second
	nativeAuthority = `{"scope":"named","read_only":false,"approve_only":false,"projects":["ACME"],"binding_generation":1,"on_behalf_of":"service:probe","member":"full"}`
	otherAuthority  = `{"scope":"named","read_only":false,"approve_only":false,"projects":["ACME","OTHER"],"binding_generation":1,"on_behalf_of":"service:probe","member":"full"}`
	tokenLasts      = time.Hour
)

type stubBroker struct {
	mu     sync.Mutex
	status int
	answer map[string]any
	asked  []string
}

func (b *stubBroker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	b.mu.Lock()
	b.asked = append(b.asked, r.PostForm.Get("envoy_paths"))
	answer := map[string]any{"access_token": "tok-" + strings.Repeat("i", len(b.asked)), "token_type": "DPoP", "expires_in": int(tokenLasts / time.Second)}
	status := b.status
	if status != http.StatusOK {
		answer = map[string]any{}
	}
	for name, value := range b.answer {
		answer[name] = value
	}
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(answer)
}

func (b *stubBroker) says(status int, answer map[string]any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.status, b.answer = status, answer
}

func (b *stubBroker) trades() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.asked)
}

func offeredNative() map[string]any {
	return map[string]any{"envoy_path": "native", "authority": json.RawMessage(nativeAuthority)}
}

func anotherList() map[string]any {
	return map[string]any{
		"envoy_path": "native", "envoy_path_problem": "another_list", "envoy_list_differs": "projects", "authority": json.RawMessage(otherAuthority),
	}
}

var errCut = errors.New("the test cut the connection")

type stubHub struct {
	t      *testing.T
	mail   *mailtest.Service
	roles  *roleSide
	mu     sync.Mutex
	refuse error
	answer func(native.HeartbeatRequest) *native.HeartbeatAnswer
	raw    []byte
	dials  int
	under  string
	beats  []native.HeartbeatRequest
	open   *stubConnection
	held   []*stubPending
}

type stubConnection struct {
	hub    *stubHub
	events nativeclient.Events
	over   chan struct{}
	once   sync.Once
}

type stubPending struct {
	c      *stubConnection
	id     string
	answer chan []byte
}

func standing(request native.HeartbeatRequest) *native.HeartbeatAnswer {
	if request.End != "" {
		return &native.HeartbeatAnswer{RequestID: request.RequestID, Presence: native.HeartbeatPresenceEnded}
	}
	return &native.HeartbeatAnswer{RequestID: request.RequestID, Presence: native.HeartbeatPresenceStands}
}

func refusing(code native.HeartbeatRefusalCode, again uint64) func(native.HeartbeatRequest) *native.HeartbeatAnswer {
	return func(request native.HeartbeatRequest) *native.HeartbeatAnswer {
		return &native.HeartbeatAnswer{RequestID: request.RequestID, Refusal: &native.HeartbeatRefusal{Code: code, RetryAfterMs: again}}
	}
}

func silent(native.HeartbeatRequest) *native.HeartbeatAnswer { return nil }

func (h *stubHub) dial(_ context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
	options := nats.GetDefaultOptions()
	for _, option := range rights.NATS {
		if err := option(&options); err != nil {
			return nil, err
		}
	}
	if _, err := options.SignatureCB([]byte("nonce")); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dials++
	h.under = rights.Context
	if h.refuse != nil {
		return nil, h.refuse
	}
	h.open = &stubConnection{hub: h, events: events, over: make(chan struct{})}
	return h.open, nil
}

func (h *stubHub) set(change func(h *stubHub)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change(h)
}

func (h *stubHub) heard() []native.HeartbeatRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.beats)
}

func (h *stubHub) connection() *stubConnection {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.open == nil {
		h.t.Fatal("the session has not dialled the hub")
	}
	return h.open
}

func (h *stubHub) cut() {
	h.t.Helper()
	c := h.connection()
	c.Close()
	c.events.Lost(errCut)
}

func (h *stubHub) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.held {
		p.answer <- encoded(h.t, *standing(native.HeartbeatRequest{RequestID: p.id}))
	}
	h.held = nil
}

func encoded(t *testing.T, answer native.HeartbeatAnswer) []byte {
	t.Helper()
	raw, err := native.EncodeHeartbeatAnswer(answer)
	if err != nil {
		t.Errorf("encode the answer %+v: %v", answer, err)
	}
	return raw
}

func (c *stubConnection) Close() { c.once.Do(func() { close(c.over) }) }

func (c *stubConnection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	h := c.hub
	if h.roles != nil && h.roles.isAsked(subject) {
		p := &stubPending{c: c, id: id, answer: make(chan []byte, 1)}
		p.answer <- h.roles.answers(subject, header, body, id)
		return p, nil
	}
	if answer, known := h.mail.Answers(subject, header, body); known {
		p := &stubPending{c: c, id: id, answer: make(chan []byte, 1)}
		p.answer <- answer
		return p, nil
	}
	if !strings.HasPrefix(subject, "envoy.catchup.v1.heartbeat.session."+nativeID+".") {
		h.t.Errorf("the session sent on %s, want its own heartbeat subject", subject)
	}
	request, err := native.DecodeHeartbeatRequest(body, nativeID)
	if err != nil || request.RequestID != id {
		h.t.Errorf("the session sent %s as %s: %v", body, id, err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beats = append(h.beats, request)
	p := &stubPending{c: c, id: id, answer: make(chan []byte, 1)}
	switch answer := h.answer(request); {
	case h.raw != nil:
		p.answer <- h.raw
	case answer != nil:
		if answer.Presence == native.HeartbeatPresenceStands {
			answer.Mail = h.mail.Mail()
			if h.roles != nil {
				h.roles.world.Seen(nativeID, request.Presence.ClientInstanceID)
			}
		}
		p.answer <- encoded(h.t, *answer)
	default:
		h.held = append(h.held, p)
	}
	return p, nil
}

func (p *stubPending) Answer(ctx context.Context) ([]byte, error) {
	select {
	case raw := <-p.answer:
		return raw, nil
	case <-ctx.Done():
		return nil, nativeclient.ErrNoAnswer
	case <-p.c.over:
		return nil, errors.New("the connection has ended")
	}
}

type nativeRig struct {
	*stateRig
	t      *testing.T
	broker *stubBroker
	hub    *stubHub
	start  time.Time
	logs   *logtest.Buffer
	client *cipherclient.Client
	stop   context.CancelFunc
	ended  chan struct{}
	stays  atomic.Int32
	left   atomic.Int32
}

func withNative(t *testing.T, test func(r *nativeRig)) {
	t.Helper()
	listener := newStubListener(t)
	synctest.Test(t, func(t *testing.T) {
		test(newNativeRig(t, listener))
	})
}

func newNativeRig(t *testing.T, listener *stubListener) *nativeRig {
	t.Helper()
	return newNativeRigOn(t, listener, listener.server.Config.Handler, Settings{NativeSessionID: nativeID})
}

func newNativeRigOn(t *testing.T, listener *stubListener, answers http.Handler, third Settings) *nativeRig {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("an identity the stubs read not\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &nativeRig{
		stateRig: newStateRigOn(t, listener, roundtrip.Handler(answers), third),
		t:        t, broker: &stubBroker{status: http.StatusOK, answer: offeredNative()}, hub: &stubHub{t: t, mail: mailtest.New(t, nativeID), answer: standing},
		start: stateStart, logs: &logtest.Buffer{},
	}
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	r.client, err = cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New("http://broker.example"), Key: key, Subject: cipherclient.NewProjectedToken(token), Session: nativeID,
		NoLauncherCredential: true, Paths: []string{MailPathLegacy, MailPathNative}, HTTP: &http.Client{Transport: roundtrip.Handler(r.broker)},
	})
	if err != nil {
		t.Fatal(err)
	}
	presence := nativePresence(func(name string) string {
		return map[string]string{"ENVOY_MACHINE_ID": "machine-1", "ENVOY_MACHINE_LABEL": " probe host "}[name]
	})
	r.probe.log = slog.New(slog.NewJSONHandler(r.logs, nil))
	r.probe.instance = nativeProcess
	r.probe.native = r.probe.newNativeSession(r.client, presence)
	r.probe.native.listens = func(ctx context.Context) {
		r.stays.Add(1)
		<-ctx.Done()
		r.left.Add(1)
	}
	r.probe.third = r.probe.native.onListener(r.probe.holder.http)
	return r
}

func (r *nativeRig) run(dials ...nativeclient.Dial) {
	r.t.Helper()
	if len(dials) == 0 {
		dials = []nativeclient.Dial{r.hub.dial}
	}
	var ctx context.Context
	ctx, r.stop = context.WithCancel(r.t.Context())
	r.ended = make(chan struct{})
	r.t.Cleanup(r.finish)
	go func() {
		defer close(r.ended)
		r.probe.native.run(ctx, dials)
	}()
	synctest.Wait()
}

func (r *nativeRig) finish() {
	r.t.Helper()
	if r.stop == nil {
		return
	}
	r.stop()
	<-r.probe.native.ended
	<-r.ended
	r.stop = nil
}

func (r *nativeRig) after(d time.Duration) {
	for end := r.clock.Now().Add(d); r.clock.Now().Before(end); {
		r.moveTo(r.clock.Now().Add(min(time.Second, end.Sub(r.clock.Now()))))
		synctest.Wait()
	}
}

type nativeLine struct {
	Session string     `json:"session"`
	Result  string     `json:"result"`
	Code    string     `json:"code"`
	Detail  string     `json:"detail"`
	Since   *time.Time `json:"since"`
	At      *time.Time `json:"at"`
}

type change struct {
	state, code string
	since, at   time.Duration
}

const noSince = time.Duration(-1)

func (r *nativeRig) changes(want ...change) {
	r.t.Helper()
	var got []change
	counted := map[string]float64{NativeStands: 0, NativeLost: 0, NativeRefused: 0, NativeNotOffered: 0}
	for text := range strings.Lines(r.out.Lines(`"event":"native"`)) {
		var l nativeLine
		if err := json.Unmarshal([]byte(text), &l); err != nil || l.Session != nativeID || l.At == nil {
			r.t.Fatalf("the probe wrote the line %q: %v", text, err)
		}
		since := noSince
		if l.Since != nil {
			since = l.Since.Sub(r.start)
		}
		got = append(got, change{l.Result, l.Code, since, l.At.Sub(r.start)})
		counted[l.Result]++
	}
	if !slices.Equal(got, want) {
		r.t.Errorf("at %s the probe has written the changes\n%+v, want\n%+v\n%s", r.clock.Now().Sub(r.start), got, want, r.out.Lines(`"event":"native"`))
	}
	for state, n := range counted {
		if value := r.value(r.t, NativeChangesMetric+`{state="`+state+`"}`); value != n {
			r.t.Errorf("%s of %s is %v, want %v, one for each line", NativeChangesMetric, state, value, n)
		}
	}
	if logged := r.logs.Lines(`"state":`); strings.Count(logged, "\n") != len(want) {
		r.t.Errorf("the probe logged these lines of its session on the native path, want one for each of its %d changes:\n%s", len(want), logged)
	}
}

func (r *nativeRig) missingSince(want time.Duration) {
	r.t.Helper()
	if got := r.value(r.t, NativeMissingSinceMetric); got != seconds(r.start.Add(want)) {
		r.t.Errorf("at %s %s is %s after the start, want %s", r.clock.Now().Sub(r.start), NativeMissingSinceMetric, time.Unix(int64(got), 0).Sub(r.start), want)
	}
}

func (r *nativeRig) stands() {
	r.t.Helper()
	if got := r.value(r.t, NativeMissingSinceMetric); got != 0 {
		r.t.Errorf("at %s %s is %v, want 0", r.clock.Now().Sub(r.start), NativeMissingSinceMetric, got)
	}
}

func (r *nativeRig) absent() {
	r.t.Helper()
	if value, served := bodySeriesValue(string(r.probe.registry.Text(NativeMissingSinceMetric)), NativeMissingSinceMetric); served {
		r.t.Errorf("at %s %s is %v, want no sample", r.clock.Now().Sub(r.start), NativeMissingSinceMetric, value)
	}
}

func (r *nativeRig) heartbeats(stands, refused, unanswered, other float64) {
	r.t.Helper()
	for result, want := range map[string]float64{NativeStands: stands, NativeRefused: refused, NativeUnanswered: unanswered, metrics.Other: other} {
		if got := r.value(r.t, NativeHeartbeatsMetric+`{result="`+result+`"}`); got != want {
			r.t.Errorf("at %s %s of %s is %v, want %v", r.clock.Now().Sub(r.start), NativeHeartbeatsMetric, result, got, want)
		}
	}
}

func TestAnAnsweredNativeHeartbeatStands(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.absent()
		r.heartbeats(0, 0, 0, 0)
		r.run()
		r.stands()
		r.heartbeats(1, 0, 0, 0)
		r.after(2 * nativeBeat)
		r.stands()
		r.heartbeats(3, 0, 0, 0)
		r.changes(change{NativeStands, "", noSince, 0})

		beats := r.hub.heard()
		if len(beats) != 3 || beats[0].Presence == nil {
			t.Fatalf("the read service heard %+v, want three presences", beats)
		}
		got := *beats[0].Presence
		if got.Dir == "" || got.PluginVersion == "" {
			t.Errorf("the presence names the directory %q and the version %q, want both", got.Dir, got.PluginVersion)
		}
		got.Dir, got.PluginVersion, got.Capabilities = "", "", nil
		if want := (native.Presence{
			SessionID: nativeID, ClientInstanceID: nativeProcess, Plugin: "envoy-probe", MachineID: "machine-1", Host: "machine-1",
			MachineLabel: "probe host", Title: "envoy probe",
		}); got.SessionID != want.SessionID || got.ClientInstanceID != want.ClientInstanceID || got.Plugin != want.Plugin || got.MachineID != want.MachineID ||
			got.Host != want.Host || got.MachineLabel != want.MachineLabel || got.Title != want.Title || got.TmuxPlace != nil {
			t.Errorf("the presence is %+v, want %+v", got, want)
		}
		if asked := r.broker.asked; !slices.Equal(slices.Compact(slices.Clone(asked)), []string{"legacy native"}) {
			t.Errorf("the trades named the paths %q, want legacy native in each", asked)
		}
	})
}

func TestALateNativeAnswerIsNoChange(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.run()
		r.hub.set(func(h *stubHub) { h.answer = silent })
		r.after(nativeBeat)
		r.missingSince(nativeBeat)
		r.after(9 * time.Second)
		r.missingSince(nativeBeat)
		r.hub.set(func(h *stubHub) { h.answer = standing })
		r.hub.release()
		synctest.Wait()
		r.stands()
		r.heartbeats(2, 0, 0, 0)
		r.changes(change{NativeStands, "", noSince, 0})
	})
}

func TestAnUnansweredNativeHeartbeatIsMissingFromItsFirstSend(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.run()
		r.hub.set(func(h *stubHub) { h.answer = silent })
		for range (nativeBeat + 2*time.Minute) / DefaultInterval {
			r.stillSends()
		}
		r.missingSince(nativeBeat)
		lost := []change{{NativeStands, "", noSince, 0}, {NativeLost, "unanswered", nativeBeat, nativeBeat + 10*time.Second}}
		r.changes(lost...)
		unanswered := r.value(t, NativeHeartbeatsMetric+`{result="unanswered"}`)
		if unanswered < 3 || r.value(t, NativeHeartbeatsMetric+`{result="stands"}`) != 1 {
			t.Errorf("in 2 minutes with no answer %v heartbeats count as unanswered, want at least 3, and no more than the first as standing", unanswered)
		}

		r.hub.set(func(h *stubHub) { h.answer, h.held = standing, nil })
		for r.value(t, NativeHeartbeatsMetric+`{result="stands"}`) == 1 && r.clock.Now().Before(r.start.Add(nativeBeat+3*time.Minute)) {
			r.after(time.Second)
		}
		again := r.clock.Now().Sub(r.start)
		r.stands()
		r.changes(append(lost, change{NativeStands, "", noSince, again})...)
	})
}

func TestALostNativeConnectionIsMissingUntilItIsBack(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.run()
		r.stillSends()
		r.stillSends()
		r.hub.set(func(h *stubHub) { h.refuse = errors.New("no server answers") })
		r.hub.cut()
		synctest.Wait()
		r.missingSince(30 * time.Second)
		r.stillSends()
		r.after(5 * time.Second)
		r.missingSince(30 * time.Second)
		lost := []change{{NativeStands, "", noSince, 0}, {NativeLost, "connection", 30 * time.Second, 30 * time.Second}}
		r.changes(lost...)
		if r.hub.dials < 3 {
			t.Errorf("the session dialled %d times in 20 s without a connection, want the library's tries", r.hub.dials)
		}

		r.hub.set(func(h *stubHub) { h.refuse = nil })
		for r.value(t, NativeHeartbeatsMetric+`{result="stands"}`) == 1 && r.clock.Now().Before(r.start.Add(2*time.Minute)) {
			r.after(time.Second)
		}
		r.stands()
		r.heartbeats(2, 0, 0, 0)
		r.changes(append(lost, change{NativeStands, "", noSince, r.clock.Now().Sub(r.start)})...)
	})
}

func TestAConnectionLostUnderAnOpenHeartbeatIsOneChange(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(c *stubConnection)
	}{
		{"the heartbeat hears it first", func(c *stubConnection) {
			c.Close()
			synctest.Wait()
			c.events.Lost(errCut)
		}},
		{"the session hears it first", func(c *stubConnection) {
			c.events.Lost(errCut)
			synctest.Wait()
			c.Close()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			withNative(t, func(r *nativeRig) {
				r.run()
				r.hub.set(func(h *stubHub) { h.answer = silent })
				r.after(nativeBeat + time.Second)
				r.hub.set(func(h *stubHub) { h.answer = standing })
				row.end(r.hub.connection())
				synctest.Wait()
				r.stands()
				r.heartbeats(2, 0, 0, 1)
				r.changes(
					change{NativeStands, "", noSince, 0},
					change{NativeLost, "connection", nativeBeat, nativeBeat + time.Second},
					change{NativeStands, "", noSince, nativeBeat + time.Second},
				)
			})
		})
	}
}

func TestARefusedNativeHeartbeatNamesItsCode(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.hub.set(func(h *stubHub) { h.answer = refusing(native.HeartbeatRefusalBadRequest, 0) })
		r.run()
		r.after(nativeBeat)
		r.missingSince(0)
		r.heartbeats(0, 2, 0, 0)
		refused := []change{{NativeRefused, "bad_request", 0, 0}}
		r.changes(refused...)

		r.hub.set(func(h *stubHub) { h.answer = refusing(native.HeartbeatRefusalUnavailable, 20_000) })
		r.after(nativeBeat)
		r.missingSince(0)
		refused = append(refused, change{NativeRefused, "unavailable", 0, 2 * nativeBeat})
		r.changes(refused...)

		r.hub.set(func(h *stubHub) { h.answer = standing })
		r.after(20 * time.Second)
		r.stands()
		r.heartbeats(1, 3, 0, 0)
		r.changes(append(refused, change{NativeStands, "", noSince, 2*nativeBeat + 20*time.Second})...)
	})
}

func TestAnUnreadableNativeAnswerDoesNotStand(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"no answer of the contract":         `{}`,
		"an answer to another heartbeat":    `{"request_id":"0123456789abcdef0123456789abcdef","result":{"presence":"stands"}}`,
		"a refusal of another heartbeat":    `{"request_id":"0123456789abcdef0123456789abcdef","refusal":{"code":"bad_request"}}`,
		"an ended presence, for a presence": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			withNative(t, func(r *nativeRig) {
				r.hub.set(func(h *stubHub) {
					h.raw = []byte(raw)
					if raw == "" {
						h.raw = nil
						h.answer = func(request native.HeartbeatRequest) *native.HeartbeatAnswer {
							return &native.HeartbeatAnswer{RequestID: request.RequestID, Presence: native.HeartbeatPresenceEnded}
						}
					}
				})
				r.run()
				r.missingSince(0)
				r.heartbeats(0, 0, 0, 1)
				unreadable := change{NativeLost, "unreadable", 0, 0}
				r.changes(unreadable)
				for range 4 {
					r.stillSends()
					r.missingSince(0)
				}
				r.changes(unreadable)
			})
		})
	}
}

func TestASessionNotOfferedTheNativePathLeavesTodaysProbeAsItIs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, code string
		answer     map[string]any
	}{
		{"a broker that names the path legacy", "legacy", map[string]any{"envoy_path": "legacy", "authority": json.RawMessage(nativeAuthority)}},
		{"a broker that knows no paths", "", nil},
		{"a session whose program cannot run its path", "program_too_old", map[string]any{"envoy_path": "legacy", "envoy_path_problem": "program_too_old"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			withNative(t, func(r *nativeRig) {
				r.broker.says(http.StatusOK, row.answer)
				r.run()
				for range 12 {
					r.stillSends()
					r.absent()
				}
				before := r.broker.trades()
				time.Sleep(tokenLasts / 2)
				synctest.Wait()
				if after := r.broker.trades(); after <= before {
					t.Errorf("half the token's life brought no renewal: %d trades before, %d after", before, after)
				}
				r.absent()
				r.heartbeats(0, 0, 0, 0)
				r.changes(change{NativeNotOffered, row.code, noSince, 0})
				if r.hub.dials != 0 {
					t.Errorf("the session dialled the hub %d times, want none: a login stores the session's path for good", r.hub.dials)
				}
				if stays, left := r.stays.Load(), r.left.Load(); stays != 1 || left != 0 {
					t.Errorf("the session went to the listener %d times and left it %d times, want it there", stays, left)
				}
			})
		})
	}
}

func (r *nativeRig) stillSends() {
	r.t.Helper()
	at := stateStart.Add(time.Duration(r.sends+1) * DefaultInterval)
	r.after(at.Sub(r.clock.Now()))
	want := map[string]float64{}
	for path, name := range paths[:nativeSessionPath] {
		if words := r.deliver(r.t, r.listener.last(r.t, path)); !slices.Equal(words, []string{bus.RelayReplyReceived, bus.RelayReplyDone}) {
			r.t.Fatalf("the probe answered its message on %s %v", name, words)
		}
		want[on(LastSendMetric, name)] = seconds(at)
		want[SendsMetric+`{path="`+name+`",result="accepted"}`] = float64(r.sends)
		want[on(SendToReceiptMetric+"_count", name)] = float64(r.sends)
		want[on(OverdueTotalMetric, name)] = 0
	}
	r.expect(r.t, want)
}

func TestTheNativePathCanBeOfferedAndWithdrawn(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		legacy := map[string]any{"envoy_path": "legacy"}
		r.broker.says(http.StatusOK, legacy)
		r.run()
		r.after(time.Minute)
		r.absent()

		r.hub.set(func(h *stubHub) { h.answer = silent })
		r.renew(http.StatusOK, offeredNative())
		r.missingSince(time.Minute)
		r.hub.set(func(h *stubHub) { h.answer = standing })
		r.hub.release()
		synctest.Wait()
		r.stands()

		r.after(time.Minute)
		r.renew(http.StatusOK, legacy)
		r.absent()
		beats := len(r.hub.heard())
		r.after(5 * time.Minute)
		r.absent()
		if now := len(r.hub.heard()); now != beats {
			t.Errorf("a session whose offer has ended sent %d heartbeats more", now-beats)
		}
		select {
		case <-r.hub.connection().over:
		default:
			t.Error("the connection stays open after the offer has ended")
		}
		r.changes(
			change{NativeNotOffered, "legacy", noSince, 0},
			change{NativeStands, "", noSince, time.Minute},
			change{NativeNotOffered, "legacy", noSince, 2 * time.Minute},
		)
	})
}

func (r *nativeRig) renew(status int, answer map[string]any) {
	r.t.Helper()
	r.broker.says(status, answer)
	before := r.broker.trades()
	r.client.Wake()
	synctest.Wait()
	if r.broker.trades() == before {
		r.t.Fatal("the session asked the broker for no new token")
	}
}

func (r *nativeRig) untilItStandsAgain(within time.Duration) time.Duration {
	r.t.Helper()
	stood := r.value(r.t, NativeHeartbeatsMetric+`{result="stands"}`)
	for end := r.clock.Now().Add(within); r.value(r.t, NativeHeartbeatsMetric+`{result="stands"}`) == stood && r.clock.Now().Before(end); {
		r.after(time.Second)
	}
	r.stands()
	return r.clock.Now().Sub(r.start)
}

func TestAnotherListOfProjectsLeavesARunningNativeConnectionAsItIs(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.run()
		first, under := r.hub.connection(), r.hub.under
		r.renew(http.StatusOK, anotherList())
		r.stands()
		r.hub.set(func(h *stubHub) { h.answer = silent })
		r.after(nativeBeat + 20*time.Second)
		r.renew(http.StatusOK, anotherList())
		r.after(20 * time.Second)
		r.missingSince(nativeBeat)
		want := []change{{NativeStands, "", noSince, 0}, {NativeLost, "unanswered", nativeBeat, nativeBeat + 10*time.Second}}
		r.changes(want...)
		if r.hub.connection() != first || r.hub.dials != 1 {
			t.Fatalf("the session dialled the hub %d times while its first connection ran, want once", r.hub.dials)
		}

		r.hub.set(func(h *stubHub) { h.refuse, h.answer, h.held = nats.ErrAuthorization, standing, nil })
		r.hub.cut()
		synctest.Wait()
		r.after(time.Minute)
		r.missingSince(nativeBeat)
		ended := nativeBeat + 40*time.Second
		want = append(want, change{NativeLost, "connection", nativeBeat, ended}, change{NativeRefused, "another_list", nativeBeat, ended})
		r.changes(want...)
		if r.hub.dials < 4 || r.hub.under == under {
			t.Errorf("once its connection had ended the session dialled %d times, the last under the old rights: %t, want it to go on under those of the new token", r.hub.dials-1, r.hub.under == under)
		}

		r.hub.set(func(h *stubHub) { h.refuse = nil })
		r.changes(append(want, change{NativeStands, "", noSince, r.untilItStandsAgain(time.Minute)})...)
	})
}

func TestANativeSessionThatStartsWithAnotherListGoesOnDialling(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.broker.says(http.StatusOK, anotherList())
		r.hub.set(func(h *stubHub) { h.refuse = nats.ErrAuthorization })
		r.run()
		for range 8 {
			r.stillSends()
			r.missingSince(0)
		}
		refused := change{NativeRefused, "another_list", 0, 0}
		r.changes(refused)
		dials := r.hub.dials
		if dials < 4 {
			t.Errorf("the session dialled the hub %d times in two minutes, want the library's tries", dials)
		}

		r.hub.set(func(h *stubHub) { h.refuse = errors.New("no server answers") })
		for r.hub.dials == dials && r.clock.Now().Before(r.start.Add(3*time.Minute)) {
			r.after(time.Second)
		}
		unreached := change{NativeLost, "connection", 0, r.clock.Now().Sub(r.start)}
		r.after(time.Minute)
		r.missingSince(0)
		r.changes(refused, unreached)

		r.hub.set(func(h *stubHub) { h.refuse = nil })
		r.changes(refused, unreached, change{NativeStands, "", noSince, r.untilItStandsAgain(time.Minute)})
	})
}

func TestAFailureAfterNotOfferedHasNoSampleUntilTheNativePathIsNamed(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		legacy, tryAgain := map[string]any{"envoy_path": "legacy"}, map[string]any{"envoy_path_problem": "try_again"}
		r.broker.says(http.StatusOK, legacy)
		r.run()
		want := []change{{NativeNotOffered, "legacy", noSince, 0}}
		without := func(state, code string) {
			t.Helper()
			r.absent()
			want = append(want, change{state, code, noSince, r.clock.Now().Sub(r.start)})
			r.changes(want...)
		}

		refuse := func() {
			t.Helper()
			r.broker.says(http.StatusBadRequest, map[string]any{"error": "invalid_target"})
			time.Sleep(cipherclient.PathAskEvery)
			synctest.Wait()
			without(NativeRefused, "invalid_target")
		}

		r.after(time.Minute)
		r.renew(http.StatusOK, tryAgain)
		without(NativeRefused, "try_again")
		refuse()

		r.broker.says(http.StatusOK, tryAgain)
		r.after(cipherclient.PathAskEvery)
		without(NativeRefused, "try_again")
		refuse()

		r.broker.says(http.StatusInternalServerError, map[string]any{"error": "server_error"})
		r.after(cipherclient.PathAskEvery)
		without(NativeLost, "sign_in")

		r.broker.says(http.StatusOK, map[string]any{"envoy_path": "native"})
		r.after(cipherclient.PathAskEvery)
		offered := r.clock.Now().Sub(r.start)
		r.after(20 * time.Minute)
		r.missingSince(offered)
		want = append(want, change{NativeLost, "sign_in", offered, offered})
		r.changes(want...)
		if r.hub.dials != 0 {
			t.Errorf("the session dialled the hub %d times with no rights, want none", r.hub.dials)
		}

		r.broker.says(http.StatusOK, legacy)
		time.Sleep(tokenLasts / 2)
		r.after(cipherclient.PathAskEvery)
		without(NativeNotOffered, "legacy")
	})
}

func TestNoLineOfTheNativeSessionHoldsTheBrokersOwnText(t *testing.T) {
	t.Parallel()
	const text = "https://demouser7q:demopass9z-not-a-secret@id.example.test"
	authority := json.RawMessage(nativeAuthority)
	for _, row := range []struct {
		name   string
		status int
		answer map[string]any
		want   change
	}{
		{"a refusal", http.StatusBadRequest, map[string]any{"error": text, "error_description": text}, change{NativeRefused, "not_printed", 0, 0}},
		{"a path", http.StatusOK, map[string]any{"envoy_path": text}, change{NativeNotOffered, "not_printed", noSince, 0}},
		{"a problem of another path", http.StatusOK, map[string]any{"envoy_path": "legacy", "envoy_path_problem": text}, change{NativeNotOffered, "not_printed", noSince, 0}},
		{"a problem of the native path", http.StatusOK, map[string]any{"envoy_path": "native", "envoy_path_problem": text, "authority": authority}, change{NativeRefused, "not_printed", 0, 0}},
		{"a problem and no path", http.StatusOK, map[string]any{"envoy_path_problem": text}, change{NativeRefused, "not_printed", 0, 0}},
		{"an authority", http.StatusOK, map[string]any{"envoy_path": "native", "authority": map[string]any{text: true}}, change{NativeLost, "sign_in", 0, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			withNative(t, func(r *nativeRig) {
				r.broker.says(row.status, row.answer)
				r.hub.set(func(h *stubHub) { h.refuse = nats.ErrAuthorization })
				r.run()
				r.after(time.Minute)
				r.changes(row.want)
				for stream, written := range map[string]string{"standard output": r.out.String(), "the log": r.logs.String()} {
					if strings.Contains(written, "demouser7q") || strings.Contains(written, "demopass9z") {
						t.Errorf("%s holds the broker's text:\n%s", stream, written)
					}
				}
			})
		})
	}
}

func TestARefusedNativeSignInIsSaidOnceAndTriedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, state, code string
		status            int
		answer            map[string]any
	}{
		{"a refusal", NativeRefused, "invalid_target", http.StatusBadRequest, map[string]any{"error": "invalid_target", "error_description": "no such session for this machine"}},
		{"a broker that fails", NativeLost, "sign_in", http.StatusInternalServerError, map[string]any{"error": "server_error"}},
		{"a path the broker cannot tell", NativeRefused, "try_again", http.StatusOK, map[string]any{"envoy_path_problem": "try_again"}},
		{"a path with no authority beside it", NativeLost, "sign_in", http.StatusOK, map[string]any{"envoy_path": "native"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			withNative(t, func(r *nativeRig) {
				r.broker.says(row.status, row.answer)
				r.run()
				for range 8 {
					r.stillSends()
					r.missingSince(0)
				}
				failed := change{row.state, row.code, 0, 0}
				r.changes(failed)
				if r.hub.dials != 0 {
					t.Errorf("the session dialled the hub %d times with no sign-in, want none", r.hub.dials)
				}
				tries := r.broker.trades()
				r.broker.says(http.StatusOK, offeredNative())
				time.Sleep(tokenLasts / 2)
				r.after(cipherclient.PathAskEvery)
				if r.broker.trades() == tries {
					t.Error("the session asked the broker no more")
				}
				r.stands()
				lines := r.out.Lines(`"event":"native","session":"` + nativeID + `","result":"stands"`)
				if strings.Count(lines, "\n") != 1 {
					t.Errorf("after the sign-in the probe wrote the lines %q, want one that the session stands", lines)
				}
			})
		})
	}
}

func TestARefusedRenewalLeavesARunningNativeConnectionAsItIs(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.run()
		r.broker.says(http.StatusBadRequest, map[string]any{"error": "invalid_target"})
		r.client.Wake()
		synctest.Wait()
		r.after(2 * nativeBeat)
		r.stands()
		want := []change{{NativeStands, "", noSince, 0}}
		r.changes(want...)

		r.hub.set(func(h *stubHub) { h.answer = silent })
		r.after(nativeBeat + 2*time.Minute)
		r.missingSince(3 * nativeBeat)
		want = append(want, change{NativeLost, "unanswered", 3 * nativeBeat, 3*nativeBeat + 10*time.Second})
		r.changes(want...)

		r.hub.cut()
		synctest.Wait()
		r.missingSince(3 * nativeBeat)
		ended := 3*nativeBeat + 2*time.Minute
		r.changes(append(want, change{NativeLost, "connection", 3 * nativeBeat, ended}, change{NativeRefused, "invalid_target", 3 * nativeBeat, ended})...)
	})
}

func TestAHubThatRefusesTheNativeLoginGetsANewToken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer map[string]any
		last   change
	}{
		{"with a token the hub still refuses", offeredNative(), change{NativeRefused, "authorization_violation", 0, 0}},
		{"with a token that names the path legacy", map[string]any{"envoy_path": "legacy"}, change{NativeNotOffered, "legacy", noSince, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			withNative(t, func(r *nativeRig) {
				r.hub.set(func(h *stubHub) { h.refuse = nats.ErrAuthorization })
				r.run()
				r.missingSince(0)
				r.changes(change{NativeRefused, "authorization_violation", 0, 0})
				trades := r.broker.trades()
				r.broker.says(http.StatusOK, row.answer)
				for range 8 {
					r.stillSends()
				}
				if after := r.broker.trades(); after != trades+1 {
					t.Errorf("two minutes of refused logins brought %d trades, want one", after-trades)
				}
				lines := strings.Split(strings.TrimSpace(r.out.Lines(`"event":"native"`)), "\n")
				var last nativeLine
				if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil || last.Result != row.last.state || last.Code != row.last.code {
					t.Errorf("the last change is %s, want %s %s", lines[len(lines)-1], row.last.state, row.last.code)
				}
				if row.last.state == NativeNotOffered {
					r.absent()
				} else {
					r.missingSince(0)
				}
			})
		})
	}
}

func TestTheNativeSessionGoesOnToTheNextServer(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		tries := 0
		r.run(func(context.Context, nativeclient.Rights, nativeclient.Events) (nativeclient.Connection, error) {
			tries++
			return nil, errors.New("this server answers not")
		}, r.hub.dial)
		r.after(5 * time.Second)
		r.stands()
		r.after(time.Minute)
		r.hub.cut()
		synctest.Wait()
		r.stands()
		if tries != 1 {
			t.Errorf("the session dialled the server that does not answer %d times, want once: it stays with the one that does", tries)
		}
	})
}

func TestTheNativeSessionSaysGoodbyeWithinTheProbesBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func(native.HeartbeatRequest) *native.HeartbeatAnswer
		most   time.Duration
	}{
		{"to a read service that answers", standing, 0},
		{"to one that does not, while the probe's clock stands", silent, requestTimeout},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			withNative(t, func(r *nativeRig) {
				r.run()
				before := r.out.String()
				r.hub.set(func(h *stubHub) { h.answer = row.answer })
				r.stop()
				began := time.Now()
				r.finish()
				if took := time.Since(began); took > row.most {
					t.Errorf("the end took %s, want at most %s", took, row.most)
				}
				beats := r.hub.heard()
				if len(beats) == 0 {
					t.Fatal("the read service heard no heartbeat")
				}
				if last := beats[len(beats)-1]; last.End != nativeProcess {
					t.Errorf("the last heartbeat is %+v, want the goodbye of %s", last, nativeProcess)
				}
				select {
				case <-r.hub.connection().over:
				default:
					t.Error("the connection is open after the end")
				}
				r.heartbeats(1, 0, 0, 0)
				if after := r.out.String(); after != before {
					t.Errorf("the end wrote %q", strings.TrimPrefix(after, before))
				}
			})
		})
	}
}

func noProxy(string) (string, bool) { return "", false }

func dialNative(t *testing.T, servers []string, at int, lookup func(string) (string, bool)) (nativeclient.Connection, error) {
	t.Helper()
	return nativeDials(servers, nativeID, lookup)[at](testwait.Context(t), nativeclient.Rights{Context: strings.Repeat("0", 64)}, nativeclient.Events{Push: func([]byte) {}, Lost: func(error) {}, Failed: func(error) {}})
}

func TestTheNativeSessionDialsTheHubByNameThroughTheProxy(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	through := testsocks5.Start(t, strings.TrimPrefix(url, "nats://"))
	conn, err := dialNative(t, []string{"nats://hub.example:4222"}, 0, func(name string) (string, bool) {
		return through.Addr, name == natscred.SOCKS5ProxyEnvVar
	})
	if err != nil {
		t.Fatalf("dial through the proxy: %v", err)
	}
	t.Cleanup(conn.Close)
	if requests := through.Requests(); len(requests) != 1 || requests[0].Address != "hub.example:4222" {
		t.Errorf("the proxy was asked for %+v, want hub.example:4222 by its name", requests)
	}
}

func TestTheNativeSessionDialsAServerWithNoSchemeAsTheFirstOfItsList(t *testing.T) {
	t.Parallel()
	var upgrades atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "websocket" {
			upgrades.Add(1)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	servers := []string{"ws://hub.example:8080", strings.TrimPrefix(server.URL, "http://")}
	conn, err := dialNative(t, servers, 1, noProxy)
	if err == nil {
		conn.Close()
		t.Fatal("the dial of a server that refuses each websocket succeeded")
	}
	if upgrades.Load() == 0 {
		t.Errorf("the server was asked for no websocket; the dial ended with %v", err)
	}
}

func TestTheNativeSessionAsksEveryServerForTLSWhereItsListDoes(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	const asks = "tls://hub.example:4222"
	for _, row := range []struct {
		name    string
		servers []string
		plain   int
	}{
		{"before the one that asks", []string{url, asks}, 0},
		{"after it, with no scheme", []string{asks, strings.TrimPrefix(url, "nats://")}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn, err := dialNative(t, row.servers, row.plain, noProxy)
			if err == nil {
				conn.Close()
			}
			if !errors.Is(err, nats.ErrSecureConnWanted) {
				t.Errorf("the dial of the plain server ended with %v, want %v", err, nats.ErrSecureConnWanted)
			}
		})
	}
}

func TestTheNativeSessionDialsNoServerThatOnlyAServerNames(t *testing.T) {
	t.Parallel()
	listen := func() net.Listener {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		return listener
	}
	listed, named := listen(), listen()
	go func() {
		conn, err := listed.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = fmt.Fprintf(conn, "INFO {\"server_id\":\"listed\",\"version\":\"2.12.0\",\"max_payload\":1048576,\"connect_urls\":[%q]}\r\n-ERR 'Authorization Violation'\r\n", named.Addr())
		_, _ = io.Copy(io.Discard, conn)
	}()
	dialled := make(chan string, 1)
	go func() {
		conn, err := named.Accept()
		if err != nil {
			return
		}
		dialled <- conn.RemoteAddr().String()
		_ = conn.Close()
	}()
	conn, err := dialNative(t, []string{"nats://" + listed.Addr().String()}, 0, noProxy)
	if err == nil {
		conn.Close()
	}
	if !errors.Is(err, nats.ErrAuthorization) {
		t.Errorf("the dial ended with %v, want the listed server's refusal", err)
	}
	own, err := net.Dial("tcp", named.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close()
	if first := testwait.Receive(t, "the first dial of the server that only the listed one names", dialled); first != own.LocalAddr().String() {
		t.Error("the session dialled a server that only the listed one names")
	}
}

func TestTheServersOfTheThirdSessionAreCheckedBeforeAnyDial(t *testing.T) {
	t.Parallel()
	const here, elsewhere, unreadable = "nats://127.0.0.1:4222", "nats://hub.example:4222", "nats://127.0.0.1:4222/a@b"
	for _, list := range []struct {
		name, setting string
		set           func(settings *Settings, server string)
	}{
		{"its own", NativeNATSURLsSetting, func(settings *Settings, server string) { settings.NativeNATSURLs = []string{server} }},
		{"the probe's", NATSURLsSetting, func(settings *Settings, server string) { settings.NATSURLs = []string{server} }},
		{"the probe's beside its own", NATSURLsSetting, func(settings *Settings, server string) {
			settings.NATSURLs, settings.NativeNATSURLs = []string{server}, []string{here}
		}},
	} {
		for _, row := range []struct {
			name, server string
			environment  map[string]string
			refusal      error
		}{
			{"this machine's", here, nil, nil},
			{"another machine's", elsewhere, nil, bus.ErrRemoteNATS},
			{"another machine's, allowed", elsewhere, map[string]string{bus.AllowRemoteEnvVar: "1"}, nil},
			{"through a proxy", here, map[string]string{natscred.SOCKS5ProxyEnvVar: "127.0.0.1:1080"}, bus.ErrRemoteNATS},
			{"through a proxy, allowed", elsewhere, map[string]string{natscred.SOCKS5ProxyEnvVar: "127.0.0.1:1080", bus.AllowRemoteEnvVar: "1"}, nil},
			{"unreadable", unreadable, nil, bus.ErrUnreadableNATSURL},
		} {
			t.Run(list.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				p := newProbeOfTheThirdSessionAlone(t, newStubListener(t))
				p.lookup = func(name string) (string, bool) { value, set := row.environment[name]; return value, set }
				list.set(&p.settings, row.server)
				over, end := context.WithCancel(t.Context())
				end()
				err := p.Run(over)
				if !errors.Is(err, row.refusal) || err != nil && !strings.Contains(err.Error(), "NATS_URLS names") {
					t.Errorf("Run ended with %v, want %v", err, row.refusal)
				}
				if proxied := row.environment[natscred.SOCKS5ProxyEnvVar] != ""; err != nil && !proxied && !strings.Contains(err.Error(), " "+list.setting+" ") {
					t.Errorf("Run ended with %v, which does not name %s", err, list.setting)
				}
			})
		}
	}
}

func TestTheSettingsTakeTheThirdSessionWithItsRoleAndWithoutTheOldSessions(t *testing.T) {
	t.Parallel()
	old := map[string]string{SessionSetting: "ses_holder", SenderSetting: "ses_sender", RoleSetting: "EXAMPLE.probe"}
	third := map[string]string{NativeSessionSetting: "ses_native"}
	with := func(all ...map[string]string) map[string]string {
		set := map[string]string{ListenerURLSetting: "http://listener.example", NATSURLsSetting: "nats://127.0.0.1:4222", MetricsAddrSetting: "127.0.0.1:0"}
		for _, some := range all {
			maps.Copy(set, some)
		}
		return set
	}
	for _, row := range []struct {
		name    string
		set     map[string]string
		served  []string
		refusal []string
	}{
		{"the old sessions alone", with(old), []string{PathDirect, PathRole}, nil},
		{"all three", with(old, third), []string{PathDirect, PathRole, PathNativeSession}, nil},
		{"all three and both roles", with(old, third, map[string]string{NativeRoleSetting: " probe "}), []string{PathDirect, PathRole, PathNativeSession, PathNativeRole}, nil},
		{"the third session alone", with(third), []string{PathNativeSession}, nil},
		{"the third session and its role", with(third, map[string]string{NativeRoleSetting: "EXAMPLE.probe"}), []string{PathNativeSession, PathNativeRole}, nil},
		{"no session", with(), nil, []string{SessionSetting}},
		{"no sender", with(third, map[string]string{SessionSetting: "ses_holder", RoleSetting: "probe"}), nil, []string{SenderSetting}},
		{"a sender alone", with(third, map[string]string{SenderSetting: "ses_sender"}), nil, []string{SessionSetting}},
		{"the role of an old session alone", with(third, map[string]string{RoleSetting: "probe"}), nil, []string{SessionSetting}},
		{"a role for no third session", with(old, map[string]string{NativeRoleSetting: "other"}), nil, []string{NativeRoleSetting, NativeSessionSetting}},
		{"one role for two sessions", with(old, third, map[string]string{NativeRoleSetting: "EXAMPLE.probe"}), nil, []string{NativeRoleSetting, RoleSetting}},
		{"a role that no claim can take", with(third, map[string]string{NativeRoleSetting: "Not A Role"}), nil, []string{NativeRoleSetting}},
		{"the third session alone beside a bearer file", with(third, map[string]string{TokenFileSetting: "/a/bearer"}), nil, []string{TokenFileSetting}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			settings, err := LoadSettings(func(name string) string { return row.set[name] })
			for _, setting := range row.refusal {
				if err == nil || !strings.Contains(err.Error(), setting) {
					t.Errorf("LoadSettings says %v, want a refusal that names %s", err, setting)
				}
			}
			if row.refusal != nil {
				return
			}
			var served []string
			for _, path := range settings.paths() {
				served = append(served, paths[path])
			}
			if err != nil || !slices.Equal(served, row.served) {
				t.Errorf("LoadSettings gives the paths %v and %v, want %v", served, err, row.served)
			}
		})
	}
}

func TestTheSettingsRefuseANativeSessionThatCannotRun(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		ListenerURLSetting: "http://listener.example", NATSURLsSetting: "nats://127.0.0.1:4222", SessionSetting: "ses_holder", SenderSetting: "ses_sender",
		RoleSetting: "probe", MetricsAddrSetting: "127.0.0.1:0",
	}
	for _, row := range []struct {
		name, value, token, servers string
		refusal                     []string
	}{
		{"unset", "", "", "", nil},
		{"unset beside a bearer file", "", "/a/bearer", "", nil},
		{"a third session", " ses_native ", "", "", nil},
		{"a third session on servers of its own", "ses_native", "", " nats://127.0.0.1:4223 , ", nil},
		{"no id of the native path", "ses.native", "", "", []string{NativeSessionSetting}},
		{"an id that the listener cannot serve", "ses/native", "", "", []string{NativeSessionSetting, "consumer"}},
		{"the probe's session", "ses_holder", "", "", []string{NativeSessionSetting, SessionSetting}},
		{"the probe's sender", "ses_sender", "", "", []string{NativeSessionSetting, SenderSetting}},
		{"beside a bearer file", "ses_native", "/a/bearer", "", []string{NativeSessionSetting, TokenFileSetting}},
		{"servers for no session", "", "", "nats://127.0.0.1:4223", []string{NativeNATSURLsSetting, NativeSessionSetting}},
		{"a third session on a list of no server", "ses_native", "", ",", []string{NativeNATSURLsSetting}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			settings, err := LoadSettings(func(name string) string {
				switch name {
				case NativeSessionSetting:
					return row.value
				case TokenFileSetting:
					return row.token
				case NativeNATSURLsSetting:
					return row.servers
				}
				return base[name]
			})
			if row.refusal == nil {
				if err != nil || settings.NativeSessionID != strings.TrimSpace(row.value) {
					t.Fatalf("LoadSettings gave the session %q and %v, want %q", settings.NativeSessionID, err, strings.TrimSpace(row.value))
				}
				if got, want := strings.Join(settings.NativeNATSURLs, ","), strings.Trim(row.servers, " ,"); got != want {
					t.Errorf("LoadSettings gave that session the servers %q, want %q", got, want)
				}
				return
			}
			if err == nil {
				t.Fatalf("LoadSettings took %q, want it refused", row.value)
			}
			for _, setting := range row.refusal {
				if !strings.Contains(err.Error(), setting) {
					t.Errorf("LoadSettings refused with %q, want it to name %s", err, setting)
				}
			}
		})
	}
}
