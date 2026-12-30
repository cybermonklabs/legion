package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type listenerAnswer struct {
	name      string
	status    int
	body      string
	refusal   bool
	elsewhere bool
	delivered bool
	cut       bool
	hangUp    bool
}

var (
	refusedUnclaimed = listenerAnswer{name: "404 unclaimed", status: http.StatusNotFound, body: listenerNoHolder, refusal: true}
	refusedLapsed    = listenerAnswer{name: "404 holder_lapsed, its holder unresponsive", status: http.StatusNotFound, refusal: true,
		body: `{"error":"role lapsed; claim retained","reason":"holder_lapsed","holder":"ses_silent","holder_state":"unresponsive","claim_revision":1,"last_seen":1796059546352,"claim_released":false}`}
	refusedGone = listenerAnswer{name: "404 holder_lapsed, its holder gone", status: http.StatusNotFound, refusal: true,
		body: `{"error":"role lapsed; claim retained","reason":"holder_lapsed","holder":"ses_deleted","holder_state":"gone","claim_revision":4,"last_seen":1796059546540,"claim_released":false}`}
	refusedStopped = listenerAnswer{name: "404 session_stopped", status: http.StatusNotFound, refusal: true,
		body: `{"error":"the session of the role's holder stopped","reason":"session_stopped"}`}
	refusedLost = listenerAnswer{name: "409 lost", status: http.StatusConflict, refusal: true,
		body: `{"error":"the record of this send ended","reason":"lost"}`}
	refusedStoppedConflict = listenerAnswer{name: "409 session_stopped", status: http.StatusConflict, refusal: true,
		body: `{"error":"the session is stopped","reason":"session_stopped"}`}
	refusedNoJSON404  = listenerAnswer{name: "404 whose body is no JSON", status: http.StatusNotFound, body: "404 page not found\n", refusal: true}
	refusedNoJSON403  = listenerAnswer{name: "403 whose body is no JSON", status: http.StatusForbidden, body: "Forbidden\n", refusal: true}
	refusedBare400    = listenerAnswer{name: "400 without a reason", status: http.StatusBadRequest, body: `{}`, refusal: true}
	refusedBare413    = listenerAnswer{name: "413 whose body is no JSON", status: http.StatusRequestEntityTooLarge, body: "<html>413 Request Entity Too Large</html>", refusal: true}
	refusedCut404     = listenerAnswer{name: "404 whose body is cut off", status: http.StatusNotFound, body: listenerNoHolder, cut: true, refusal: true}
	refusedCapability = listenerAnswer{name: "403 capability", status: http.StatusForbidden, refusal: true,
		body: `{"error":"session ses_holder (holder) does not advertise steer","reason":"capability","holder":"ses_holder"}`}
	refusedDenied = listenerAnswer{name: "403 publish denied", status: http.StatusForbidden, refusal: true,
		body: `{"error":"envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to \"notifications.agent.ses_denied\": nats: permissions violation"}`}
	refusedMessage  = listenerAnswer{name: "400 a field it requires", status: http.StatusBadRequest, body: listenerFieldRequired, refusal: true}
	refusedTooLarge = listenerAnswer{name: "413 past the max payload", status: http.StatusRequestEntityTooLarge, body: listenerTooLarge, refusal: true}
	answeredBusDown = listenerAnswer{name: "503", status: http.StatusServiceUnavailable, body: listenerBusDown}
	answeredMaybe   = listenerAnswer{name: "503 maybe_stored", status: http.StatusServiceUnavailable,
		body: `{"code":"maybe_stored","error":"envoy: an earlier attempt of this message is still being stored: nats: duplicate message id is in process"}`}
	answeredClaimUnread = listenerAnswer{name: "500 claim unreadable", status: http.StatusInternalServerError,
		body: `{"error":"envoy: the claim record of role legion-legion-legion-1-architect is unreadable: malformed role claim: it names no holder"}`}
	answeredWrongHost = listenerAnswer{name: "421 host", status: http.StatusMisdirectedRequest,
		body: `{"error":"request Host \"192.0.2.1:19023\" is not a host this listener serves"}`}
	answeredUnauthorized = listenerAnswer{name: "401", status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`}
	answeredUnsent       = listenerAnswer{name: "504 delivery_failed", status: http.StatusGatewayTimeout,
		body: `{"error":"event e-1 was not stored for its holder ses_live within 4s (delivery_failed)","reason":"delivery_failed","event_id":"e-1","holder":"ses_live","attempts":40}`}
	answeredUnconfirmed = listenerAnswer{name: "504 receipt_timeout", status: http.StatusGatewayTimeout, body: listenerReceiptTimeout}
	answeredUnread      = listenerAnswer{name: "502 whose body is cut off", status: http.StatusBadGateway, body: `{"error":"the bus`, cut: true}
	answeredNot         = listenerAnswer{name: "no answer", hangUp: true}
	answeredUnreadTake  = listenerAnswer{name: "a take whose answer is lost", hangUp: true, delivered: true}
	answeredTaken       = listenerAnswer{name: "200", status: http.StatusOK, body: `{}`}
	answeredElsewhere   = takenBy("ses_other")
)

func takenBy(session string) listenerAnswer {
	return listenerAnswer{name: "200 for " + session, status: http.StatusOK, body: fmt.Sprintf(`{"holder":%q}`, session), elsewhere: true}
}

func (a listenerAnswer) write(w http.ResponseWriter) {
	switch {
	case a.hangUp:
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	case a.cut:
		w.Header().Set("Content-Length", strconv.Itoa(len(a.body)+64))
		w.WriteHeader(a.status)
		_, _ = io.WriteString(w, a.body)
		w.(http.Flusher).Flush()
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	default:
		w.WriteHeader(a.status)
		_, _ = io.WriteString(w, a.body)
	}
}

type roleService struct {
	listener *listenerStandIn
	script   *listenerAnswer
	live     bool
	other    string
	outcome  map[string]listenerAnswer
	taken    []string
	before   func(listenerwire.PublishRequest) (listenerAnswer, bool)
}

func (l *listenerStandIn) answersAsRoleService(first listenerAnswer) *roleService {
	service := &roleService{listener: l, script: &first, outcome: map[string]listenerAnswer{}}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.serve = func(w http.ResponseWriter, request listenerwire.PublishRequest) {
		service.serve(request).write(w)
	}
	return service
}

func (s *roleService) serve(request listenerwire.PublishRequest) listenerAnswer {
	key := request.DedupeKey
	scripted, ok := listenerAnswer{}, false
	if s.before != nil {
		scripted, ok = s.before(request)
	}
	if !ok && s.script != nil {
		scripted, ok = *s.script, true
	}
	if ok {
		switch {
		case scripted.refusal:
			recorded := scripted
			recorded.cut = false
			s.outcome[key] = recorded
		case scripted.elsewhere:
			s.outcome[key] = scripted
		case scripted.delivered:
			s.outcome[key] = s.targetAnswer(request)
			s.taken = append(s.taken, key)
		}
		return scripted
	}
	if recorded, ok := s.outcome[key]; ok {
		return recorded
	}
	answer := refusedUnclaimed
	switch {
	case s.other != "":
		answer = takenBy(s.other)
	case s.live:
		answer = s.targetAnswer(request)
		s.taken = append(s.taken, key)
	}
	s.outcome[key] = answer
	return answer
}

func (s *roleService) targetAnswer(request listenerwire.PublishRequest) listenerAnswer {
	answer := answeredTaken
	if holder := s.listener.holders[strings.TrimPrefix(request.Topic, notify.RoleTopicPrefix)]; holder != "" {
		answer.body = fmt.Sprintf(`{"holder":%q}`, holder)
	}
	return answer
}

func (s *roleService) forwardFailed(key string) {
	s.listener.mu.Lock()
	defer s.listener.mu.Unlock()
	delete(s.outcome, key)
}

func (s *roleService) answer(next listenerAnswer) {
	s.listener.mu.Lock()
	defer s.listener.mu.Unlock()
	s.script = &next
}

func (s *roleService) holderTakes() {
	s.listener.mu.Lock()
	defer s.listener.mu.Unlock()
	s.script, s.live, s.other = nil, true, ""
}

func (s *roleService) otherHolds(role, session string) {
	s.listener.holds(role, session)
	s.listener.mu.Lock()
	defer s.listener.mu.Unlock()
	s.script, s.live, s.other = nil, false, session
}

func (s *roleService) takenKeys() []string {
	s.listener.mu.Lock()
	defer s.listener.mu.Unlock()
	return slices.Clone(s.taken)
}

func (s *roleService) intercept(before func(listenerwire.PublishRequest) (listenerAnswer, bool)) {
	s.listener.mu.Lock()
	defer s.listener.mu.Unlock()
	s.before = before
}

func (s *roleService) read(read func()) {
	s.listener.mu.Lock()
	defer s.listener.mu.Unlock()
	read()
}

type refusalRow struct {
	name        string
	kind        record.OutboxKind
	queue       func(t *testing.T, listener *listenerStandIn) (*outbox, int64, string)
	ends        []listenerAnswer
	heldMessage bool
}

var refusalRows = []refusalRow{
	{name: "a hook prompt", kind: record.OutboxKindHookPrompt, queue: queueHookPrompt},
	{name: "a phase-ended message", kind: record.OutboxKindPhaseEnded, queue: queuePhaseEnded},
	{name: "the review round cap's prompt", kind: record.OutboxKindCapPrompt, queue: queueCapPrompt},
	{name: "an architect's notice", kind: record.OutboxKindNotice, queue: queueWorkingArchitectsNotice, ends: []listenerAnswer{refusedCapability, refusedDenied}},
	{name: "the notice of a closed child's failed check", kind: record.OutboxKindNotice, queue: queueClosedChildNotice, ends: []listenerAnswer{refusedCapability, refusedDenied}},
	{name: "a controller's notice", kind: record.OutboxKindControllerNotice, queue: queueControllerNotice},
	{name: "a role message", kind: record.OutboxKindRoleMessage, queue: queueRoleMessage, ends: []listenerAnswer{refusedUnclaimed, refusedGone, refusedCapability, refusedDenied}},
	{name: "a role message a project's pause still owes its role", kind: record.OutboxKindRoleMessage, queue: queuePauseHeldRoleMessage, ends: []listenerAnswer{refusedCapability, refusedDenied}},
	{name: "a merge-conflict notice", kind: record.OutboxKindRoleMessage, queue: queueConflictNotice, heldMessage: true},
	{name: "an update round's ask", kind: record.OutboxKindUpdateAsk, queue: queueUpdateAsk, ends: []listenerAnswer{refusedUnclaimed, refusedGone}},
	{name: "the ask of the project release this process runs", kind: record.OutboxKindUpdateAsk, queue: queueReleaseAsk},
}

func queueConflictNotice(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	return queueConflictNoticeOn(t, listener.publisher)
}

func retriedIntoAFreshSession(t *testing.T, runner *outbox, machine *supervise.Machine) {
	t.Helper()
	failed := machine.Claim()
	runner.supervisor.deps.Runtime.(*fake.Runtime).ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: the session table holds no such session",
		failed.Token, runtime.ErrSessionFileMissing)})
	if err := machine.Handle(context.Background(), supervise.RequestAskedRetry{Claim: failed.Token, By: supervise.AskedByOperator}); err != nil {
		t.Fatalf("the operator's retry of the %s: %v", failed.Role, err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if launching := machine.Claim(); launching.State != supervise.StateLaunching || launching.Generation != 2 || launching.Session != "" {
		t.Fatalf("after the retry the %s is %s at launch %d recording session %q, want launch 2 launching a fresh session",
			failed.Role, launching.State, launching.Generation, launching.Session)
	}
}

func queueWorkingArchitectsNotice(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	runner, id, topic := queueNotice(t, listener, supervise.StateWorking, "ses_live")
	listener.holds(strings.TrimPrefix(topic, notify.RoleTopicPrefix), "ses_live")
	return runner, id, topic
}

func queueClosedChildNotice(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	r := newClosedReholdRig(t)
	r.offer(t)
	r.runner.notices = listener.publisher
	topic := architectTopic(t, closedReholdRoot)
	listener.holds(strings.TrimPrefix(topic, notify.RoleTopicPrefix), "ses_live")
	return r.runner, r.noticeRowID(t), topic
}

func queueReleaseAsk(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	runner, sup, pool := hookRunner(t, listener.publisher)
	const release = 7
	runner.release = releasedMark(t)
	runner.release.recorded(releaseAskHook{id: release, bound: time.Now().Add(time.Hour), reached: func(claim.Token) {}})
	tester := mustClaimToken(t, "LEGION-208", claim.RoleTester)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: tester, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleTester, State: supervise.StateQueued}); err != nil {
		t.Fatalf("create the tester's claim: %v", err)
	}
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.UpdateAsk{Role: claim.RoleTester, Claim: tester,
		Round: projectReleaseRound(release), Pod: askedPod, Text: askedText}, time.Now().Add(-time.Minute)))
	return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(tester)
}

func runRowAt(t *testing.T, runner *outbox, id int64, after time.Duration) {
	t.Helper()
	at := runner.now().Add(after)
	runner.now = func() time.Time { return at }
	queued, ok := outboxRowOf(t, runner.pool, id)
	if !ok {
		t.Fatalf("UNKNOWN: row %d is no longer in the outbox, so there is nothing to run", id)
	}
	if err := runner.runRow(context.Background(), queued); err != nil {
		t.Fatalf("run row %d: %v", id, err)
	}
}

func restarted(runner *outbox) *outbox {
	return &outbox{log: runner.log, pool: runner.pool, records: runner.records, dispatch: runner.dispatch, notices: runner.notices,
		supervisor: runner.supervisor, trees: runner.trees, project: runner.project, dispatchProject: runner.dispatchProject,
		now: runner.now, owedDelivered: runner.owedDelivered, corePoint: runner.corePoint, coreNow: runner.coreNow}
}

