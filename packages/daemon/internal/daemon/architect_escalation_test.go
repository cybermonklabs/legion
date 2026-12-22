package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// An architect's escalation (api's escalate, POST /legion/v1/escalations) is queued as a controller
// notice of the architect's own issue, and the outbox publishes it to the project's controller on
// the controller's role topic: an escalation, with the architect's role and its words. The call
// sent again under its request id, as the legion tool's retry across a daemon restart sends it,
// queues nothing more, before the publish and after it, and a call under another id is an
// escalation of its own. Another role's grant is refused, and queues nothing.
//
// The control is the daemon before this route: the catch-all answers the architect's call 404,
// and nothing reaches the controller.
func TestAnArchitectsEscalationReachesTheControllerOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, listener := routedOutbox(t, &bytes.Buffer{}, time.Now)
	root := retroRunningTree()
	putOutboxIssue(t, runner.pool, runner.records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	grants := credential.New(nil)
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		Pool: runner.pool, Record: runner.records, Grants: grants, Log: quietLogger()}).Handler

	grantOf := func(role claim.Role) string { return noticeGrant(t, ctx, sup, grants, root, role) }
	const reason = "stop the implementer of LEGION-208: it rewrites the schema the spec keeps"
	escalate := func(grant, requestID string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]string{"grantId": grant, "requestId": requestID, "reason": reason, "to": "person"})
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/escalations", bytes.NewReader(body)))
		return recorder
	}
	queued := func() int { return outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindControllerNotice) }
	drain := func() { drainControllerNotices(t, runner) }
	const first, second = "0b6f3c1e-4a2d-4f8b-9c7e-1d2a3b4c5d6e", "7d1e2f3a-5b6c-4d7e-8f90-a1b2c3d4e5f6"

	refused := escalate(grantOf(claim.RoleImplementer), first)
	var failure api.Failure
	if err := json.Unmarshal(refused.Body.Bytes(), &failure); err != nil || refused.Code != http.StatusForbidden ||
		failure.Code != "ARCHITECT_REQUIRED" {
		t.Fatalf("the implementer's escalation = %d %s, want 403 ARCHITECT_REQUIRED", refused.Code, refused.Body)
	}
	if rows := queued(); rows != 0 {
		t.Fatalf("%d controller notices queued after the implementer's escalation, want none", rows)
	}

	architect := grantOf(claim.RoleArchitect)
	for attempt := range 2 {
		if answered := escalate(architect, first); answered.Code != http.StatusOK {
			t.Fatalf("attempt %d of the architect's escalation = %d %s, want 200", attempt+1, answered.Code, answered.Body)
		}
	}
	if rows := queued(); rows != 1 {
		t.Fatalf("%d controller notices queued after two attempts of one escalation, want one", rows)
	}
	drain()
	published := listener.publishes()
	if len(published) != 1 || published[0].Payload == nil {
		t.Fatalf("published %+v, want the escalation once, with a payload", published)
	}
	if want := notify.RoleTopicPrefix + string(claim.ControllerToken("legion")); published[0].Topic != want {
		t.Fatalf("the escalation was published to %s, want the controller's role topic %s", published[0].Topic, want)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(*published[0].Payload), &payload); err != nil {
		t.Fatalf("decode the published payload %q: %v", *published[0].Payload, err)
	}
	if payload["kind"] != string(record.ArchitectEscalationNotice) || payload["role"] != string(claim.RoleArchitect) ||
		payload["reason"] != reason || payload["class"] != string(record.ClassEscalation) || payload["origin"] != "daemon" {
		t.Fatalf("published the payload %s, want the architect's escalation with its words, as an escalation of the daemon's", *published[0].Payload)
	}

	if answered := escalate(architect, first); answered.Code != http.StatusOK {
		t.Fatalf("the escalation sent again after its publish = %d %s, want 200", answered.Code, answered.Body)
	}
	if rows := queued(); rows != 0 {
		t.Fatalf("%d controller notices queued by the escalation sent again after its publish, want none", rows)
	}
	if answered := escalate(architect, second); answered.Code != http.StatusOK {
		t.Fatalf("a second escalation = %d %s, want 200", answered.Code, answered.Body)
	}
	if rows := queued(); rows != 1 {
		t.Fatalf("%d controller notices queued by a second escalation, want one", rows)
	}
}

