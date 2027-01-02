package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

const releaseOneBaseBuildVariable = "DISPATCH_RELEASE_ONE_BASE_BUILD"

const releaseOneBrokerOrigin = "https://dispatch-under-test.example"

func releaseOneBrokerEnv(t *testing.T, broker *ciphertokentest.StubBroker) map[string]string {
	t.Helper()
	return map[string]string{
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "agent-secrets-account-token", "dispatch-account-token\n"),
		"DISPATCH_SERVER_URL":                       releaseOneBrokerOrigin,
	}
}

const releaseOneDeliverySweepLease = conversations.DeliveryResumeLease

func releaseOneAwaitPasses(t *testing.T, database *store.Store, lease string, passes int, what string) {
	t.Helper()
	var since time.Time
	if err := database.Pool.QueryRow(context.Background(), `select now()`).Scan(&since); err != nil {
		t.Fatalf("%s: read the database's clock: %v", what, err)
	}
	testwait.Until(t, fmt.Sprintf("%s: %d periods of %s's passes after %s", what, passes, lease, since.Format(time.RFC3339Nano)), func() (string, bool) {
		var boundary *time.Time
		var period *int64
		if err := database.Pool.QueryRow(context.Background(), `
			select max(boundary), min(period_ns) from duty_passes where lease = $1 or lease like $1 || '/%'`, lease).Scan(&boundary, &period); err != nil {
			t.Fatalf("%s: read %s's passes: %v", what, lease, err)
		}
		if boundary == nil || period == nil {
			return "no pass recorded", false
		}
		return "the last period served began at " + boundary.Format(time.RFC3339Nano),
			!boundary.Before(since.Add(time.Duration(passes-1) * time.Duration(*period)))
	})
}

const (
	releaseOneBaseSender = "base"
	releaseOneHeadSender = "head"
	releaseOneSeedSender = "seed"
)

const releaseOneRelayWait = 120 * time.Second

const releaseOneSweep = 2 * time.Second

type releaseOneSend struct {
	sender    string
	key       string
	target    string
	role      string
	duplicate bool
	kept      bool
	frame     json.RawMessage
	msgID     string
	at        time.Time
}

func (s releaseOneSend) post() string {
	key := strings.TrimPrefix(s.key, "definition:")
	id, _, _ := strings.Cut(key, ":")
	return id
}

type releaseOneArrival struct {
	sender, key string
	gone        <-chan struct{}
}

type releaseOneListener struct {
	stand  *envoytest.Envoy
	js     natsgo.JetStreamContext
	core   *natsgo.Conn
	fronts map[string]string

	mu        sync.Mutex
	gone      map[string]bool
	handedOff map[string]bool
	roles     map[string]string
	answered  []releaseOneSend
	holds     []*releaseOneHold
	failing   []*releaseOneHold
	arrivals  []releaseOneArrival
	arrival   chan struct{}
}

type releaseOneHold struct {
	matches func(sender, key string) bool
	release chan struct{}
	once    sync.Once
}

// Release lets every send the hold keeps be answered, and ends the hold.
func (h *releaseOneHold) Release() { h.once.Do(func() { close(h.release) }) }

func startReleaseOneListener(t *testing.T, conn *natsgo.Conn, senders ...string) *releaseOneListener {
	t.Helper()
	l := &releaseOneListener{
		core: conn, fronts: map[string]string{}, arrival: make(chan struct{}),
		gone: map[string]bool{}, handedOff: map[string]bool{}, roles: map[string]string{},
	}
	if conn != nil {
		js, err := conn.JetStream()
		if err != nil {
			t.Fatalf("open JetStream for the listener stand-in: %v", err)
		}
		l.js = js
	}
	l.stand = l.envoy(t)
	for _, sender := range senders {
		each := apitest.EachBuildsEnvoy(l.stand, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { l.serve(sender, w, r) }))
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			each.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), releaseOneSenderKey{}, sender)))
		}))
		t.Cleanup(server.Close)
		l.fronts[sender] = server.URL
	}
	t.Cleanup(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, hold := range l.holds {
			hold.Release()
		}
	})
	return l
}

