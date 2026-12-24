package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAnArchitectEscalationReachesTheParentCustodyAndNoController(t *testing.T) {
	t.Parallel()
	r := newEscalationRig(t)
	root := retroRunningTree()
	r.architect(root)
	child := root
	child.Key, child.Parent, child.Rank = "LEGION-209", &root.Key, "V"
	grant := r.architect(child)
	worker := noticeGrant(t, t.Context(), r.runner.supervisor, r.grants, child, claim.RoleImplementer)
	if failure := escalationRefusal(t, r.direct(worker, escalationRequestID, "parent", http.StatusForbidden), ""); failure.Code != "ARCHITECT_REQUIRED" {
		t.Fatalf("worker escalation = %+v; want ARCHITECT_REQUIRED", failure)
	}
	for _, id := range []string{strings.ToUpper(escalationRequestID), escalationRequestID} {
		r.direct(grant, id, "parent", http.StatusOK)
	}
	rows := r.rows(record.OutboxKindNotice)
	if len(rows) != 1 {
		t.Fatalf("parent escalation rows = %+v; want one for the repeated request", rows)
	}
	r.assertNoControllerCopy()
	if err := r.runner.runRow(t.Context(), rows[0]); err != nil {
		t.Fatal(err)
	}
	_, delivered := r.publisher.snapshot()
	if len(delivered) != 1 || delivered[0].topic != architectTopic(t, root.Key) {
		t.Fatalf("delivered %+v; want the child's escalation once to the parent", delivered)
	}
	if notice, ok := delivered[0].payload.(record.Notice); !ok || !strings.Contains(notice.Reason, escalationWords) {
		t.Fatalf("published %+v; want the architect's words", delivered[0].payload)
	}
	r.direct(grant, escalationRequestID, "parent", http.StatusOK)
	if rows := r.rows(record.OutboxKindNotice); len(rows) != 0 {
		t.Fatalf("retry after delivery left %+v; want no second notice", rows)
	}
	r.assertNoControllerCopy()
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
	board := fixtureEscalationBoard(t, func(key string) (record.Issue, int) {
		var row record.Issue
		err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			shown, err := records.Issue(ctx, tx, key)
			if shown != nil {
				row = *shown
			}
			return err
		})
		if err != nil || row.Key == "" {
			return record.Issue{}, http.StatusServiceUnavailable
		}
		return row, http.StatusOK
	})
	runner := &outbox{pool: pool, records: records, supervisor: sup, notices: publisher, log: quietLogger(),
		project: "legion", dispatchProject: "LEGION", dispatch: board, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: steps}, quietLogger(), workflowtest.Core)
	grants := credential.New(nil)
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		Pool: pool, Record: records, Grants: grants, Steps: steps, Handlers: []intake.Handler{engine}, Dispatch: board, Log: quietLogger()}).Handler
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

func (r *escalationRig) assertNoControllerCopy() {
	r.t.Helper()
	if rows := r.rows(record.OutboxKindControllerNotice); len(rows) != 0 {
		r.t.Fatalf("controller notices = %+v; want no escalation copy", rows)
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
	r.assertNoControllerCopy()
	escalationRefusal(t, r.retry(parentGrant, child.Key, "escalate", "person", http.StatusBadRequest), "to must be parent")
	if asks := r.rows(record.OutboxKindPersonAsk); len(asks) != 0 {
		t.Fatalf("a refused second escalation queued asks: %+v", asks)
	}
	if rows := r.rows(record.OutboxKindNotice); len(rows) != 0 {
		t.Fatalf("architect notices after retrying the delivered escalation = %+v; want none", rows)
	}
}

func TestAnEscalationToAPersonIsRefusedWithoutAnAsk(t *testing.T) {
	t.Parallel()
	r := newEscalationRig(t)
	root := retroRunningTree()
	root.Phase, root.Hold = phase.Held, &record.Hold{From: phase.Implementing}
	grant := r.architect(root)
	escalationRefusal(t, r.direct(grant, escalationRequestID, "person", http.StatusBadRequest), "to must be parent")
	escalationRefusal(t, r.retry(grant, root.Key, "escalate", "person", http.StatusBadRequest), "to must be parent")
	r.assertHold(root.Key, phase.Held, "")
	if got := outboxRows(t, r.runner.pool); got != 0 {
		t.Fatalf("refused escalations left %d rows; want no notice or ask", got)
	}
}

func TestAnOperatorTargetIsRefused(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("held=%t", held), func(t *testing.T) {
			r := newEscalationRig(t)
			issue := retroRunningTree()
			if held {
				issue.Phase = phase.Held
				issue.Hold = &record.Hold{From: phase.Implementing}
			}
			grant := r.architect(issue)
			var resp *httptest.ResponseRecorder
			if held {
				resp = r.retry(grant, issue.Key, "escalate", "operator", http.StatusBadRequest)
			} else {
				resp = r.direct(grant, escalationRequestID, "operator", http.StatusBadRequest)
			}
			if failure := escalationRefusal(t, resp, "to must be parent"); failure.Code != "INVALID_ESCALATION_TARGET" {
				t.Fatalf("refusal code = %q; want INVALID_ESCALATION_TARGET", failure.Code)
			}
			if rows := outboxRows(t, r.runner.pool); rows != 0 {
				t.Fatalf("refused operator target queued %d rows; want none", rows)
			}
		})
	}
}

func TestARootArchitectCannotEscalateToAParent(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"root", "parentless child", "self parent", "missing parent"} {
		t.Run(boundary, func(t *testing.T) {
			r := newEscalationRig(t)
			root := retroRunningTree()
			issue := root
			if boundary != "root" {
				putOutboxIssue(t, r.runner.pool, r.runner.records, root)
				issue.Key, issue.Rank = "LEGION-209", "V"
				switch boundary {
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
			wantStatus := http.StatusBadRequest
			if boundary == "missing parent" {
				wantStatus = http.StatusBadGateway
			}
			for _, resp := range []*httptest.ResponseRecorder{
				r.direct(grant, escalationRequestID, "parent", wantStatus),
				r.retry(grant, issue.Key, "escalate", "parent", wantStatus),
			} {
				var failure api.Failure
				if err := json.Unmarshal(resp.Body.Bytes(), &failure); err != nil || failure.Code == "" {
					t.Fatalf("read the custody refusal %s: %v", resp.Body, err)
				}
			}
			r.assertHold(issue.Key, phase.Held, "")
			if rows := outboxRows(t, r.runner.pool); rows != 0 {
				t.Fatalf("refused parent queued %d rows; want none", rows)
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
	if rows := r.rows(record.OutboxKindRoleMessage); len(rows) != 1 || rows[0].Issue != child.Key {
		t.Fatalf("queued reports = %+v; want a terminal report for the source architect", rows)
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
	if rows := outboxRows(t, r.runner.pool); rows != 0 {
		t.Fatalf("invalid target queued %d rows; want none", rows)
	}
	r.retry(grant, root.Key, "retry", "", http.StatusOK)
	r.assertHold(root.Key, phase.Implementing, "")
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