const escalationRequestID = "0b6f3c1e-4a2d-4f8b-9c7e-1d2a3b4c5d6e"
const escalationWords = "Decide whether the runner can change its network policy"
const escalationFailure = "runner exhausted"

type escalationRig struct {
	t         *testing.T
	runner    *outbox
	publisher *holderPublisher
	engine    *workflow.Engine
	grants    *credential.Grants
	handler   http.Handler
}

func newEscalationRig(t *testing.T) *escalationRig {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	publisher := &holderPublisher{}
	runner := &outbox{pool: pool, records: records, supervisor: sup, notices: publisher, log: quietLogger(),
		project: "legion", dispatchProject: "LEGION", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: steps}, quietLogger(), workflowtest.Core)
	grants := credential.New(nil)
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		Pool: pool, Record: records, Grants: grants, Steps: steps, Handlers: []intake.Handler{engine}, Log: quietLogger()}).Handler
	return &escalationRig{t: t, runner: runner, publisher: publisher, engine: engine, grants: grants, handler: handler}
}

func (r *escalationRig) architect(issue record.Issue) string {
	r.t.Helper()
	putOutboxIssue(r.t, r.runner.pool, r.runner.records, issue)
	return noticeGrant(r.t, r.t.Context(), r.runner.supervisor, r.grants, issue, claim.RoleArchitect)
}

func (r *escalationRig) post(path string, fields any, want int) *httptest.ResponseRecorder {
	r.t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		r.t.Fatal(err)
	}
	resp := httptest.NewRecorder()
	r.handler.ServeHTTP(resp, httptest.NewRequestWithContext(r.t.Context(), http.MethodPost, path, bytes.NewReader(body)))
	if resp.Code != want {
		r.t.Fatalf("POST %s = %d %s; want %d", path, resp.Code, resp.Body, want)
	}
	return resp
}

func (r *escalationRig) direct(grant, id, to string, want int) *httptest.ResponseRecorder {
	r.t.Helper()
	fields := map[string]string{"grantId": grant, "requestId": id, "reason": escalationWords}
	if to != "" {
		fields["to"] = to
	}
	return r.post("/legion/v1/escalations", fields, want)
}

func (r *escalationRig) retry(grant, issue, decision, to string, want int) *httptest.ResponseRecorder {
	r.t.Helper()
	fields := map[string]string{"grantId": grant, "issue": issue, "decision": decision, "reason": escalationWords}
	if to != "" {
		fields["to"] = to
	}
	return r.post("/legion/v1/phase/retry", fields, want)
}

func (r *escalationRig) rows(kind record.OutboxKind) []record.OutboxRow {
	r.t.Helper()
	rows, err := r.runner.listDue(r.t.Context(), "", []record.OutboxKind{kind}, time.Now())
	if err != nil {
		r.t.Fatal(err)
	}
	return rows
}

func (r *escalationRig) faults() []record.OperatorFault {
	r.t.Helper()
	var faults []record.OperatorFault
	err := store.Transact(r.t.Context(), r.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		faults, err = r.runner.records.OperatorFaults(ctx, tx, "LEGION", 10)
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return faults
}

func (r *escalationRig) assertControllerCopy(to string) {
	r.t.Helper()
	rows := r.rows(record.OutboxKindControllerNotice)
	if len(rows) != 1 {
		r.t.Fatalf("controller notices = %+v; want one legacy copy", rows)
	}
	var marked bool
	err := r.runner.pool.QueryRow(r.t.Context(), `select exists (
		select 1 from processed_events where source = $1 and event_id = $2
	)`, "routed-escalation:"+to, record.OutboxPublishKey(rows[0].ID, rows[0].CreatedAt)).Scan(&marked)
	if err != nil || !marked {
		r.t.Fatalf("controller copy %d: receipt for to=%s = %t, %v; want a receipt", rows[0].ID, to, marked, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rows[0].Payload, &fields); err != nil || fields["to"] != nil {
		r.t.Fatalf("controller copy payload = %s, %v; want no new to field", rows[0].Payload, err)
	}
}

func (r *escalationRig) apply(id string, fact intake.Fact) {
	r.t.Helper()
	result, err := intake.ApplyFact(r.t.Context(), r.runner.pool, "test", id, fact, r.engine)
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("%s: refusal %+v, error %v", id, result.Refusal, err)
	}
}

func (r *escalationRig) assertHold(issue string, wantPhase phase.Phase, wantReason string) {
	r.t.Helper()
	var at, reason string
	if err := r.runner.pool.QueryRow(r.t.Context(), "select phase, coalesce(hold_reason, '') from issues where key = $1", issue).Scan(&at, &reason); err != nil {
		r.t.Fatal(err)
	}
	if at != string(wantPhase) || reason != wantReason {
		r.t.Fatalf("%s stands in %s with hold reason %q; want %s, %q", issue, at, reason, wantPhase, wantReason)
	}
}

func (r *escalationRig) recordFailedWorker(issue record.Issue) {
	r.t.Helper()
	ctx := r.t.Context()
	st, err := store.Open(ctx, r.runner.pool.Config().ConnString())
	if err != nil {
		r.t.Fatal(err)
	}
	defer st.Close()
	token := mustClaimToken(r.t, issue.Key, claim.RoleImplementer)
	err = st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Issue: issue.Key, Tree: issue.Tree,
		Role: claim.RoleImplementer, State: supervise.StateFailed, Generation: 1, Failure: escalationFailure,
		FailureCause: supervise.CauseDied, FailedAt: time.Now().UTC()})
	if err != nil {
		r.t.Fatal(err)
	}
}

