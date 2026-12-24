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

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestEscalationNeverQueuesAControllerCopy(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"direct", "held"} {
		t.Run(mode, func(t *testing.T) {
			board := escalationCustodyFixture{issues: map[string]dispatch.Issue{}}
			r := newEscalationRigOn(t, board)
			root := retroRunningTree()
			r.architect(root)
			board.record(root)
			issue := root
			issue.Key, issue.Parent, issue.Rank = "LEGION-209", &root.Key, "V"
			if mode == "held" {
				issue.Phase = phase.Held
				issue.Hold = &record.Hold{From: phase.Implementing}
			}
			board.record(issue)
			architect := r.architect(issue)
			worker := noticeGrant(t, t.Context(), r.runner.supervisor, r.grants, issue, claim.RoleImplementer)
			call := func(grant string, want int) *httptest.ResponseRecorder {
				if mode == "held" {
					return r.retry(grant, issue.Key, "escalate", "parent", want)
				}
				return r.direct(grant, escalationRequestID, "parent", want)
			}
			resp := call(worker, http.StatusForbidden)
			var failure api.Failure
			if err := json.Unmarshal(resp.Body.Bytes(), &failure); err != nil || failure.Code != "ARCHITECT_REQUIRED" {
				t.Fatalf("worker response = %s (%v), want ARCHITECT_REQUIRED", resp.Body, err)
			}
			if rows := outboxRows(t, r.runner.pool); rows != 0 {
				t.Fatalf("worker's refused escalation queued %d rows", rows)
			}

			call(architect, http.StatusAccepted)
			call(architect, http.StatusAccepted)
			var parents int
			for _, row := range r.rows(record.OutboxKindNotice) {
				payload, err := record.DecodeOutboxPayload(row)
				if err != nil {
					t.Fatal(err)
				}
				if notice := payload.(record.Notice); notice.Kind == record.ParentEscalationNotice {
					if notice.Claim != mustClaimToken(t, root.Key, claim.RoleArchitect) {
						t.Fatalf("parent escalation addresses %s, want architect of %s", notice.Claim, root.Key)
					}
					parents++
				}
			}
			if parents != 1 {
				t.Fatalf("submitting a parent escalation twice queued %d parent notices; want one", parents)
			}
			r.assertNoControllerCopy()
		})
	}
}

