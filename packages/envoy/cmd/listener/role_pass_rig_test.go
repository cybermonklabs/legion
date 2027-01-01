package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	passSender = "ses_pass_sender"
	passOther  = "ses_pass_other"
	passHolder = "ses_pass_holder"
	passRole   = "legion-infra-infra-9-reviewer"
)

type passRig struct {
	*privateRig
	pass       *rolePass
	service    *natsgo.Conn
	token      string
	logsRead   int
	sends      *clocktest.Fake
	deliveries *dispatchstore.Store
}

func newPassRig(t *testing.T, options ...bus.ConnectOption) *passRig {
	t.Helper()
	return newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{connect: options})
}

func newPassRigOf(t *testing.T, slots int) *passRig {
	t.Helper()
	return newPassRigWith(t, slots, privateRigOptions{})
}

func newPassRigWith(t *testing.T, slots int, options privateRigOptions) *passRig {
	t.Helper()
	rig := &passRig{privateRig: newPrivateRigWith(t, options)}
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	rig.deliveries = rig.admitRoutineForwards(t)
	rig.token = rig.namedToken(passSender, "INFRA")
	rig.deps.delivery.logger = rig.harness.config.logger
	rig.pass = newRolePass(rig.deps, newRolePassGauge(rig.met), newListenerRequests(rig.met), rig.harness.config.logger)
	rig.pass.slots = make(chan struct{}, slots)
	if err := rig.pass.subscribe(); err != nil {
		t.Fatalf("subscribe to the hand-overs: %v", err)
	}
	t.Cleanup(func() {
		rig.pass.drain()
		rig.pass.await(testwait.Context(t))
	})
	rig.service = testnats.Connect(t, rig.url, natsgo.CustomInboxPrefix(natsgrant.RoleServiceInbox))
	t.Cleanup(rig.service.Close)
	return rig
}

func (r *privateRig) admitRoutineForwards(t *testing.T) *dispatchstore.Store {
	t.Helper()
	enableRoleFixtureAtomicPublishing(t, r.harness.client)
	database := migratedDispatchDatabase(t)
	gate := dispatchstore.NewControllerDeliveryGate(database.Pool)
	if err := gate.Initialize(testwait.Context(t), nil); err != nil {
		t.Fatalf("initialize the role delivery gate: %v", err)
	}
	serveKeptControllerDelivery(t, r.harness.client, gate)
	r.deps.delivery.controllerDeliveryGate = true
	return database
}

func (r *passRig) advanceDeliveryEpoch(t *testing.T, session string) {
	t.Helper()
	if _, err := r.deliveries.Pool.Exec(testwait.Context(t), `
		insert into public.controller_delivery_epochs as epochs (session_id, epoch) values ($1, 2)
		on conflict (session_id) do update set epoch = epochs.epoch + 1
	`, session); err != nil {
		t.Fatalf("advance the controller delivery epoch of %s: %v", session, err)
	}
}

func (r *passRig) publishCopy(ctx context.Context, session, subject string, item contracts.Envelope, msgID string) error {
	if item.ControllerDelivery != contracts.ControllerDeliveryRoutine || !bus.RequiresControllerDeliveryClass(subject, item) {
		return r.harness.client.PublishStoredAs(ctx, subject, item, msgID)
	}
	_, err := r.harness.client.PublishAutomaticEnvelope(ctx, session, subject, item, msgID, bus.Keep{})
	return err
}

func passSession(sessionID string, projects ...string) native.VerifiedDelegatedCaller {
	return native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: sessionID, Session: sessionID,
		Scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: slices.Sorted(slices.Values(projects)), OnBehalfOf: "person:outside@example.com"}}
}

const passDispatchSends = "envoy.roles.v1.send.dispatch.example-dispatch"

func passDispatch() native.VerifiedDelegatedCaller {
	return native.VerifiedDelegatedCaller{Kind: native.RoleCallerDispatch, Identity: "example-dispatch",
		Scope: native.CanonicalScope{Scope: native.RoleScopeAll, OnBehalfOf: native.RoleServiceOnBehalfOf(native.RoleCallerDispatch, "example-dispatch")}}
}

