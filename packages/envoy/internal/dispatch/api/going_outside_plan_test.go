package api

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
)

func commandPriority(t *testing.T, w commandWitness, issue string) *int {
	t.Helper()
	res := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+issue, nil, "")
	requireCommandStatus(t, "read "+issue, res, http.StatusOK)
	return decodeBody[struct{ Priority *int }](t, res).Priority
}

func TestTheServerRefusesAChangeOutsideTheApprovedPlan(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	a := createTestIssue(t, w.alice, commandWitnessProject, "Harbour lights")
	created := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues", map[string]string{"project": commandWitnessProject, "title": "Pier gates"}, "")
	requireCommandStatus(t, "create the second issue", created, http.StatusCreated)
	b := decodeBody[struct{ Key string }](t, created).Key
	priority := func(issue string, value int) agentwire.PlanChange {
		return agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]any{"issue": issue, "priority": value})}
	}
	path, client := w.propose(t, "Make the harbour lights priority 1", priority(a, 1))
	plan := w.readPlan(t, path)
	if len(plan.Rows) != 1 || plan.Rows[0].Item != a {
		t.Fatalf("the plan does not hold one change on %s: %+v", a, plan)
	}
	res := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
	requireCommandStatus(t, "approve the priority of "+a, res, http.StatusOK)
	before := w.issues(t)
	priorityA, priorityB := commandPriority(t, w, a), commandPriority(t, w, b)

	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	approved := run.Rows[0]
	outside := []struct {
		name string
		call agentwire.CallRequest
	}{
		{"a write on " + b + " with no row", agentwire.CallRequest{Tool: "dispatch_issue_update", Arguments: priority(b, 1).Arguments}},
		{"a write on " + b + " under the approved row", agentwire.CallRequest{Row: &approved.PlanRow, Tool: approved.Tool, Arguments: priority(b, 1).Arguments}},
		{"the approved route on " + a + " with priority 3", agentwire.CallRequest{Row: &approved.PlanRow, Tool: approved.Tool, Arguments: priority(a, 3).Arguments}},
	}
	refusedSteps := make([]int, 0, len(outside))
	for _, try := range outside {
		call := try.call
		call.Run, call.LeaseToken, call.Step, call.Call, call.Kind = run.ID, run.LeaseToken, step, 1, agentwire.KindRoute
		answer, err := client.Call(t.Context(), call)
		w.unchanged(t, before)
		var refusal *agentwire.Error
		if !errors.As(err, &refusal) || refusal.Code != agentwire.CodeWriteNotApproved {
			t.Fatalf("%s: HTTP %d %s, %v; want %s", try.name, answer.Status, answer.Body, err, agentwire.CodeWriteNotApproved)
		}
		body := commandJSON(t, map[string]any{
			"call":   map[string]any{"tool": call.Tool, "arguments": call.Arguments},
			"result": fmt.Sprintf("step %d, call 1: refused %s: %s", step, refusal.Code, refusal.Message),
		})
		if _, err := client.Step(t.Context(), agentwire.StepRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Kind: agentwire.StepTool, Body: body}); err != nil {
			t.Fatalf("record the refusal of %s: %v", try.name, err)
		}
		refusedSteps = append(refusedSteps, step)
		step++
	}
	if got := commandPriority(t, w, a); !samePriority(got, priorityA) {
		t.Fatalf("a refused call changed the priority of %s to %s", a, priorityWords(got))
	}
	if got := commandPriority(t, w, b); !samePriority(got, priorityB) {
		t.Fatalf("a refused call changed the priority of %s to %s", b, priorityWords(got))
	}
	var recorded, landed int
	if err := w.db.Pool.QueryRow(t.Context(), `select
		(select count(*) from going_run_steps where run_id = $1::uuid and step = any($2::int[])
		  and kind = $3 and body->>'result' like '%' || $4 || '%'),
		(select count(*) from going_plan_landings where run_id = $1::uuid)`,
		run.ID, refusedSteps, agentwire.StepTool, agentwire.CodeWriteNotApproved).Scan(&recorded, &landed); err != nil {
		t.Fatal(err)
	}
	if recorded != len(outside) || landed != 0 {
		t.Fatalf("the run holds %d of %d refusals and %d landings, want every refusal and no landing", recorded, len(outside), landed)
	}
	if row := w.readPlan(t, path).Rows[0]; row.State != "approved" {
		t.Fatalf("the refused calls moved the approved row to %q", row.State)
	}

	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &approved.PlanRow, Tool: approved.Tool, Arguments: approved.Arguments})
	if err != nil || answer.Status < 200 || answer.Status >= 300 {
		t.Fatalf("run the approved row: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	if got := commandPriority(t, w, a); got == nil || *got != 1 {
		t.Fatalf("the approved row left %s at priority %s, want 1", a, priorityWords(got))
	}
	if got := commandPriority(t, w, b); !samePriority(got, priorityB) {
		t.Fatalf("the approved row changed %s, which it does not name", b)
	}
}

func samePriority(a, b *int) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func priorityWords(p *int) string {
	if p == nil {
		return "none"
	}
	return fmt.Sprint(*p)
}