func launchSession(t *testing.T, runner *outbox, role string) string {
	t.Helper()
	launch, err := runner.heldClaim(context.Background(), nil, claim.Token(role))
	if err != nil || launch.Session == "" {
		t.Fatalf("UNKNOWN: read the session of %s's launch: %q (%v)", role, launch.Session, err)
	}
	return string(launch.Session)
}

func targetTakes(t *testing.T, listener *listenerStandIn, service *roleService, runner *outbox, row refusalRow, topic string) {
	t.Helper()
	if row.heldMessage {
		role := strings.TrimPrefix(topic, notify.RoleTopicPrefix)
		listener.holds(role, launchSession(t, runner, role))
	}
	service.holderTakes()
}

func wantHeldDeliveryFinished(t *testing.T, service *roleService, runner *outbox, row refusalRow, topic, key string) {
	t.Helper()
	if !row.heldMessage {
		return
	}
	role := strings.TrimPrefix(topic, notify.RoleTopicPrefix)
	launch, err := runner.heldClaim(t.Context(), nil, claim.Token(role))
	if err != nil {
		t.Fatal(err)
	}
	var holder string
	service.read(func() {
		var answer struct {
			Holder string `json:"holder"`
		}
		if err := json.Unmarshal([]byte(service.outcome[key].body), &answer); err != nil {
			t.Fatal(err)
		}
		holder = answer.Holder
	})
	if holder == "" || holder != string(launch.Session) {
		t.Fatalf("the held send under %s reached %q, want its target %q", key, holder, launch.Session)
	}
	if remaining := outboxRowsOfKind(t, runner.pool, launch.Issue, row.kind); remaining != 0 {
		t.Fatalf("after target delivery %d matching %s rows remain for %s, want no original or successor send", remaining, row.kind, launch.Issue)
	}
}

func stoppedLaunch(t *testing.T, runner *outbox, role string) *supervise.Machine {
	t.Helper()
	token := claim.Token(role)
	machine, ok := runner.supervisor.Machine(token)
	if !ok {
		t.Fatalf("UNKNOWN: no machine for %s", token)
	}
	if err := machine.Handle(context.Background(), supervise.RequestStop{Claim: token, By: supervise.AskedByOperator}); err != nil {
		t.Fatalf("the operator's stop of %s: %v", token, err)
	}
	if err := decisionsEnded(t, machine); err != nil {
		t.Fatal(err)
	}
	if got := machine.Claim(); got.State != supervise.StateQueued {
		t.Fatalf("after the operator's stop %s is %s, want queued", token, got.State)
	}
	return machine
}

func relaunchedOn(t *testing.T, runner *outbox, role, session string) {
	t.Helper()
	machine := stoppedLaunch(t, runner, role)
	retriedIntoAFreshSession(t, runner, machine)
	registeredLaunchOn(t, runner, machine, session)
}

func registeredLaunchOn(t *testing.T, runner *outbox, machine *supervise.Machine, session string) {
	t.Helper()
	launch := machine.Claim()
	token, generation := launch.Token, launch.Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: session, SessionFile: t.TempDir() + "/resumed.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: session},
	} {
		if err := machine.Handle(context.Background(), ev); err != nil {
			t.Fatalf("bring up %s's launch %d on %s: handle %T: %v", token, generation, session, ev, err)
		}
	}
	if err := decisionsEnded(t, machine); err != nil {
		t.Fatal(err)
	}
	if got := launchSession(t, runner, string(token)); got != session {
		t.Fatalf("UNKNOWN: %s's launch %d records session %s, want %s", token, generation, got, session)
	}
}

func publishedKeys(listener *listenerStandIn) []string {
	var keys []string
	for _, published := range listener.publishes() {
		keys = append(keys, published.DedupeKey)
	}
	return keys
}

type incompleteSavedPublicationCase struct {
	name, field, sentinel string
	missing               bool
	value                 string
}

var incompleteSavedPublicationCases = []incompleteSavedPublicationCase{
	{name: "missing dedupe_key", field: "dedupe_key", sentinel: "pin-key-absent", missing: true},
	{name: "empty dedupe_key", field: "dedupe_key", sentinel: "pin-key-empty"},
	{name: "missing message", field: "message", sentinel: "pin-msg-absent", missing: true},
	{name: "empty message", field: "message", sentinel: "pin-msg-empty"},
	{name: "absent payload", field: "payload", missing: true},
	{name: "empty payload", field: "payload"},
	{name: "invalid JSON payload", field: "payload", sentinel: "pin-json-bad", value: "pin-json-bad{"},
}

func claimIncompleteSavedPublication(t *testing.T, runner *outbox, id int64, first record.FirstPublish,
	gap incompleteSavedPublicationCase, callerHasPin bool,
) (record.OutboxRow, []byte) {
	t.Helper()
	var row record.OutboxRow
	if !callerHasPin {
		row = claimedRow(t, runner, id)
	}
	fields := map[string]string{"dedupe_key": first.DedupeKey, "message": first.Message, "payload": first.Payload}
	if gap.missing {
		delete(fields, gap.field)
	} else {
		fields[gap.field] = gap.value
	}
	saved, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.pool.Exec(t.Context(), `update outbox set first_publish = $2::jsonb where id = $1`, id, string(saved)); err != nil {
		t.Fatal(err)
	}
	if callerHasPin {
		row = claimedRow(t, runner, id)
	}
	if (row.FirstPublish != nil) != callerHasPin {
		t.Fatalf("row %d has a loaded saved publication: %t, want %t", id, row.FirstPublish != nil, callerHasPin)
	}
	return row, saved
}

func wantIncompleteSavedPublicationHeld(t *testing.T, runner *outbox, row record.OutboxRow, saved []byte,
	gap incompleteSavedPublicationCase, publishedBefore int,
) {
	t.Helper()
	var samePin, sameRow bool
	var lastError string
	var published, retained int
	if err := runner.pool.QueryRow(t.Context(), `select first_publish = $2::jsonb,
		kind = $3 and issue = $4 and payload = $5::jsonb and created_at = $6 and refusals = $7,
		last_error, (select count(*) from processed_events where source = 'outbox-notice-published'),
		(select count(*) from published_controller_notices) from outbox where id = $1`,
		row.ID, string(saved), string(row.Kind), row.Issue, string(row.Payload), row.CreatedAt, row.Refusals).
		Scan(&samePin, &sameRow, &lastError, &published, &retained); err != nil {
		t.Fatalf("read the incomplete saved publication's retained physical row %d: %v", row.ID, err)
	}
	if !samePin || !sameRow {
		t.Errorf("row %d kept its exact saved publication: %t, and its identity, payload and refusal count: %t; want both unchanged",
			row.ID, samePin, sameRow)
	}
	if !strings.Contains(lastError, fmt.Sprintf("row %d", row.ID)) || !strings.Contains(lastError, gap.field) {
		t.Errorf("row %d's durable last_error is %q; want its physical row and bad saved field %s", row.ID, lastError, gap.field)
	}
	if gap.sentinel != "" && strings.Contains(lastError, gap.sentinel) {
		t.Errorf("row %d's durable last_error disclosed its saved payload sentinel: %q", row.ID, lastError)
	}
	if published != publishedBefore || retained != 0 {
		t.Errorf("the incomplete saved publication left %d architect published-key marks and %d retained controller notices; want %d and 0",
			published, retained, publishedBefore)
	}
}

func requireSameJSONB(t testing.TB, pool rowReader, got, want []byte) {
	t.Helper()
	var same bool
	if err := pool.QueryRow(context.Background(), `select $1::jsonb = $2::jsonb`, string(got), string(want)).Scan(&same); err != nil || !same {
		t.Fatalf("JSON payload %s, want complete semantic payload %s (%v)", got, want, err)
	}
}

func refusalsOf(t *testing.T, pool *store.Pool, id int64) int {
	t.Helper()
	var refusals int
	if err := pool.QueryRow(context.Background(), `select refusals from outbox where id = $1`, id).Scan(&refusals); err != nil {
		t.Fatalf("read the refusals of outbox row %d: %v", id, err)
	}
	return refusals
}

