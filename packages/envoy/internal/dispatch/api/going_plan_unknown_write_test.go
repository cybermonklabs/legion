package api

import (
	"net/http"
	"strings"
	"testing"
)

// TestASavedRowThatNamesAWriteThisBuildDoesNotKnowIsRefusedWithItsName approves a waiting plan
// whose saved row names a write that no build of Dispatch knows, as a row an earlier build saved
// with a write this build dropped would: the approval is refused before the row runs, with a
// reason that names the write, and the plan still waits.
func TestASavedRowThatNamesAWriteThisBuildDoesNotKnowIsRefusedWithItsName(t *testing.T) {
	t.Parallel()
	const unknown = "dispatch_a_write_no_build_of_dispatch_knows"
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	scriptDecisions(t, w.server, &scriptedDecisions{yes: []string{"op:create"}, picks: map[string]string{"project:$0": commandWitnessProject}})
	w.server.deps.ChangeWriter = scriptedTitles(`{"issues":[{"title":"Test the navigation beacon"}]}`)
	runPlanner(t, w.server)
	path := w.ask(t, goingRunInput{Words: "file a beacon test like " + issue + " for " + commandWitnessProject, Line: "do"})
	w.reaches(t, path, "waiting")
	plan := w.readPlan(t, path)
	if _, err := w.server.deps.Store.Pool.Exec(t.Context(), `update going_plan_rows set change = jsonb_set(change::jsonb, '{tool}', to_jsonb($2::text))::json
		where run_id = $1::uuid and plan = $3 and row = 0`, runIDOf(path), unknown, plan.Number); err != nil {
		t.Fatalf("name a write no build knows in the saved plan: %v", err)
	}
	res := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), unknown) {
		t.Fatalf("approve a saved row that names %s: %d %s; want 400 naming the write", unknown, res.Code, res.Body)
	}
	if state := w.reaches(t, path, "waiting").State; state != "waiting" {
		t.Fatalf("the run whose saved row names %s is %s; want its plan still waiting", unknown, state)
	}
	if created := runCount(t, w, `select count(*) from issues where title = 'Test the navigation beacon'`); created != 0 {
		t.Fatalf("the refused row made %d issues", created)
	}
}
