package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// taskBranchReadRows is the id of each task_branch_read row of task e the outbox holds for
// taskBranchIssue, oldest first.
func taskBranchReadRows(t *testing.T, rig *taskBranchRig) []int64 {
	t.Helper()
	var ids []int64
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id from outbox where issue = $1 and kind = $2 and payload->>'task' = 'e' order by id`,
			taskBranchIssue.Key, string(record.OutboxKindTaskBranchRead))
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		return err
	}); err != nil {
		t.Fatalf("read the task branch reads of %s: %v", taskBranchIssue.Key, err)
	}
	return ids
}

// readRowAfterReport takes the report of e's merger (atMergeWithNoPullRequest, reportMerge) and
// answers the one read of e's branch that report asked, failing the test unless the report left the
// issue in merging with exactly that one read queued.
func readRowAfterReport(t *testing.T, rig *taskBranchRig, merger record.Run) int64 {
	t.Helper()
	reportMerge(t, rig, merger)
	stillMerging(t, rig, "the merger's report of e, whose branch no read cleared")
	reads := taskBranchReadRows(t, rig)
	if len(reads) != 1 {
		t.Fatalf("after the merger's report the outbox holds the reads %v of e's branch; want the one the report asked", reads)
	}
	return reads[0]
}

// The read of the branch of e, the task that merges with no pull request of its own
// (atMergeWithNoPullRequest), which its merger's report asks (record.TaskBranchRead), reads the head
// GitHub holds for e's branch and compares main with it:
//   - "nothing ahead of main": e's branch holds nothing main lacks. The read applies its answer
//     with nothing ahead (intake.TaskBranchRead), which clears e's branch at the head it read, and
//     the merge finishes: the issue stands in verifying, e done at its merge, and GitHub holds no
//     pull request.
//   - "a commit ahead of main": a commit main lacks lands on e's branch, and no push of it is heard.
//     The read opens e's pull request on GitHub and applies its answer as ahead, which clears
//     nothing: the issue stands in merging, e running at its merge, its branch read clear nowhere,
//     and no read of it is asked again, since the record of the pull request it opened is what ends
//     the merge's wait.
//
// The fault each case catches is the read answering the other way: a read that finds nothing ahead
// where a commit is ahead loses that commit, and one that finds a commit ahead where none is leaves
// the merge waiting for a pull request nobody opens.
func TestATaskBranchReadAnswersWhetherTheBranchHoldsWorkMainLacks(t *testing.T) {
	t.Parallel()
	t.Run("nothing ahead of main", func(t *testing.T) {
		t.Parallel()
		rig, merger := atMergeWithNoPullRequest(t)
		read := readRowAfterReport(t, rig, merger)
		head := rig.github.Head(t, rig.branch(t, "e"))
		if err := rig.execute(read); err != nil {
			t.Fatalf("the read of e's branch answered %v; want it finished", err)
		}
		mergeFinished(t, rig, "the read of e's branch, which holds nothing main lacks")
		if e := rig.task(t, "e"); e.BranchReadHead != head || e.BranchHead != head {
			t.Fatalf("after the read e's branch is heard at %q and read clear at %q; want both %s, the head the read found", e.BranchHead, e.BranchReadHead, head)
		}
		if pulls := rig.github.PullRequests(); len(pulls) != 0 {
			t.Fatalf("the read opened the pull requests %+v; want none: e's branch holds nothing main lacks", pulls)
		}
		if reads := taskBranchReadRows(t, rig); len(reads) != 0 {
			t.Fatalf("after the read the outbox still holds the reads %v of e's branch; want none", reads)
		}
	})
	t.Run("a commit ahead of main", func(t *testing.T) {
		t.Parallel()
		rig, merger := atMergeWithNoPullRequest(t)
		branch := rig.branch(t, "e")
		rig.github.Commit(t, branch, map[string]string{"late.txt": "late work\n"}, "e: work landed after its join")
		read := readRowAfterReport(t, rig, merger)
		if err := rig.execute(read); err != nil {
			t.Fatalf("the read of e's branch answered %v; want it finished", err)
		}
		stillMerging(t, rig, "the read of e's branch, which holds a commit main lacks")
		pulls := rig.github.PullRequests()
		if len(pulls) != 1 {
			t.Fatalf("the pull requests GitHub holds after the read = %+v; want the one the read opens for task e", pulls)
		}
		if wrong := legionPullRequest(pulls[0], "e", branch, "main"); wrong != "" {
			t.Fatalf("the pull request the read opened for task e = %+v: %s", pulls[0], wrong)
		}
		if e := rig.task(t, "e"); e.BranchReadHead != "" {
			t.Fatalf("after the read ahead of main e's branch is read clear at %q; want nowhere", e.BranchReadHead)
		}
		if reads := taskBranchReadRows(t, rig); len(reads) != 0 {
			t.Fatalf("after the read ahead of main the outbox holds the reads %v of e's branch; want none: the opened pull request ends the wait", reads)
		}
	})
}

// The record heard a head of e's branch (a push of it applied) that the head GitHub holds for the
// branch does not hold: a commit on main, which is no commit of e's branch. The read finds GitHub's
// head does not hold the head heard, so it reads nothing more and waits to read again
// (wait.ErrWaiting), clearing nothing and opening nothing; the row stays queued. Once the push of
// GitHub's head is heard, the read runs again and clears the branch, and the merge finishes. The
// fault it catches is a read that answers for a head older than the one heard, which the workflow
// would refuse, so the merge would wait for a read nobody asks again.
func TestATaskBranchReadOfAHeadThatDoesNotHoldTheHeadHeardReadsAgain(t *testing.T) {
	t.Parallel()
	rig, merger := atMergeWithNoPullRequest(t)
	branch := rig.branch(t, "e")
	head := rig.github.Head(t, branch)
	elsewhere := rig.github.Commit(t, "main", map[string]string{"main.txt": "main moved\n"}, "main moved")
	applyAsGitHub(t, rig, "push-elsewhere", intake.Push{Repo: taskBranchIssue.Repo, Branch: branch, Before: head, After: elsewhere,
		Pusher: "legion-implement[bot]", Sender: "legion-implement[bot]"})
	if e := rig.task(t, "e"); e.BranchHead != elsewhere {
		t.Fatalf("premise: after the push e's branch is heard at %q; want %s", e.BranchHead, elsewhere)
	}
	read := readRowAfterReport(t, rig, merger)
	if err := rig.execute(read); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the read of e's branch, whose head on GitHub does not hold the head heard, answered %v; want it to wait and read again", err)
	}
	stillMerging(t, rig, "a read of e's branch that waits to read again")
	if pulls := rig.github.PullRequests(); len(pulls) != 0 {
		t.Fatalf("the waiting read opened the pull requests %+v; want none", pulls)
	}
	if e := rig.task(t, "e"); e.BranchReadHead != "" {
		t.Fatalf("after the waiting read e's branch is read clear at %q; want nowhere", e.BranchReadHead)
	}
	if reads := taskBranchReadRows(t, rig); len(reads) != 1 || reads[0] != read {
		t.Fatalf("after the waiting read the outbox holds the reads %v of e's branch; want row %d alone, queued to read again", reads, read)
	}
	applyAsGitHub(t, rig, "push-back", intake.Push{Repo: taskBranchIssue.Repo, Branch: branch, Before: elsewhere, After: head,
		Pusher: "legion-implement[bot]", Sender: "legion-implement[bot]"})
	if err := rig.execute(read); err != nil {
		t.Fatalf("the read of e's branch once its head is heard answered %v; want it finished", err)
	}
	mergeFinished(t, rig, "the read of e's branch once GitHub's head was heard")
}
