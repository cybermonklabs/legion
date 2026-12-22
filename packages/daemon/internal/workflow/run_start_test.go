package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merge GitHub made in the second its issue's run began is of the run: GitHub gives merged_at to
// the second and the record holds the run's start to the microsecond, so a merged_at in the second
// of the start cannot be placed before the start (changedInRun, madeBeforeStart). LEGION-209's run
// starts at 09:00:00.600, and the run reaches merging within that second. GitHub merges its own #43,
// and the event carries merged_at 09:00:00, the second the run began: the merge is recorded, it
// moves LEGION-209 into verifying as a merge of the run does, and the read of its checks opens the
// check of #43 at merge-43.
//
// The fault it catches: a rule that places a change against the run's start to the microsecond
// (made.Before(run.StartedAt)), under which the merge, which GitHub made after the run began, reads
// as made before it: the event records nothing of #43 and deletes its row, and LEGION-209 waits in
// merging with no way out, as the third issue of TestAnIssueClosesWhenTheChecksOfItsGoalPass did in
// CI's daemon-go-race leg 2 at 0fb032039b30.
func TestAMergeInTheSecondTheRunBeganIsOfTheRun(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, child, "LEGION-208", phase.Admitted, 43)
	started := retroOpened.Add(600 * time.Millisecond)
	r.at(600 * time.Millisecond)
	firstStep(t, r.pool, r.engine, child)
	run := issueRecord(t, r.pool, child).Generation
	if row, found := runRetroOf(t, r.pool, child, run); !found || !row.startedAt.Equal(started) {
		t.Fatalf("premise: the run_retros row of %s run %d = %+v (found %t), want its start at %s", child, run, row, found, started.Format(time.RFC3339Nano))
	}
	r.walkTo(t, child, phase.Merging)

	merge := started.Truncate(time.Second)
	mustSpend(t, "the merge of #43", r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43",
		HeadSHA: "head-" + child, MergedAt: merge}))
	if pr := storedPullRequest(t, r.pool, "sjawhar/legion", 43); pr == nil || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge-43" {
		t.Fatalf("after its merge at %s, in the second %s's run began at %s, #43 is %+v, want it merged at merge-43",
			merge.Format(time.RFC3339), child, started.Format(time.RFC3339Nano), pr)
	}
	if got := issueAt(t, r.pool, child); got != phase.Verifying {
		t.Fatalf("after the merge of #43 at %s %s stands in %s, want verifying on that merge, which GitHub made in the second its run began at %s",
			merge.Format(time.RFC3339), child, got, started.Format(time.RFC3339Nano))
	}
	r.readChecks("read:"+child, child, run)
	checkOf43(t, r, "the read of "+child+"'s checks")
}

func TestRunStartMarksTheReceivingAncestorBeforeEnvironmentJoin(t *testing.T) {
	t.Parallel()
	const formerRoot, receiver = "LEGION-209", "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	seedAt(t, r.pool, record.Issue{Key: formerRoot, Tree: formerRoot, Parent: new(receiver),
		Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Project: "LEGION", Title: formerRoot, Status: "in_progress", Rank: "C", Generation: 2}, phase.Admitted)
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		return record.NewStore().PutIssueManager(t.Context(), tx, formerRoot, record.Manager{
			Tree: receiver, ManagedAway: true, Operation: "53d3c7f4-fce4-45e6-8e68-9700f4aeb03d",
		})
	})
	assertNeverStarted(t, r.pool, receiver)
	r.at(time.Minute)
	onStored(t, r.pool, r.engine, formerRoot, r.engine.markRunStarted)

	if row, found := runRetroOf(t, r.pool, formerRoot, 2); !found || row.tree != formerRoot {
		t.Fatalf("the moved issue's run = %+v (found %t), want a run recorded in its original environment %s", row, found, formerRoot)
	}
	want := retroOpened.Add(time.Minute)
	if row, found := runRetroOf(t, r.pool, receiver, 1); !found || row.tree != receiver || !row.startedAt.Equal(want) {
		t.Fatalf("the receiving ancestor's run = %+v (found %t), want its run in %s starting at %s", row, found, receiver, want)
	}
}