func escalationRefusal(t *testing.T, resp *httptest.ResponseRecorder, prefix string) api.Failure {
	t.Helper()
	var failure api.Failure
	if err := json.Unmarshal(resp.Body.Bytes(), &failure); err != nil || !strings.HasPrefix(failure.Error, prefix) {
		t.Fatalf("refusal %s does not start with %q", resp.Body, prefix)
	}
	return failure
}

func TestAHoldEscalatedToTheParentReachesTheParentArchitect(t *testing.T) {
	t.Parallel()
	r := newEscalationRig(t)
	root := retroRunningTree()
	rootGrant := r.architect(root)
	parent := root
	parent.Key, parent.Parent, parent.Rank = "LEGION-209", &root.Key, "V"
	parentGrant := r.architect(parent)
	child := parent
	child.Key, child.Parent, child.Rank = "LEGION-210", &parent.Key, "W"
	child.Phase = phase.Held
	child.Hold = &record.Hold{From: phase.Implementing}
	grant := r.architect(child)
	r.recordFailedWorker(child)
	escalationRefusal(t, r.retry(rootGrant, child.Key, "escalate", "parent", http.StatusBadRequest), "to cannot be parent:")

	r.retry(grant, child.Key, "escalate", "parent", http.StatusOK)
	repeated := r.retry(grant, child.Key, "escalate", "parent", http.StatusConflict)
	if failure := escalationRefusal(t, repeated, child.Key+" is already escalated."); failure.Code != "HOLD_ALREADY_ESCALATED" {
		t.Fatalf("repeat refusal = %+v; want HOLD_ALREADY_ESCALATED", failure)
	}
	r.assertHold(child.Key, phase.Held, "escalated")
	rows := r.rows(record.OutboxKindNotice)
	if len(rows) != 2 {
		t.Fatalf("architect notices = %+v; want one legacy held notice and one parent notice", rows)
	}
	for _, row := range rows {
		if err := r.runner.runRow(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	_, delivered := r.publisher.snapshot()
	var toParent, toChild int
	for _, delivery := range delivered {
		notice := delivery.payload.(record.Notice)
		switch delivery.topic {
		case architectTopic(t, parent.Key):
			toParent++
			if notice.Phase != phase.Implementing {
				t.Fatalf("parent notice = %+v; want implementing", notice)
			}
			for _, words := range []string{child.Key, "task ", escalationFailure, escalationWords} {
				if !strings.Contains(notice.Reason, words) {
					t.Fatalf("parent notice text %q does not contain %q", notice.Reason, words)
				}
			}
		case architectTopic(t, child.Key):
			toChild++
			if notice.Kind != "held" || notice.Escalation != escalationWords {
				t.Fatalf("child notice = %+v; want legacy held notice", notice)
			}
		default:
			t.Fatalf("unexpected architect topic %s", delivery.topic)
		}
	}
	if toParent != 1 || toChild != 1 {
		t.Fatalf("deliveries to parent = %d, to child = %d; want one each", toParent, toChild)
	}
	r.assertControllerCopy("parent")
	escalationRefusal(t, r.retry(parentGrant, child.Key, "escalate", "person", http.StatusConflict), child.Key+" is already escalated.")
	if asks := r.rows(record.OutboxKindPersonAsk); len(asks) != 0 {
		t.Fatalf("a refused second escalation queued asks: %+v", asks)
	}
	if rows := r.rows(record.OutboxKindNotice); len(rows) != 0 {
		t.Fatalf("architect notices after retrying the delivered escalation = %+v; want none", rows)
	}
}

func TestAnEscalationToAPersonOpensOneAsk(t *testing.T) {
	t.Parallel()
	r := newEscalationRig(t)
	root := retroRunningTree()
	grant := r.architect(root)
	r.direct(grant, strings.ToUpper(escalationRequestID), "person", http.StatusOK)
	r.direct(grant, escalationRequestID, "person", http.StatusOK)
	rows := r.rows(record.OutboxKindPersonAsk)
	if len(rows) != 1 || rows[0].Issue != root.Key {
		t.Fatalf("person asks = %+v; want one on %s", rows, root.Key)
	}
	payload, err := record.DecodeOutboxPayload(rows[0])
	if err != nil {
		t.Fatal(err)
	}
	ask := payload.(record.PersonAsk)
	for _, words := range []string{root.Key, escalationWords, escalationRequestID} {
		if !strings.Contains(ask.Question, words) {
			t.Fatalf("ask %q does not contain %q", ask.Question, words)
		}
	}
	// Changing the destination on a duplicate must not issue a second action.
	r.direct(grant, escalationRequestID, "operator", http.StatusOK)
	if faults := r.faults(); len(faults) != 0 {
		t.Fatalf("duplicate produced faults %+v", faults)
	}
	r.assertControllerCopy("person")
	r.assertHold(root.Key, phase.Implementing, "")
	var opened atomic.Int32
	dispatchAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Question string `json:"question"`
			AskedOf  string `json:"asked_of"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Errorf("decode Dispatch ask: %v", err)
		}
		if req.Method != http.MethodPost || req.URL.Path != "/api/v2/issues/"+root.Key+"/asks" || body.Question != ask.Question || body.AskedOf != "" {
			t.Errorf("Dispatch ask is %s %s %+v; want the persisted question on the issue for its default recipient", req.Method, req.URL.Path, body)
		}
		key := req.Header.Get(dispatch.IdempotencyKeyHeader)
		if key == "" {
			t.Error("Dispatch ask has no idempotency key")
		}
		w.Header().Set(dispatch.IdempotencyKeyHeader, key)
		w.Header().Set("Content-Type", "application/json")
		opened.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"3e58cbd3-d03a-4a7e-a02f-a368968e7878"}`))
	}))
	t.Cleanup(dispatchAPI.Close)
	r.runner.dispatch = dispatch.New(dispatchAPI.URL, dispatch.BearerTransport("fixture-token", nil))
	if err := r.runner.runRow(t.Context(), rows[0]); err != nil {
		t.Fatal(err)
	}
	r.direct(grant, escalationRequestID, "person", http.StatusOK)
	if left := outboxRowsOfKindAnywhere(t, r.runner.pool, record.OutboxKindPersonAsk); left != 0 || opened.Load() != 1 {
		t.Fatalf("asks left = %d, opened = %d; want the one delivery removed with no new row", left, opened.Load())
	}
}