func TestAnArchitectEscalationReachesTheParentCustodyAndNoController(t *testing.T) {
	t.Parallel()
	base, token := startScratchDispatch(t)
	rootKey := createScratchDispatchIssue(t, base, "legion")
	board := dispatch.New(base, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
	patch := func(key string, fields map[string]any) {
		t.Helper()
		if status, body := dispatchAnswerWith(t, base, http.MethodPatch, "/api/v2/issues/"+key, fields,
			signedInAsThePerson); status != http.StatusOK {
			t.Fatalf("update %s in Dispatch: %d %s", key, status, body)
		}
	}
	makeChild := func(parent, title string) string {
		t.Helper()
		code, body := dispatchAnswerWith(t, base, http.MethodPost, "/api/v2/issues",
			map[string]string{"project": "LEGION", "parent": parent, "title": title}, signedInAsThePerson)
		var child struct{ Key string }
		if err := json.Unmarshal(body, &child); err != nil || code != http.StatusCreated || child.Key == "" {
			t.Fatalf("create %s in Dispatch: %d %s (%v)", title, code, body, err)
		}
		patch(child.Key, map[string]any{"status": "in_progress"})
		return child.Key
	}
	patch(rootKey, map[string]any{"status": "in_progress"})
	oldKey := makeChild(rootKey, "The old parent")
	newKey := makeChild(rootKey, "The current parent")
	childKey := makeChild(oldKey, "The child with the fault")
	patch(childKey, map[string]any{"parent": newKey})
	childRow, err := board.IssueRow(t.Context(), childKey)
	if err != nil || childRow.Parent == nil || *childRow.Parent != newKey {
		t.Fatalf("Dispatch custody fixture: %s has parent %v, want %s (%v)", childKey, childRow.Parent, newKey, err)
	}

	for _, mode := range []string{"live", "unclaimed", "detached"} {
		t.Run(mode, func(t *testing.T) {
			r := newEscalationRigOn(t, board)
			root := retroRunningTree()
			root.Key, root.Tree = rootKey, rootKey
			r.architect(root)
			old := root
			old.Key, old.Parent, old.Rank = oldKey, &rootKey, "V"
			r.architect(old)
			current := root
			current.Key, current.Parent, current.Rank = newKey, &rootKey, "W"
			publish := func(key string, holders ...dispatch.RoleHolder) {
				t.Helper()
				if err := board.PutRoleHolders(t.Context(), key, holders); err != nil {
					t.Fatalf("publish Dispatch custody for %s: %v", key, err)
				}
			}
			registerHolder := func(key string) {
				t.Helper()
				publish(key, dispatch.RoleHolder{Role: "architect", Session: "ses-" + key + "-architect",
					Claim: string(mustClaimToken(t, key, claim.RoleArchitect))})
			}
			registerHolder(rootKey)
			registerHolder(oldKey)
			if mode == "live" {
				r.architect(current)
				registerHolder(newKey)
			} else {
				putOutboxIssue(t, r.runner.pool, r.runner.records, current)
				publish(newKey)
			}

			child := root
			child.Key, child.Parent, child.Rank = childKey, &oldKey, "X"
			grant := r.architect(child)
			if mode == "detached" {
				patch(childKey, map[string]any{"parent": nil})
				reply := r.direct(grant, escalationRequestID, "parent", http.StatusBadRequest)
				if failure := escalationRefusal(t, reply, "to cannot be parent:"); failure.Code != "NO_PARENT" {
					t.Fatalf("detached issue refusal = %q, want NO_PARENT", failure.Code)
				}
				if rows := outboxRows(t, r.runner.pool); rows != 0 {
					t.Fatalf("ineligible immediate parent queued %d rows; want no ancestor notice or person ask", rows)
				}
				return
			}
			want := architectTopic(t, newKey)
			if mode == "unclaimed" {
				r.publisher.setAbsent(want)
			}
			r.direct(grant, escalationRequestID, "parent", http.StatusAccepted)
			if copies := r.rows(record.OutboxKindControllerNotice); len(copies) != 0 {
				t.Fatalf("parent escalation queued a controller copy: %+v", copies)
			}
			rows := r.rows(record.OutboxKindNotice)
			if len(rows) != 1 {
				t.Fatalf("accepted parent escalation queued %+v; want one notice", rows)
			}
			if err := r.runner.runRow(t.Context(), rows[0]); err != nil {
				t.Fatal(err)
			}
			_, sent := r.publisher.snapshot()
			if mode == "unclaimed" {
				if len(sent) != 0 || outboxRowsOfKindAnywhere(t, r.runner.pool, record.OutboxKindNotice) != 1 {
					t.Fatalf("unclaimed immediate parent: published %+v; want the action retained without another recipient", sent)
				}
				return
			}
			if len(sent) != 1 || sent[0].topic != want {
				t.Fatalf("Dispatch named %s parent of %s, stale daemon parent %s; delivered %+v, want %s once", newKey, childKey, oldKey, sent, want)
			}
		})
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
	return newEscalationRigOn(t, nil)
}

func newEscalationRigOn(t *testing.T, board dispatch.Client) *escalationRig {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	publisher := &holderPublisher{}
	runner := &outbox{pool: pool, records: records, supervisor: sup, notices: publisher, log: quietLogger(),
		project: "legion", dispatchProject: "LEGION", now: time.Now, dispatch: board, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: steps}, quietLogger(), workflowtest.Core)
	grants := credential.New(nil)
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		Pool: pool, Record: records, Dispatch: board, Grants: grants, Steps: steps, Handlers: []intake.Handler{engine}, Log: quietLogger()}).Handler
	return &escalationRig{t: t, runner: runner, publisher: publisher, engine: engine, grants: grants, handler: handler}
}