func passDaemon(project string) native.VerifiedDelegatedCaller {
	return native.VerifiedDelegatedCaller{Kind: native.RoleCallerDaemon, Identity: "example-daemon",
		Scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{project}, OnBehalfOf: native.RoleServiceOnBehalfOf(native.RoleCallerDaemon, "example-daemon")}}
}

func passEnvelope(role, source, sourceSession, key, message string) contracts.Envelope {
	return contracts.Envelope{
		EventID: id.New(), Source: source, SourceEventID: id.New(), SourceSession: sourceSession, Topic: contracts.RoleTopicPrefix + role,
		DedupeKey: key, IssuedAt: contracts.NowMillis(), PayloadSummary: message, TraceID: id.New(),
	}
}

func passOf(t *testing.T, caller native.VerifiedDelegatedCaller, item contracts.Envelope) native.RolePassRequest {
	t.Helper()
	return native.RolePassRequest{PublicationID: item.DedupeKey, Envelope: marshalListenerEnvelope(t, item),
		DeliveryMode: native.RoleDeliveryOrdinary, Caller: caller}
}

type passedAs struct {
	status       int
	retryAfterMS uint64
	body         string
	taken        listenerwire.PublishResponse
	refusal      listenerwire.RoleRefusal
}

func readPassed(status int, retryAfterMS uint64, body []byte) (passedAs, error) {
	read := passedAs{status: status, retryAfterMS: retryAfterMS, body: strings.TrimSpace(string(body))}
	var into any = &read.refusal
	if status < http.StatusMultipleChoices {
		into = &read.taken
	}
	if err := json.Unmarshal(body, into); err != nil {
		return read, fmt.Errorf("decode the answer %d %s: %w", status, body, err)
	}
	return read, nil
}

func (r *passRig) ask(ctx context.Context, request []byte) (passedAs, error) {
	reply, err := r.service.RequestWithContext(ctx, native.RolePassSubject, request)
	if err != nil {
		return passedAs{}, err
	}
	return readPassAnswer(reply)
}

func readPassAnswer(reply *natsgo.Msg) (passedAs, error) {
	answer, err := native.DecodeRolePassAnswer(reply.Data)
	if err != nil {
		return passedAs{}, fmt.Errorf("decode the pass answer %s: %w", reply.Data, err)
	}
	return readPassed(answer.Status, answer.RetryAfterMS, answer.Body)
}

func (r *passRig) askRaw(t *testing.T, request []byte) passedAs {
	t.Helper()
	answer, err := r.ask(testwait.Context(t), request)
	if err != nil {
		t.Fatalf("hand over %s: %v", request, err)
	}
	return answer
}

func encodedPass(t *testing.T, request native.RolePassRequest) []byte {
	t.Helper()
	data, err := native.EncodeRolePassRequest(request)
	if err != nil {
		t.Fatalf("encode the hand-over of %s by %+v: %v", request.Envelope, request.Caller, err)
	}
	return data
}

func (r *passRig) send(t *testing.T, request native.RolePassRequest) passedAs {
	t.Helper()
	return r.askRaw(t, encodedPass(t, request))
}

type passedResult struct {
	answer passedAs
	err    error
}

func (r *passRig) start(t *testing.T, request native.RolePassRequest) <-chan passedResult {
	t.Helper()
	data, ctx := encodedPass(t, request), testwait.Context(t)
	answered := make(chan passedResult, 1)
	go func() {
		answer, err := r.ask(ctx, data)
		answered <- passedResult{answer, err}
	}()
	return answered
}

func receivePassed(t *testing.T, what string, answered <-chan passedResult) passedAs {
	t.Helper()
	result := testwait.Receive(t, what, answered)
	if result.err != nil {
		t.Fatalf("%s: %v", what, result.err)
	}
	return result.answer
}