type releaseOneSenderKey struct{}

func releaseOneSender(ctx context.Context) string {
	sender, _ := ctx.Value(releaseOneSenderKey{}).(string)
	return sender
}

func (l *releaseOneListener) envoy(t *testing.T) *envoytest.Envoy {
	t.Helper()
	stand := envoytest.New(t)
	stand.Anyone(func(id string) envoytest.Session {
		switch {
		case l.handsOff(id):
			stopped := envoytest.Stopped(id, id, time.Now().Add(-time.Hour))
			stopped.HandsOff = true
			return stopped
		case l.isGone(id):
			return envoytest.Session{}
		}
		return envoytest.Live(id, id, "btw", "aside", "steer")
	})
	stand.Before(func(ctx context.Context, call envoytest.Call) error {
		if !call.Sends() {
			return nil
		}
		sender := releaseOneSender(ctx)
		if !l.await(ctx, sender, call.Send.Key) {
			return ctx.Err()
		}
		if l.isFailing(sender, call.Send.Key) {
			return envoytest.Unavailable("service starting")
		}
		return nil
	})
	stand.Landed(func(ctx context.Context, send envoytest.Send) error {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.answered = append(l.answered, releaseOneSend{
			sender: releaseOneSender(ctx), key: send.Key, target: send.Session, role: send.Role, duplicate: send.Duplicate,
			kept: send.Role != "" && send.Session == "", frame: json.RawMessage(send.Payload), at: time.Now(),
		})
		return nil
	})
	return stand
}

func (l *releaseOneListener) env(sender string) map[string]string {
	env := apitest.EachBuildsSettings(l.fronts[sender])
	env["DISPATCH_TEST_HOOKS"] = "1"
	env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = releaseOneSweep.String()
	return env
}

func (l *releaseOneListener) setRole(role, holder string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roles[role] = holder
	l.stand.Hold(role, holder)
}

func (l *releaseOneListener) setGone(session string, gone bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gone[session] = gone
}

func (l *releaseOneListener) setHandedOff(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.handedOff[session] = true
}

func (l *releaseOneListener) failSends(matches func(sender, key string) bool) (stop func()) {
	failing := &releaseOneHold{matches: matches, release: make(chan struct{})}
	l.mu.Lock()
	l.failing = append(l.failing, failing)
	l.mu.Unlock()
	return failing.Release
}

func (l *releaseOneListener) hold(matches func(sender, key string) bool) *releaseOneHold {
	hold := &releaseOneHold{matches: matches, release: make(chan struct{})}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holds = append(l.holds, hold)
	return hold
}

func (l *releaseOneListener) awaitArrival(t *testing.T, within time.Duration, what string, matches func(releaseOneArrival) bool) releaseOneArrival {
	t.Helper()
	deadline := time.After(within)
	for {
		l.mu.Lock()
		at := slices.IndexFunc(l.arrivals, matches)
		var arrived releaseOneArrival
		if at >= 0 {
			arrived = l.arrivals[at]
		}
		next, seen := l.arrival, len(l.arrivals)
		l.mu.Unlock()
		if at >= 0 {
			return arrived
		}
		select {
		case <-next:
		case <-deadline:
			t.Fatalf("%s: no such send reached the listener within %v (%d sends reached it)", what, within, seen)
		}
	}
}

func (l *releaseOneListener) sends() []releaseOneSend {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.answered)
}

func (l *releaseOneListener) sendsOf(post, sender string) []releaseOneSend {
	var of []releaseOneSend
	for _, send := range l.sends() {
		if send.post() == post && (sender == "" || send.sender == sender) {
			of = append(of, send)
		}
	}
	return of
}

func (l *releaseOneListener) keysOf(post string) map[string]int {
	keys := map[string]int{}
	for _, send := range l.sendsOf(post, "") {
		keys[send.key]++
	}
	return keys
}