func TestAnEscalationToTheOperatorIsOneFault(t *testing.T) {
	t.Parallel()
	r := newEscalationRig(t)
	root := retroRunningTree()
	grant := r.architect(root)
	for _, target := range []string{"person", "operator"} {
		resp := r.post("/legion/v1/escalations", map[string]string{"grantId": grant, "requestId": escalationRequestID,
			"to": target, "reason": strings.Repeat("x", 32001)}, http.StatusBadRequest)
		escalationRefusal(t, resp, "reason ")
	}
	if rows, faults := outboxRows(t, r.runner.pool), r.faults(); rows != 0 || len(faults) != 0 {
		t.Fatalf("refused reasons changed the record: %d rows, faults %+v", rows, faults)
	}
	for range 2 {
		r.direct(grant, escalationRequestID, "operator", http.StatusOK)
	}
	faults := r.faults()
	if len(faults) != 1 || faults[0].Issue != root.Key || faults[0].Kind != "escalation" || faults[0].Evidence.Role != claim.RoleArchitect {
		t.Fatalf("faults = %+v; want one escalation by %s's architect", faults, root.Key)
	}
	posts := r.rows(record.OutboxKindDispatchMessage)
	if len(posts) != 1 || posts[0].Issue != root.Key {
		t.Fatalf("issue posts = %+v; want one post on %s", posts, root.Key)
	}
	payload, err := record.DecodeOutboxPayload(posts[0])
	if err != nil {
		t.Fatal(err)
	}
	posted := payload.(record.MessagePost)
	for _, words := range []string{root.Key, escalationWords, escalationRequestID} {
		if !strings.Contains(faults[0].Evidence.Reason, words) || !strings.Contains(posted.Body, words) {
			t.Fatalf("fault and issue post must include %q: %+v, %+v", words, faults[0].Evidence, posted)
		}
	}
	r.assertControllerCopy("operator")
	r.assertHold(root.Key, phase.Implementing, "")
}