// When the listener refuses a publish, and the row's executor holds the row for a later attempt,
// that attempt goes out under a key no earlier attempt of the row sent: the row's key, then :r and
// the count of its refusals (record.AfterRefusals). So once a session that takes the message holds
// the role, the row is delivered, though the listener's role service answers a key it refused with
// the same refusal for 72 hours, and this listener answers so. A 400, 403, 404, 409 or 413 whose
// body the daemon read is a refusal whatever that body or its reason: a reason the daemon does not
// know (session_stopped, lost) and a body that is no JSON are retried as a plain failure, under a
// new key. A row its executor finishes on the refusal still finishes there with no further send:
// the key changes no executor's decision, and the message the listener refuses for itself, a 400 or
// a 413, ends every row. The first attempt goes out under the row's key with no count, and after
// the refusal an answer that is no refusal (a 503) moves the key no further. The count is the
// store's: a daemon that stops after a refusal is counted sends the next attempt under a new key,
// and one that stops before sends the refused key once more, meets the recorded refusal though a
// holder now holds the role, counts it, and then goes on under a new key. A 404 whose body the
// daemon could not read is an outcome it did not read: the next attempt sends the same key, reads
// the recorded 404 in full, and the attempt after it goes out under a new key.
//
// A send for a launch's session (deliverHeld's senders) goes out only while the listener names no
// other session the role's holder, at its first attempt and after a refusal alike: while an earlier
// launch's session holds it, across several backoff periods and across a stop of the daemon, or
// another session holds it after a refusal, nothing is sent, and once the launch's own session
// does, the send goes out under the key its count names and reaches it once. Where the holder
// changes between that read and the publish, and the listener stores the send for another session,
// the take is counted once and the row waits, sending nothing, while that session holds the role,
// across a stop of the daemon too: the role service answers the same key with that delivery again.
// Once the launch's session holds the role, the send goes out under the counted key and reaches it
// once. The wait is on the target alone, so where the claim's next launch resumes the taking
// session's id, that launch is the target and gets the send.
//
// The control is each other retry a row makes: after a 503, a 503 maybe_stored, a 500, a 421, a
// 401, a 504 delivery_failed for a holder that did not store the forward, a 502 whose body is cut
// off and no answer at all, the next attempt sends the key the first attempt sent, and its target
// takes the send once; and so does the run of a row whose settlement did not commit after the
// listener took its message, and a publish and a kept role message's publish the outbox's own gate
// held back, which no listener refused.
func TestEachSendAfterARefusalTakesANewKey(t *testing.T) {
	t.Parallel()
	for _, row := range refusalRows {
		for _, refusal := range []listenerAnswer{refusedUnclaimed, refusedLapsed, refusedGone, refusedStopped, refusedStoppedConflict, refusedLost,
			refusedNoJSON404, refusedNoJSON403, refusedCapability, refusedDenied, refusedMessage, refusedTooLarge} {
			t.Run(row.name+", "+refusal.name, func(t *testing.T) {
				t.Parallel()
				listener := newListenerStandIn(t, 0, "")
				service := listener.answersAsRoleService(refusal)
				runner, id, topic := row.queue(t, listener)
				first := publishKey(t, runner.pool, id)
				runRowAt(t, runner, id, 0)
				_, held := outboxRowOf(t, runner.pool, id)
				ends := refusal == refusedMessage || refusal == refusedTooLarge || slices.Contains(row.ends, refusal)
				if keys := publishedKeys(listener); len(keys) != 1 || keys[0] != first || held == ends {
					t.Fatalf("after the refusal: publishes under %v and the row held: %t; want one publish under %s, and the row held: %t", keys, held, first, !ends)
				}
				if ends {
					return
				}
				service.answer(answeredBusDown)
				runRowAt(t, runner, id, 5*time.Minute)
				targetTakes(t, listener, service, runner, row, topic)
				runRowAt(t, runner, id, 5*time.Minute)
				second := record.AfterRefusals(first, 1)
				if keys := publishedKeys(listener); !slices.Equal(keys, []string{first, second, second}) {
					t.Fatalf("publishes under %v; want %s, then %s after the refusal, and %s again after the 503", keys, first, second, second)
				}
				if _, kept := outboxRowOf(t, runner.pool, id); kept || !slices.Equal(service.takenKeys(), []string{second}) {
					t.Fatalf("the row is kept: %t, and the holder took %v; want the row finished and the message taken once, under %s", kept, service.takenKeys(), second)
				}
				wantHeldDeliveryFinished(t, service, runner, row, topic, second)
			})
		}
	}
	for _, stop := range []struct {
		name    string
		counted bool
	}{{"a daemon stopped after the refusal was counted", true}, {"a daemon stopped before the refusal was counted", false}} {
		t.Run(stop.name, func(t *testing.T) {
			t.Parallel()
			listener := newListenerStandIn(t, 0, "")
			service := listener.answersAsRoleService(refusedUnclaimed)
			runner, id, _ := queueWorkingArchitectsNotice(t, listener)
			first := publishKey(t, runner.pool, id)
			var count func()
			if !stop.counted {
				count = refuseWrites(t, runner.pool, "outbox", "new.refusals <> old.refusals")
			}
			runRowAt(t, runner, id, 0)
			want := []string{first}
			next := restarted(runner)
			service.holderTakes()
			if !stop.counted {
				if refusals := refusalsOf(t, runner.pool, id); refusals != 0 {
					t.Fatalf("UNKNOWN: the row counts %d refusals while the store refuses the count, so the stop tests nothing", refusals)
				}
				count()
				runRowAt(t, next, id, 5*time.Minute)
				want = append(want, first)
			}
			runRowAt(t, next, id, 5*time.Minute)
			want = append(want, record.AfterRefusals(first, 1))
			if keys := publishedKeys(listener); !slices.Equal(keys, want) {
				t.Fatalf("publishes under %v; want %v", keys, want)
			}
			if _, kept := outboxRowOf(t, runner.pool, id); kept {
				t.Fatalf("the row is still in the outbox after a holder took its message")
			}
		})
	}
	for _, row := range refusalRows {
		failures := []listenerAnswer{answeredBusDown, answeredMaybe, answeredClaimUnread, answeredWrongHost, answeredUnauthorized, answeredUnsent, answeredUnread, answeredNot}
		for _, failure := range failures {
			t.Run("control: "+row.name+", "+failure.name, func(t *testing.T) {
				t.Parallel()
				listener := newListenerStandIn(t, 0, "")
				service := listener.answersAsRoleService(failure)
				runner, id, topic := row.queue(t, listener)
				first := publishKey(t, runner.pool, id)
				runRowAt(t, runner, id, 0)
				targetTakes(t, listener, service, runner, row, topic)
				runRowAt(t, runner, id, 5*time.Minute)
				if keys := publishedKeys(listener); !slices.Equal(keys, []string{first, first}) {
					t.Fatalf("publishes under %v; want both attempts under %s", keys, first)
				}
				if _, kept := outboxRowOf(t, runner.pool, id); kept || !slices.Equal(service.takenKeys(), []string{first}) {
					t.Fatalf("the row is kept: %t, and the holder took %v; want the row finished and the message taken once, under %s", kept, service.takenKeys(), first)
				}
				wantHeldDeliveryFinished(t, service, runner, row, topic, first)
			})
		}
	}
	for _, row := range refusalRows {
		if !row.heldMessage {
			continue
		}
		for _, stop := range []bool{false, true} {
			name := row.name + ", an earlier launch's session holding the role"
			if stop {
				name += " across a stop of the daemon"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				listener := newListenerStandIn(t, 0, "")
				service := listener.answersAsRoleService(answeredTaken)
				runner, id, topic := row.queue(t, listener)
				role := strings.TrimPrefix(topic, notify.RoleTopicPrefix)
				service.otherHolds(role, "ses_earlier")
				first := publishKey(t, runner.pool, id)
				for attempt := range 3 {
					if stop && attempt == 1 {
						runner = restarted(runner)
					}
					runRowAt(t, runner, id, 5*time.Minute)
				}
				if keys := publishedKeys(listener); len(keys) != 0 {
					t.Fatalf("publishes under %v while the listener names ses_earlier, an earlier launch's session, the holder; want none", keys)
				}
				targetTakes(t, listener, service, runner, row, topic)
				runRowAt(t, runner, id, 5*time.Minute)
				if keys := publishedKeys(listener); !slices.Equal(keys, []string{first}) {
					t.Fatalf("publishes under %v; want one publish under %s once the launch's session holds the role", keys, first)
				}
				if _, kept := outboxRowOf(t, runner.pool, id); kept || !slices.Equal(service.takenKeys(), []string{first}) {
					t.Fatalf("the row is kept: %t, and the target took %v; want the row finished and the message taken once, under %s", kept, service.takenKeys(), first)
				}
				wantHeldDeliveryFinished(t, service, runner, row, topic, first)
			})
		}
		t.Run(row.name+", refused and then another session holding the role", func(t *testing.T) {
			t.Parallel()
			listener := newListenerStandIn(t, 0, "")
			service := listener.answersAsRoleService(refusedUnclaimed)
			runner, id, topic := row.queue(t, listener)
			role := strings.TrimPrefix(topic, notify.RoleTopicPrefix)
			first := publishKey(t, runner.pool, id)
			runRowAt(t, runner, id, 0)
			service.otherHolds(role, "ses_other")
			for range 3 {
				runRowAt(t, runner, id, 5*time.Minute)
			}
			if keys := publishedKeys(listener); !slices.Equal(keys, []string{first}) || refusalsOf(t, runner.pool, id) != 1 {
				t.Fatalf("publishes under %v and %d refusals counted while ses_other holds the role; want the one refused publish, counted once",
					keys, refusalsOf(t, runner.pool, id))
			}
			targetTakes(t, listener, service, runner, row, topic)
			runRowAt(t, runner, id, 5*time.Minute)
			second := record.AfterRefusals(first, 1)
			if keys := publishedKeys(listener); !slices.Equal(keys, []string{first, second}) {
				t.Fatalf("publishes under %v; want %s, which the listener refused, then %s once the launch's session holds the role", keys, first, second)
			}
			if _, kept := outboxRowOf(t, runner.pool, id); kept || !slices.Equal(service.takenKeys(), []string{second}) {
				t.Fatalf("the row is kept: %t, and the target took %v; want the row finished and the message taken once, under %s", kept, service.takenKeys(), second)
			}
			wantHeldDeliveryFinished(t, service, runner, row, topic, second)
		})
		for _, then := range []string{"", " before the daemon stops", " whose own id the next launch resumes",
			" before a stopped launch with a known target", " before a fresh launch stops without registering"} {
			t.Run(row.name+", taken by another session"+then, func(t *testing.T) {
				t.Parallel()
				listener := newListenerStandIn(t, 0, "")
				service := listener.answersAsRoleService(answeredElsewhere)
				runner, id, topic := row.queue(t, listener)
				role := strings.TrimPrefix(topic, notify.RoleTopicPrefix)
				target := launchSession(t, runner, role)
				listener.holds(role, target)
				first := publishKey(t, runner.pool, id)
				runRowAt(t, runner, id, 0)
				service.otherHolds(role, "ses_other")
				if then == " before the daemon stops" {
					runner = restarted(runner)
				}
				for range 3 {
					runRowAt(t, runner, id, 5*time.Minute)
				}
				if keys := publishedKeys(listener); !slices.Equal(keys, []string{first}) || refusalsOf(t, runner.pool, id) != 1 {
					t.Fatalf("publishes under %v and %d refusals counted while ses_other holds the role; want the one publish ses_other took, counted once",
						keys, refusalsOf(t, runner.pool, id))
				}
				switch then {
				case " whose own id the next launch resumes":
					relaunchedOn(t, runner, role, "ses_other")
				case " before a stopped launch with a known target", " before a fresh launch stops without registering":
					machine := stoppedLaunch(t, runner, role)
					if got := machine.Claim(); got.Generation == 0 || got.Session != target {
						t.Fatalf("the stopped launch is generation %d with session %q, want a launched claim recording %q",
							got.Generation, got.Session, target)
					}
					waitWithoutPublishing := func(when string) {
						runner = restarted(runner)
						for range 3 {
							runRowAt(t, runner, id, 5*time.Minute)
							_, kept := outboxRowOf(t, runner.pool, id)
							counted := 0
							if kept {
								counted = refusalsOf(t, runner.pool, id)
							}
							if keys := publishedKeys(listener); !slices.Equal(keys, []string{first}) || !kept || counted != 1 {
								t.Fatalf("%s: publishes under %v, row retained: %t, counted takes: %d; want only %s, the row retained, and the first take counted once",
									when, keys, kept, counted, first)
							}
						}
					}
					if then == " before a fresh launch stops without registering" {
						retriedIntoAFreshSession(t, runner, machine)
						generation := machine.Claim().Generation
						stoppedLaunch(t, runner, role)
						if got := machine.Claim(); got.Generation != generation || got.Session != "" {
							t.Fatalf("the fresh launch stopped at generation %d with session %q, want generation %d with no target session",
								got.Generation, got.Session, generation)
						}
						waitWithoutPublishing("while the queued fresh launch has no target session")
						if err := machine.Handle(context.Background(), supervise.RequestAskedRetry{Claim: claim.Token(role), By: supervise.AskedByOperator}); err != nil {
							t.Fatalf("retry the launch stopped before registration: %v", err)
						}
						if err := decisionsEnded(t, machine); err != nil {
							t.Fatal(err)
						}
						if got := machine.Claim(); got.State != supervise.StateLaunching || got.Generation <= generation || got.Session != "" {
							t.Fatalf("the replacement is %s at generation %d with session %q, want a fresh launch after generation %d",
								got.State, got.Generation, got.Session, generation)
						}
						waitWithoutPublishing("while the replacement launch is still registering")
						registeredLaunchOn(t, runner, machine, "ses_replacement")
					}
					waitWithoutPublishing("while ses_other holds the role instead of the recorded target")
				}
				if then == " before a stopped launch with a known target" {
					held, err := runner.heldClaim(t.Context(), nil, claim.Token(role))
					if err != nil || held.State != supervise.StateQueued || string(held.Session) != target {
						t.Fatalf("before target delivery the stopped launch is %+v (%v), want queued with its retained target %s", held, err, target)
					}
				}
				targetTakes(t, listener, service, runner, row, topic)
				runRowAt(t, runner, id, 5*time.Minute)
				second := record.AfterRefusals(first, 1)
				if keys := publishedKeys(listener); !slices.Equal(keys, []string{first, second}) {
					t.Fatalf("publishes under %v; want %s, which ses_other took, then %s once the launch's session holds the role", keys, first, second)
				}
				if _, kept := outboxRowOf(t, runner.pool, id); kept || !slices.Equal(service.takenKeys(), []string{second}) {
					t.Fatalf("the row is kept: %t, and the target took %v; want the row finished and the message taken once, under %s", kept, service.takenKeys(), second)
				}
				wantHeldDeliveryFinished(t, service, runner, row, topic, second)
			})
		}
		t.Run(row.name+", registration fails between claim snapshots", func(t *testing.T) {
			t.Parallel()
			listener := newListenerStandIn(t, 0, "")
			service := listener.answersAsRoleService(answeredTaken)
			runner, id, topic := row.queue(t, listener)
			role := strings.TrimPrefix(topic, notify.RoleTopicPrefix)
			machine := stoppedLaunch(t, runner, role)
			retriedIntoAFreshSession(t, runner, machine)
			clock := runner.supervisor.deps.Clock.(*hourClock)
			limit := runner.supervisor.deps.Limits.LaunchFailures
			expireRegistration := func() {
				t.Helper()
				watch, watching := machine.RegistrationWatch()
				if !watching {
					t.Fatal("the fresh launch has no registration deadline")
				}
				var due time.Time
				clock.mu.Lock()
				for _, timer := range clock.timers {
					if !timer.stopped && !timer.due.After(watch.Deadline) && timer.due.After(due) {
						due = timer.due
					}
				}
				clock.mu.Unlock()
				if due.IsZero() {
					t.Fatal("the registration watch has no armed clock timer")
				}
				clock.passTheHold(due)
				if err := decisionsEnded(t, machine); err != nil {
					t.Fatal(err)
				}
			}
			for failures := machine.Claim().Budgets.LaunchFailures; failures < limit-1; failures++ {
				expireRegistration()
			}
			initial := machine.Claim()
			if initial.State != supervise.StateLaunching || initial.Generation == 0 || initial.Session != "" ||
				initial.Budgets.LaunchFailures != limit-1 {
				t.Fatalf("before delivery the fresh launch is %+v, want launching without a session and one allowed failure remaining", initial)
			}
			service.otherHolds(role, "ses_earlier")
			runRowAt(t, runner, id, 5*time.Minute)
			if keys := publishedKeys(listener); len(keys) != 0 || refusalsOf(t, runner.pool, id) != 0 {
				t.Fatalf("the registering launch published %v and counted %d refusals/takes, want the row retained without a publish or count",
					keys, refusalsOf(t, runner.pool, id))
			}
			for _, statement := range []string{
				`create table ended_held_send (refusals integer not null)`,
				`create function keep_ended_held_send() returns trigger language plpgsql as $$
					begin insert into ended_held_send values (old.refusals); return old; end $$`,
				fmt.Sprintf(`create trigger keep_ended_held_send before delete on outbox for each row when (old.id = %d)
					execute function keep_ended_held_send()`, id),
			} {
				if _, err := runner.pool.Exec(t.Context(), statement); err != nil {
					t.Fatal(err)
				}
			}
			betweenReads := false
			runner.supervisor.deps.DeliveryWaits = func(held supervise.Claim, _ bool, source string) error {
				if source != outboxHoldSource(id) || held.Token != initial.Token {
					return nil
				}
				if betweenReads || held.State != supervise.StateLaunching || held.Session != "" {
					t.Fatalf("between-read callback got %+v after already firing: %t", held, betweenReads)
				}
				betweenReads = true
				expireRegistration()
				if final := machine.Claim(); final.State != supervise.StateFailed || final.Session != "" ||
					final.Generation != initial.Generation || final.FailureCause != supervise.CauseNeverRegistered ||
					final.Budgets.LaunchFailures != limit {
					t.Fatalf("after the final registration deadline the launch is %+v, want failed without a target session and its launch budget spent", final)
				}
				return nil
			}
			runRowAt(t, runner, id, 5*time.Minute)
			if !betweenReads {
				t.Fatal("delivery did not reach the callback between its claim snapshots")
			}
			if keys := publishedKeys(listener); len(keys) != 0 || len(service.takenKeys()) != 0 {
				t.Fatalf("the final failed launch published %v and delivered %v; want no HTTP publication or take", keys, service.takenKeys())
			}
			if remaining := outboxRowsOfKind(t, runner.pool, initial.Issue, row.kind); remaining != 0 {
				t.Fatalf("the final failed launch left %d matching %s rows, want the send ended undelivered with no successor", remaining, row.kind)
			}
			var ended, counted int
			if err := runner.pool.QueryRow(t.Context(), `select count(*), coalesce(sum(refusals), 0) from ended_held_send`).
				Scan(&ended, &counted); err != nil || ended != 1 || counted != 0 {
				t.Fatalf("terminal settlement ended %d rows with %d refusals/takes (%v), want one undelivered row and no count", ended, counted, err)
			}
		})
	}
	t.Run("an architect's notice, a 404 whose body is cut off", func(t *testing.T) {
		t.Parallel()
		listener := newListenerStandIn(t, 0, "")
		service := listener.answersAsRoleService(refusedCut404)
		runner, id, _ := queueWorkingArchitectsNotice(t, listener)
		first := publishKey(t, runner.pool, id)
		runRowAt(t, runner, id, 0)
		service.holderTakes()
		runRowAt(t, runner, id, 5*time.Minute)
		if keys := publishedKeys(listener); !slices.Equal(keys, []string{first, first}) {
			t.Fatalf("publishes under %v; want %s, then %s again, since the daemon read no body of the first 404", keys, first, first)
		}
		runRowAt(t, runner, id, 5*time.Minute)
		second := record.AfterRefusals(first, 1)
		if keys := publishedKeys(listener); !slices.Equal(keys, []string{first, first, second}) {
			t.Fatalf("publishes under %v; want %s, again under %s, whose 404 it then read in full, and %s after that refusal", keys, first, first, second)
		}
		if _, kept := outboxRowOf(t, runner.pool, id); kept || !slices.Equal(service.takenKeys(), []string{second}) {
			t.Fatalf("the row is kept: %t, and the holder took %v; want the row finished and the message taken once, under %s", kept, service.takenKeys(), second)
		}
	})
	for _, complete := range []bool{false, true} {
		t.Run("an oversized 404, complete body "+strconv.FormatBool(complete), func(t *testing.T) {
			t.Parallel()
			listener := newListenerStandIn(t, 0, "")
			requests := 0
			listener.serve = func(w http.ResponseWriter, _ listenerwire.PublishRequest) {
				requests++
				if requests != 1 {
					if !complete && requests == 2 {
						refusedUnclaimed.write(w)
					} else {
						answeredTaken.write(w)
					}
					return
				}
				length := 8192
				if complete {
					length = 5000
				}
				w.Header().Set("Content-Length", strconv.Itoa(length))
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, strings.Repeat("x", 5000))
				w.(http.Flusher).Flush()
				if !complete {
					connection, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = connection.Close()
				}
			}
			runner, id, _ := queueWorkingArchitectsNotice(t, listener)
			base := publishKey(t, runner.pool, id)
			first := claimedRow(t, runner, id)
			result := runner.execute(t.Context(), first)
			runner.settle(t.Context(), first, result)
			if result == nil || errors.Is(result, notify.ErrPublishRefused) != complete {
				t.Fatalf("complete body %t: publish answered %v, want a refusal only after the complete body", complete, result)
			}
			var count int
			var saved []byte
			if err := runner.pool.QueryRow(t.Context(), `select refusals, first_publish from outbox where id = $1`, id).Scan(&count, &saved); err != nil {
				t.Fatal(err)
			}
			wantCount := 0
			if complete {
				wantCount = 1
			}
			if count != wantCount || (saved == nil) != complete {
				t.Fatalf("complete body %t: count %d, saved publication %s; want count %d and a saved publication only for an unknown outcome",
					complete, count, saved, wantCount)
			}
			if !complete {
				var pin record.FirstPublish
				if err := json.Unmarshal(saved, &pin); err != nil {
					t.Fatal(err)
				}
				sent := listener.publishAt(t, 0)
				if pin.DedupeKey != base || pin.Message != sent.Message || sent.Payload == nil || pin.Payload != *sent.Payload {
					t.Fatalf("saved publication %+v differs from the uncertain HTTP publication %+v", pin, sent)
				}
			}
			runner = restarted(runner)
			runRowAt(t, runner, id, 5*time.Minute)
			want := []string{base, record.AfterRefusals(base, 1)}
			if !complete {
				if count := refusalsOf(t, runner.pool, id); count != 1 {
					t.Fatalf("the fully read retry counts %d refusals, want 1", count)
				}
				runRowAt(t, runner, id, 5*time.Minute)
				want = []string{base, base, record.AfterRefusals(base, 1)}
			}
			if keys := publishedKeys(listener); !slices.Equal(keys, want) {
				t.Fatalf("complete body %t: HTTP keys %v, want %v", complete, keys, want)
			}
			if _, kept := outboxRowOf(t, runner.pool, id); kept {
				t.Fatal("accepted notice remains queued")
			}
		})
	}
	t.Run("control: a role message whose settlement did not commit", func(t *testing.T) {
		t.Parallel()
		listener := newListenerStandIn(t, 0, "")
		listener.answersAsRoleService(answeredTaken).holderTakes()
		runner, id, _ := queueRoleMessage(t, listener)
		first := publishKey(t, runner.pool, id)
		failed := false
		runner.failFinish = func(record.OutboxRow) error {
			if failed {
				return nil
			}
			failed = true
			return fmt.Errorf("the store did not commit the finish")
		}
		runRowAt(t, runner, id, 0)
		runRowAt(t, runner, id, outboxLease+time.Second)
		if keys := publishedKeys(listener); !slices.Equal(keys, []string{first, first}) {
			t.Fatalf("publishes under %v; want the run after the lost settlement under %s again", keys, first)
		}
	})
	t.Run("control: a publish and a kept publish the outbox's own gate held back", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		st := openClaimsStore(t, pool)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		onTheClaimsStore(sup, st, true)
		records := record.NewStore()
		putOutboxIssue(t, pool, records, runningRoot("LEGION-209", phase.Implementing))
		token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
		c := putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester,
			Session: "ses-shared"})
		other := mustClaimToken(t, "LEGION-210", claim.RoleTester)
		if holders, err := st.HoldSessions(ctx, "legion", other, supervise.RecordedHolds(c.Session, c.SessionFile)); err != nil || len(holders) != 1 || holders[0] != other {
			t.Fatalf("UNKNOWN: hold the session for another claim: %v %v", holders, err)
		}
		loadOverMachine(t, sup, token)
		enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-209", record.RoleMessage{Role: string(token), Body: "message"}, time.Now()))
		id := noticeRowID(t, pool)
		gated, unsupervised := notify.RoleTopicPrefix+string(token), notify.RoleTopicPrefix+"legion-legion-legion-209-critic"
		listener := newListenerStandIn(t, 0, "")
		listener.answersAsRoleService(refusedUnclaimed)
		runner := &outbox{supervisor: sup, project: "legion", pool: pool, records: records, log: quietLogger(), notices: listener.publisher, now: time.Now}
		row := claimedRow(t, runner, id)
		_, err := runner.publishTo(ctx, row, gated, "message", "message")
		if attempts := len(listener.publishes()); !errors.Is(err, notify.ErrNoHolder) || errors.Is(err, notify.ErrPublishRefused) || attempts != 0 || refusalsOf(t, pool, id) != 0 {
			t.Fatalf("the gated publish answered %v after %d publishes, and the row counts %d refusals; want the gate's no holder, no publish and no refusal",
				err, attempts, refusalsOf(t, pool, id))
		}
		enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-209", record.CapPrompt{Role: claim.RoleTester, Claim: token, Body: "prompt"}, time.Now()))
		var keptID int64
		if err := pool.QueryRow(ctx, `select id from outbox where kind = $1`, string((record.CapPrompt{}).OutboxKind())).Scan(&keptID); err != nil {
			t.Fatalf("read the cap prompt's row: %v", err)
		}
		kept := claimedRow(t, runner, keptID)
		_, err = runner.publishKept(ctx, kept, gated, "prompt", "prompt")
		if attempts := len(listener.publishes()); !errors.Is(err, notify.ErrNoHolder) || errors.Is(err, notify.ErrPublishRefused) || attempts != 0 || refusalsOf(t, pool, keptID) != 0 {
			t.Fatalf("the gated kept publish answered %v after %d publishes, and its row counts %d refusals; want the gate's no holder, no publish and no refusal",
				err, attempts, refusalsOf(t, pool, keptID))
		}
		_, err = runner.publishTo(ctx, row, unsupervised, "message", "message")
		if attempts := len(listener.publishes()); !errors.Is(err, notify.ErrPublishRefused) || attempts != 1 || refusalsOf(t, pool, id) != 1 {
			t.Fatalf("the publish the listener refused answered %v after %d publishes, and the row counts %d refusals; want the listener's refusal counted once",
				err, attempts, refusalsOf(t, pool, id))
		}
	})
}