func (l *releaseOneListener) awaitSends(t *testing.T, post string, count int, within time.Duration, what string) []releaseOneSend {
	t.Helper()
	began := time.Now()
	sends := testwait.Until(t, fmt.Sprintf("%s: the listener to answer %d sends of %s", what, count, post), func() ([]releaseOneSend, bool) {
		sends := l.sendsOf(post, "")
		return sends, len(sends) >= count
	})
	if took := time.Since(began); took > within {
		t.Fatalf("%s: the listener answered %d sends of %s after %v, want within %v: %+v", what, count, post, took, within, sends)
	}
	return sends
}

func (l *releaseOneListener) requireNoSend(t *testing.T, span time.Duration, what string, posts ...string) {
	t.Helper()
	testwait.Span(t, span, "a send that is never made leaves no state to wait on, and the builds' relays and sweeps run on their own timers in other processes, which synctest does not reach; so only a span of their passes shows that none of them sent "+strings.Join(posts, " or "))
	for _, post := range posts {
		if sends := l.sendsOf(post, ""); len(sends) > 0 {
			t.Fatalf("%s: the listener answered a send of %s: %+v", what, post, sends)
		}
	}
}

func (l *releaseOneListener) serve(sender string, w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
		session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		if l.handsOff(session) {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(listenerwire.NoLiveSessionRefusal{Error: contracts.NoLiveSession + " " + session, State: "gone", Handoff: true})
			return
		}
		if l.isGone(session) {
			l.noLiveSession(w, session)
			return
		}
		_ = json.NewEncoder(w).Encode(l.record(session))
	case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
		_ = json.NewEncoder(w).Encode([]map[string]any{})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
		role := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
		holder := l.holder(role)
		if holder == "" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(listenerwire.RoleRefusal{Error: "no session holds role " + role, Reason: roleholder.Unclaimed, Answering: true})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"holder": holder, "holder_state": "live", "title": holder, "dir": "/work", "host": "m1", "machine_id": "m1",
			"capabilities": []string{"btw", "aside", "steer"}, "claim_revision": 1,
		})
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/successors"):
		session := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/successors")
		_ = json.NewEncoder(w).Encode(listenerwire.SessionSuccessors{SessionID: session, Principal: "session:" + session, Successors: []string{}})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		var send listenerwire.SendRequest
		if err := json.Unmarshal(body, &send); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !l.await(r.Context(), sender, send.IdempotencyKey) {
			return
		}
		if l.isFailing(sender, send.IdempotencyKey) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "service starting"})
			return
		}
		if l.isGone(send.TargetSession) {
			l.noLiveSession(w, send.TargetSession)
			return
		}
		if send.Role != "" && l.holder(send.Role) != send.TargetSession {
			l.answerKept(w, sender, send.MessageBody, send.TargetSession, send.Role, "")
			return
		}
		l.answerSend(w, sender, send.MessageBody, send.TargetSession, "")
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
		var publish listenerwire.PublishRequest
		if err := json.Unmarshal(body, &publish); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !l.await(r.Context(), sender, publish.IdempotencyKey) {
			return
		}
		envelope, err := l.publishOnTopic(publish)
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		role := strings.TrimPrefix(publish.Topic, contracts.RoleTopicPrefix)
		if holder := l.holder(role); holder != "" {
			l.answerSend(w, sender, publish.MessageBody, holder, role)
			return
		}
		l.answerKept(w, sender, publish.MessageBody, "", role, envelope)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (l *releaseOneListener) record(session string) map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var roles []string
	for role, holder := range l.roles {
		if holder == session {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	return map[string]any{
		"session_id": session, "title": session, "state": "live", "machine_id": "m1", "host": "m1",
		"roles": append([]string{}, roles...), "capabilities": []string{"btw", "aside", "steer"},
	}
}

func (l *releaseOneListener) isGone(session string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.gone[session]
}

func (l *releaseOneListener) handsOff(session string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.handedOff[session]
}

func (l *releaseOneListener) isFailing(sender, key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.failing, func(failing *releaseOneHold) bool {
		select {
		case <-failing.release:
			return false
		default:
			return failing.matches(sender, key)
		}
	})
}

