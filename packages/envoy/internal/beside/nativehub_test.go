package beside

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cmd/envoy-probe/probe/mailtest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/stretchr/testify/require"
)

const (
	nativeVar = "BESIDE_TEST_NATIVE"
	brokerVar = "BESIDE_TEST_BROKER"

	rolesProject = contracts.NoProject
	nativeScope  = `{"scope":"named","read_only":false,"approve_only":false,"projects":["ACME","INFRA"],"binding_generation":1,"on_behalf_of":"service:beside","member":"full"}`
)

type keepsNothing struct{}

func (keepsNothing) Keep(context.Context, *nats.Conn) {}
func (keepsNothing) Failed(error)                     {}

func nativeSettings(s Settings) Settings {
	if os.Getenv(nativeVar) == "" {
		return s
	}
	s.NativeNATSURLs = []string{os.Getenv(nativeVar)}
	s.NativeLogin = func(session string, replaces []string) (NativeLogin, error) {
		key, err := proof.NewKey()
		if err != nil {
			return NativeLogin{}, err
		}
		client, err := cipherclient.New(cipherclient.Config{
			BrokerURL: cipheraddr.New(os.Getenv(brokerVar)), Key: key, Subject: cipherclient.NewProjectedToken(filepath.Join(s.StateDir, "identity")),
			Session: session, NoLauncherCredential: true, Paths: MailPaths, Replaces: replaces,
		})
		return NativeLogin{
			Client: client, Transport: bearer{},
			Credential: func() (nats.Option, natscred.Keeper) { return func(*nats.Options) error { return nil }, keepsNothing{} },
		}, err
	}
	return s
}

type nativeHub struct {
	t      testing.TB
	url    string
	conn   *nats.Conn
	mail   *mailtest.Service
	world  *storetest.World
	engine *roleservice.Engine
	broker *httptest.Server

	mu     sync.Mutex
	path   string
	lasts  time.Duration
	traded int
	deaf   string
	missed int
	word   string
	under  string
	beats  []native.HeartbeatRequest
}

type pushes struct {
	roleservice.Notices
	conn *nats.Conn
}

func (p pushes) Push(ctx context.Context, subject string, body []byte) error {
	if err := p.conn.Publish(subject, body); err != nil {
		return err
	}
	return p.Notices.Push(ctx, subject, body)
}

func startNativeHub(t *testing.T, path string) *nativeHub {
	t.Helper()
	_, address := testnats.Start(t)
	h := &nativeHub{
		t: t, url: address, conn: testnats.Connect(t, address), mail: mailtest.New(t, hubSession), world: storetest.NewWorldOn(time.Now), path: path, lasts: time.Hour,
	}
	h.broker = httptest.NewServer(http.HandlerFunc(h.trade))
	t.Cleanup(h.broker.Close)
	stores := h.world.Stores()
	stores.Notices = pushes{stores.Notices, h.conn}
	h.engine = roleservice.New(stores, roleservice.Options{Now: h.world.Now, Logger: slog.New(slog.DiscardHandler), Signals: roleservice.NewSignals(metrics.New())})
	go h.engine.Run(t.Context())
	for subject, answer := range map[string]nats.MsgHandler{native.CatchupPrefix + ">": h.read, native.RoleServicePrefix + ">": h.role} {
		_, err := h.conn.Subscribe(subject, answer)
		require.NoError(t, err)
	}
	require.NoError(t, h.conn.Flush())
	return h
}

