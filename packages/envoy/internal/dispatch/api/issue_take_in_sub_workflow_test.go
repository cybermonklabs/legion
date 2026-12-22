package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The same operation must not move management twice. Changed terms and a child held
// by an open declaration are the controls: neither may change any manager in the batch.
func TestSubWorkflowTakeInMovesAllChildrenOrNone(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, false, false)
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	first := rig.issue(t, []string{"legion"}, "", "todo")
	untouched := rig.issue(t, nil, parent, "todo")
	second := rig.issue(t, nil, parent, "todo")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	caller := newBrokerCaller(t)
	const token = "sub-workflow-take-in-test-daemon"
	rig.broker.Says(token, liveDaemonToken(caller.jkt))
	ordinary := caller.presenting(t, http.MethodPost, "/api/v2/issues/"+first+"/take-in", token, map[string]any{
		"kind": "takeover", "tree": parent, "session": childStatusArchitect, "operation": uuid.NewString(),
		"expected_parent": nil, "expected_revision": 0,
	})
	wantStatus(t, "a completed ordinary takeover does not reserve a sub-workflow", rig.serve(ordinary), http.StatusOK)
	path := "/api/v2/issues/" + parent + "/take-in"
	send := func(httpKey string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		req := caller.presenting(t, http.MethodPost, path, token, body)
		req.Header.Set("Idempotency-Key", httpKey)
		response := rig.serve(req)
		if got := response.Header().Get("Idempotency-Key"); got != httpKey {
			t.Fatalf("take-in response %d echoed key %q, want %q: %s", response.Code, got, httpKey, response.Body)
		}
		return response
	}
	terms := func(child, task, role string) map[string]any {
		return map[string]any{"child": child, "task": task, "block_id": parent + "/plan-md#" + task + "@1", "manager_role": role}
	}
	operation := uuid.NewString()
	body := map[string]any{
		"kind": "sub_workflow", "tree": parent, "session": childStatusArchitect, "operation": operation,
		"parent": parent, "generation": 1, "children": []map[string]any{terms(first, "one", "implementer"), terms(second, "two", "reviewer")},
	}
	check := func(label string, response *httptest.ResponseRecorder, wantChanged bool) {
		t.Helper()
		answer := decodeBody[struct {
			TakenIn struct {
				Operation string
				Kind      string
				Children  []struct {
					Child    string
					Revision int64 `json:"management_revision"`
				}
			} `json:"taken_in"`
			Changed bool
		}](t, wantStatus(t, label, response, http.StatusOK))
		if answer.Changed != wantChanged || answer.TakenIn.Operation != operation || answer.TakenIn.Kind != "sub_workflow" || len(answer.TakenIn.Children) != 2 {
			t.Fatalf("%s = %s; want two child receipts, changed=%t and the same operation", label, asJSON(t, answer), wantChanged)
		}
		revisions := map[string]int64{}
		for _, child := range answer.TakenIn.Children {
			revisions[child.Child] = child.Revision
		}
		if revisions[first] != 2 || revisions[second] != 1 {
			t.Errorf("%s = %v; want the first revision raised from 1 to 2, and the second from 0 to 1", label, revisions)
		}
	}
	check("first take", send(operation, body), true)
	replay := send(operation, body)
	check("same HTTP key", replay, true)
	if replay.Header().Get("Idempotency-Replayed") != "?1" {
		t.Fatal("same HTTP key did not replay the saved answer")
	}
	check("different HTTP key, same operation", send(uuid.NewString(), body), false)
	check("same terms in another order", send(uuid.NewString(), withFields(body, map[string]any{
		"children": []map[string]any{terms(second, "two", "reviewer"), terms(first, "one", "implementer")},
	})), false)
	conflict := withFields(body, map[string]any{"children": []map[string]any{terms(first, "one", "tester"), terms(second, "two", "reviewer")}})
	expectRefusal(t, "changed request under the same HTTP key", send(operation, conflict), http.StatusUnprocessableEntity, apicode.KeyReused.Name(), "different content")
	expectRefusal(t, "changed terms of the same operation under a new HTTP key", send(uuid.NewString(), conflict), http.StatusConflict, apicode.TakeInOperationReused.Name(), "operation")
	other := uuid.NewString()
	held := withFields(body, map[string]any{"operation": other, "children": []map[string]any{terms(untouched, "three", "tester"), terms(second, "four", "reviewer")}})
	expectRefusal(t, "second child's live binding", send(other, held), http.StatusConflict, apicode.TakeInHeld.Name(), second)

	for _, child := range []string{first, second} {
		wantRevision := int64(1)
		if child == first {
			wantRevision = 2
		}
		var root, authority, storedOperation string
		var revision int64
		if err := rig.database.Pool.QueryRow(t.Context(), `select tree, authority_parent, revision, operation::text from issue_managers where issue_key = $1`, child).
			Scan(&root, &authority, &revision, &storedOperation); err != nil || root != parent || authority != parent || revision != wantRevision || storedOperation != operation {
			t.Errorf("manager of %s: tree=%s authority=%s revision=%d operation=%s error=%v", child, root, authority, revision, storedOperation, err)
		}
	}
	var absent bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select not exists (select from issue_managers where issue_key = $1)`, untouched).Scan(&absent); err != nil || !absent {
		t.Errorf("refused batch left a manager on %s: absent=%t error=%v", untouched, absent, err)
	}
	feed := wantStatus(t, "read back the committed receipt", dispatchRequest(t, rig.handler, http.MethodGet,
		"/api/v1/issues/"+parent+"/events", nil, "alice"), http.StatusOK)
	events := decodeBody[[]struct {
		Type    string
		Payload struct {
			TakenIn struct{ Operation string } `json:"taken_in"`
		}
	}](t, feed)
	var committed int
	for _, event := range events {
		if event.Type == "issue.updated" && event.Payload.TakenIn.Operation == operation {
			committed++
		}
	}
	if committed != 1 {
		t.Errorf("declaring issue's event log holds %d copies of the receipt; want 1", committed)
	}
	stored := ruleRig{database: rig.database}
	stored.requireIssue(t, first, "todo", "")
	publication := caller.presenting(t, http.MethodPut, "/api/v1/issues/"+parent+"/plans/"+uuid.NewString(), token,
		map[string]any{
			"generation": 1, "source": "default",
			"tasks": []map[string]any{{"id": "one", "issue": first, "steps": []string{"reviewer"}}},
		})
	wantStatus(t, "publish the managed child, with its reference task's own step", rig.serve(publication), http.StatusOK)
	if tasks := subWorkflowTestTasks(t, rig.handler, parent); len(tasks) != 1 || tasks[0]["issue"] != first ||
		!strings.Contains(asJSON(t, tasks[0]["planned"]), `"reviewer"`) {
		t.Errorf("parent steps = %s; want the child link through management and the task's own step", asJSON(t, tasks))
	}
	stored.requireIssue(t, second, "todo", parent)
}

func TestSubWorkflowTakeInAcceptsAPlanBeforeTheDeclaringIssueStarts(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, false, false)
	tree := rig.issue(t, []string{"legion"}, "", "in_progress")
	parent := rig.issue(t, nil, tree, "todo")
	child := rig.issue(t, []string{"legion"}, "", "todo")
	rig.publishRoles(t, tree, architectOf(childStatusArchitect))
	caller := newBrokerCaller(t)
	const token = "sub-workflow-before-start-daemon"
	rig.broker.Says(token, liveDaemonToken(caller.jkt))
	path := "/api/v2/issues/" + parent + "/take-in"
	body := map[string]any{
		"kind": "sub_workflow", "tree": tree, "session": childStatusArchitect,
		"operation": uuid.NewString(), "parent": parent,
		"children": []map[string]string{
			{"child": child, "task": "part", "block_id": "part@1", "manager_role": "architect"},
		},
	}
	send := func() *httptest.ResponseRecorder {
		req := caller.presenting(t, http.MethodPost, path, token, body)
		req.Header.Set("Idempotency-Key", uuid.NewString())
		return rig.serve(req)
	}
	expectRefusal(t, "generation missing", send(), http.StatusBadRequest, apicode.InvalidIssue.Name(), "generation")
	body["generation"] = 0
	wantStatus(t, "generation zero reserved the binding", send(), http.StatusOK)
	var managedBy, declaring string
	if err := rig.database.Pool.QueryRow(t.Context(), `select tree, authority_parent from issue_managers where issue_key = $1`, child).
		Scan(&managedBy, &declaring); err != nil || managedBy != tree || declaring != parent {
		t.Fatalf("%s manager = %s via %s (%v); want %s via %s", child, managedBy, declaring, err, tree, parent)
	}
}