func (l *releaseOneListener) holder(role string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.roles[role]
}

func (l *releaseOneListener) noLiveSession(w http.ResponseWriter, session string) {
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": contracts.NoLiveSession + " " + session, "state": "gone"})
}

func (l *releaseOneListener) await(ctx context.Context, sender, key string) bool {
	l.mu.Lock()
	l.arrivals = append(l.arrivals, releaseOneArrival{sender: sender, key: key, gone: ctx.Done()})
	close(l.arrival)
	l.arrival = make(chan struct{})
	var holding []*releaseOneHold
	for _, hold := range l.holds {
		if hold.matches(sender, key) {
			holding = append(holding, hold)
		}
	}
	l.mu.Unlock()
	for _, hold := range holding {
		select {
		case <-hold.release:
		case <-ctx.Done():
			return false
		}
	}
	return ctx.Err() == nil
}

func (l *releaseOneListener) answerSend(w http.ResponseWriter, sender string, body listenerwire.MessageBody, session, role string) {
	item := contracts.AgentSendEnvelope(session, body.IdempotencyKey, contracts.Message{
		Source: body.Source, SourceSession: body.SourceSession, Text: body.Message, Payload: body.Payload,
	})
	msgID := bus.ForwardMsgID(item.DedupeKey, item.Topic)
	l.mu.Lock()
	duplicate := slices.ContainsFunc(l.answered, func(prior releaseOneSend) bool {
		return prior.key == body.IdempotencyKey && prior.target == session && !prior.kept
	})
	send := releaseOneSend{sender: sender, key: body.IdempotencyKey, target: session, role: role, duplicate: duplicate, msgID: msgID, at: time.Now()}
	if body.Payload != nil {
		send.frame = json.RawMessage(*body.Payload)
	}
	l.answered = append(l.answered, send)
	envelope := fmt.Sprintf("release-one-envelope-%d", len(l.answered))
	l.mu.Unlock()
	if l.js != nil {
		if data, err := json.Marshal(item); err == nil {
			if _, err := l.js.Publish(item.Topic, data, natsgo.MsgId(msgID)); err == nil {
				envelope = item.EventID
			}
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"event_id": envelope, "recipient": session, "state": "connected", "duplicate": duplicate,
	})
}

func (l *releaseOneListener) publishOnTopic(publish listenerwire.PublishRequest) (string, error) {
	if l.core == nil {
		return "", nil
	}
	item := contracts.MessageEnvelope(contracts.Message{
		Source: publish.Source, SourceSession: publish.SourceSession, Text: publish.Message, Payload: publish.Payload,
	}, publish.Topic, bus.PublishDedupePrefix+publish.IdempotencyKey)
	if publish.DispatchPost != nil {
		item.SourceEventID = bus.DispatchPostEventID(*publish.DispatchPost)
	}
	data, err := json.Marshal(item)
	if err != nil {
		return "", err
	}
	msg := natsgo.NewMsg(item.Topic)
	msg.Data = data
	msg.Header.Set(natsgo.MsgIdHdr, bus.ForwardMsgID(item.DedupeKey, item.Topic))
	if err := l.core.PublishMsg(msg); err != nil {
		return "", err
	}
	if err := l.core.Flush(); err != nil {
		return "", err
	}
	return item.EventID, nil
}

func (l *releaseOneListener) answerKept(w http.ResponseWriter, sender string, body listenerwire.MessageBody, session, role, envelope string) {
	l.mu.Lock()
	send := releaseOneSend{sender: sender, key: body.IdempotencyKey, target: session, role: role, kept: true, at: time.Now()}
	if body.Payload != nil {
		send.frame = json.RawMessage(*body.Payload)
	}
	l.answered = append(l.answered, send)
	if envelope == "" {
		envelope = fmt.Sprintf("release-one-kept-%d", len(l.answered))
	}
	l.mu.Unlock()
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"event_id": envelope, "recipient": session, "kept": true, "kept_reason": roleholder.Unclaimed,
		"kept_until": time.Now().Add(roleholder.KeptRoleWindow).UnixMilli(),
	})
}

