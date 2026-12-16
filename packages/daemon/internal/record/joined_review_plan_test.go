package record_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

const (
	// joinedReviewIssue runs `implementer tester+reviewer acceptance:owner` (joinedPlan), and
	// joinedCheckIssue `implementer tester+checker acceptance:owner`: each stores a join and stands
	// at its first step, and only the first joins the reviewer's step.
	joinedReviewIssue = "LEGION-6000"
	joinedCheckIssue  = "LEGION-6001"
)

// serialRunKey is the key of the n-th issue of seedJoinedReviewRuns whose plan joins nothing, from
// number 10000 up, clear of joinedReviewIssue and joinedCheckIssue whatever the count.
func serialRunKey(n int) string { return fmt.Sprintf("LEGION-%d", 10000+n) }

// seedJoinedReviewRuns stores serial issues in testing whose plans join nothing, each
// `implementer tester reviewer acceptance:owner` running at its tester's step 2, and
// joinedReviewIssue and joinedCheckIssue, each at generation 1, then analyzes the tables the
// issue list reads, so the planner plans over the rows as they stand.
func seedJoinedReviewRuns(t *testing.T, st *store.Store, serial int) {
	t.Helper()
	ctx := context.Background()
	put := func(tx pgx.Tx, key string, steps func([]PlanStep)) {
		t.Helper()
		issue := issueFixture(key)
		issue.Phase, issue.Generation = phase.Testing, 1
		v, tasks, planSteps := joinedPlan(key, 1)
		steps(planSteps)
		seedPlan(t, tx, v, tasks, planSteps)
		seedAt(t, tx, issue, phase.Testing)
	}
	inTx(t, st, func(tx pgx.Tx) {
		for n := range serial {
			put(tx, serialRunKey(n), func(steps []PlanStep) { steps[2].Together = false })
		}
		put(tx, joinedReviewIssue, func([]PlanStep) {})
		put(tx, joinedCheckIssue, func(steps []PlanStep) {
			steps[2].Role, steps[2].Type, steps[2].Agent = "checker", plan.TypeTesting, "checker"
		})
	})
	if _, err := st.Pool().Exec(ctx, "analyze issues, issue_plans, plan_tasks, plan_steps"); err != nil {
		t.Fatalf("analyze the seeded tables: %v", err)
	}
}

// The read of the tasks that stand at a join holding the reviewer's step
// (pods.JoinedReviewColumn) runs only for the runs that store a join. Over 200 issues whose
// plans join nothing, each running at its tester's step, and two that join, joinedReviewIssue and
// joinedCheckIssue, the column's plan over every issue scans plan_tasks once for each of the two,
// and no scan of plan_tasks or plan_steps runs more often than that, whatever the number of
// issues: the guard on a stored join is one scan of plan_steps, and the read of the tasks runs
// behind it. The answer is the read's own: Issues reads joinedReviewIssue with its task default,
// joinedCheckIssue with none, since its join holds no reviewer's step, and each serial issue with
// none, and Issue reads joinedReviewIssue with its task default too.
//
// The fault it catches is a read of the tasks, and its probe of plan_steps, for every issue of the
// list. Its control is JoinedReviewColumn without its guard, the column before this test, under
// which plan_tasks and plan_steps are each scanned once for each of the 202 issues.
func TestTheJoinedReviewReadRunsOnlyForTheRunsThatJoin(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	const serial, joined = 200, 2
	seedJoinedReviewRuns(t, st, serial)

	var raw []byte
	if err := st.Pool().QueryRow(ctx, "explain (analyze, format json) select "+
		pods.JoinedReviewColumn("issues.key", "issues.generation")+" from issues order by key").Scan(&raw); err != nil {
		t.Fatalf("explain the column over every issue: %v", err)
	}
	analyzed := pgplan.OnePlan(t, raw)
	var taskLoops float64
	for _, relation := range []string{"plan_tasks", "plan_steps"} {
		scans := pgplan.Scans(t, analyzed, relation)
		if len(scans) == 0 {
			t.Fatalf("the column's plan holds no scan of %s, so it says nothing of how often the read runs:\n%s",
				relation, pgplan.Outline(t, analyzed))
		}
		for _, scan := range scans {
			if relation == "plan_tasks" {
				taskLoops = max(taskLoops, scan.Loops)
			}
			if scan.Loops > joined {
				t.Errorf("the column's %s ran %.0f times (%.0f index searches) over %d issues, want at most %d, one for each run that joins:\n%s",
					scan, scan.Loops, scan.IndexSearches, serial+joined, joined, pgplan.Outline(t, analyzed))
			}
		}
	}
	if taskLoops != joined {
		t.Errorf("the column's read of plan_tasks ran %.0f times, want %d, one for each run that joins:\n%s",
			taskLoops, joined, pgplan.Outline(t, analyzed))
	}

	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		issues, err := records.Issues(ctx, tx)
		must(t, err)
		if len(issues) != serial+joined {
			t.Fatalf("Issues reads %d issues, want %d", len(issues), serial+joined)
		}
		for _, issue := range issues {
			var want []string
			if issue.Key == joinedReviewIssue {
				want = []string{plan.DefaultTask}
			}
			if !slices.Equal(issue.JoinedReviewTasks, want) || (want == nil) != (issue.JoinedReviewTasks == nil) {
				t.Errorf("Issues reads %s with the joined review tasks %#v, want %#v", issue.Key, issue.JoinedReviewTasks, want)
			}
		}
		one, err := records.Issue(ctx, tx, joinedReviewIssue)
		must(t, err)
		if one == nil {
			t.Fatalf("Issue reads %s as no record", joinedReviewIssue)
		}
		if !slices.Equal(one.JoinedReviewTasks, []string{plan.DefaultTask}) {
			t.Errorf("Issue reads %s with the joined review tasks %#v, want [%s]", joinedReviewIssue, one.JoinedReviewTasks, plan.DefaultTask)
		}
	})
}
