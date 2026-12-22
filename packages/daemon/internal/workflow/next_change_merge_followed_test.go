package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// inRepository is block with each basis in repo, as Dispatch names the branch a check compares
// with in the repository of the merge it reads, here a linked pull request's of another
// repository than the issue's (record.CloseFacts' mergeBranchBasis).
func inRepository(block dispatch.CheckBlock, repo string) dispatch.CheckBlock {
	block.ComparedWith = slices.Clone(block.ComparedWith)
	for at := range block.ComparedWith {
		block.ComparedWith[at].Repo = repo
	}
	return block
}

// The merge snapshot a next change's clear keeps is the newest merge of the issue's set, by
// GitHub's merged_at, the task's own breaking a tie only (record.Store.ClearChangeGeneration,
// dispatch://INFRA-5910 D6): the merge the issue entered verifying at, which its checks read and
// the change follows. LEGION-208 links acme/deploy#6990, which merges while its own #42 is open,
// so the issue waits in merging; then #42 merges and the issue enters verifying at the newer of
// the two merges. A check fails, so its next change starts, and that start deletes the merged rows
// of #42 and #6990. Its rows:
//   - acme/deploy#6990 merged after #42: the issue enters verifying at #6990's merge, and after the
//     start's clear the snapshot is still #6990's, in acme/deploy at its merge commit;
//   - #42 merged after acme/deploy#6990: the snapshot is #42's before and after the clear.
//
// The fault it catches: a clear that keeps the merge of the task's own row whatever its time,
// under which the first row's change starts its branch at #42's merge, older than the merge its
// checks read, and the change follows a merge the issue never verified.
func TestANextChangeKeepsTheNewestMergeOfTheSetAsItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// linkedAt is GitHub's merged_at of acme/deploy#6990, beside #42's at waitMergedAt.
		linkedAt time.Time
		want     record.Merge
	}{
		{name: "the linked pull request merged last", linkedAt: waitMergedAt.Add(30 * time.Second),
			want: record.Merge{Number: deployLink.Number, SHA: deployMerged.MergeSHA, Repo: deployLink.Repo}},
		{name: "the own pull request merged last", linkedAt: waitMergedAt.Add(-30 * time.Minute),
			want: record.Merge{Number: waitRootNumber, SHA: waitRootMerge, Repo: waitRepo}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, "retro")
			rig.fact(linksOf(waitRoot, 2, "retro", deployLink))
			rig.fact(linkRead(waitRoot, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy"))
			linked := deployMerged
			linked.MergedAt = tc.linkedAt
			rig.fact(linked)
			rig.mergeRoot()
			snapshotIs := func(when string, want record.Merge) {
				t.Helper()
				if got := rig.issue(waitRoot).Merge; got.Number != want.Number || !strings.EqualFold(got.Repo, want.Repo) || got.SHA != want.SHA {
					t.Fatalf("the merge snapshot of %s %s = %s#%d at %s, want %s#%d at %s, the newest merge of its set",
						waitRoot, when, got.Repo, got.Number, got.SHA, want.Repo, want.Number, want.SHA)
				}
			}
			rig.stands(waitRoot, phase.Verifying, "retro")
			snapshotIs("in verifying", tc.want)

			rig.read(waitRoot, answerOf(waitRoot, nil, inRepository(failing("c-after", tc.want.SHA), tc.want.Repo)))
			rig.started(waitRoot, changeGeneration, 1)
			for _, pr := range []struct {
				repo   string
				number int
			}{{waitRepo, waitRootNumber}, {deployLink.Repo, deployLink.Number}} {
				if row := storedPullRequest(t, rig.pool, pr.repo, pr.number); row != nil {
					t.Fatalf("premise: after the next change's start %s#%d is %+v, want its row deleted with the generation before", pr.repo, pr.number, row)
				}
			}
			snapshotIs("after its next change's clear", tc.want)
		})
	}
}

