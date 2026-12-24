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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestEscalationNeverQueuesAControllerCopy(t *testing.T) {
	t.Parallel()
	board := escalationCustodyFixture{issues: map[string]dispatch.Issue{}}
	r := newEscalationRigOn(t, board)
	root := retroRunningTree()
	r.architect(root)
	board.record(root)
	issue := root
	issue.Key, issue.Parent, issue.Rank = "LEGION-209", &root.Key, "V"
	board.record(issue)
	architect := r.architect(issue)
	worker := noticeGrant(t, t.Context(), r.runner.supervisor, r.grants, issue, claim.RoleImplementer)
	resp := r.direct(worker, escalationRequestID, http.StatusForbidden)
	var failure api.Failure
	if err := json.Unmarshal(resp.Body.Bytes(), &failure); err != nil || failure.Code != "ARCHITECT_REQUIRED" {
		t.Fatalf("worker response = %s (%v), want ARCHITECT_REQUIRED", resp.Body, err)
	}
	if rows := outboxRows(t, r.runner.pool); rows != 0 {
		t.Fatalf("worker's refused escalation queued %d rows", rows)
	}

	r.direct(architect, escalationRequestID, http.StatusAccepted)
	r.direct(architect, escalationRequestID, http.StatusAccepted)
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
				reply := r.direct(grant, escalationRequestID, http.StatusBadRequest)
				if failure := escalationRefusal(t, reply, "Dispatch records no immediate parent"); failure.Code != "NO_PARENT" {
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
			r.direct(grant, escalationRequestID, http.StatusAccepted)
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

type escalationRig struct {
	t         *testing.T
	runner    *outbox
	publisher *holderPublisher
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
	return &escalationRig{t: t, runner: runner, publisher: publisher, grants: grants, handler: handler}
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

func (r *escalationRig) direct(grant, id string, want int) *httptest.ResponseRecorder {
	r.t.Helper()
	return r.post("/legion/v1/escalations", map[string]string{"grantId": grant, "requestId": id, "reason": escalationWords}, want)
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

func escalationRefusal(t *testing.T, resp *httptest.ResponseRecorder, prefix string) api.Failure {
	t.Helper()
	var failure api.Failure
	if err := json.Unmarshal(resp.Body.Bytes(), &failure); err != nil || !strings.HasPrefix(failure.Error, prefix) {
		t.Fatalf("refusal %s does not start with %q", resp.Body, prefix)
	}
	return failure
}

func TestAnEscalationWithNoParentArchitectToAddressIsRefused(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"root", "parentless child", "foreign parent", "unread issue"} {
		t.Run(boundary, func(t *testing.T) {
			board := escalationCustodyFixture{issues: map[string]dispatch.Issue{}}
			r := newEscalationRigOn(t, board)
			root := retroRunningTree()
			foreign := "OTHER-250"
			issue := root
			if boundary != "root" {
				putOutboxIssue(t, r.runner.pool, r.runner.records, root)
				issue.Key, issue.Rank = "LEGION-209", "V"
				if boundary == "foreign parent" {
					issue.Parent = &foreign
				}
			}
			if boundary != "unread issue" {
				board.record(issue)
			}
			status, code, message := http.StatusBadRequest, "NO_PARENT", "Dispatch records no immediate parent"
			switch boundary {
			case "foreign parent":
				code, message = "PARENT_IN_ANOTHER_PROJECT", "Dispatch records this issue or its immediate parent in another project"
			case "unread issue":
				status, code, message = http.StatusBadGateway, "DISPATCH_UNAVAILABLE", "could not read the parent architect"
			}
			grant := r.architect(issue)
			if failure := escalationRefusal(t, r.direct(grant, escalationRequestID, status), message); failure.Code != code {
				t.Fatalf("refusal = %q, want %q", failure.Code, code)
			}
			if rows := outboxRows(t, r.runner.pool); rows != 0 {
				t.Fatalf("refused parent queued %d rows; want none", rows)
			}
		})
	}
}

func TestAQueuedParentEscalationGoesToTheArchitectDispatchNamedAtSendTime(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"different parent", "Dispatch unreadable"} {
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
			r.direct(grant, escalationRequestID, http.StatusAccepted)
			rows := r.rows(record.OutboxKindNotice)
			if len(rows) != 1 {
				t.Fatalf("architect notices = %+v; want one parent escalation", rows)
			}
			if mode == "different parent" {
				replacement := root
				replacement.Key, replacement.Tree = "LEGION-210", "LEGION-210"
				r.architect(replacement)
				board.record(replacement)
				child.Parent = &replacement.Key
				board.record(child)
			} else {
				delete(board.issues, child.Key)
			}
			if err := r.runner.runRow(t.Context(), rows[0]); err != nil {
				t.Fatal(err)
			}
			_, sent := r.publisher.snapshot()
			if len(sent) != 1 || sent[0].topic != architectTopic(t, root.Key) ||
				!strings.Contains(sent[0].payload.(record.Notice).Reason, escalationWords) {
				t.Fatalf("delivered %+v; want the escalation once to the architect of %s, the parent Dispatch named when it was sent", sent, root.Key)
			}
			if left := outboxRows(t, r.runner.pool); left != 0 {
				t.Fatalf("%d outbox rows left; want the escalation row finished", left)
			}
		})
	}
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