func TestARootArchitectCannotEscalateToAParent(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"root", "parentless child", "parent in another tree", "self parent", "missing parent"} {
		t.Run(boundary, func(t *testing.T) {
			r := newEscalationRig(t)
			root := retroRunningTree()
			other := root
			other.Key, other.Tree = "LEGION-250", "LEGION-250"
			putOutboxIssue(t, r.runner.pool, r.runner.records, other)
			issue := root
			if boundary == "root" {
				issue.Parent = &other.Key
			} else {
				putOutboxIssue(t, r.runner.pool, r.runner.records, root)
				issue.Key, issue.Rank = "LEGION-209", "V"
				switch boundary {
				case "parent in another tree":
					issue.Parent = &other.Key
				case "self parent":
					issue.Parent = &issue.Key
				case "missing parent":
					missing := "LEGION-251"
					issue.Parent = &missing
				}
			}
			issue.Phase = phase.Held
			issue.Hold = &record.Hold{From: phase.Implementing}
			grant := r.architect(issue)
			for _, resp := range []*httptest.ResponseRecorder{
				r.direct(grant, escalationRequestID, "parent", http.StatusBadRequest),
				r.retry(grant, issue.Key, "escalate", "parent", http.StatusBadRequest),
			} {
				failure := escalationRefusal(t, resp, "to cannot be parent:")
				if !strings.Contains(failure.Error, "person or operator") {
					t.Fatalf("refusal omits the alternatives: %s", resp.Body)
				}
			}
			r.assertHold(issue.Key, phase.Held, "")
			if rows, faults := outboxRows(t, r.runner.pool), r.faults(); rows != 0 || len(faults) != 0 {
				t.Fatalf("refused parent changed the record: %d rows, faults %+v", rows, faults)
			}
			// The refused request must not spend its request ID.
			r.direct(grant, escalationRequestID, "person", http.StatusOK)
			if rows := r.rows(record.OutboxKindPersonAsk); len(rows) != 1 {
				t.Fatalf("asks after correcting to = %+v; want one", rows)
			}
		})
	}
}

func TestAQueuedParentEscalationDoesNotReturnToItsArchitectAfterTreeChanges(t *testing.T) {
	t.Parallel()
	r := newEscalationRig(t)
	root := retroRunningTree()
	r.architect(root)
	child := root
	child.Key, child.Parent, child.Rank = "LEGION-209", &root.Key, "V"
	grant := r.architect(child)
	r.direct(grant, escalationRequestID, "parent", http.StatusOK)
	rows := r.rows(record.OutboxKindNotice)
	if len(rows) != 1 {
		t.Fatalf("architect notices = %+v; want one parent escalation", rows)
	}
	// The route accepted a child, but the same issue can be a tree root by delivery.
	if _, err := r.runner.pool.Exec(t.Context(), "update issues set tree = key, parent = null where key = $1", child.Key); err != nil {
		t.Fatal(err)
	}
	if err := r.runner.runRow(t.Context(), rows[0]); err != nil {
		t.Fatal(err)
	}
	if _, delivered := r.publisher.snapshot(); len(delivered) != 0 {
		t.Fatalf("a parent escalation under a now-root issue published %+v; want no delivery", delivered)
	}
	var lastError string
	if err := r.runner.pool.QueryRow(t.Context(), "select last_error from outbox where id = $1", rows[0].ID).Scan(&lastError); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastError, "has no parent in its tree") {
		t.Fatalf("parent escalation retained for %q; want its parent lookup failure", lastError)
	}
}