// A next change follows a merge by its repository and its number, as every reference the record
// keeps to a pull request names it (Issue.NextChangeFollowsRepo and NextChangeFollows,
// dispatch://INFRA-5910 D1). Its rows:
//   - the change follows acme/deploy#42: LEGION-208's own #41 merges, and acme/deploy#42, which it
//     links, merges after it, so the issue enters verifying at acme/deploy#42's merge, and a failed
//     check starts its next change there. The change opens its own #42, in the issue's repository,
//     and a person merges it in the change's retro. A read that passes the change's check leaves
//     the change open, since #42 of the issue's repository is the change's own merge and not the
//     merge it follows, and the retro's completion ends the change as merged by #42, its reason
//     merged.
//   - the reverse: the change follows the issue's own #42, which merges after acme/deploy#42, and
//     opens no pull request of its own. The merged #42 comes back, as an opened and a merge
//     delivered again write it, and a read that passes the change's check ends the change with no
//     pull request: #42 of the issue's repository is the merge it follows.
//
// The fault it catches: a change that follows a number alone, under which the first row's read
// ends the change with no pull request while its own #42 merged, its retro unfinished, and its
// reason never marked merged.
func TestANextChangeFollowsTheMergeByRepositoryAndNumber(t *testing.T) {
	t.Parallel()
	deploy := intake.PullRequestLink{Repo: "acme/deploy", Number: 42}
	const deployMerge = "merge-deploy-42"
	// link links acme/deploy#42 on the root, which stands in merging, open, so it holds the close.
	link := func(rig *waitRig) {
		rig.t.Helper()
		rig.fact(linksOf(waitRoot, 2, "retro", deploy))
		rig.fact(linkRead(waitRoot, deploy.Repo, deploy.Number, record.PullRequestOpen, "fix/deploy"))
	}
	// deployMerges is GitHub's merge of acme/deploy#42 at at.
	deployMerges := func(rig *waitRig, at time.Time) {
		rig.t.Helper()
		rig.fact(intake.PullRequestMerged{Repo: deploy.Repo, Number: deploy.Number, MergeSHA: deployMerge, HeadSHA: "head-42", MergedAt: at})
	}
	// clearedRead is the read of acme/deploy#42's link that the change's start queued, finding it
	// merged: it records nothing, and the link holds nothing of the change's close.
	clearedRead := func(rig *waitRig, at time.Time) {
		rig.t.Helper()
		read := linkRead(waitRoot, deploy.Repo, deploy.Number, record.PullRequestMerged, "fix/deploy")
		read.MergeSHA, read.MergedAt, read.Cleared = deployMerge, at, true
		rig.fact(read)
		if pr := storedPullRequest(rig.t, rig.pool, deploy.Repo, deploy.Number); pr != nil {
			rig.t.Fatalf("premise: after the clear's read of %s#%d the record holds %+v, want nothing", deploy.Repo, deploy.Number, pr)
		}
	}

	t.Run("the change's own #42 is not the linked acme/deploy#42 it follows", func(t *testing.T) {
		rig := newWaitRig(t, "")
		seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
			Title: "root", Phase: phase.Merging, Generation: waitGeneration, Status: "retro", DispatchStatus: "retro", Rank: "U", LastDispatchSeq: 1}, phase.Merging)
		seedTreeLifecycle(t, rig.pool, waitRoot)
		seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleMerger, Claim: "root-merger", HandoffCommit: headOne})
		seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 41,
			Branch: claim.IssueBranch(waitRoot), Base: "main", HeadSHA: headOne, Failing: []string{}})
		linkedAt := waitMergedAt.Add(30 * time.Second)
		link(rig)
		rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: 41, MergeSHA: waitRootMerge, HeadSHA: headOne, MergedAt: waitMergedAt})
		rig.stands(waitRoot, phase.Merging, "retro")
		deployMerges(rig, linkedAt)
		if got := rig.issue(waitRoot); got.Phase != phase.Verifying || got.Merge.Number != deploy.Number || !strings.EqualFold(got.Merge.Repo, deploy.Repo) {
			t.Fatalf("premise: after the merges of #41 and %s#%d %s stands in %s at the merge of %s#%d, want verifying at %s#%d's, made last",
				deploy.Repo, deploy.Number, waitRoot, got.Phase, got.Merge.Repo, got.Merge.Number, deploy.Repo, deploy.Number)
		}
		rig.read(waitRoot, answerOf(waitRoot, nil, inRepository(failing("c-after", deployMerge), deploy.Repo)))
		rig.started(waitRoot, changeGeneration, 1)
		clearedRead(rig, linkedAt)

		rig.standIn(waitRoot, phase.Retro, "retro")
		seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleImplementer, Claim: wakeTokenOf(t, waitRoot, claim.RoleImplementer)})
		rig.pullRequestMerges(waitRoot, 42, waitLaterMerge, headTwo)
		if got := rig.issue(waitRoot); got.Phase != phase.Retro || got.NextChange != changeGeneration || got.Merge.Number != 42 ||
			!strings.EqualFold(got.Merge.Repo, waitRepo) {
			t.Fatalf("premise: %s after its #42 merged in its retro stands in %s with change %d open and the snapshot of %s#%d, want retro, change %d and %s#42",
				waitRoot, got.Phase, got.NextChange, got.Merge.Repo, got.Merge.Number, changeGeneration, waitRepo)
		}

		rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitLaterMerge)))

		if got := rig.issue(waitRoot); got.Phase != phase.Retro || got.NextChange != changeGeneration {
			t.Fatalf("%s after a read passing its change's check stands in %s with change %d open, want change %d still in retro: its own %s#42 merged, and the merge it follows is %s#42",
				waitRoot, got.Phase, got.NextChange, changeGeneration, waitRepo, deploy.Repo)
		}
		if ended := rig.stored(waitRoot).Ended; ended != nil {
			t.Fatalf("the stored wait's end after the read = %+v, want none: change %d opened %s#42", ended, changeGeneration, waitRepo)
		}
		if result := rig.fact(intake.HandoffComplete{Issue: waitRoot, Role: claim.RoleImplementer, Claim: wakeTokenOf(t, waitRoot, claim.RoleImplementer), Generation: changeGeneration,
			Summary: "retro done", Commit: headTwo}); result.Refusal != nil {
			t.Fatalf("the change's retro completion = %+v, want it taken", result.Refusal)
		}
		rig.stands(waitRoot, phase.Verifying, "retro")
		if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 42 {
			t.Fatalf("the stored wait's end = %+v, want change %d merged as #42", ended, changeGeneration)
		}
		if rows := rig.defectRows(waitRoot); len(rows) != 1 || !rows[0].merged {
			t.Fatalf("the reasons = %+v, want the change's one reason merged", rows)
		}
	})

	t.Run("the reverse: the change follows its own #42 beside the linked acme/deploy#42", func(t *testing.T) {
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		linkedAt := waitMergedAt.Add(-30 * time.Minute)
		link(rig)
		deployMerges(rig, linkedAt)
		rig.stands(waitRoot, phase.Merging, "retro")
		rig.mergeRoot()
		if got := rig.issue(waitRoot); got.Phase != phase.Verifying || got.Merge.Number != waitRootNumber || !strings.EqualFold(got.Merge.Repo, waitRepo) {
			t.Fatalf("premise: after the merges of %s#%d and #42 %s stands in %s at the merge of %s#%d, want verifying at #42's, made last",
				deploy.Repo, deploy.Number, waitRoot, got.Phase, got.Merge.Repo, got.Merge.Number)
		}
		rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
		rig.started(waitRoot, changeGeneration, 1)
		clearedRead(rig, linkedAt)

		rig.fact(intake.PullRequestOpened{Repo: waitRepo, Number: waitRootNumber, Branch: claim.IssueBranch(waitRoot), Base: "main", HeadSHA: headOne})
		rig.mergeRoot()
		if pr := storedPullRequest(t, rig.pool, waitRepo, waitRootNumber); pr == nil || pr.State != record.PullRequestMerged {
			t.Fatalf("premise: %s#%d after its opened and its merge came again = %+v, want it merged", waitRepo, waitRootNumber, pr)
		}

		rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))

		rig.stands(waitRoot, phase.Verifying, "todo")
		if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != 0 {
			t.Fatalf("%s after the read stands at generation %d with change %d open, want %d with none", waitRoot, got.Generation, got.NextChange, changeGeneration)
		}
		if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 0 {
			t.Fatalf("the stored wait's end = %+v, want change %d ended with no pull request: %s#42 is the merge it follows", ended, changeGeneration, waitRepo)
		}
	})
}