// A run's first start written at its retro keeps each merge the run counted while it had no start
// (decision dispatch://INFRA-5910/comment/0d33da28-d342-4987-8e3d-3796f2b7b54a). Where the record
// holds no row of the run when its retro step starts, as the record a release before this one wrote
// of a run that runs at the release holds none, the retro writes the run's start first by the rule
// of a first phase's start (runStart, markRunStartedAtRetro), and its own start alone after it
// (record.Store.MarkRetroStarted). LEGION-209 stands in reviewing with no row of its run, as the
// boot finds the record of the release before (the third issue of
// TestAnIssueClosesWhenTheChecksOfItsGoalPass), its own #43 open. It links acme/deploy#6990, which
// GitHub merged at 09:30, and the read of the link records the merge, which a run past its first
// phase with no start counts. Its retro step starts at 10:00: the run's start is 09:30, no later
// than #6990's merge, and the retro's start is 10:00. The run reaches merging, and two rows end it:
//
//   - a person sets LEGION-209 done with #43 open: the leave opens the check of #6990 at
//     merge-6990, the newest merge of the run;
//   - GitHub merges #43 at 10:30: LEGION-209 moves into verifying at #43's merge, the newest merge
//     of the run, made after #6990's, and the read of its checks opens the check of each merge of
//     the run, #43's at merge-43 and #6990's at merge-6990.
//
// The fault it catches: a retro step that writes the run's first start at its own start
// (MarkRetroStarted's insert, with no runStart), under which the run starts at 10:00 and #6990's
// merge, which the run counted, falls before it: the leave finds no merge of the run in the first
// row and opens no check.
func TestARunsFirstStartWrittenAtItsRetroKeepsTheMergesItCounted(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, r *retroRig)
	}{
		{name: "a person's done with the own pull request open", end: func(t *testing.T, r *retroRig) {
			r.at(2 * time.Hour)
			r.person(t, child, "done")
			if got := issueAt(t, r.pool, child); got != phase.Done {
				t.Fatalf("after a person's done on %s it stands in %s, want done", child, got)
			}
			if check := productionCheck(t, r.pool, child); check == nil || check.Repo != deployLink.Repo || check.Number != deployLink.Number ||
				check.MergeSHA != "merge-6990" {
				t.Fatalf("after a person's done on %s its check = %+v, want the check of %s at merge-6990, the newest merge of its run", child, check, linkedPR)
			}
		}},
		{name: "the own merge after the linked one", end: func(t *testing.T, r *retroRig) {
			r.at(time.Hour + 30*time.Minute)
			mustSpend(t, "the merge of #43", r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43",
				HeadSHA: "head-" + child, MergedAt: retroOpened.Add(time.Hour + 30*time.Minute)}))
			if got := issueAt(t, r.pool, child); got != phase.Verifying {
				t.Fatalf("after the merge of #43 %s stands in %s, want verifying: nothing of its set holds its close", child, got)
			}
			r.readChecks("read:"+child, child, issueRecord(t, r.pool, child).Generation)
			if got := issueRecord(t, r.pool, child).Merge; got.Repo != "sjawhar/legion" || got.Number != 43 || got.SHA != "merge-43" {
				t.Fatalf("after the merge of #43 the merge snapshot of %s = %+v, want #43's at merge-43, the newest merge of its run", child, got)
			}
			checkOfEachMerge(t, r.pool, child, "the read of "+child+"'s checks",
				record.Merge{Repo: "sjawhar/legion", Number: 43, SHA: "merge-43"}, record.Merge{Repo: deployLink.Repo, Number: deployLink.Number, SHA: "merge-6990"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, child, "LEGION-208", phase.Reviewing, 43)
			assertNeverStarted(t, r.pool, child)
			r.seq++
			mustSpend(t, "the link of "+linkedPR, r.apply("linked-6990", linkEvent(t, r.pool, child, "LEGION-208", r.seq, deployLink)))
			merge := retroOpened.Add(30 * time.Minute)
			r.at(40 * time.Minute)
			mustSpend(t, "the read of "+linkedPR+", merged", r.apply("read-6990", mergedDeployRead(child, merge, merge.Add(time.Minute))))
			if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestMerged || !pr.Linked {
				t.Fatalf("premise: after its read %s is %+v, want it merged and linked: a run past its first phase with no start counts its merge", linkedPR, pr)
			}
			assertNeverStarted(t, r.pool, child)

			retro := retroOpened.Add(time.Hour)
			r.at(time.Hour)
			// The walk from reviewing, where the record of the release before stands, to merging: the
			// review's approval, the owner's sign-off, which starts the retro's step, and the retro.
			step := func(trigger TriggerKind, to phase.Phase) {
				move(t, r.pool, r.engine, child, trigger, record.TaskPlace{}, record.PhaseRow{})
				issueStandsIn(t, r.pool, child, to)
			}
			step(TriggerReviewApproved, phase.Accepting)
			step(TriggerSignOff, phase.Retro)
			run := issueRecord(t, r.pool, child).Generation
			row, found := runRetroOf(t, r.pool, child, run)
			if !found || row.startedAt.After(merge) || row.retroStartedAt == nil || !row.retroStartedAt.Equal(retro) {
				t.Fatalf("the run_retros row of %s run %d once its retro started holds its start at %s and its retro's at %v (found %t), want its start no "+
					"later than %s, when GitHub made %s's merge, which the run counted, and its retro's start at %s", child, run,
					row.startedAt.UTC().Format(time.RFC3339Nano), row.retroStartedAt, found, merge.Format(time.RFC3339), linkedPR, retro.Format(time.RFC3339))
			}
			step(TriggerRetroCompleted, phase.Merging)
			tc.end(t, r)
		})
	}
}