func (h *nativeHub) trade(w http.ResponseWriter, _ *http.Request) {
	h.mu.Lock()
	h.traded++
	answer := map[string]any{
		"access_token": fmt.Sprint("token-", h.traded), "token_type": "DPoP", "expires_in": int(h.lasts / time.Second),
		"envoy_path": h.path, "authority": json.RawMessage(nativeScope),
	}
	h.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

func (h *nativeHub) role(m *nats.Msg) {
	if answer := server.AnswerCall(h.engine, nil, slog.New(slog.DiscardHandler), m.Subject, m.Reply, m.Header, m.Data); answer != nil {
		_ = m.Respond(answer)
	}
}

func (h *nativeHub) read(m *nats.Msg) {
	parts := strings.Split(m.Subject, ".")
	verb, under := parts[3], parts[len(parts)-1]
	h.mu.Lock()
	isDeaf, word := h.deaf == verb, h.word
	if isDeaf {
		h.missed++
	}
	h.mu.Unlock()
	if isDeaf {
		return
	}
	answer, known := h.mail.Answers(m.Subject, m.Header, m.Data)
	if !known {
		answer = h.beat(under, m.Data)
	}
	if verb == native.SessionCallVerbMail && word != "" {
		answer = bytes.ReplaceAll(answer, []byte(`"handled_elsewhere":"no"`), []byte(`"handled_elsewhere":"`+word+`"`))
	}
	var asked struct {
		RequestID string `json:"request_id"`
	}
	replies, err := native.SessionReplyPrefix(hubSession, under)
	if err := json.Unmarshal(m.Data, &asked); err != nil || asked.RequestID == "" {
		h.t.Errorf("the call %s on %s names no request: %v", m.Data, m.Subject, err)
	}
	if err != nil {
		h.t.Errorf("the call on %s: %v", m.Subject, err)
	}
	_ = h.conn.Publish(replies+"."+native.CatchupReplyToken+"."+asked.RequestID, answer)
}

func (h *nativeHub) beat(under string, raw []byte) []byte {
	request, err := native.DecodeHeartbeatRequest(raw, hubSession)
	if err != nil {
		h.t.Errorf("a heartbeat cannot be read: %v: %s", err, raw)
	}
	answer := native.HeartbeatAnswer{RequestID: request.RequestID, Presence: native.HeartbeatPresenceEnded}
	if request.Presence == nil {
		h.world.Gone(hubSession, request.End)
	} else {
		h.world.Seen(hubSession, request.Presence.ClientInstanceID)
		answer.Presence, answer.Mail = native.HeartbeatPresenceStands, h.mail.Mail()
	}
	h.mu.Lock()
	h.beats, h.under = append(h.beats, request), under
	h.mu.Unlock()
	said, err := native.EncodeHeartbeatAnswer(answer)
	if err != nil {
		h.t.Errorf("the answer to a heartbeat: %v", err)
	}
	return said
}

func (h *nativeHub) says(change func(h *nativeHub)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change(h)
}

func (h *nativeHub) brings(t *testing.T, e listenerwire.Envelope) {
	t.Helper()
	raw, err := json.Marshal(e)
	require.NoError(t, err)
	h.mu.Lock()
	under := h.under
	h.mu.Unlock()
	header, live := h.mail.Stores(string(raw), under)
	if under == "" {
		return
	}
	subject, err := native.SessionLiveSubject(hubSession, under)
	require.NoError(t, err)
	require.NoError(t, h.conn.PublishMsg(&nats.Msg{Subject: subject, Header: header, Data: live}))
}

func (h *nativeHub) awaitPresent(t *testing.T) *native.Presence {
	t.Helper()
	return testwait.Until(t, "the session to be present on the native path", func() (*native.Presence, bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if len(h.beats) == 0 {
			return nil, false
		}
		last := h.beats[len(h.beats)-1].Presence
		return last, last != nil
	})
}

func (h *nativeHub) awaitGone(t *testing.T) string {
	t.Helper()
	return testwait.Until(t, "the session to end its presence on the native path", func() (string, bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if len(h.beats) == 0 {
			return "", false
		}
		last := h.beats[len(h.beats)-1].End
		return last, last != ""
	})
}

func (h *nativeHub) awaitHandled(t *testing.T, seq uint64) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the session to confirm its mail up to %d", seq), func() bool { return h.mail.Handled() == seq })
}

func sentTo(topic, id, text string) listenerwire.Envelope {
	e := agentSent(id, text)
	e.Topic, e.DedupeKey, e.SourceEventID, e.TraceID = topic, id, id, id
	return e
}

func (h *nativeHub) tellRole(t *testing.T, id, text string) string {
	t.Helper()
	raw, err := json.Marshal(sentTo("notifications.role."+legionsRole, id, text))
	require.NoError(t, err)
	answer, err := h.engine.Send(t.Context(), h.another(), roleservice.SendRequest{
		Role: legionsRole, Project: rolesProject, ID: id, Origin: "envoy.roles.v1.send.session.session-2." + strings.Repeat("d", 64), Mode: rolelease.ModeOrdinary, Envelope: raw,
	})
	require.NoError(t, err)
	require.Contains(t, []any{rolelease.SendStored, rolelease.SendDelivered}, any(answer.Result))
	return answer.EventID
}