func TestAnOpenNextChangePullRequestKeepsTheCloseWaitingAfterItsPredecessorReplays(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	rig.standIn(waitRoot, phase.Merging, "retro")

	open := func(number int, head string) {
		rig.fact(intake.PullRequestOpened{Repo: waitRepo, Number: number, Branch: claim.IssueBranch(waitRoot), Base: "main", HeadSHA: head})
	}
	const current = 45
	open(current, headTwo)
	if pr := storedPullRequest(t, rig.pool, waitRepo, current); pr == nil || pr.State != record.PullRequestOpen {
		t.Fatalf("the next change's pull request = %+v, want #%d open", pr, current)
	}
	if before := rig.issue(waitRoot); !before.ObservedCloseWaits || before.Phase != phase.Merging {
		t.Fatalf("before replay the change stands in %s with waits=%t, want merging with a close wait", before.Phase, before.ObservedCloseWaits)
	}

	open(waitRootNumber, headOne)
	rig.mergeRoot()

	history := storedPullRequest(t, rig.pool, waitRepo, waitRootNumber)
	if history == nil || history.State != record.PullRequestMerged || history.MergedAsOwn {
		t.Errorf("the replayed predecessor = %+v, want merged history without the own-merge mark", history)
	}
	after := rig.issue(waitRoot)
	if after.Generation != changeGeneration || after.NextChange != changeGeneration || after.Phase != phase.Merging || !after.ObservedCloseWaits {
		t.Errorf("after replay phase=%s generation=%d change=%d waits=%t, want the same waiting change still in merging",
			after.Phase, after.Generation, after.NextChange, after.ObservedCloseWaits)
	}
}

func TestEnteringMergingDoesNotTakeThePredecessorOfAnOpenChange(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	rig.standIn(waitRoot, phase.Retro, "retro")
	approvedGate(t, rig, waitRoot)

	rig.fact(intake.PullRequestOpened{Repo: waitRepo, Number: waitRootNumber, Branch: claim.IssueBranch(waitRoot), Base: "main", HeadSHA: headOne})
	rig.mergeRoot()
	issue := rig.issue(waitRoot)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		scope, err := rig.engine.mergingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		pr, err := rig.engine.scopePullRequestRow(ctx, tx, scope)
		if err != nil {
			return err
		}
		if pr == nil || pr.State != record.PullRequestMerged || pr.Number != waitRootNumber {
			t.Fatalf("the merge task's recorded pull request = %+v, want only the merged predecessor", pr)
		}
		return rig.engine.transition(ctx, tx, scope, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{}, pr, "")
	})
	if got := rig.issue(waitRoot); got.Phase != phase.Merging || got.NextChange != changeGeneration {
		t.Fatalf("finishing retro left phase %s, change %d; want the current change still open at merging", got.Phase, got.NextChange)
	}
}