func readRouted(t *testing.T, recorder *httptest.ResponseRecorder) passedAs {
	t.Helper()
	seconds, _ := strconv.ParseUint(recorder.Header().Get("Retry-After"), 10, 32)
	answer, err := readPassed(recorder.Code, seconds*1000, recorder.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func routedBody(t *testing.T, item contracts.Envelope, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"topic": item.Topic, "message": item.PayloadSummary}
	if item.Source != "" {
		body["source"] = item.Source
	}
	if item.SourceSession != "" {
		body["source_session"] = item.SourceSession
	}
	if item.Payload != "" {
		body["payload"] = item.Payload
	}
	if item.ControllerDelivery != "" {
		body["controller_delivery"] = item.ControllerDelivery
	}
	if key, minted := strings.CutPrefix(item.DedupeKey, bus.PublishDedupePrefix); minted {
		body["idempotency_key"] = key
	} else {
		body["dedupe_key"] = item.DedupeKey
	}
	return messageJSON(t, body, fields)
}

func (r *passRig) route(t *testing.T, token string, item contracts.Envelope, fields map[string]any) passedAs {
	t.Helper()
	return readRouted(t, r.call(t, http.MethodPost, token, publishRoute, routedBody(t, item, fields)))
}

func (r *passRig) routeAsDispatch(t *testing.T, item contracts.Envelope) passedAs {
	t.Helper()
	post, ok := bus.ParseDispatchPostEventID(item.SourceEventID)
	if !ok {
		t.Fatalf("%q names no post of Dispatch's", item.SourceEventID)
	}
	request := readingKeyTaken(postJSON(publishRoute, routedBody(t, item, map[string]any{"dispatch_post": post})))
	recorder := httptest.NewRecorder()
	r.mux.ServeHTTP(recorder, request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal)))
	return readRouted(t, recorder)
}

func (a passedAs) require(t *testing.T, what string, status int) passedAs {
	t.Helper()
	if a.status != status {
		t.Fatalf("%s answered %d %s, want %d", what, a.status, a.body, status)
	}
	return a
}

func (a passedAs) requireCode(t *testing.T, what, code string) {
	t.Helper()
	if a.require(t, what, http.StatusServiceUnavailable); a.refusal.Code != code || !listenerwire.IsCode(code) {
		t.Fatalf("%s answered %d %s, want the code %s, which listenerwire knows", what, a.status, a.body, code)
	}
}

func (a passedAs) requireOwnRepeat(t *testing.T, what, eventID string) {
	t.Helper()
	if a.status >= http.StatusMultipleChoices || a.taken.EventID != eventID || a.taken.Source == "" {
		t.Fatalf("%s answered %d %s, want the caller's own copy, event %s", what, a.status, a.body, eventID)
	}
}

func (a passedAs) requireKeyTaken(t *testing.T, what, words string) {
	t.Helper()
	if a.status >= http.StatusMultipleChoices || !a.taken.Duplicate || a.taken.Source != "" || strings.Contains(a.body, words) {
		t.Fatalf("%s answered %d %s, want a duplicate that names no source and quotes nothing of the other sender's", what, a.status, a.body)
	}
}

func (r *passRig) claimed(t *testing.T, sessionID, role, project string) {
	t.Helper()
	token := r.namedToken(sessionID, project)
	requireStatus(t, r.subscribe(t, token, sessionID), http.StatusOK, "the registration of "+sessionID)
	requireStatus(t, r.claimAs(t, token, sessionID, role), http.StatusOK, sessionID+"'s claim of "+role)
}

func (r *passRig) stored(t *testing.T, subject string) []bus.StoredMessage {
	t.Helper()
	stored, err := readStored(testwait.Context(t), r.harness.client, subject)
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	return stored
}

func (r *passRig) copies(t *testing.T, subject string) []contracts.Envelope {
	t.Helper()
	stored := r.stored(t, subject)
	items := make([]contracts.Envelope, len(stored))
	for i, message := range stored {
		if err := json.Unmarshal(message.Data, &items[i]); err != nil {
			t.Fatalf("decode the copy at %d: %v", message.Sequence, err)
		}
	}
	return items
}