func (h *nativeHub) another() rolelease.Caller {
	return rolelease.Caller{
		Kind: rolelease.CallerSession, Principal: "somebody", Session: "session-2", Context: strings.Repeat("d", 64), Projects: []string{"INFRA"},
	}
}

func (h *nativeHub) anotherTakes(t *testing.T, role string) (givesBack func()) {
	t.Helper()
	h.world.Seen("session-2", "other")
	held := h.engine.Claim(t.Context(), h.another(), native.RoleClaimRequest{Role: role, Project: rolesProject, ClientInstanceID: "other", Mode: native.RoleClaimModeHard})
	require.Equal(t, native.RoleClaimResultHeld, held.Result, "%+v", held)
	return func() {
		ended := h.engine.Release(t.Context(), h.another(), native.RoleReleaseRequest{
			HeldRole: native.HeldRole{Role: role, Project: rolesProject, HolderEpoch: held.HolderEpoch}, Mode: native.RoleReleaseModeRelease,
		})
		require.Equal(t, native.RoleEndResultDone, ended.Result)
	}
}

func (h *nativeHub) lease(t *testing.T, role string) rolelease.Lease {
	t.Helper()
	named := rolelease.Role{Project: rolesProject, Name: role}
	record, err := h.world.Leases.Read(t.Context(), named.Key())
	require.NoError(t, err)
	if !record.Found {
		return rolelease.Lease{}
	}
	lease, err := rolelease.DecodeLease(named, record.Value)
	require.NoError(t, err)
	return lease
}

func (h *nativeHub) awaitHolder(t *testing.T, role string) rolelease.Lease {
	t.Helper()
	return testwait.Until(t, "the agent to have the role "+role, func() (rolelease.Lease, bool) {
		lease := h.lease(t, role)
		return lease, lease.Holder != nil && lease.Holder.Session == hubSession
	})
}

func (h *nativeHub) awaitRoleRead(t *testing.T) {
	t.Helper()
	mailbox := rolemailbox.Name(rolelease.Role{Project: rolesProject, Name: legionsRole}.Mailbox())
	testwait.Eventually(t, "the role's mail to be confirmed", func() bool {
		unread, err := h.world.Mail.Subjects(t.Context(), mailbox)
		require.NoError(t, err)
		return len(unread) == 0
	})
}

func startNativePod(t *testing.T, role string, change func(*pod)) (*pod, *nativeHub) {
	t.Helper()
	h := startNativeHub(t, pathNative)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the program asks the listener for %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(listener.Close)
	p := h.pod(t, listener.URL, testnats.StartProxy(t, h.url))
	p.role = role
	change(p)
	p.begin()
	p.startProgram(t)
	h.awaitPresent(t)
	return p, h
}

func startMovingPod(t *testing.T, path string, lasts time.Duration) (*pod, *nativeHub) {
	t.Helper()
	h := startNativeHub(t, path)
	h.lasts = lasts
	listener := listenerservertest.Start(t)
	target, err := url.Parse(listener.URL)
	require.NoError(t, err)
	onward, asks := httputil.NewSingleHostReverseProxy(target), &atomic.Int64{}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asks.Add(1)
		onward.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	p := h.pod(t, front.URL, testnats.StartProxy(t, listener.NATSURL()))
	p.server, p.asksOfTheListener = listener, asks
	p.begin()
	p.startProgram(t)
	return p, h
}

func (h *nativeHub) pod(t *testing.T, listener string, wire *testnats.Proxy) *pod {
	t.Helper()
	p := &pod{hub: startHub(t), native: h, listener: listener, wire: wire, dispatch: httptest.NewServer(http.NotFoundHandler()), state: t.TempDir()}
	t.Cleanup(p.dispatch.Close)
	require.NoError(t, os.WriteFile(filepath.Join(p.state, "identity"), []byte("an identity that the stub does not read"), 0o600))
	p.socket, p.agentSocket = p.listen(), testtmp.Socket(t, "agent")
	return p
}

func (p *pod) lineAfter(id string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	blocks := p.blocks[id]
	if len(blocks) < 2 {
		return ""
	}
	return blocks[len(blocks)-1].Text.Text
}

func (p *pod) sentToTheLauncher(id string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls[id])
}