func TestAPhaseRetryEscalationCarriesItsTarget(t *testing.T) {
	t.Parallel()
	r := newEscalationRig(t)
	root := retroRunningTree()
	root.Phase = phase.Held
	root.Hold = &record.Hold{From: phase.Implementing}
	grant := r.architect(root)
	r.recordFailedWorker(root)
	for _, resp := range []*httptest.ResponseRecorder{
		r.direct(grant, escalationRequestID, "", http.StatusBadRequest),
		r.direct(grant, escalationRequestID, "controller", http.StatusBadRequest),
		r.retry(grant, root.Key, "escalate", "", http.StatusBadRequest),
		r.retry(grant, root.Key, "escalate", "controller", http.StatusBadRequest),
		r.post("/legion/v1/phase/retry", map[string]any{"grantId": grant, "issue": root.Key, "decision": "escalate", "to": 1}, http.StatusBadRequest),
	} {
		escalationRefusal(t, resp, "to ")
	}
	for _, to := range []any{"person", "", nil} {
		resp := r.post("/legion/v1/phase/retry", map[string]any{"grantId": grant, "issue": root.Key, "decision": "retry", "to": to}, http.StatusBadRequest)
		escalationRefusal(t, resp, "omit to ")
	}
	r.assertHold(root.Key, phase.Held, "")
	if rows, faults := outboxRows(t, r.runner.pool), r.faults(); rows != 0 || len(faults) != 0 {
		t.Fatalf("invalid target changed the record: %d rows, faults %+v", rows, faults)
	}
	r.retry(grant, root.Key, "escalate", "person", http.StatusOK)
	escalationRefusal(t, r.retry(grant, root.Key, "escalate", "operator", http.StatusConflict), root.Key+" is already escalated.")
	rows := r.rows(record.OutboxKindPersonAsk)
	if len(rows) != 1 || rows[0].Issue != root.Key || len(r.faults()) != 0 {
		t.Fatalf("first hold: asks %+v, faults %+v; want one ask and no fault", rows, r.faults())
	}
	payload, err := record.DecodeOutboxPayload(rows[0])
	if err != nil {
		t.Fatal(err)
	}
	question := payload.(record.PersonAsk).Question
	for _, words := range []string{root.Key, "task ", "implementing", escalationFailure, escalationWords} {
		if !strings.Contains(question, words) {
			t.Fatalf("ask %q does not contain %q", question, words)
		}
	}
	r.retry(grant, root.Key, "retry", "", http.StatusOK)
	r.assertHold(root.Key, phase.Implementing, "")
	r.apply("implementer-failed-again", intake.ClaimFailed{Issue: root.Key, Role: claim.RoleImplementer})
	r.retry(grant, root.Key, "escalate", "person", http.StatusOK)
	rows = r.rows(record.OutboxKindPersonAsk)
	if len(rows) != 2 || bytes.Equal(rows[0].Payload, rows[1].Payload) {
		t.Fatalf("asks after a later hold in the same phase = %+v; want a new ask", rows)
	}
	var first, second record.PersonAsk
	if err := json.Unmarshal(rows[0].Payload, &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rows[1].Payload, &second); err != nil {
		t.Fatal(err)
	}
	if first.Episode == second.Episode {
		t.Fatalf("later hold reused episode %q", first.Episode)
	}
}

// noticeGrant brings up role's claim on root and mints the grant its notice route redeems.
func noticeGrant(t *testing.T, ctx context.Context, sup *supervisor, grants *credential.Grants, root record.Issue, role claim.Role) string {
	t.Helper()
	token := mustClaimToken(t, root.Key, role)
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Tree, Issue: root.Key,
		Role: role, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the %s's claim: %v", role, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn the %s: %v", role, err)
	}
	readyUpAs(ctx, t, machine, token, "ses-"+root.Key+"-"+string(role))
	grant, err := grants.Mint(machine.Claim())
	if err != nil {
		t.Fatalf("mint the %s's grant: %v", role, err)
	}
	return grant.ID
}

func drainControllerNotices(t *testing.T, runner *outbox) {
	t.Helper()
	ctx := context.Background()
	rows, err := runner.listDue(ctx, "", []record.OutboxKind{record.OutboxKindControllerNotice}, time.Now().UTC())
	if err != nil {
		t.Fatalf("list the due controller notices: %v", err)
	}
	for _, row := range rows {
		if err := runner.runRow(ctx, row); err != nil {
			t.Fatalf("run the controller notice row %d: %v", row.ID, err)
		}
	}
}
