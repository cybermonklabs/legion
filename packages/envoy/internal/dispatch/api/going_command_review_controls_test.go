package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

func TestCommandReviewAndReversalAreOwnerScopedAndReplaySafe(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	before := w.issues(t)
	review := map[string]any{"decision": "approve", "plan": plan.Number, "version": plan.Version}
	requireCommandStatus(t, "another signed-in person cannot approve", dispatchRequest(t, w.bob, http.MethodPut, path+"/plan-review", review, ""), http.StatusNotFound)
	review["version"] = "not-the-presented-version"
	requireCommandStatus(t, "wrong plan version", dispatchRequest(t, w.alice, http.MethodPut, path+"/plan-review", review, ""), http.StatusConflict)
	w.unchanged(t, before)

	requireCommandStatus(t, "approve the presented version", w.review(t, path, plan), http.StatusOK)
	requireCommandStatus(t, "the old approval cannot release the rows twice", w.review(t, path, plan), http.StatusConflict)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	req := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
	first, err := client.Call(t.Context(), req)
	if err != nil || first.Status != http.StatusOK {
		t.Fatalf("approved call: %d %s (%v)", first.Status, first.Body, err)
	}
	e4IssueTitle(t, w.alice, issue, "", "Published chart")
	after := w.issues(t)
	replay, err := client.Call(t.Context(), req)
	if err != nil || replay.Status != first.Status || !bytes.Equal(replay.Body, first.Body) {
		t.Fatalf("same worker call did not replay its answer: %+v (%v)", replay, err)
	}
	req.Call++
	_, err = client.Call(t.Context(), req)
	requireAgentCode(t, err, agentwire.CodeWriteNotApproved)
	w.unchanged(t, after)
	if err := client.End(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	undoable := func(want bool) {
		t.Helper()
		res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read run", res, http.StatusOK)
		var got struct{ Undoable bool }
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || got.Undoable != want {
			t.Fatalf("run undoable = %t, want %t: %s (%v)", got.Undoable, want, res.Body, err)
		}
	}
	undoable(true)
	requireCommandStatus(t, "another signed-in person cannot undo", dispatchRequest(t, w.bob, http.MethodPut, path+"/reversal", nil, ""), http.StatusNotFound)
	w.unchanged(t, after)
	undo := dispatchRequest(t, w.alice, http.MethodPut, path+"/reversal", nil, "")
	requireCommandStatus(t, "undo one's own command", undo, http.StatusOK)
	e4IssueTitle(t, w.alice, issue, "", "Unpublished chart")
	reversed := w.issues(t)
	undoable(false)
	again := dispatchRequest(t, w.alice, http.MethodPut, path+"/reversal", nil, "")
	requireCommandStatus(t, "repeat reversal", again, http.StatusOK)
	if !bytes.Equal(undo.Body.Bytes(), again.Body.Bytes()) {
		t.Fatalf("repeated Undo changed its receipt: first %s; again %s", undo.Body, again.Body)
	}
	w.unchanged(t, reversed)
}

func TestCommandRejectionDoesNotReleaseRows(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, _ := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	before := w.issues(t)
	res := dispatchRequest(t, w.alice, http.MethodPut, path+"/plan-review", map[string]any{
		"decision": "reject", "plan": plan.Number, "version": plan.Version,
	}, "")
	requireCommandStatus(t, "reject review", res, http.StatusOK)
	if got := w.readPlan(t, path); got.State != "rejected" || got.Rows[0].State != "skipped" {
		t.Fatalf("rejected review did not settle the plan: %+v", got)
	}
	requireCommandStatus(t, "rejected plan cannot later be approved", w.review(t, path, plan), http.StatusConflict)
	w.unchanged(t, before)
}

func TestApprovedCommandResumesAfterLeaseLossBeforeSavingTheStep(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	first := createTestIssue(t, w.alice, commandWitnessProject, "First chart")
	second := createTestIssue(t, w.alice, commandWitnessProject, "Second chart")
	path, client := w.propose(t, "Publish both charts",
		e4Rename(t, first, "First public chart"), e4Rename(t, second, "Second public chart"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve both rows", w.review(t, path, plan), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0, 1})
	initial := run.Rows[0]
	req := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &initial.PlanRow, Tool: initial.Tool, Arguments: initial.Arguments}
	answer, err := client.Call(t.Context(), req)
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("apply first row: %d %s (%v)", answer.Status, answer.Body, err)
	}
	after := w.issues(t)
	// Simulate the original worker disappearing after the canonical PATCH committed.
	// It never records StepRequest for this write.
	if err := goingrun.ReleaseClaim(t.Context(), w.db.Pool, run.ID, run.LeaseToken); err != nil {
		t.Fatal(err)
	}
	resumed, nextStep := claimCommandRows(t, client, plan.Run, []int{1})
	if resumed.LeaseToken == run.LeaseToken || nextStep <= step {
		t.Fatalf("takeover did not advance the lease and call key: old step %d, next %d", step, nextStep)
	}
	req.LeaseToken = resumed.LeaseToken
	if replay, err := client.Call(t.Context(), req); err != nil || replay.Status != http.StatusOK {
		t.Fatalf("replay after takeover: %d %s (%v)", replay.Status, replay.Body, err)
	}
	w.unchanged(t, after)
	row := resumed.Rows[0]
	res, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: resumed.LeaseToken,
		Step: nextStep, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	if err != nil || res.Status != http.StatusOK {
		t.Fatalf("apply remaining row: %d %s (%v)", res.Status, res.Body, err)
	}
	e4IssueTitle(t, w.alice, first, "", "First public chart")
	e4IssueTitle(t, w.alice, second, "", "Second public chart")
	var writes, effects int
	err = w.db.Pool.QueryRow(t.Context(), `select
		(select count(*) from events where issue_key in ($2, $3) and type = 'issue.updated'
		  and actor->>'id' = 'alice@d.example' and actor->'act'->>'run' = $1::text),
		(select count(*) from going_plan_landings where run_id = $1::uuid and effect is not null)`,
		plan.Run, first, second).Scan(&writes, &effects)
	if err != nil || writes != 2 || effects != 2 {
		t.Fatalf("expected two canonical actor-marked writes and two committed effects: %d and %d (%v)", writes, effects, err)
	}
}

func TestApprovedCommandChecksTheIssueAgainAfterReview(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve plan", w.review(t, path, plan), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	requireCommandStatus(t, "Bob edits after approval", dispatchRequest(t, w.bob, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]string{"title": "Bob's corrected chart"}, ""), http.StatusOK)
	before := w.issues(t)
	row := run.Rows[0]
	_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	requireAgentCode(t, err, agentwire.CodeRowWaits)
	w.unchanged(t, before)
	fresh := w.readPlan(t, path)
	if fresh.State != "waiting" || fresh.Version == plan.Version ||
		!bytes.Contains(fresh.Rows[0].Before, []byte("Bob's corrected chart")) {
		t.Fatalf("the row must show the intervening edit without applying: %+v", fresh)
	}
}