// A notice copy queued again after the listener did not complete the forward of an attempt goes
// out first under that attempt's key, the count of the refusals the attempt had met included, as
// it is queued from an older listener's 504 receipt_timeout, which answers the attempt itself (a
// listener of today answers delivery_failed there, and no copy is queued), and from an earlier
// listener's report of a failed forward alike: a session that took the forward drops the copy. A
// refusal of the copy counts on from there, so its next attempt goes out under the next count, and
// a report of that attempt's failed forward finds the row and queues the next copy under that key.
// Where the report comes before the notice's own answer, which then never comes, the notice is sent
// again under that key while its copy waits behind it (earlierNoticeFor): the notice meets a
// refusal there, which the listener records, and is delivered under the next count once a holder
// holds the role. The copy then sends the key it starts at once, meets the refusal recorded under
// it, and goes out under the next count, which the holder already took, so the holder takes the
// message once. A notice whose first attempt the holder took, its answer lost before the daemon
// read it, goes out again under that same key, which the role service answers delivered, so the
// holder takes the message once. The re-hold reads the copy's row, created_at and count from the
// key of the attempt it is handed alone, so a re-hold handed a key that names no outbox row answers
// an error naming that key and writes nothing: no copy and no mark. The control is a copy whose
// count starts at 0: its first attempt goes out under the notice's first key, which the listener
// refused, and it is refused again while a holder holds the role.
func TestARecopiedNoticeStartsAtItsAttemptsKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	refusedOnce := func(t *testing.T) (*listenerStandIn, *roleService, *outbox, int64, string) {
		t.Helper()
		listener := newListenerStandIn(t, 0, "")
		service := listener.answersAsRoleService(refusedUnclaimed)
		runner, id, _ := queueWorkingArchitectsNotice(t, listener)
		first := publishKey(t, runner.pool, id)
		runRowAt(t, runner, id, 0)
		return listener, service, runner, id, first
	}
	report := func(t *testing.T, runner *outbox, published listenerwire.PublishRequest) error {
		return runner.rehold(ctx, laneReport{"evt-" + published.DedupeKey, "delivery_failed", published.Topic, published.Message,
			json.RawMessage(*published.Payload), published.DedupeKey, "ses_live"}.envelope(t))
	}
	copyOf := func(t *testing.T, runner *outbox, id int64) int64 {
		t.Helper()
		if _, kept := outboxRowOf(t, runner.pool, id); kept {
			t.Fatalf("UNKNOWN: row %d is still queued after its forward failed, want it finished and its copy queued", id)
		}
		return noticeRowID(t, runner.pool)
	}
	legacyCopy := func(t *testing.T) (*listenerStandIn, *roleService, *outbox, int64, int64, string) {
		t.Helper()
		listener := newListenerStandIn(t, 0, "")
		service := listener.answersAsRoleService(answeredTaken)
		service.holderTakes()
		runner, source, topic := queueWorkingArchitectsNotice(t, listener)
		if _, err := runner.pool.Exec(ctx, `update outbox set created_at = $2 where id = $1`,
			source, time.UnixMicro(1797665400123455).UTC()); err != nil {
			t.Fatal(err)
		}
		original := claimedRow(t, runner, source)
		decoded, err := record.DecodeOutboxPayload(original)
		if err != nil {
			t.Fatal(err)
		}
		notice := decoded.(record.Notice)
		key := record.OutboxKey(source)
		if _, err := listener.publisher.Publish(ctx, topic, noticeSummary(notice.Kind, original.Issue), notice, key); err != nil {
			t.Fatalf("publish the older release's id-only attempt: %v", err)
		}
		if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
			return runner.records.FinishOutbox(ctx, tx, source, original.LeaseToken)
		}); err != nil {
			t.Fatal(err)
		}
		if err := report(t, runner, listener.publishAt(t, 0)); err != nil {
			t.Fatalf("decode and re-hold the legacy HTTP attempt's exception: %v", err)
		}
		copied := copyOf(t, runner, source)
		var at time.Time
		var count int
		var first []byte
		var resendOf int64
		var marked bool
		if err := runner.pool.QueryRow(ctx, `select created_at, refusals, first_publish, (payload->>'resend_of')::bigint,
			exists (select 1 from processed_events where source = $2 and event_id = $3)
			from outbox where id = $1`, copied, record.LegacyNoticeCopySource, strconv.FormatInt(copied, 10)).
			Scan(&at, &count, &first, &resendOf, &marked); err != nil {
			t.Fatal(err)
		}
		if copied == source || at.UnixMicro() <= 0 || count != 0 || first != nil || resendOf != source || !marked {
			t.Fatalf("legacy copy %d: created_at %s, refusals %d, saved publication %s, resend_of %d, own origin mark %t; want a new marked unpublished row copying %d",
				copied, at, count, first, resendOf, marked, source)
		}
		return listener, service, runner, source, copied, key
	}
	for _, path := range []string{"exception-report", "saved-id-only receipt_timeout"} {
		for _, pending := range []bool{false, true} {
			t.Run("an inherited "+path+" copy, source pending "+strconv.FormatBool(pending), func(t *testing.T) {
				t.Parallel()
				listener := newListenerStandIn(t, 0, "")
				service := listener.answersAsRoleService(answeredTaken)
				service.holderTakes()
				runner, source, topic := queueWorkingArchitectsNotice(t, listener)
				sourceAt := time.UnixMicro(1797665400123456).UTC()
				if _, err := runner.pool.Exec(ctx, `update outbox set created_at = $2 where id = $1`, source, sourceAt); err != nil {
					t.Fatal(err)
				}
				original := claimedRow(t, runner, source)
				decoded, err := record.DecodeOutboxPayload(original)
				if err != nil {
					t.Fatal(err)
				}
				notice := decoded.(record.Notice)
				legacy := fmt.Sprintf("legion-outbox:%d", source)
				payload, err := json.Marshal(notice)
				if err != nil {
					t.Fatal(err)
				}
				first := record.FirstPublish{DedupeKey: legacy, Message: noticeSummary(notice.Kind, original.Issue), Payload: string(payload)}
				if _, err := listener.publisher.Publish(ctx, topic, first.Message, json.RawMessage(first.Payload), legacy); err != nil {
					t.Fatalf("deliver the original id-only publication: %v", err)
				}
				if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := runner.records.KeepFirstPublish(ctx, tx, source, original.LeaseToken, first, nil); err != nil {
						return err
					}
					return runner.records.HoldOutbox(ctx, tx, source, original.LeaseToken, runner.now(), "the source awaits its saved-publication replay")
				}); err != nil {
					t.Fatal(err)
				}
				replaySource := func() {
					t.Helper()
					runRowAt(t, runner, source, 5*time.Minute)
					sent := listener.publishes()
					if len(sent) != 2 || sent[1].DedupeKey != legacy || sent[1].Message != first.Message ||
						sent[1].Payload == nil || *sent[1].Payload != first.Payload ||
						!slices.Equal(service.takenKeys(), []string{legacy}) {
						t.Fatalf("the source replayed %+v and delivered %v; want its complete saved id-only publication and no new delivery", sent, service.takenKeys())
					}
					if _, kept := outboxRowOf(t, runner.pool, source); kept {
						t.Fatal("the source stayed queued after its saved id-only publication replayed")
					}
				}
				if !pending {
					replaySource()
				}
				notice.ResendOf, notice.Resends = source, 1
				copyRow := mustOutboxRow(t, original.Issue, notice, runner.now())
				if path == "saved-id-only receipt_timeout" {
					copyRow.CreatedAt = original.CreatedAt
				}
				var copied int64
				if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					copied, err = runner.records.EnqueueID(ctx, tx, copyRow)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				copyAt := rowCreatedAt(t, runner.pool, copied)
				if copied <= source || copyAt.UnixMicro() <= 0 ||
					(path == "exception-report" && copyAt.Equal(sourceAt)) ||
					(path == "saved-id-only receipt_timeout" && !copyAt.Equal(sourceAt)) {
					t.Fatalf("%s inherited copy %d at %s from source %d at %s has the wrong physical identity", path, copied, copyAt, source, sourceAt)
				}
				wantUnpublished := func() {
					t.Helper()
					var marked bool
					var saved, storedPayload []byte
					var count int
					if err := runner.pool.QueryRow(ctx, `select first_publish, payload, refusals,
						exists (select 1 from processed_events where source = $2 and event_id = $3)
						from outbox where id = $1`, copied, record.LegacyNoticeCopySource, strconv.FormatInt(copied, 10)).
						Scan(&saved, &storedPayload, &count, &marked); err != nil {
						t.Fatal(err)
					}
					if saved != nil || count != 0 || marked || !rowCreatedAt(t, runner.pool, copied).Equal(copyAt) {
						t.Fatalf("inherited copy saved %s, counts %d refusals, has origin mark %t; want no publication or mark, count zero and stable physical timestamp", saved, count, marked)
					}
					requireSameJSONB(t, runner.pool, storedPayload, copyRow.Payload)
				}
				wantUnpublished()
				if pending {
					runRowAt(t, runner, copied, 5*time.Minute)
					var lastError string
					if err := runner.pool.QueryRow(ctx, `select last_error from outbox where id = $1`, copied).Scan(&lastError); err != nil ||
						!strings.Contains(lastError, fmt.Sprintf("waits behind its row %d", source)) {
						t.Fatalf("the inherited copy left last_error %q (%v), want it waiting behind source row %d", lastError, err, source)
					}
					if keys := publishedKeys(listener); !slices.Equal(keys, []string{legacy}) {
						t.Fatalf("the inherited copy published %v while its source was pending, want only the original id-only attempt", keys)
					}
					wantUnpublished()
					replaySource()
					wantUnpublished()
				}
				timed := fmt.Sprintf("legion-outbox:%d:%d", source, copyAt.UnixMicro())
				service.answer(answeredUnreadTake)
				runRowAt(t, runner, copied, 5*time.Minute)
				if keys := publishedKeys(listener); !slices.Equal(keys, []string{legacy, legacy, timed}) ||
					!slices.Equal(service.takenKeys(), []string{legacy, timed}) {
					t.Fatalf("inherited first send used %v and delivered %v; want exact timed key %s and two actual deliveries", keys, service.takenKeys(), timed)
				}
				var saved []byte
				var count int
				if err := runner.pool.QueryRow(ctx, `select first_publish, refusals from outbox where id = $1`, copied).Scan(&saved, &count); err != nil {
					t.Fatal(err)
				}
				var pin record.FirstPublish
				if err := json.Unmarshal(saved, &pin); err != nil || pin.DedupeKey != timed || count != 0 {
					t.Fatalf("inherited unread delivery saved %s and count %d (%v), want its timed publication and zero refusals", saved, count, err)
				}
				firstCopy := listener.publishAt(t, 2)
				if pin.Message != firstCopy.Message || firstCopy.Payload == nil || pin.Payload != *firstCopy.Payload {
					t.Fatalf("inherited unread delivery saved %+v, want complete HTTP publication %+v", pin, firstCopy)
				}
				runner = restarted(runner)
				runner.failFinish = func(record.OutboxRow) error {
					return errors.New("the inherited delivery's settlement did not commit")
				}
				service.holderTakes()
				runRowAt(t, runner, copied, 5*time.Minute)
				var samePin bool
				var storedAt time.Time
				if err := runner.pool.QueryRow(ctx, `select first_publish = $2::jsonb, refusals, created_at from outbox where id = $1`,
					copied, string(saved)).Scan(&samePin, &count, &storedAt); err != nil || !samePin || count != 0 || !storedAt.Equal(copyAt) {
					t.Fatalf("inherited restart retained pin %t, count %d and timestamp %s (%v), want the same pin, zero count and %s", samePin, count, storedAt, err, copyAt)
				}
				retry := listener.publishAt(t, 3)
				if retry.DedupeKey != pin.DedupeKey || retry.Message != pin.Message || retry.Payload == nil || *retry.Payload != pin.Payload ||
					!slices.Equal(service.takenKeys(), []string{legacy, timed}) {
					t.Fatalf("inherited restart sent %+v and delivered %v, want the whole timed publication unchanged with no additional delivery", retry, service.takenKeys())
				}
				runner = restarted(runner)
				service.answer(refusedUnclaimed)
				runRowAt(t, runner, copied, 5*time.Minute)
				if err := runner.pool.QueryRow(ctx, `select first_publish, refusals, created_at from outbox where id = $1`, copied).
					Scan(&saved, &count, &storedAt); err != nil || saved != nil || count != 1 || !storedAt.Equal(copyAt) {
					t.Fatalf("inherited refusal left pin %s, count %d and timestamp %s (%v), want no pin, count one and %s", saved, count, storedAt, err, copyAt)
				}
				runner = restarted(runner)
				service.holderTakes()
				runRowAt(t, runner, copied, 5*time.Minute)
				if keys := publishedKeys(listener); !slices.Equal(keys, []string{legacy, legacy, timed, timed, timed, timed + ":r1"}) ||
					!slices.Equal(service.takenKeys(), []string{legacy, timed, timed + ":r1"}) {
					t.Fatalf("inherited retry keys %v and deliveries %v, want a stable timed base and :r1 only after its recorded refusal", keys, service.takenKeys())
				}
				if _, kept := outboxRowOf(t, runner.pool, copied); kept {
					t.Fatal("the inherited copy stayed queued after its counted delivery")
				}
			})
		}
	}
	for _, gap := range incompleteSavedPublicationCases {
		for _, callerHasPin := range []bool{false, true} {
			t.Run("an incomplete saved publication, "+gap.name+", caller has pin "+strconv.FormatBool(callerHasPin), func(t *testing.T) {
				t.Parallel()
				listener, _, runner, _, copied, key := legacyCopy(t)
				at := runner.now().Add(5 * time.Minute)
				runner.now = func() time.Time { return at }
				createdAt := rowCreatedAt(t, runner.pool, copied)
				laterNotice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "the later notice's instructions"}
				later := mustOutboxRow(t, "LEGION-2", laterNotice, at)
				later.CreatedAt = createdAt.Add(time.Second)
				if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					later.ID, err = runner.records.EnqueueID(ctx, tx, later)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if later.ID <= copied || !rowCreatedAt(t, runner.pool, later.ID).After(createdAt) {
					t.Fatalf("later row %d at %s does not follow earlier copy %d at %s", later.ID, later.CreatedAt, copied, createdAt)
				}
				laterKey := fmt.Sprintf("legion-outbox:%d:%d", later.ID, later.CreatedAt.UnixMicro())
				first := record.FirstPublish{DedupeKey: key, Message: "the saved copy's summary",
					Payload: fmt.Sprintf(`{"reason":%q,"kind":"pull-request-missing","role":"architect","phase":"","resends":1}`, gap.sentinel)}
				row, saved := claimIncompleteSavedPublication(t, runner, copied, first, gap, callerHasPin)
				var publishedBefore int
				if err := runner.pool.QueryRow(ctx, `select count(*) from processed_events where source = 'outbox-notice-published'`).Scan(&publishedBefore); err != nil {
					t.Fatal(err)
				}
				executed := runner.execute(ctx, row)
				runner.settle(ctx, row, executed)
				if keys := publishedKeys(listener); !slices.Equal(keys, []string{key}) {
					t.Errorf("the incomplete saved publication sent HTTP keys %v; want only the original legacy attempt %s", keys, key)
				}
				wantIncompleteSavedPublicationHeld(t, runner, row, saved, gap, publishedBefore)
				laterWaits := func() {
					t.Helper()
					runRowAt(t, runner, later.ID, 5*time.Minute)
					if keys := publishedKeys(listener); !slices.Equal(keys, []string{key}) {
						t.Errorf("the later due notice sent HTTP keys %v while earlier row %d was pending; want only %s", keys, copied, key)
					}
					var lastError string
					if err := runner.pool.QueryRow(ctx, `select last_error from outbox where id = $1`, later.ID).Scan(&lastError); err != nil ||
						!strings.Contains(lastError, fmt.Sprintf("waits behind its row %d", copied)) {
						t.Fatalf("later physical row %d's durable last_error is %q (%v); want it queued behind row %d", later.ID, lastError, err, copied)
					}
				}
				laterWaits()
				wantIncompleteSavedPublicationHeld(t, runner, row, saved, gap, publishedBefore)
				complete, err := json.Marshal(first)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := runner.pool.Exec(ctx, `update outbox
					set first_publish = jsonb_set(first_publish, array[$2::text], $3::jsonb -> $2::text) where id = $1`,
					copied, gap.field, string(complete)); err != nil {
					t.Fatal(err)
				}
				laterWaits()
				runRowAt(t, runner, copied, 0)
				sent := listener.publishes()
				if len(sent) != 2 || sent[1].DedupeKey != key || sent[1].Message != first.Message || sent[1].Payload == nil {
					t.Fatalf("the repaired earlier copy's HTTP publications are %+v; want its saved key %s and summary %q before the later notice",
						sent, key, first.Message)
				}
				requireSameJSONB(t, runner.pool, []byte(*sent[1].Payload), []byte(first.Payload))
				runRowAt(t, runner, later.ID, 5*time.Minute)
				sent = listener.publishes()
				if keys := publishedKeys(listener); !slices.Equal(keys, []string{key, key, laterKey}) ||
					sent[2].Message != "pull-request-missing on LEGION-2" || sent[2].Payload == nil {
					t.Fatalf("HTTP publications after the field-only repair are %+v; want the original attempt, repaired earlier copy, then later notice under %s",
						sent, laterKey)
				}
				requireSameJSONB(t, runner.pool, []byte(*sent[2].Payload),
					[]byte(`{"kind":"pull-request-missing","role":"architect","reason":"the later notice's instructions"}`))
				for _, id := range []int64{copied, later.ID} {
					if _, kept := outboxRowOf(t, runner.pool, id); kept {
						t.Errorf("physical row %d is still queued after both notices delivered", id)
					}
				}
			})
		}
	}
	t.Run("an incomplete saved publication before an otherwise terminal notice", func(t *testing.T) {
		t.Parallel()
		listener, _, runner, _, copied, key := legacyCopy(t)
		at := runner.now().Add(5 * time.Minute)
		runner.now = func() time.Time { return at }
		createdAt := rowCreatedAt(t, runner.pool, copied)
		if _, err := runner.pool.Exec(ctx, `update outbox set payload = payload || jsonb_build_object('kind', 'task-stopped', 'stoppedBy', $2::text) where id = $1`,
			copied, string(mustClaimToken(t, "LEGION-1", claim.RoleArchitect))); err != nil {
			t.Fatal(err)
		}
		laterNotice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "the later notice after a self-stopped copy"}
		later := mustOutboxRow(t, "LEGION-2", laterNotice, at)
		later.CreatedAt = createdAt.Add(time.Second)
		if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			later.ID, err = runner.records.EnqueueID(ctx, tx, later)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		laterKey := fmt.Sprintf("legion-outbox:%d:%d", later.ID, later.CreatedAt.UnixMicro())
		first := record.FirstPublish{DedupeKey: key, Message: "the saved summary",
			Payload: `{"kind":"task-stopped","role":"architect","reason":"pin-terminal"}`}
		gap := incompleteSavedPublicationCase{field: "message", sentinel: "pin-terminal", missing: true}
		row, saved := claimIncompleteSavedPublication(t, runner, copied, first, gap, true)
		executed := runner.execute(ctx, row)
		runner.settle(ctx, row, executed)
		wantIncompleteSavedPublicationHeld(t, runner, row, saved, gap, 0)
		runRowAt(t, runner, later.ID, 5*time.Minute)
		if keys := publishedKeys(listener); !slices.Equal(keys, []string{key}) {
			t.Fatalf("the later due notice sent HTTP keys %v while incomplete terminal-eligible row %d was pending; want only %s", keys, copied, key)
		}
		var laterErr string
		if err := runner.pool.QueryRow(ctx, `select last_error from outbox where id = $1`, later.ID).Scan(&laterErr); err != nil ||
			!strings.Contains(laterErr, fmt.Sprintf("waits behind its row %d", copied)) {
			t.Fatalf("later physical row %d's durable last_error is %q (%v); want it queued behind row %d", later.ID, laterErr, err, copied)
		}
		encoded, err := json.Marshal(first.Message)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runner.pool.Exec(ctx, `update outbox set first_publish = jsonb_set(first_publish, '{message}', $2::jsonb) where id = $1`,
			copied, string(encoded)); err != nil {
			t.Fatal(err)
		}
		runRowAt(t, runner, copied, 5*time.Minute)
		if _, kept := outboxRowOf(t, runner.pool, copied); kept {
			t.Fatal("the complete saved publication stayed queued after its architect stopped its task")
		}
		if keys := publishedKeys(listener); !slices.Equal(keys, []string{key}) {
			t.Fatalf("the incomplete or self-stopped notice sent HTTP keys %v, want only the original attempt %s", keys, key)
		}
		runRowAt(t, runner, later.ID, 5*time.Minute)
		if keys := publishedKeys(listener); !slices.Equal(keys, []string{key, laterKey}) {
			t.Fatalf("after repairing and finishing row %d, HTTP keys are %v; want %s then later notice %s", copied, keys, key, laterKey)
		}
		if _, kept := outboxRowOf(t, runner.pool, later.ID); kept {
			t.Fatalf("later physical row %d stayed queued after earlier row %d finished", later.ID, copied)
		}
	})
	t.Run("an incomplete saved publication before an out-of-round update ask", func(t *testing.T) {
		t.Parallel()
		listener := newListenerStandIn(t, 0, "")
		listener.answersAsRoleService(answeredTaken).holderTakes()
		runner, id, _ := queueUpdateAsk(t, listener)
		if _, err := runner.pool.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{round}', '"pod:ended"'::jsonb) where id = $1`, id); err != nil {
			t.Fatal(err)
		}
		first := record.FirstPublish{DedupeKey: publishKey(t, runner.pool, id), Message: "the saved update ask",
			Payload: `"pin-update-ask"`}
		gap := incompleteSavedPublicationCase{field: "dedupe_key", sentinel: "pin-update-ask", missing: true}
		row, saved := claimIncompleteSavedPublication(t, runner, id, first, gap, true)
		executed := runner.execute(ctx, row)
		runner.settle(ctx, row, executed)
		wantIncompleteSavedPublicationHeld(t, runner, row, saved, gap, 0)
		encoded, err := json.Marshal(first.DedupeKey)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runner.pool.Exec(ctx, `update outbox set first_publish = jsonb_set(first_publish, '{dedupe_key}', $2::jsonb) where id = $1`,
			id, string(encoded)); err != nil {
			t.Fatal(err)
		}
		runRowAt(t, runner, id, 5*time.Minute)
		if _, kept := outboxRowOf(t, runner.pool, id); kept {
			t.Fatal("the complete out-of-round update ask stayed queued after repairing its saved key")
		}
		if sent := listener.publishes(); len(sent) != 0 {
			t.Fatalf("the out-of-round update ask published %+v, want none", sent)
		}
	})
	t.Run("an unpublished legacy copy across restart and retention pruning", func(t *testing.T) {
		t.Parallel()
		listener, service, runner, source, copied, key := legacyCopy(t)
		const aged = "legion-outbox:98:1797665400123455"
		if err := store.KeepPublishedNoticeKey(ctx, runner.pool, aged); err != nil {
			t.Fatal(err)
		}
		if _, err := runner.pool.Exec(ctx, `update processed_events set processed_at = now() - interval '10 days'`); err != nil {
			t.Fatal(err)
		}
		if err := store.KeepPublishedNoticeKey(ctx, runner.pool, "legion-outbox:99:1797665400123456"); err != nil {
			t.Fatal(err)
		}
		var stale, published, origins int
		if err := runner.pool.QueryRow(ctx, `select (select count(*) from processed_events where source = 'outbox-notice-published' and event_id = $2),
			(select count(*) from processed_events where source = 'outbox-notice-published'),
			(select count(*) from processed_events where source = $1)`, record.LegacyNoticeCopySource, aged).
			Scan(&stale, &published, &origins); err != nil || stale != 0 || published != 1 || origins != 1 {
			t.Fatalf("retention pruning left the aged published key %d times, %d published keys and %d legacy origins (%v), want it pruned, one fresh key and the origin kept",
				stale, published, origins, err)
		}
		leased := claimedRow(t, runner, copied)
		if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
			return runner.records.HoldOutbox(ctx, tx, copied, leased.LeaseToken, runner.now().Add(time.Minute), "the unpublished copy waits")
		}); err != nil {
			t.Fatal(err)
		}
		var pinned bool
		if err := runner.pool.QueryRow(ctx, `select first_publish is not null from outbox where id = $1`, copied).Scan(&pinned); err != nil || pinned {
			t.Fatalf("the held unpublished copy has a saved publication: %t (%v), want none before restart", pinned, err)
		}
		runner = restarted(runner)
		runRowAt(t, runner, copied, 5*time.Minute)
		if keys := publishedKeys(listener); !slices.Equal(keys, []string{key, key}) || !slices.Equal(service.takenKeys(), []string{key}) {
			t.Fatalf("HTTP keys %v, deliveries %v; want two sends under %s and one delivery", keys, service.takenKeys(), key)
		}
		if err := report(t, runner, listener.publishAt(t, 1)); err != nil {
			t.Fatal(err)
		}
		again := copyOf(t, runner, copied)
		var marked bool
		if err := runner.pool.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = $2)`,
			record.LegacyNoticeCopySource, strconv.FormatInt(again, 10)).Scan(&marked); err != nil || !marked {
			t.Fatalf("re-held legacy copy %d has its own origin mark: %t (%v)", again, marked, err)
		}
		runRowAt(t, restarted(runner), again, 5*time.Minute)
		if keys := publishedKeys(listener); !slices.Equal(keys, []string{key, key, key}) || !slices.Equal(service.takenKeys(), []string{key}) {
			t.Fatalf("the re-held copy of original row %d sent %v and delivered %v; want its same legacy attempt", source, keys, service.takenKeys())
		}
	})
	for _, failure := range []listenerAnswer{answeredBusDown, answeredUnread, answeredNot} {
		t.Run("a legacy copy with "+failure.name+" across restart", func(t *testing.T) {
			t.Parallel()
			listener, service, runner, _, copied, key := legacyCopy(t)
			service.answer(failure)
			runRowAt(t, runner, copied, 5*time.Minute)
			var encoded []byte
			if err := runner.pool.QueryRow(ctx, `select first_publish from outbox where id = $1`, copied).Scan(&encoded); err != nil {
				t.Fatal(err)
			}
			var first record.FirstPublish
			if err := json.Unmarshal(encoded, &first); err != nil || first.DedupeKey != key || refusalsOf(t, runner.pool, copied) != 0 {
				t.Fatalf("unknown legacy outcome saved %s (%v), want its complete publication under %s and no refusal", encoded, err, key)
			}
			service.holderTakes()
			runRowAt(t, restarted(runner), copied, 5*time.Minute)
			if keys := publishedKeys(listener); !slices.Equal(keys, []string{key, key, key}) || !slices.Equal(service.takenKeys(), []string{key}) {
				t.Fatalf("HTTP keys %v and deliveries %v; want the unknown legacy attempt retried unchanged", keys, service.takenKeys())
			}
			sent := listener.publishes()
			if sent[2].Message != first.Message || sent[2].Payload == nil || *sent[2].Payload != first.Payload {
				t.Fatalf("the restarted legacy copy replayed %+v, want saved summary %q and payload %s", sent[2], first.Message, first.Payload)
			}
		})
	}
	t.Run("a legacy copy after first and second recorded refusals", func(t *testing.T) {
		t.Parallel()
		listener, service, runner, source, copied, key := legacyCopy(t)
		at := rowCreatedAt(t, runner.pool, copied)
		base := fmt.Sprintf("legion-outbox:%d:%d", source, at.UnixMicro())
		for count, refusal := range []listenerAnswer{refusedUnclaimed, refusedGone} {
			service.answer(refusal)
			runRowAt(t, runner, copied, 5*time.Minute)
			var saved []byte
			var marked bool
			if err := runner.pool.QueryRow(ctx, `select first_publish, exists (select 1 from processed_events
				where source = $2 and event_id = $3) from outbox where id = $1`,
				copied, record.LegacyNoticeCopySource, strconv.FormatInt(copied, 10)).Scan(&saved, &marked); err != nil {
				t.Fatal(err)
			}
			if got := refusalsOf(t, runner.pool, copied); got != count+1 || saved != nil || !marked || !rowCreatedAt(t, runner.pool, copied).Equal(at) {
				t.Fatalf("after refusal %d: count %d, saved %s, origin mark %t; want count %d, no pin, and stable copy identity",
					count+1, got, saved, marked, count+1)
			}
			runner = restarted(runner)
		}
		service.holderTakes()
		runRowAt(t, runner, copied, 5*time.Minute)
		last := base + ":r2"
		if keys := publishedKeys(listener); !slices.Equal(keys, []string{key, key, base + ":r1", last}) {
			t.Fatalf("legacy refusal HTTP keys %v; want %s, %s, %s:r1, %s", keys, key, key, base, last)
		}
		if err := report(t, runner, listener.publishAt(t, 3)); err != nil {
			t.Fatal(err)
		}
		again := copyOf(t, runner, copied)
		if count := refusalsOf(t, runner.pool, again); count != 2 || !rowCreatedAt(t, runner.pool, again).Equal(at) {
			t.Fatalf("re-held counted copy has count %d and created_at %s, want 2 and %s", count, rowCreatedAt(t, runner.pool, again), at)
		}
		runRowAt(t, restarted(runner), again, 5*time.Minute)
		if keys := publishedKeys(listener); len(keys) != 5 || keys[4] != last {
			t.Fatalf("the re-held counted copy sent %v, want its last attempt under %s", keys, last)
		}
	})
	t.Run("overlapping legacy copies keep independent origin marks", func(t *testing.T) {
		t.Parallel()
		listener, service, runner, _, copied, key := legacyCopy(t)
		secondReport := listener.publishAt(t, 0)
		var notice record.Notice
		if err := json.Unmarshal([]byte(*secondReport.Payload), &notice); err != nil {
			t.Fatal(err)
		}
		notice.Resends = 1
		encoded, err := json.Marshal(notice)
		if err != nil {
			t.Fatal(err)
		}
		payload := string(encoded)
		secondReport.Payload = &payload
		if err := report(t, runner, secondReport); err != nil {
			t.Fatal(err)
		}
		var other int64
		if err := runner.pool.QueryRow(ctx, `select id from outbox where kind = 'notice' and id <> $1`, copied).Scan(&other); err != nil {
			t.Fatal(err)
		}
		runRowAt(t, runner, copied, 5*time.Minute)
		var first []byte
		var marked bool
		if err := runner.pool.QueryRow(ctx, `select first_publish, exists (select 1 from processed_events where source = $2 and event_id = $3)
			from outbox where id = $1`, other, record.LegacyNoticeCopySource, strconv.FormatInt(other, 10)).Scan(&first, &marked); err != nil ||
			first != nil || !marked {
			t.Fatalf("the surviving unpublished copy %d has saved %s and origin mark %t (%v)", other, first, marked, err)
		}
		runRowAt(t, restarted(runner), other, 5*time.Minute)
		if keys := publishedKeys(listener); !slices.Equal(keys, []string{key, key, key}) || !slices.Equal(service.takenKeys(), []string{key}) {
			t.Fatalf("overlapping copies sent %v and delivered %v; want their original legacy key and one delivery", keys, service.takenKeys())
		}
	})
	for _, callerHasPin := range []bool{false, true} {
		t.Run("a saved legacy publication re-held after receipt_timeout, caller has pin "+strconv.FormatBool(callerHasPin), func(t *testing.T) {
			t.Parallel()
			listener, service, runner, source, copied, key := legacyCopy(t)
			at := runner.now().Add(5 * time.Minute)
			runner.now = func() time.Time { return at }
			if _, err := runner.pool.Exec(ctx, `update outbox set created_at = $2 where id = $1`,
				copied, time.UnixMicro(1797665400123456).UTC()); err != nil {
				t.Fatal(err)
			}
			row := claimedRow(t, runner, copied)
			if row.ID == source || row.CreatedAt.UnixMicro() <= 0 || row.FirstPublish != nil {
				t.Fatalf("legacy running row %+v, original row %d; want a distinct unpublished physical row with positive created_at", row, source)
			}
			notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "the saved legacy attempt's instructions", Resends: 1}
			encoded, err := json.Marshal(notice)
			if err != nil {
				t.Fatal(err)
			}
			first := record.FirstPublish{Message: "the saved legacy attempt's summary", Payload: string(encoded), DedupeKey: key}
			if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and event_id = $2`,
					record.LegacyNoticeCopySource, strconv.FormatInt(copied, 10)); err != nil {
					return err
				}
				_, err := runner.records.KeepFirstPublish(ctx, tx, copied, row.LeaseToken, first, nil)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if callerHasPin {
				row.FirstPublish = &first
			}
			service.answer(answeredUnconfirmed)
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("execute the saved legacy attempt answered 504 receipt_timeout: %v", err)
			}
			sent := listener.publishes()
			if len(sent) != 2 || sent[1].DedupeKey != key || sent[1].Message != first.Message ||
				sent[1].Payload == nil || *sent[1].Payload != first.Payload {
				t.Fatalf("legacy receipt_timeout HTTP publications %+v; want the complete saved publication under %s", sent, key)
			}
			if count := refusalsOf(t, runner.pool, copied); count != 0 {
				t.Fatalf("receipt_timeout counted %d refusals on the running legacy row, want none", count)
			}
			runner.settle(ctx, row, nil)
			again := copyOf(t, runner, copied)
			var resendOf int64
			var resends, count int
			var reason string
			var saved []byte
			var marked bool
			if err := runner.pool.QueryRow(ctx, `select (payload->>'resend_of')::bigint, (payload->>'resends')::int,
				payload->>'reason', refusals, first_publish, exists (select 1 from processed_events where source = $2 and event_id = $3)
				from outbox where id = $1`, again, record.LegacyNoticeCopySource, strconv.FormatInt(again, 10)).
				Scan(&resendOf, &resends, &reason, &count, &saved, &marked); err != nil {
				t.Fatal(err)
			}
			if again == source || again == copied || resendOf != source || resends != 2 || reason != notice.Reason ||
				count != 0 || saved != nil || !marked {
				t.Fatalf("legacy receipt_timeout copy %d: resend_of %d, resends %d, reason %q, refusals %d, saved %s, own origin mark %t; want a new unpublished legacy copy of original row %d and its saved instructions",
					again, resendOf, resends, reason, count, saved, marked, source)
			}
			copyAt := rowCreatedAt(t, runner.pool, again)
			if copyAt.UnixMicro() <= 0 || copyAt.Equal(row.CreatedAt) || copyAt.UnixMicro() == 1797665400123455 {
				t.Fatalf("the further physical copy has created_at %s, want a positive timestamp distinct from running row %d at %s", copyAt, copied, row.CreatedAt)
			}
			service.answer(answeredBusDown)
			runner = restarted(runner)
			runRowAt(t, runner, again, 5*time.Minute)
			if keys := publishedKeys(listener); !slices.Equal(keys, []string{key, key, key}) {
				t.Fatalf("legacy receipt_timeout HTTP keys %v; want the further copy's first send under saved id-only key %s for original row %d, not running row %d or its created_at %s",
					keys, key, source, copied, row.CreatedAt)
			}
			if err := runner.pool.QueryRow(ctx, `select first_publish, refusals, created_at from outbox where id = $1`, again).
				Scan(&saved, &count, &at); err != nil {
				t.Fatal(err)
			}
			var pin record.FirstPublish
			if err := json.Unmarshal(saved, &pin); err != nil || pin.DedupeKey != key || count != 0 || !at.Equal(copyAt) {
				t.Fatalf("the further copy after its unknown answer saved %s, count %d, timestamp %s (%v); want its id-only publication, stable timestamp and no refusal",
					saved, count, at, err)
			}
			sent = listener.publishes()
			if pin.Message != sent[2].Message || sent[2].Payload == nil || pin.Payload != *sent[2].Payload {
				t.Fatalf("the unknown further copy saved %+v, want the complete first HTTP attempt %+v", pin, sent[2])
			}
			runner = restarted(runner)
			runner.failFinish = func(record.OutboxRow) error {
				return errors.New("the delivered copy's settlement did not commit")
			}
			service.holderTakes()
			runRowAt(t, runner, again, 5*time.Minute)
			sent = listener.publishes()
			if len(sent) != 4 || sent[3].DedupeKey != key || sent[3].Message != pin.Message ||
				sent[3].Payload == nil || *sent[3].Payload != pin.Payload || !slices.Equal(service.takenKeys(), []string{key}) {
				t.Fatalf("the unknown further copy replayed %+v and delivered %v; want its complete id-only publication and no second delivery", sent, service.takenKeys())
			}
			runner = restarted(runner)
			service.answer(refusedUnclaimed)
			runRowAt(t, runner, again, outboxLease+time.Second)
			var refusedAt time.Time
			if err := runner.pool.QueryRow(ctx, `select refusals, first_publish, created_at from outbox where id = $1`, again).
				Scan(&count, &saved, &refusedAt); err != nil {
				t.Fatal(err)
			}
			if count != 1 || saved != nil || !refusedAt.Equal(copyAt) {
				t.Fatalf("the further copy's first refusal left count %d, pin %s and created_at %s; want count 1, cleared pin and stable %s", count, saved, refusedAt, copyAt)
			}
			runner = restarted(runner)
			service.holderTakes()
			next := fmt.Sprintf("legion-outbox:%d:%d:r1", source, copyAt.UnixMicro())
			runner.failFinish = func(record.OutboxRow) error {
				return errors.New("the counted delivery's settlement did not commit")
			}
			runRowAt(t, runner, again, 5*time.Minute)
			if keys := publishedKeys(listener); !slices.Equal(keys, []string{key, key, key, key, key, next}) {
				t.Fatalf("the further legacy copy sent %v; want id-only retries followed by original row %d with its own stable timestamp under %s", keys, source, next)
			}
			if _, kept := outboxRowOf(t, runner.pool, again); !kept || !slices.Equal(service.takenKeys(), []string{key, next}) ||
				refusalsOf(t, runner.pool, again) != 1 || !rowCreatedAt(t, runner.pool, again).Equal(copyAt) {
				t.Fatalf("the further legacy copy is kept: %t, and the holder took %v; want its delivered :r1 attempt retained with count one and its own stable timestamp", kept, service.takenKeys())
			}
			runner = restarted(runner)
			service.answer(refusedGone)
			runRowAt(t, runner, again, outboxLease+time.Second)
			if err := runner.pool.QueryRow(ctx, `select refusals, first_publish, created_at from outbox where id = $1`, again).
				Scan(&count, &saved, &refusedAt); err != nil || count != 2 || saved != nil || !refusedAt.Equal(copyAt) {
				t.Fatalf("the further copy's second refusal left count %d, pin %s and created_at %s (%v); want count two, no pin and stable %s",
					count, saved, refusedAt, err, copyAt)
			}
			runner = restarted(runner)
			service.holderTakes()
			last := fmt.Sprintf("legion-outbox:%d:%d:r2", source, copyAt.UnixMicro())
			runRowAt(t, runner, again, 5*time.Minute)
			if keys := publishedKeys(listener); !slices.Equal(keys, []string{key, key, key, key, key, next, next, last}) {
				t.Fatalf("the further copy after another recorded refusal sent %v, want its stable timed base through %s", keys, last)
			}
			if _, kept := outboxRowOf(t, runner.pool, again); kept || !slices.Equal(service.takenKeys(), []string{key, next, last}) {
				t.Fatalf("the further legacy copy is kept: %t, and the holder took %v; want its final counted delivery settled", kept, service.takenKeys())
			}
		})
		t.Run("a saved legacy-copy publication across rollback and upgrade, caller has pin "+strconv.FormatBool(callerHasPin), func(t *testing.T) {
			t.Parallel()
			listener, service, runner, source, copied, legacy := legacyCopy(t)
			at := runner.now().Add(5 * time.Minute)
			runner.now = func() time.Time { return at }
			row := claimedRow(t, runner, copied)
			back, err := migrations.WayBack(20261227120818)
			if err != nil {
				t.Fatal(err)
			}
			connection, err := pgx.ConnectConfig(ctx, runner.pool.Config().ConnConfig.Copy())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = connection.Close(context.Background()) }()
			if _, err := connection.Exec(ctx, back, pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatal(err)
			}
			key := fmt.Sprintf("legion-outbox:%d:%d", source, row.CreatedAt.UnixMicro())
			notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "the rollback release's saved instructions", Resends: 1}
			encoded, err := json.Marshal(notice)
			if err != nil {
				t.Fatal(err)
			}
			first := record.FirstPublish{Message: "the rollback release's summary", Payload: string(encoded), DedupeKey: key}
			if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := runner.records.KeepFirstPublish(ctx, tx, copied, row.LeaseToken, first, nil)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			topic := listener.publishAt(t, 0).Topic
			if _, err := listener.publisher.Publish(ctx, topic, first.Message, json.RawMessage(first.Payload), first.DedupeKey); err != nil {
				t.Fatal(err)
			}
			all, err := migrations.All()
			if err != nil {
				t.Fatal(err)
			}
			if applied, err := runner.pool.PG().Migrate(ctx, all); err != nil || applied != 1 {
				t.Fatalf("migrate again: %d migrations (%v), want the refusal-key migration alone", applied, err)
			}
			if callerHasPin {
				row.FirstPublish = &first
			}
			runner = restarted(runner)
			if err := runner.execute(ctx, row); err != nil {
				t.Fatal(err)
			}
			var marked bool
			var kept []byte
			if err := runner.pool.QueryRow(ctx, `select first_publish, exists (select 1 from processed_events where source = $2 and event_id = $3)
				from outbox where id = $1`, copied, record.LegacyNoticeCopySource, strconv.FormatInt(copied, 10)).Scan(&kept, &marked); err != nil {
				t.Fatal(err)
			}
			var saved record.FirstPublish
			if err := json.Unmarshal(kept, &saved); err != nil || !marked || saved != first {
				t.Fatalf("after upgrade: legacy mark %t, saved %s (%v), want unchanged complete publication %+v", marked, kept, err, first)
			}
			sent := listener.publishes()
			if keys := publishedKeys(listener); !slices.Equal(keys, []string{legacy, key, key}) ||
				!slices.Equal(service.takenKeys(), []string{legacy, key}) || sent[2].Message != first.Message ||
				sent[2].Payload == nil || *sent[2].Payload != first.Payload {
				t.Fatalf("rollback/upgrade HTTP publications %+v, deliveries %v; want the saved complete publication retried under %s", sent, service.takenKeys(), key)
			}
			runner.settle(ctx, row, nil)
		})
	}
	for _, failMark := range []bool{false, true} {
		t.Run("a legacy copy's enqueue transaction, origin mark fails "+strconv.FormatBool(failMark), func(t *testing.T) {
			t.Parallel()
			listener, _, runner, _, copied, _ := legacyCopy(t)
			published := listener.publishAt(t, 0)
			var notice record.Notice
			if err := json.Unmarshal([]byte(*published.Payload), &notice); err != nil {
				t.Fatal(err)
			}
			notice.Resends = 1
			encoded, err := json.Marshal(notice)
			if err != nil {
				t.Fatal(err)
			}
			payload := string(encoded)
			published.Payload = &payload
			table, condition := "outbox", "new.kind = 'notice'"
			if failMark {
				table, condition = "processed_events", "new.source = '"+record.LegacyNoticeCopySource+"'"
			}
			for _, statement := range []string{
				`create function fail_legacy_copy() returns trigger language plpgsql as $$
					begin raise exception 'legacy copy transaction failed'; end $$`,
				`create trigger fail_legacy_copy before insert on ` + table + ` for each row when (` + condition + `)
					execute function fail_legacy_copy()`,
			} {
				if _, err := runner.pool.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			if err := report(t, runner, published); err == nil {
				t.Fatal("re-hold succeeded while its enqueue transaction was refused")
			}
			var copies, origins, reholds int
			if err := runner.pool.QueryRow(ctx, `select (select count(*) from outbox where kind = 'notice'),
				(select count(*) from processed_events where source = $1),
				(select count(*) from processed_events where source = $2)`, record.LegacyNoticeCopySource, reholdMarks).
				Scan(&copies, &origins, &reholds); err != nil {
				t.Fatal(err)
			}
			if copies != 1 || origins != 1 || reholds != 1 {
				t.Fatalf("failed re-hold left %d copies, %d origin marks, %d re-hold marks; want the existing copy %d and its marks alone",
					copies, origins, reholds, copied)
			}
			if _, err := runner.pool.Exec(ctx, `drop trigger fail_legacy_copy on `+table); err != nil {
				t.Fatal(err)
			}
			if err := report(t, runner, published); err != nil {
				t.Fatalf("retry the rolled-back exception: %v", err)
			}
			var other int64
			if err := runner.pool.QueryRow(ctx, `select id from outbox where kind = 'notice' and id <> $1`, copied).Scan(&other); err != nil {
				t.Fatal(err)
			}
			var marked bool
			if err := runner.pool.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = $2)`,
				record.LegacyNoticeCopySource, strconv.FormatInt(other, 10)).Scan(&marked); err != nil || !marked {
				t.Fatalf("retried copy %d has its physical-row origin mark: %t (%v)", other, marked, err)
			}
		})
	}
	for _, failed := range []string{"its 504 receipt_timeout", "an earlier listener's report"} {
		t.Run("a copy queued from "+failed, func(t *testing.T) {
			t.Parallel()
			listener, service, runner, id, first := refusedOnce(t)
			taken := record.AfterRefusals(first, 1)
			if failed == "its 504 receipt_timeout" {
				service.answer(answeredUnconfirmed)
				runRowAt(t, runner, id, 5*time.Minute)
			} else {
				service.holderTakes()
				runRowAt(t, runner, id, 5*time.Minute)
				service.forwardFailed(taken)
				if err := report(t, runner, listener.publishAt(t, 1)); err != nil {
					t.Fatalf("re-hold the report of the forward under %s: %v", taken, err)
				}
			}
			copied := copyOf(t, runner, id)
			service.answer(refusedUnclaimed)
			runRowAt(t, runner, copied, 5*time.Minute)
			service.holderTakes()
			runRowAt(t, runner, copied, 5*time.Minute)
			next := record.AfterRefusals(first, 2)
			if keys := publishedKeys(listener); !slices.Equal(keys, []string{first, taken, taken, next}) {
				t.Fatalf("publishes under %v; want %s, %s, the copy under %s, then %s after the copy's refusal", keys, first, taken, taken, next)
			}
			service.forwardFailed(next)
			if err := report(t, runner, listener.publishAt(t, 3)); err != nil {
				t.Fatalf("re-hold the report of the copy's forward under %s: %v", next, err)
			}
			again := copyOf(t, runner, copied)
			runRowAt(t, runner, again, 5*time.Minute)
			if keys := publishedKeys(listener); len(keys) != 5 || keys[4] != next {
				t.Fatalf("publishes under %v; want the copy of the copy under %s, the key of the forward that failed", keys, next)
			}
		})
	}
	t.Run("a copy of a notice the listener answered maybe stored", func(t *testing.T) {
		t.Parallel()
		listener := newListenerStandIn(t, 0, "")
		service := listener.answersAsRoleService(answeredMaybe)
		runner, id, _ := queueWorkingArchitectsNotice(t, listener)
		first := publishKey(t, runner.pool, id)
		runRowAt(t, runner, id, 0)
		service.holderTakes()
		runRowAt(t, runner, id, 5*time.Minute)
		service.forwardFailed(first)
		if err := report(t, runner, listener.publishAt(t, 1)); err != nil {
			t.Fatalf("re-hold the report of the forward under %s: %v", first, err)
		}
		runRowAt(t, runner, copyOf(t, runner, id), 5*time.Minute)
		if keys := publishedKeys(listener); !slices.Equal(keys, []string{first, first, first}) {
			t.Fatalf("publishes under %v; want the notice twice and its copy once, all under %s, the key that may be stored", keys, first)
		}
	})
	t.Run("a copy beside its notice, whose answer never came", func(t *testing.T) {
		t.Parallel()
		listener, service, runner, id, first := refusedOnce(t)
		taken, next := record.AfterRefusals(first, 1), record.AfterRefusals(first, 2)
		reporter := restarted(runner)
		reportedAt := runner.now().Add(5 * time.Minute)
		reporter.now = func() time.Time { return reportedAt }
		var reported error
		service.intercept(func(published listenerwire.PublishRequest) (listenerAnswer, bool) {
			if published.DedupeKey != taken {
				return listenerAnswer{}, false
			}
			service.before = nil
			reported = report(t, reporter, published)
			return answeredNot, true
		})
		runRowAt(t, runner, id, 5*time.Minute)
		service.read(func() {
			if reported != nil {
				t.Errorf("re-hold the report of the forward under %s: %v", taken, reported)
			}
		})
		if _, kept := outboxRowOf(t, runner.pool, id); !kept {
			t.Fatalf("UNKNOWN: the notice finished though its answer never came, so it runs beside no copy")
		}
		var copied int64
		if err := runner.pool.QueryRow(ctx, `select id from outbox where kind = 'notice' and (payload->>'resend_of')::bigint = $1`, id).Scan(&copied); err != nil {
			t.Fatalf("read the copy of the notice: %v", err)
		}
		runRowAt(t, runner, id, 5*time.Minute)
		runRowAt(t, runner, copied, 0)
		var waited string
		if err := runner.pool.QueryRow(ctx, `select last_error from outbox where id = $1`, copied).Scan(&waited); err != nil ||
			!strings.Contains(waited, fmt.Sprintf("waits behind its row %d", id)) {
			t.Fatalf("the copy's run left %q (%v); want it waiting behind its notice, row %d", waited, err, id)
		}
		if keys := publishedKeys(listener); len(keys) != 3 {
			t.Fatalf("publishes under %v; want no publish of the copy while its notice is in the outbox", keys)
		}
		service.holderTakes()
		runRowAt(t, runner, id, 5*time.Minute)
		runRowAt(t, runner, copied, 5*time.Minute)
		runRowAt(t, runner, copied, 5*time.Minute)
		if keys := publishedKeys(listener); !slices.Equal(keys, []string{first, taken, taken, next, taken, next}) {
			t.Fatalf("publishes under %v; want %s, the notice under %s twice and under %s, then its copy under %s and %s",
				keys, first, taken, next, taken, next)
		}
		if got := service.takenKeys(); !slices.Equal(got, []string{next}) {
			t.Fatalf("the holder took %v; want the message once, under %s", got, next)
		}
		for _, row := range []int64{id, copied} {
			if _, kept := outboxRowOf(t, runner.pool, row); kept {
				t.Fatalf("row %d is still in the outbox after the holder took the message", row)
			}
		}
	})
	t.Run("a notice whose delivery's answer is lost", func(t *testing.T) {
		t.Parallel()
		listener := newListenerStandIn(t, 0, "")
		service := listener.answersAsRoleService(answeredUnreadTake)
		runner, id, _ := queueWorkingArchitectsNotice(t, listener)
		first := publishKey(t, runner.pool, id)
		runRowAt(t, runner, id, 0)
		service.holderTakes()
		runRowAt(t, runner, id, 5*time.Minute)
		if keys := publishedKeys(listener); !slices.Equal(keys, []string{first, first}) {
			t.Fatalf("publishes under %v; want both attempts under %s", keys, first)
		}
		if _, kept := outboxRowOf(t, runner.pool, id); kept || !slices.Equal(service.takenKeys(), []string{first}) {
			t.Fatalf("the row is kept: %t, and the holder took %v; want the row finished and the message taken once, under %s", kept, service.takenKeys(), first)
		}
	})
	t.Run("a re-hold handed a key that names no outbox row", func(t *testing.T) {
		t.Parallel()
		runner, id, _ := queueWorkingArchitectsNotice(t, newListenerStandIn(t, 0, ""))
		const unread = "legion-outbox:x"
		reported := reportedNotice{issue: "LEGION-2", notice: record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"},
			key: unread, architect: mustClaimToken(t, "LEGION-1", claim.RoleArchitect)}
		err := runner.reholdNotice(ctx, reported, notify.ReasonReceiptTimeout, "ses_live")
		var copies, marks int
		if scan := runner.pool.QueryRow(ctx, `select (select count(*) from outbox where kind = 'notice' and id <> $1),
			(select count(*) from processed_events where source = $2)`, id, reholdMarks).Scan(&copies, &marks); scan != nil {
			t.Fatalf("read what the re-hold wrote: %v", scan)
		}
		if err == nil || !strings.Contains(err.Error(), unread) || copies != 0 || marks != 0 {
			t.Fatalf("the re-hold under %s answered %v and wrote %d copies and %d marks; want an error naming the key, and nothing written", unread, err, copies, marks)
		}
	})
}

// Every executor that publishes to a role publishes its row under the key the outbox's one publish
// path makes for it (record.SendKey), the row's key after the refusals stored on the row, and none
// under a key of its own: each row of refusalRows, and a re-held copy of a notice, run once with
// three refusals stored on its row, goes out under its key with :r3 after it. refusalRows holds
// every kind the lanes run that publishes to one role (record.OutboxKind.WaitsForRole), so a kind
// added to that list fails this test until somebody gives it a row, which
// TestEachSendAfterARefusalTakesANewKey then runs too. So does a mark that gives a role message or
// a notice a sender of its own, as Conflict does. The state lane's message is no role send, and
// keeps its head's own key whatever count the head holds.
func TestEveryExecutorPublishesThroughTheOneKeyRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stored := func(t *testing.T, runner *outbox, id int64) {
		t.Helper()
		if _, err := runner.pool.Exec(ctx, `update outbox set refusals = 3 where id = $1`, id); err != nil {
			t.Fatalf("store three refusals on row %d: %v", id, err)
		}
	}
	rows := append(slices.Clone(refusalRows),
		refusalRow{name: "a copy of an architect's notice", kind: record.OutboxKindNotice, queue: queueNoticeCopy})
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newListenerStandIn(t, 0, "")
			service := listener.answersAsRoleService(answeredTaken)
			runner, id, topic := row.queue(t, listener)
			want := record.AfterRefusals(publishKey(t, runner.pool, id), 3)
			stored(t, runner, id)
			targetTakes(t, listener, service, runner, row, topic)
			runRowAt(t, runner, id, 0)
			if published := listener.publishes(); len(published) != 1 || published[0].Topic != topic || published[0].DedupeKey != want {
				t.Fatalf("publishes = %+v, want the row's one publish to %s under %s", published, topic, want)
			}
			wantHeldDeliveryFinished(t, service, runner, row, topic, want)
		})
	}
	t.Run("the state lane's message", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		issue := stateIssue()
		ids := r.commit(t, r.records, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			issue.Phase = phase.Admitted
			_, err := seedIssueAt(ctx, tx, records, issue, phase.Admitted)
			return err
		})
		if len(ids) != 1 {
			t.Fatalf("UNKNOWN: the write queued the state rows %v, want one", ids)
		}
		stored(t, r.runner, ids[0])
		r.drain(t)
		want := r.key(t, ids[0])
		if published := statesPublished(t, r.publisher, 0); len(published) != 1 || published[0].key != want {
			t.Fatalf("state publishes = %+v, want the one message under %s, its head's own key", published, want)
		}
	})
	for kind, stored := range map[record.OutboxKind]reflect.Type{
		record.OutboxKindRoleMessage: reflect.TypeFor[record.RoleMessage](),
		record.OutboxKindNotice:      reflect.TypeFor[record.StoredNotice](),
	} {
		t.Run("each mark of a stored "+string(kind), func(t *testing.T) {
			t.Parallel()
			marked := map[string]bool{}
			for _, row := range refusalRows {
				if row.kind != kind {
					continue
				}
				runner, id, _ := row.queue(t, newListenerStandIn(t, 0, ""))
				payload := reflect.New(stored)
				if err := runner.pool.QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(payload.Interface()); err != nil {
					t.Fatalf("%s: read the payload of row %d: %v", row.name, id, err)
				}
				for i := range stored.NumField() {
					if field := payload.Elem().Field(i); field.Kind() == reflect.Pointer && !field.IsNil() {
						marked[stored.Field(i).Name] = true
					}
				}
			}
			for i := range stored.NumField() {
				if field := stored.Field(i); field.Type.Kind() == reflect.Pointer && !marked[field.Name] {
					t.Errorf("a %s marked %s has a sender of its own, and no row of refusalRows carries that mark: give it a row", kind, field.Name)
				}
			}
		})
	}
	held := map[record.OutboxKind]bool{}
	for _, row := range refusalRows {
		held[row.kind] = true
	}
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			if kind.WaitsForRole() && !held[kind] {
				t.Errorf("%s publishes to one role, and this test holds no row of it: give it a row", kind)
			}
		}
	}
}

func TestAGoalCheckRetriesARefusalUnderANewKeyWithItsCurrentPlan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	listener := newListenerStandIn(t, 0, "")
	service := listener.answersAsRoleService(refusedUnclaimed)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	runner := &outbox{log: quietLogger(), pool: pool, records: records, supervisor: sup, notices: listener.publisher,
		project: "legion", dispatchProject: "LEGION", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	now := time.Now().UTC().Truncate(time.Microsecond)
	opening := fmt.Sprintf("LEGION-1:1:%d", now.UnixMicro())
	const artifact = "0c34d00c-61b9-4844-be6c-1ef49e9b2d8f"
	putPlan := func(ctx context.Context, tx pgx.Tx, version int) error {
		return records.PutPlan(ctx, tx, record.PlanVersion{Issue: "LEGION-1", Generation: 1, Version: version,
			ArtifactID: artifact, Source: record.PlanSourceOwner, GivenAt: now}, nil, nil)
	}
	var id int64
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutGoalCheck(ctx, tx, record.GoalCheck{Issue: "LEGION-1", Opening: opening, Generation: 1,
			OpenedAt: now, DueAt: now.Add(time.Hour)}); err != nil {
			return err
		}
		if err := putPlan(ctx, tx, 7); err != nil {
			return err
		}
		var err error
		id, err = records.EnqueueID(ctx, tx, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: record.GoalCheckNotice,
			Role: claim.RoleArchitect, Reason: "Run the goal check.", GoalCheck: &record.NoticeGoalCheck{Opening: opening}}, now))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	first := publishKey(t, pool, id)
	runRowAt(t, runner, id, 0)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return putPlan(ctx, tx, 9)
	}); err != nil {
		t.Fatal(err)
	}
	service.holderTakes()
	runRowAt(t, runner, id, 5*time.Minute)
	second := record.AfterRefusals(first, 1)
	if keys := publishedKeys(listener); !slices.Equal(keys, []string{first, second}) {
		t.Fatalf("goal-check attempts used %v, want refused %s then fresh %s", keys, first, second)
	}
	if _, kept := outboxRowOf(t, pool, id); kept || !slices.Equal(service.takenKeys(), []string{second}) {
		t.Fatalf("goal-check row kept: %t, holder took %v; want row finished and only %s delivered", kept, service.takenKeys(), second)
	}
	for i, request := range listener.publishes() {
		var notice record.Notice
		if request.Payload == nil {
			t.Fatal("goal-check attempt has no notice payload")
		}
		if err := json.Unmarshal([]byte(*request.Payload), &notice); err != nil {
			t.Fatal(err)
		}
		version := []int{7, 9}[i]
		if notice.GoalCheck == nil || notice.GoalCheck.Opening != opening ||
			!strings.Contains(notice.Reason, fmt.Sprintf("--artifact %s --version %d", artifact, version)) {
			t.Fatalf("attempt %d notice = %+v, want opening %s and plan version %d", i+1, notice, opening, version)
		}
	}
}

func queueNoticeCopy(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	ctx := context.Background()
	runner, original, topic := queueNotice(t, listener, supervise.StateWorking, "ses_live")
	if _, err := runner.pool.Exec(ctx, `delete from outbox where id = $1`, original); err != nil {
		t.Fatalf("finish the architect's row %d: %v", original, err)
	}
	copied := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request", Resends: 1, ResendOf: original}
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-2", copied, time.Now()))
	var id int64
	if err := runner.pool.QueryRow(ctx, `select id from outbox where kind = 'notice' and (payload->>'resend_of')::bigint = $1`, original).Scan(&id); err != nil {
		t.Fatalf("read the copy of the architect's row %d: %v", original, err)
	}
	return runner, id, topic
}