func (r *passRig) keptCopies(t *testing.T, role string) []contracts.Envelope {
	t.Helper()
	return r.copies(t, bus.KeptRoleSubject(role))
}

func (r *passRig) forwards(t *testing.T, holder string) []contracts.Envelope {
	t.Helper()
	return r.copies(t, contracts.LegacyAgentSubject(holder))
}

func (r *passRig) requireKeptWakes(t *testing.T, role string, count int) {
	t.Helper()
	for i := range count {
		message, err := r.wakes.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("%d of %d kept sends reported a wake of %s: %v", i, count, role, err)
		}
		if report := wakeReportIn(t, message); report.Kind != wakeKindRole || report.Role != role || !report.Kept {
			t.Fatalf("a kept send reported the wake %+v, want %s's, kept", report, role)
		}
	}
}

func (r *passRig) one(t *testing.T, subject string) contracts.Envelope {
	t.Helper()
	items := r.copies(t, subject)
	if len(items) != 1 {
		t.Fatalf("the stream holds %d copies on %s, want 1: %+v", len(items), subject, items)
	}
	return items[0]
}

func (r *passRig) holdForwards(t *testing.T, matches func(contracts.Envelope) bool) (held <-chan struct{}, release func()) {
	t.Helper()
	waiting, gate := make(chan struct{}), make(chan struct{})
	var heldOnce, releaseOnce sync.Once
	delivery := *r.deps.delivery
	forward, publish := delivery.forwardRole, delivery.publishAutomaticEnvelope
	hold := func(item contracts.Envelope) {
		if matches(item) {
			heldOnce.Do(func() { close(waiting) })
			<-gate
		}
	}
	delivery.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		hold(item)
		return forward(ctx, subject, item, msgID, timeout, keep)
	}
	delivery.publishAutomatic = func(ctx context.Context, session, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		hold(item)
		return publish(ctx, session, subject, item, msgID, keep)
	}
	r.deps.delivery = &delivery
	release = func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	return waiting, release
}

func (r *passRig) legionAnswers(t *testing.T, project, issue, role, roleToken, agent string) {
	t.Helper()
	if _, err := r.agents.Put(testwait.Context(t), legionagents.Entry{
		SessionID: agent, LegionProject: project, Issue: issue, Role: role, RoleToken: roleToken,
		Title: "Legion " + role + " · " + issue, Harness: "omp", StartedAt: "2026-10-26T03:00:00Z",
	}); err != nil {
		t.Fatalf("record the stopped agent %s: %v", agent, err)
	}
	if _, err := r.agents.PutProject(testwait.Context(t), project, legionagents.Project{
		Answering: true, UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("state that project %s answers: %v", project, err)
	}
	r.deps.handoff = &legionHandoff{client: r.deps.client, registry: r.deps.registry, sessions: r.deps.sessions, agents: r.deps.legionAgents, logger: r.harness.config.logger}
	delivery := *r.deps.delivery
	delivery.handoff = r.deps.handoff
	r.deps.delivery = &delivery
}

func passLines(t *testing.T, logged string, want map[string]any) []map[string]any {
	t.Helper()
	var found []map[string]any
	for line := range strings.Lines(logged) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		stated := maps.Clone(want)
		maps.DeleteFunc(stated, func(key string, value any) bool { return record[key] == value })
		if len(stated) == 0 {
			found = append(found, record)
		}
	}
	return found
}

var errPassAckLost = fmt.Errorf("%w: the connection closed", bus.ErrUnacknowledged)

func (r *passRig) loseAKeepsAck(t *testing.T) {
	t.Helper()
	var lost atomic.Bool
	delivery := *r.deps.delivery
	keep := delivery.keepPublish
	delivery.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, kept bus.Keep) (bus.StoredAck, error) {
		ack, err := keep(ctx, subject, item, msgID, kept)
		if err != nil || lost.Swap(true) {
			return ack, err
		}
		return bus.StoredAck{}, errPassAckLost
	}
	r.deps.delivery = &delivery
}