type escalationCustodyFixture struct {
	dispatch.Client
	issues map[string]dispatch.Issue
}

func (f escalationCustodyFixture) CustodyIssue(_ context.Context, key string) (dispatch.Issue, error) {
	issue, ok := f.issues[key]
	if !ok {
		return dispatch.Issue{}, fmt.Errorf("cannot read %s", key)
	}
	return issue, nil
}

func (f escalationCustodyFixture) CustodyHolders(_ context.Context, key string) ([]dispatch.RoleHolder, error) {
	return []dispatch.RoleHolder{{Role: "architect", Claim: "legion-legion-" + strings.ToLower(key) + "-architect",
		Session: "ses-" + key + "-architect"}}, nil
}

func (f escalationCustodyFixture) record(issue record.Issue) {
	f.issues[issue.Key] = dispatch.Issue{Key: issue.Key, Project: issue.Project, Parent: issue.Parent, Status: issue.Status}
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
	if decision == "escalate" {
		fields["requestId"] = escalationRequestID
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
	if got := outboxRowsOfKindAnywhere(r.t, r.runner.pool, record.OutboxKindControllerNotice); got != 0 {
		r.t.Fatalf("escalation queued %d controller notices; want none", got)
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
	board := escalationCustodyFixture{issues: map[string]dispatch.Issue{}}
	r := newEscalationRigOn(t, board)
	root := retroRunningTree()
	rootGrant := r.architect(root)
	parent := root
	parent.Key, parent.Parent, parent.Rank = "LEGION-209", &root.Key, "V"
	r.architect(parent)
	child := parent
	child.Key, child.Parent, child.Rank = "LEGION-210", &parent.Key, "W"
	child.Phase = phase.Held
	child.Hold = &record.Hold{From: phase.Implementing}
	board.record(root)
	board.record(parent)
	board.record(child)
	grant := r.architect(child)
	r.recordFailedWorker(child)
	escalationRefusal(t, r.retry(rootGrant, child.Key, "escalate", "parent", http.StatusBadRequest), "to cannot be parent:")

	for range 2 {
		r.retry(grant, child.Key, "escalate", "parent", http.StatusAccepted)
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
	if rows := r.rows(record.OutboxKindNotice); len(rows) != 0 {
		t.Fatalf("architect notices after retrying the delivered escalation = %+v; want none", rows)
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
	for _, boundary := range []string{"root", "parentless child", "foreign parent", "self parent", "unread parent"} {
		t.Run(boundary, func(t *testing.T) {
			board := escalationCustodyFixture{issues: map[string]dispatch.Issue{}}
			r := newEscalationRigOn(t, board)
			root := retroRunningTree()
			foreign := "OTHER-250"
			issue := root
			if boundary != "root" {
				putOutboxIssue(t, r.runner.pool, r.runner.records, root)
				issue.Key, issue.Rank = "LEGION-209", "V"
				switch boundary {
				case "foreign parent":
					issue.Parent = &foreign
				case "self parent":
					issue.Parent = &issue.Key
				case "unread parent":
					missing := "LEGION-251"
					issue.Parent = &missing
				}
			}
			issue.Phase = phase.Held
			issue.Hold = &record.Hold{From: phase.Implementing}
			board.record(issue)
			status := http.StatusBadRequest
			message := "to cannot be parent:"
			code := "INVALID_ESCALATION_TARGET"
			switch boundary {
			case "root", "parentless child":
				code = "NO_PARENT"
			case "unread parent":
				status, code, message = http.StatusBadGateway, "DISPATCH_UNAVAILABLE", "could not read the parent architect"
			}
			grant := r.architect(issue)
			for _, resp := range []*httptest.ResponseRecorder{
				r.direct(grant, escalationRequestID, "parent", status),
				r.retry(grant, issue.Key, "escalate", "parent", status),
			} {
				if failure := escalationRefusal(t, resp, message); failure.Code != code {
					t.Fatalf("refusal = %q, want %q", failure.Code, code)
				}
			}
			r.assertHold(issue.Key, phase.Held, "")
			if rows := outboxRows(t, r.runner.pool); rows != 0 {
				t.Fatalf("refused parent queued %d rows; want none", rows)
			}
		})
	}
}

func TestAQueuedParentEscalationEndsWithAReportWhenCustodyChanges(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"parent removed", "different parent"} {
		t.Run(mode, func(t *testing.T) {
			board := escalationCustodyFixture{issues: map[string]dispatch.Issue{}}
			r := newEscalationRigOn(t, board)
			root := retroRunningTree()
			r.architect(root)
			child := root
			child.Key, child.Parent, child.Rank = "LEGION-209", &root.Key, "V"
			board.record(root)
			board.record(child)
			grant := r.architect(child)
			r.direct(grant, escalationRequestID, "parent", http.StatusAccepted)
			rows := r.rows(record.OutboxKindNotice)
			if len(rows) != 1 {
				t.Fatalf("architect notices = %+v; want one parent escalation", rows)
			}
			child.Parent = nil
			want := "no longer has a parent"
			if mode == "different parent" {
				replacement := root
				replacement.Key, replacement.Tree = "LEGION-210", "LEGION-210"
				r.architect(replacement)
				board.record(replacement)
				child.Parent = &replacement.Key
				want = "now names LEGION-210"
			}
			board.record(child)
			if err := r.runner.runRow(t.Context(), rows[0]); err != nil {
				t.Fatal(err)
			}
			if _, delivered := r.publisher.snapshot(); len(delivered) != 0 {
				t.Fatalf("parent escalation after a custody change published %+v; want no delivery", delivered)
			}
			if outstanding := outboxRowsOfKindAnywhere(t, r.runner.pool, record.OutboxKindNotice); outstanding != 0 {
				t.Errorf("old parent still has %d escalation rows; want none", outstanding)
			}
			messages := r.rows(record.OutboxKindRoleMessage)
			if len(messages) != 1 {
				t.Fatalf("source reports = %+v; want one end-of-delivery report", messages)
			}
			if err := r.runner.runRow(t.Context(), messages[0]); err != nil {
				t.Fatal(err)
			}
			_, sent := r.publisher.snapshot()
			if len(sent) != 1 || sent[0].topic != architectTopic(t, child.Key) ||
				!strings.Contains(sent[0].payload.(string), want) {
				t.Fatalf("source architect got %+v; want a report containing %q", sent, want)
			}
		})
	}
}

func TestAPhaseRetryRequiresTheEscalationCallIDOnlyForEscalation(t *testing.T) {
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
	for _, tc := range []struct {
		decision string
		id       any
		message  string
	}{
		{"escalate", nil, "requestId must be a UUID"},
		{"escalate", "bad", "requestId must be a UUID"},
		{"retry", escalationRequestID, "omit requestId"},
	} {
		fields := map[string]any{"grantId": grant, "issue": root.Key, "decision": tc.decision, "requestId": tc.id}
		if tc.decision == "escalate" {
			fields["to"] = "parent"
		}
		reply := r.post("/legion/v1/phase/retry", fields, http.StatusBadRequest)
		if failure := escalationRefusal(t, reply, tc.message); failure.Code != "INVALID_REQUEST_ID" {
			t.Errorf("refusal = %q, want INVALID_REQUEST_ID", failure.Code)
		}
	}
	r.assertHold(root.Key, phase.Held, "")
	if rows := outboxRows(t, r.runner.pool); rows != 0 {
		t.Fatalf("invalid target queued %d rows; want none", rows)
	}
	r.retry(grant, root.Key, "retry", "", http.StatusOK)
	r.assertHold(root.Key, phase.Implementing, "")
}

func noticeGrant(t *testing.T, ctx context.Context, sup *supervisor, grants *credential.Grants, root record.Issue, role claim.Role) string {
	t.Helper()
	token, err := claim.NewToken(sup.project, root.Key, role)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: sup.project, Tree: root.Tree, Issue: root.Key,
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
