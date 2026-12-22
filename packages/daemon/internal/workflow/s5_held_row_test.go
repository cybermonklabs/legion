package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// S5 (INFRA-3570): where a link holds the issue-final take of a task's merge, the recheck of that
// merge still completes the issue's merge snapshot from the row of the pull request the workflow
// core selected and held (record.MergeDecision.Merge), read as the take reads it
// (Engine.TakeMerge: under its repository, then the configured rename's other name), and never
// from a second selector of the engine's own. a, the plan's one task, stands at its merge, its own
// pull request #44 merged to main and its merge run open on it; a link holds the close; the
// issue's merge snapshot is empty. Where the run names #44 under the repository's other name, a
// configured rename's, the engine's run reader (record.Store.MergeRunPullRequestRow, which matches
// the recorded repository alone) finds no row, while the core, which reads a run's selection
// under the renames, selects and holds #44. The run is named after #44's merged row is written:
// the record's write of a pull request names it, as the record holds it, on each open run of its
// branch (record.Store.PutPullRequest), which would put the recorded name back on the run.
//
// The passing neighbor: the run names #44 under the name the record holds it by, and either reader
// finds the row.
//
// The fault it catches: the held recheck reading its row through MergeRunPullRequestRow (the
// boolean decision of before), under which the renamed case leaves the snapshot empty.
func TestAHeldTakeCompletesTheSnapshotFromTheRowTheCoreSelected(t *testing.T) {
	t.Parallel()
	const renamed = "moved-owner/legion"
	for _, tc := range []struct {
		name string
		// runRepo is the repository the merge run names #44 under; "" for the name the record
		// holds it by.
		runRepo string
	}{
		{name: "the run names the recorded repository"},
		{name: "the run names the repository's other name", runRepo: renamed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), noCheckEngine()
			root := stepRoot(t, pool, phase.Implementing)
			engine.cfg.RepositoryRenames = ghrepo.MustRenames(ghrepo.MustRename(root.GitHubRepo, renamed))
			pulls := s5Merges(t, pool, root, s5TaskA(record.TaskRunning, s5AtMergePlace), s5Sibling{name: "the-only-task"})
			apply := applyFacts(t, pool, engine)
			linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
			merger := seedReleasedAgent(t, pool, root.Key, claim.RoleMerger, claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber))
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceMerge}, merger,
				record.RunEntry{Entry: 1, Task: "Merge the pull request of task a."}, stepClock, true)
			own := pulls["a"]
			own.State, own.MergeSHA, own.MergedAt = record.PullRequestMerged, "merge-a", stepClock
			seedPR(t, pool, own)
			runRepo := own.Repo
			if tc.runRepo != "" {
				runRepo = tc.runRepo
			}
			if _, err := pool.Exec(t.Context(), `update step_starts set pr_repo = $1, pr_number = $2
				where issue = $3 and generation = $4 and task = 'a' and kind = $5`, runRepo, own.Number, root.Key, int64(root.Generation), record.PlaceMerge); err != nil {
				t.Fatalf("name #%d on a's merge run under %s: %v", own.Number, runRepo, err)
			}
			if got := storedIssue(t, pool, root.Key).Merge; got.Merged() {
				t.Fatalf("premise: %s's merge snapshot is %+v, want none", root.Key, got)
			}
			var engineRow *record.PullRequest
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				var err error
				engineRow, err = records.MergeRunPullRequestRow(t.Context(), tx, root.Key, storedTaskID(t, tx, records, root.Key, root.Generation, "a").String())
				return err
			})
			if found := engineRow != nil; found != (tc.runRepo == "") {
				t.Fatalf("premise: the engine's run reader answers %+v, want a row only where the run names the recorded repository", engineRow)
			}
			var judged judgedMerge
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				judged, err = engine.judgeMergeWait(ctx, tx, root.Key, nil, "the recheck of a held take")
				return err
			})
			if judged.moved || len(judged.holds) == 0 {
				t.Fatalf("premise: the recheck answered %+v, want a held take: the link holds the close", judged)
			}
			if a := mergeTaskState(t, pool, root, "a"); a != record.TaskRunning {
				t.Fatalf("premise: a stands %q after the held recheck, want running at its merge", a)
			}
			if got := storedIssue(t, pool, root.Key).Merge; got.Number != own.Number || got.SHA != "merge-a" || got.Head != own.HeadSHA {
				t.Fatalf("after the held recheck %s's merge snapshot is %+v, want #%d at merge-a, head %s: the row the core selected and held",
					root.Key, got, own.Number, own.HeadSHA)
			}
		})
	}
}
