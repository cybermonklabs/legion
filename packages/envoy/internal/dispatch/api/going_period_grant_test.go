package api

import "testing"

// TestARunAskedLongAgoWorksAWholePeriodBehindTheProxy gives a run asked an hour ago, whose grant
// is the person's assertion behind the Identity-Aware Proxy, its first period of work: a run has
// no bound on its total working time, so the period it works in starts when it is claimed.
func TestARunAskedLongAgoWorksAWholePeriodBehindTheProxy(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	scriptDecisions(t, w.server, &scriptedDecisions{yes: []string{"op:create"}, picks: map[string]string{"project:$0": commandWitnessProject}})
	w.server.deps.ChangeWriter = scriptedTitles(`{"issues":[{"title":"Test the navigation beacon"}]}`)
	path := w.ask(t, goingRunInput{Words: "file a beacon test like " + issue + " for " + commandWitnessProject, Line: "do"})
	run := runIDOf(path)
	pool := w.server.deps.Store.Pool
	if _, err := pool.Exec(t.Context(), `update going_run_grants set kind = $2, generation = null, expires_at = null, token_id = null
		where run_id = $1::uuid`, run, goingGrantIAP); err != nil {
		t.Fatalf("give the run the grant of the proxy's assertion: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `update going_runs set created_at = created_at - interval '1 hour' where id = $1::uuid`, run); err != nil {
		t.Fatalf("date the run an hour back: %v", err)
	}
	runPlanner(t, w.server)
	if plan := w.reaches(t, path, "waiting").Plan; plan == nil || len(plan.Rows) == 0 {
		t.Fatalf("the run asked an hour ago planned %+v; want the new issue", plan)
	}
}