type releaseOneFrame struct {
	Event struct {
		ID        int64           `json:"id"`
		Seq       int64           `json:"seq"`
		Type      string          `json:"type"`
		IssueKey  *string         `json:"issue_key"`
		Project   *string         `json:"project"`
		Payload   json.RawMessage `json:"payload"`
		ProjectIn bool            `json:"-"`
	} `json:"event"`
	Delivery map[string]json.RawMessage `json:"delivery"`
}

func decodeReleaseOneFrame(t *testing.T, send releaseOneSend) (releaseOneFrame, map[string]json.RawMessage) {
	t.Helper()
	var frame releaseOneFrame
	if err := json.Unmarshal(send.frame, &frame); err != nil {
		t.Fatalf("the send under %s carries a frame that does not decode: %v: %s", send.key, err, send.frame)
	}
	var event map[string]json.RawMessage
	if err := json.Unmarshal(send.frame, &struct {
		Event *map[string]json.RawMessage `json:"event"`
	}{&event}); err != nil {
		t.Fatalf("the send under %s carries an event that does not decode: %v", send.key, err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(frame.Event.Payload, &payload); err != nil {
		t.Fatalf("the send under %s carries a payload that does not decode: %v", send.key, err)
	}
	_, frame.Event.ProjectIn = event["project"]
	return frame, payload
}

func releaseOnePublishing(p *dispatchProcess) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url("/healthz"), nil)
	if err != nil {
		return false, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	var health struct {
		Publisher *bool `json:"outbox_publisher"`
	}
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		return false, err
	}
	return health.Publisher != nil && *health.Publisher, nil
}

func awaitReleaseOnePublisher(t *testing.T, p *dispatchProcess, name string) {
	t.Helper()
	testwait.Until(t, name+" to hold the outbox's publisher hold", func() (withOutput[string], bool) {
		holds, err := releaseOnePublishing(p)
		return readWith(fmt.Sprintf("outbox_publisher=%v err=%v", holds, err), p.Output), err == nil && holds
	})
}

func killReleaseOneProcess(t *testing.T, p *dispatchProcess) {
	t.Helper()
	if err := p.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the process: %v", err)
	}
	<-p.Exited
}

const releaseOneWriter = "release-one-writer"

func releaseOneModelEnv(t *testing.T) map[string]string {
	t.Helper()
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{
		Text: `{"definitions":[{"words":"store","meaning":"The table that keeps the drafts.","links":[]}]}`,
	}})
	return standInGroup(rewriteDefineModel, "anthropic", map[string]string{"DISPATCH_TEST_MODEL_URL": stand.URL})
}

func releaseOneEnv(base map[string]string, more ...map[string]string) map[string]string {
	env := map[string]string{}
	for _, one := range append([]map[string]string{base}, more...) {
		for name, value := range one {
			env[name] = value
		}
	}
	return env
}

func releaseOneCall(t *testing.T, p *dispatchProcess, method, path string, body any, header http.Header) httpAnswer {
	t.Helper()
	text := ""
	switch value := body.(type) {
	case nil:
	case string:
		text = value
	default:
		text = jsonBody(t, value)
	}
	if text != "" && header.Get("Content-Type") == "" {
		header = header.Clone()
		header.Set("Content-Type", "application/json")
	}
	return p.send(t, method, path, text, header)
}

