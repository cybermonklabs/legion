package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func commitOf(commit *string) string {
	if commit == nil {
		return ""
	}
	return *commit
}

func runRecords(t *testing.T, pool *pgxpool.Pool, place int, starts int64) (start, end *record.StepRecord) {
	t.Helper()
	id := StepID("LEGION-208", 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: place}, starts)
	for _, write := range stepWrites(t, pool, "LEGION-208") {
		if write.ID != id {
			continue
		}
		switch {
		case isStart(write):
			start = &write
		case isEnd(write):
			end = &write
		}
	}
	return start, end
}

func TestAPlannerBeforeAnyPullRequestNamesNoStartCommit(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, "LEGION-208")
	seedStepsPlan(t, pool, "LEGION-208", 1, "planner", "implementer", "reviewer")
	firstStep(t, pool, engine, "LEGION-208")

	start, _ := runRecords(t, pool, 1, 1)
	if start == nil || start.StartCommit != nil {
		t.Fatalf("the start of the planner's run = %+v, want one naming no start commit", start)
	}

	t.Run("a step that starts with an open pull request names its head", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "planner", "implementer", "reviewer")
		firstStep(t, pool, returnEngine(), root.Key)
		start, _ := runRecords(t, pool, 1, 1)
		if start == nil || commitOf(start.StartCommit) != "head" {
			t.Fatalf("the start of the planner's run with pull request #42 open = %+v, want it at head", start)
		}
	})
}

func TestARunNamesItsStepsCommits(t *testing.T) {
	t.Parallel()
	const ended = "3333333333333333333333333333333333333333"
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	firstStep(t, pool, engine, root.Key)

	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, HandoffCommit: ended})

	_, end := runRecords(t, pool, 1, 1)
	if end == nil || commitOf(end.EndCommit) != ended {
		t.Fatalf("the end of the implementer's run = %+v, want it at %s, the commit its completion reports", end, ended)
	}
	start, _ := runRecords(t, pool, 2, 1)
	if start == nil || commitOf(start.StartCommit) != "head" {
		t.Fatalf("the start of the reviewer's run = %+v, want it at head, the pull request's head", start)
	}
}

func TestAMergeEndsTheMergeStepAtTheMergedHead(t *testing.T) {
	t.Parallel()
	for _, lingering := range []bool{false, true} {
		name := "a merge in a live tree"
		if lingering {
			name = "a merge in a lingering tree"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			stepRoot(t, pool, phase.Reviewing)
			engine := stepEngine(nil)
			mergingChild(t, pool, engine)
			apply := applyFacts(t, pool, engine)
			if lingering {
				apply("root-done", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
					Status: "done", Title: "root", Rank: "U"})
			}
			if _, err := pool.Exec(t.Context(), `update pull_requests set state = 'merged', head_sha = 'head-43', merge_sha = 'merge-43' where repo = 'sjawhar/legion' and number = 43`); err != nil {
				t.Fatalf("record the merge of #43: %v", err)
			}
			settleOnce(t, pool, engine, "LEGION-209")
			_, end := runOf(stepWrites(t, pool, "LEGION-209"), "merge", 0)
			if !isEnd(end) || commitOf(end.EndCommit) != "head-43" {
				t.Fatalf("the end of LEGION-209's merge step = %+v, want it at head-43, the merged head", end)
			}
		})
	}

	for _, tc := range []struct {
		name string
		pr   record.PullRequest
		want string
	}{
		{name: "a pull request closed without a merge leaves the task no head", pr: record.PullRequest{State: record.PullRequestClosed}},
		{name: "a merge into another issue's branch leaves the task at its merged head",
			pr: record.PullRequest{State: record.PullRequestMerged, MergeSHA: "merge", Base: claim.IssueBranch("LEGION-300")}, want: "head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			stepRoot(t, pool, phase.Merging)
			pr := tc.pr
			pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.HeadSHA, pr.Failing = "LEGION-208", "sjawhar/legion", 42, claim.IssueBranch("LEGION-208"), "head", []string{}
			seedPR(t, pool, pr)
			engine := stepEngine(nil)
			var head string
			seedRecord(t, pool, func(tx pgx.Tx) error {
				own, err := engine.store.PullRequestRowOnBranch(t.Context(), tx, "LEGION-208", claim.IssueBranch("LEGION-208"))
				head = headOf(own)
				return err
			})
			if head != tc.want {
				t.Fatalf("the task's head with %s = %q, want %q", tc.name, head, tc.want)
			}
		})
	}
}
