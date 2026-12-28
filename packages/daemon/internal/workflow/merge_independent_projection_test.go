package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestStateNamesIndependentPassesOnlyAtTheMergeGate(t *testing.T) {
	t.Parallel()
	t.Run("earlier failed attestation", func(t *testing.T) {
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
			planTask{id: "d", steps: []string{"tester", "reviewer"}, agents: []claim.Agent{"test-d", "rev-d"},
				needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
		f.completionHead = "head-d"
		deliverStart(t, f.pool, f.issue.Key, "d", claim.RoleTester)
		mustTake(t, "d's failing test of a", f.complete("d", claim.RoleTester, "test-d", "fail", "d-found-a-defect", "a"))
		tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
		if tasks["a"].State != record.TaskRunning || tasks["d"].Place != stepPlace(1) || tasks["d"].StepWait != record.StepWaitAttestation {
			t.Fatalf("after d's failed test: a = %+v, d = %+v, want a reworking and d waiting at its test before review", tasks["a"], tasks["d"])
		}
		assertProjectedMergeWait(t, f, nil)
	})

	for _, tc := range []struct {
		name          string
		savedOldPull  bool
		branch        string
		wantProtected bool
		want          []api.IndependentPassView
	}{
		{name: "protected own pull fallback", branch: "main", wantProtected: true, want: []api.IndependentPassView{{Task: "b", Head: "head-b"}}},
		{name: "protected pull named by a run before a repository rename", savedOldPull: true, branch: "main", wantProtected: true,
			want: []api.IndependentPassView{{Task: "b", Head: "head-b"}}},
		{name: "intermediate pull named by a run before a repository rename", savedOldPull: true, branch: "integration",
			want: []api.IndependentPassView{{Task: "a", Head: "head-a"}, {Task: "b", Head: "head-b"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "d", steps: []string{"tester", "reviewer"}, agents: []claim.Agent{"test-d", "rev-d"},
					needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(2)})
			key, target := f.issue.Key, f.pulls["a"]
			if tc.savedOldPull {
				const priorRepo = "sjawhar/legion-old"
				f.engine.cfg.RepositoryRenames = ghrepo.MustRenames(ghrepo.MustRename(priorRepo, target.Repo))
				target.Repo = priorRepo
				seedRunAt(t, f.pool, key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}, agentClaim(t, key, "impl-a"),
					record.RunEntry{Entry: 1, Task: "the completed implementation of a before the rename"}, stepClock, false)
				if tag, err := f.pool.Exec(t.Context(), `update step_starts set pr_repo = $2, pr_number = $3
					where issue = $1 and generation = 1 and task = 'a' and kind = 'step' and place = 1`, key, target.Repo, target.Number); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("bind a's run to the pull request before the rename: %v, %v", tag, err)
				}
			}
			target.State, target.Base, target.MergeSHA, target.MergedAt, target.MergedAsOwn = record.PullRequestMerged, tc.branch, "merge-a", stepClock, true
			seedPR(t, f.pool, target)
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return record.NewStore().SetStepWait(t.Context(), tx, key, 1, "d", record.StepWaitAttestation, &stepClock)
			})
			onTask(t, f.pool, f.engine, key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				onMain, err := f.engine.onMainTasks(ctx, tx, s.issue, s.plan)
				if err == nil && (onMain["a"] != tc.wantProtected || onMain["b"]) {
					t.Errorf("engine protected delivery = %v, want a %t, b false", onMain, tc.wantProtected)
				}
				return err
			})
			assertProjectedMergeWait(t, f, tc.want)
		})
	}
}

func assertProjectedMergeWait(t *testing.T, f *attestationFixture, want []api.IndependentPassView) {
	t.Helper()
	issue := independentMergeState(t, &mergesOfMainGate{attestationFixture: f})
	for _, task := range issue.Tasks {
		if task.ID != "d" {
			continue
		}
		if task.Wait != string(record.StepWaitAttestation) || !slices.Equal(task.MissingIndependentPasses, want) {
			t.Errorf("state for d: wait %q, independent passes %+v, want attestation wait and %+v", task.Wait, task.MissingIndependentPasses, want)
		}
		return
	}
	t.Fatalf("projected issue %s has no task d", issue.Key)
}