func releaseOneCallClosing(t *testing.T, p *dispatchProcess, method, path string, body any, header http.Header) (httpAnswer, bool) {
	t.Helper()
	request, err := http.NewRequest(method, p.url(path), strings.NewReader(jsonBody(t, body)))
	if err != nil {
		t.Fatalf("make the request %s %s: %v", method, path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	for name, values := range header {
		request.Header[name] = values
	}
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	read, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", method, path, err)
	}
	return httpAnswer{status: response.StatusCode, header: response.Header, body: read}, response.Close
}

func asReleaseOnePerson() http.Header { return asUser(dispatchTestLogin) }

func asReleaseOneKeyed(key string) http.Header {
	header := asUser(dispatchTestLogin)
	header.Set("Idempotency-Key", key)
	return header
}

func releaseOneSessionActor(session string) map[string]string {
	return map[string]string{"kind": "session", "id": session}
}

func releaseOneAs(path, session string) string {
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	return path + separator + "session=" + session
}

func requireReleaseOneStatus(t *testing.T, what string, answer httpAnswer, status int) httpAnswer {
	t.Helper()
	if answer.status != status {
		t.Fatalf("%s: %s, want %d", what, answer, status)
	}
	return answer
}

func releaseOneID(t *testing.T, what string, answer httpAnswer, status int) string {
	t.Helper()
	requireReleaseOneStatus(t, what, answer, status)
	var read struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil || read.ID == "" {
		t.Fatalf("%s: the answer names no id: %v: %s", what, err, answer)
	}
	return read.ID
}

func releaseOneDirectPost(t *testing.T, p *dispatchProcess, session, body, mode string, replyTo *string) string {
	t.Helper()
	input := map[string]any{"body": body, "delivery": mode}
	if replyTo != nil {
		input["reply_to"] = *replyTo
	}
	return releaseOneID(t, "alice's direct post to "+session,
		releaseOneCall(t, p, http.MethodPost, "/api/v2/agents/"+session+"/comments", input, asReleaseOneKeyed(uuid.NewString())), http.StatusCreated)
}

func releaseOneDirectMessage(t *testing.T, p *dispatchProcess, session, body, mode string, inReplyTo *string) string {
	t.Helper()
	input := map[string]any{"body": body, "delivery": mode}
	if inReplyTo != nil {
		input["in_reply_to"] = *inReplyTo
	}
	return releaseOneID(t, "alice's direct message to "+session,
		releaseOneCall(t, p, http.MethodPost, "/api/v1/agents/"+session+"/messages", input, asReleaseOneKeyed(uuid.NewString())), http.StatusCreated)
}

func releaseOneIssueMessage(t *testing.T, p *dispatchProcess, key, body, target string, inReplyTo *string) string {
	t.Helper()
	input := map[string]any{"body": body}
	if target != "" {
		input["target"], input["delivery"] = target, "steer"
	}
	if inReplyTo != nil {
		input["in_reply_to"] = *inReplyTo
	}
	return releaseOneID(t, "alice's message on "+key,
		releaseOneCall(t, p, http.MethodPost, "/api/v1/issues/"+key+"/messages", input, asReleaseOneKeyed(uuid.NewString())), http.StatusCreated)
}

func releaseOneMention(t *testing.T, p *dispatchProcess, key, body string, targets ...string) string {
	t.Helper()
	mentions := make([]map[string]string, 0, len(targets))
	for _, target := range targets {
		mentions = append(mentions, map[string]string{"target": target})
	}
	return releaseOneID(t, "alice's comment on "+key,
		releaseOneCall(t, p, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": body, "mentions": mentions}, asReleaseOnePerson()),
		http.StatusCreated)
}

func releaseOneBroadcast(t *testing.T, p *dispatchProcess, body string, sessions ...string) (string, map[string]string) {
	t.Helper()
	answer := requireReleaseOneStatus(t, "alice's broadcast", releaseOneCall(t, p, http.MethodPost, "/api/v2/broadcasts",
		map[string]any{"body": body, "delivery": "steer", "session_ids": sessions}, asReleaseOneKeyed(uuid.NewString())), http.StatusCreated)
	var read struct {
		ID         string `json:"id"`
		Recipients []struct {
			SessionID string `json:"session_id"`
			Message   struct {
				ID string `json:"id"`
			} `json:"message"`
		} `json:"recipients"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil {
		t.Fatalf("decode the broadcast's answer: %v: %s", err, answer)
	}
	copies := map[string]string{}
	for _, recipient := range read.Recipients {
		copies[recipient.SessionID] = recipient.Message.ID
	}
	if len(copies) != len(sessions) {
		t.Fatalf("the broadcast answered copies %v, want one for each of %v: %s", copies, sessions, answer)
	}
	return read.ID, copies
}

func releaseOneWriterAsk(t *testing.T, p *dispatchProcess, key, question string) string {
	t.Helper()
	return releaseOneID(t, "the writer's ask", releaseOneCall(t, p, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": question,
		"options": []map[string]string{
			{"label": "Keep them", "description": "A week."}, {"label": "Drop them", "description": "At once."},
		},
		"actor": releaseOneSessionActor(releaseOneWriter),
	}, agentBearer()), http.StatusCreated)
}

func releaseOneRewrite(t *testing.T, p *dispatchProcess, ask string) {
	t.Helper()
	answer := releaseOneCall(t, p, http.MethodPost, "/api/v2/asks/"+ask+"/rewrites", nil, asReleaseOnePerson())
	if answer.status < 200 || answer.status > 299 {
		t.Fatalf("alice's Rewrite of %s: %s, want a 2xx", ask, answer)
	}
}

func releaseOneDefine(t *testing.T, p *dispatchProcess, ask string) string {
	t.Helper()
	answer := releaseOneCall(t, p, http.MethodPost, "/api/v2/definitions", map[string]any{"ask_id": ask, "words": []string{"store"}}, asReleaseOnePerson())
	if answer.status < 200 || answer.status > 299 {
		t.Fatalf("alice's Define of %s: %s, want a 2xx", ask, answer)
	}
	var read struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil || read.ID == "" {
		t.Fatalf("alice's Define of %s names no definition: %v: %s", ask, err, answer)
	}
	return read.ID
}

func releaseOneSessionAnswer(session, body string, attempt int) map[string]any {
	return map[string]any{"actor": releaseOneSessionActor(session), "attempt": attempt, "body": body}
}

// releaseOneErrorLines is each ERROR line of p's log that names one of ids, or any where there are
// none, and each line of a failed delivery sweep, in the forms of p's build.
func releaseOneErrorLines(p *dispatchProcess, ids ...string) []dispatchlog.Line {
	sweepFailed := logLine("dispatch: delivery sweep failed")
	return slices.DeleteFunc(p.serverLines(), func(line dispatchlog.Line) bool {
		named := len(ids) == 0 || slices.ContainsFunc(ids, func(id string) bool { return strings.Contains(line.Raw, id) })
		return !sweepFailed.holds(line) && (line.Level != "ERROR" || !named)
	})
}

func TestTheErrorLinesOfARollAreFoundInTheFormsOfTheirBuild(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	for _, form := range serverLogForms {
		p := &dispatchProcess{Process: &cmdtest.Process{Output: &cmdtest.LockedBuffer{}}, earlierBuild: !form.current}
		sweep := form.line(t, at, slog.LevelWarn, "dispatch: delivery sweep failed")
		failed := form.line(t, at, slog.LevelError, "dispatch: relay a comment", slog.String("comment_id", "c1"))
		other := form.line(t, at, slog.LevelError, "dispatch: relay a comment", slog.String("comment_id", "c2"))
		for _, line := range []string{form.info(t, "dispatch: listening"), sweep, failed, other} {
			if _, err := p.Output.Write([]byte(line)); err != nil {
				t.Fatal(err)
			}
		}
		for _, row := range []struct {
			ids  []string
			want string
		}{
			{nil, sweep + failed + other},
			{[]string{"c1"}, sweep + failed},
		} {
			if got := rawLines(releaseOneErrorLines(p, row.ids...)) + "\n"; got != row.want {
				t.Errorf("%s: the error lines naming %v are\n%swant\n%s", form.name, row.ids, got, row.want)
			}
		}
	}
}