func (r *passRig) loseAForwardsAck(t *testing.T) (stored <-chan struct{}, release func()) {
	t.Helper()
	var lost atomic.Bool
	holds, gate := make(chan struct{}), make(chan struct{})
	delivery := *r.deps.delivery
	forward, publish := delivery.forwardRole, delivery.publishAutomaticEnvelope
	lose := func() (bus.StoredAck, error) {
		close(holds)
		<-gate
		return bus.StoredAck{}, errPassAckLost
	}
	delivery.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		wait, err := forward(ctx, subject, item, msgID, timeout, keep)
		if err != nil || lost.Swap(true) {
			return wait, err
		}
		return func() (bus.StoredAck, error) {
			if ack, err := wait(); err != nil {
				return ack, err
			}
			return lose()
		}, nil
	}
	delivery.publishAutomatic = func(ctx context.Context, session, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		ack, err := publish(ctx, session, subject, item, msgID, keep)
		if err != nil || lost.Swap(true) {
			return ack, err
		}
		return lose()
	}
	r.deps.delivery = &delivery
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	return holds, release
}

func (r *passRig) keepAnswers(answer func() (bus.StoredAck, error)) {
	delivery := *r.deps.delivery
	delivery.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
		return answer()
	}
	r.deps.delivery = &delivery
}

func (r *passRig) released(t *testing.T, sessionID, role string) {
	t.Helper()
	if _, err := r.deps.registry.Remove(testwait.Context(t), sessionID, []string{contracts.RoleTopicPrefix + role}, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
		t.Fatalf("release %s's claim of %s: %v", sessionID, role, err)
	}
	if holder, err := r.deps.registry.RoleHolder(role); err != nil || holder != "" {
		t.Fatalf("%s is still held by %q (%v)", role, holder, err)
	}
}

func (r *passRig) holderReads(t *testing.T) (everything func()) {
	t.Helper()
	startSessionStandIn(t, r.url, passHolder, answerDone)
	return func() {
		t.Helper()
		sent := r.stored(t, contracts.LegacyAgentSubject(passHolder))
		awaitAcked(t, r.deps.consumers.consumers, passHolder, sent[len(sent)-1].Sequence)
	}
}

func (r *passRig) forgetsItsForwards(t *testing.T) {
	t.Helper()
	delivery := *r.deps.delivery
	delivery.dedupeCache, delivery.attemptCache = dedupe.New[bus.MsgKey](time.Minute), dedupe.New[bus.MsgKey](time.Minute)
	t.Cleanup(delivery.dedupeCache.Stop)
	t.Cleanup(delivery.attemptCache.Stop)
	r.deps.delivery = &delivery
}

func (r *passRig) requireMaybeStored(t *testing.T, what string, request native.RolePassRequest, answer passedAs, outcome requestOutcome, counted sendOutcome) {
	t.Helper()
	if answer.status != http.StatusServiceUnavailable || answer.refusal.Code != listenerwire.CodeMaybeStored || answer.retryAfterMS == 0 {
		t.Fatalf("%s answered %d %s, again after %d ms; want 503 %s with a time to wait", what, answer.status, answer.body, answer.retryAfterMS, listenerwire.CodeMaybeStored)
	}
	logged := r.harness.logs.String()[r.logsRead:]
	want := map[string]any{"msg": "listener publish", "publication_id": request.PublicationID, "outcome": string(outcome), "status": float64(http.StatusServiceUnavailable)}
	if len(passLines(t, logged, want)) != 1 {
		t.Fatalf("%s is not logged once as %v:\n%s", what, want, logged)
	}
	sent := map[string]any{"msg": "listener publish role send", "dedupe_key": request.PublicationID}
	if lines := passLines(t, logged, sent); len(lines) != 1 || lines[0]["reason"] != string(counted) {
		t.Fatalf("%s is counted in %v, want one line with the reason %s", what, lines, counted)
	}
}