func TestAReleasedStandingMergePermitsTheNextChange(t *testing.T) {
	t.Parallel()
	f := independentMergeFixture(t, "later-reviewed-head", false, false)
	key, pr := f.issue.Key, f.pulls["d"]
	f.signOff()
	f.answerOwnRead()
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, key, "settle:next-change")
	})
	deliverStart(t, f.pool, key, "d", claim.RoleMerger)
	merger := taskRoleRun(t, f.pool, f.engine, key, "d", claim.RoleMerger)
	completed := completedBy(t, key, claim.RoleMerger, "merger", "d", "")
	completed.Commit, completed.HandoffRecord, completed.Claim, completed.Entry = pr.HeadSHA, "merge-report", merger.Claim, merger.Entry.Entry
	mustTake(t, "the merger's report", completeRaw(t, f.pool, f.engine, completed.HandoffRecord, completed))
	apply := applyFactsRaw(t, f.pool, f.engine)
	const merge = "merge-d"
	mustTake(t, "the merge of d", apply("merged-d", intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number,
		HeadSHA: pr.HeadSHA, MergeSHA: merge, Base: pr.Base, MergedAt: stepClock}))
	if issue := issueOf(t, f.pool, f.engine, key); issue.Phase != phase.Verifying || issue.Generation != 1 || issue.Merge.SHA != merge {
		t.Fatalf("after release and merge: phase %s, generation %d, merge %+v, want verifying at delivered generation 1", issue.Phase, issue.Generation, issue.Merge)
	}
	runs := cycleOpenRuns(t, f.attestationFixture)
	if len(runs) != 1 || runs[0].Ref.Kind() != record.PlaceRetro {
		t.Fatalf("open runs after the merge = %+v, want the outstanding retro", runs)
	}
	mustTake(t, "the retro's report", apply("retro-report", intake.RetroReport{Issue: key, Claim: runs[0].Claim, Generation: 1,
		PlanRating: &record.PlanRating{Rating: 4, Reason: "The review used the delivered head."}}))
	answer := answerOf(key, nil, failing("goal", merge))
	mustTake(t, "the read of the failed goal check", apply("checks-read", intake.CloseChecksRead{Issue: key,
		Generation: 1, ReadAt: stepClock.Add(time.Second), Answer: &answer}))
	issue := issueOf(t, f.pool, f.engine, key)
	if issue.Generation != 2 || issue.NextChange != 2 || issue.Phase == phase.Verifying {
		t.Fatalf("after settling the first change: phase = %s, generation = %d, next change = %d, want generation 2 started", issue.Phase, issue.Generation, issue.NextChange)
	}
	if issue.NextChangeStart.Number != pr.Number || issue.NextChangeStart.Head != pr.HeadSHA {
		t.Errorf("next change starts from %+v, want the delivered pull request %d at %s", issue.NextChangeStart, pr.Number, pr.HeadSHA)
	}
}

func TestAnAnsweredReviewForwardReadDoesNotSuppressTheCarryRead(t *testing.T) {
	t.Parallel()
	f := approvedAcceptanceFixture(t)
	const from, to = "head-d", "carried-head-d"
	pr := f.pulls["d"]
	pr.Base, pr.HeadSHA = f.issue.DefaultBranch, to
	pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{
		ID: "answered-review-read", Generation: f.issue.Generation, Task: "d", Repo: pr.Repo, Number: pr.Number,
		BaseBranch: pr.Base, From: from, Head: to,
	}, Answer: &dispatch.ForwardMergeAnswer{Read: true, Base: "base-main", From: from, To: to,
		ForwardMergeOnly: true, ConflictMerges: []string{}}}
	seedPR(t, f.pool, pr)
	onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.ReadForward(ctx, tx, s.issue, s.taskID, from, to)
	})
	read, queued := f.queuedForwardRead("d")
	if !queued || !read.Carry || read.From != from || read.Head != to || read.ID == pr.ForwardRead.ID {
		t.Fatalf("carry request = %+v, queued = %t, want a new carry read for %s to %s", read, queued, from, to)
	}
}
