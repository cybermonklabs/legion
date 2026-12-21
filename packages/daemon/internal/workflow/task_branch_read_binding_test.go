package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Heads of M's branch the cases below hear and read.
const (
	branchHeadOne = "1111111111111111111111111111111111111111"
	branchHeadTwo = "2222222222222222222222222222222222222222"
)

// mergeReportedWithNoPull is M at its merge (mergeTaskAtItsMerge), its merger's start delivered,
// with no pull request of its own (the record's row of it deleted) and its merger's report taken:
// the report finishes nothing, since no read of M's branch stands, and asks one read of it, a
// task_branch_read row of M (the workflow core's read_branch). It answers the fixture and the
// apply of a fact.
func mergeReportedWithNoPull(t *testing.T) (*attestationFixture, func(id string, fact intake.Fact) intake.Result) {
	t.Helper()
	f := mergeTaskAtItsMerge(t)
	key, own := f.issue.Key, f.pulls["m"]
	deliverStart(t, f.pool, key, "m", claim.RoleMerger)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return record.NewStore().DeletePullRequest(t.Context(), tx, own.Repo, own.Number)
	})
	apply := applyFactsRaw(t, f.pool, f.engine)
	run := taskRoleRun(t, f.pool, f.engine, key, "m", claim.RoleMerger)
	report := completedBy(t, key, claim.RoleMerger, "merger", "m", "")
	report.Claim, report.Entry, report.Commit = run.Claim, run.Entry.Entry, own.HeadSHA
	report.HandoffRecord, report.HandoffVersion = "", 0
	mustTake(t, "M's merger's report", apply("merger-report", report))
	stillOpen(t, f.pool, key, phase.Merging, "the merger's report of M, whose branch no read cleared")
	if reads := branchReadRowsOf(t, f, "m"); len(reads) != 1 {
		t.Fatalf("premise: after the merger's report the outbox holds %d reads of M's branch; want the one the report asked", len(reads))
	}
	return f, apply
}

// branchReadRowsOf is the id of each task_branch_read row of task the outbox holds for f's issue.
func branchReadRowsOf(t *testing.T, f *attestationFixture, task string) []int64 {
	t.Helper()
	return branchReadRowsAt(t, f.pool, f.issue.Key, f.issue.Generation, task)
}

// branchReadRowsAt is the id of each task_branch_read row of task of key at generation the outbox
// holds.
func branchReadRowsAt(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, task string) []int64 {
	t.Helper()
	var ids []int64
	for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindTaskBranchRead)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindTaskBranchRead, Issue: key, Payload: row.payload})
		if err != nil {
			t.Fatalf("decode the read row %d of %s: %v", row.id, key, err)
		}
		if read := payload.(record.TaskBranchRead); read.Task == task && read.Generation == generation {
			ids = append(ids, row.id)
		}
	}
	return ids
}

// answerBranchReadClear is answerBranchRead of f's issue.
func answerBranchReadClear(t *testing.T, f *attestationFixture, apply func(string, intake.Fact) intake.Result, task, head, after string) {
	t.Helper()
	answerBranchRead(t, f.pool, apply, f.issue.Key, task, head, after)
}

// answerBranchRead fails the test unless key stands in merging with one read of task's branch asked
// (the workflow core's read_branch, after after), and then applies that read's answer as the
// outbox applies it: the branch holds nothing main lacks at the head heard for it last
// (record.PlanTask.BranchHead), else, where none was heard, at head.
func answerBranchRead(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key, task, head, after string) {
	t.Helper()
	stillOpen(t, pool, key, phase.Merging, after+", before any read of "+task+"'s branch")
	generation := storedIssue(t, pool, key).Generation
	if reads := branchReadRowsAt(t, pool, key, generation, task); len(reads) != 1 {
		t.Fatalf("after %s the outbox holds the reads %v of %s's branch; want one", after, reads, task)
	}
	var heard string
	if err := pool.QueryRow(t.Context(), `select branch_head from plan_tasks where issue = $1 and generation = $2 and task = $3`,
		key, int64(generation), task).Scan(&heard); err != nil {
		t.Fatalf("read the head heard for %s's branch: %v", task, err)
	}
	if heard != "" {
		head = heard
	}
	mustTake(t, "the read of "+task+"'s branch", apply("read-"+task+"-"+head, intake.TaskBranchRead{Issue: key,
		Generation: generation, Task: task, Head: head, Heard: heard}))
}

// leaseRow holds the outbox row id under a live lease, as the lane that runs it holds it while the
// fact it applies is applied.
func leaseRow(t *testing.T, f *attestationFixture, id int64) {
	t.Helper()
	tag, err := f.pool.Exec(t.Context(), `update outbox set lease_token = 'running', lease_until = now() + interval '5 minutes' where id = $1`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("lease the outbox row %d: %d rows, %v", id, tag.RowsAffected(), err)
	}
}

// pushToBranchOf applies GitHub's push of after to the branch of task.
func pushToBranchOf(t *testing.T, f *attestationFixture, apply func(string, intake.Fact) intake.Result, task, before, after string) {
	t.Helper()
	branch := tasksOf(t, f.pool, f.engine, f.issue.Key)[task].BranchOf(f.issue.Key)
	mustTake(t, "the push to "+branch, apply("push-"+after, intake.Push{Repo: f.issue.GitHubRepo, Branch: branch, Before: before, After: after,
		Pusher: "legion-implement[bot]", Sender: "legion-implement[bot]"}))
}

// The binding of a read of a task's branch to the last head heard for it (workflow's
// taskBranchRead): a read that found nothing main lacks clears the branch only where the head heard
// last (record.PlanTask.BranchHead) is none, is the head the read began from (Heard: no push was
// heard since the read was queued, and the read compared a head that holds it), or is the read's own
// head. M's merger has reported (mergeReportedWithNoPull), and its read's row runs (leased) when its
// answer applies.
//   - "a push heard after the read began": GitHub's push of h2 to M's branch is applied, then the
//     read's answer of h1, begun from h1. h2 is a commit the read may not have compared, so the
//     answer clears nothing and the merge does not finish; the settle it raises asks the next read,
//     a second task_branch_read row beside the running one. That read's answer at h2 then clears
//     the branch, and the merge finishes.
//   - "a head heard before the read began, which its head holds": the push of h1 is applied, then the
//     read's answer of h2, begun from h1. The merge finishes.
//   - "no head heard": the read's answer of h1, begun from none, takes h1 as the head heard, and the
//     merge finishes.
//
// The fault the first case catches is a read that clears whatever was heard after it began, so the
// merge finishes while h2's commit is in no pull request; the plant drops the push's write of the
// head heard (Engine.push's heardTaskBranchHead), under which the first answer finishes the merge.
func TestAReadOfATasksBranchClearsItOnlyAtTheLastHeadHeard(t *testing.T) {
	t.Parallel()
	read := func(f *attestationFixture, head, heard string) intake.TaskBranchRead {
		return intake.TaskBranchRead{Issue: f.issue.Key, Generation: f.issue.Generation, Task: "m", Head: head, Heard: heard}
	}
	t.Run("a push heard after the read began", func(t *testing.T) {
		t.Parallel()
		f, apply := mergeReportedWithNoPull(t)
		key := f.issue.Key
		first := branchReadRowsOf(t, f, "m")[0]
		pushToBranchOf(t, f, apply, "m", branchHeadOne, branchHeadTwo)
		if reads := branchReadRowsOf(t, f, "m"); len(reads) != 1 {
			t.Fatalf("premise: after the push the outbox holds the reads %v of M's branch; want the waiting row %d alone", reads, first)
		}
		leaseRow(t, f, first)
		mustTake(t, "the read of M's branch at h1", apply("read-h1", read(f, branchHeadOne, branchHeadOne)))
		m := tasksOf(t, f.pool, f.engine, key)["m"]
		stillOpen(t, f.pool, key, phase.Merging, "a read of M's branch at h1 after the push of h2 was heard")
		if m.State != record.TaskRunning || m.Place != atMergePlace || m.BranchReadHead != "" || m.BranchHead != branchHeadTwo {
			t.Fatalf("after the read at h1 M is %s at %+v, its branch heard at %q and read clear at %q; want it running at its merge, heard at h2 and read clear nowhere",
				m.State, m.Place, m.BranchHead, m.BranchReadHead)
		}
		reads := branchReadRowsOf(t, f, "m")
		if len(reads) != 2 || reads[0] != first {
			t.Fatalf("after the stale read the outbox holds the reads %v of M's branch; want the running row %d and a new one", reads, first)
		}
		mustTake(t, "the read of M's branch at h2", apply("read-h2", read(f, branchHeadTwo, branchHeadTwo)))
		closedDone(t, f.pool, key, "the read of M's branch at h2, the head heard")
		if m := tasksOf(t, f.pool, f.engine, key)["m"]; m.State != record.TaskDone || m.Place != atMergePlace {
			t.Fatalf("after the read at h2 M is %s at %+v; want it done at its merge", m.State, m.Place)
		}
	})
	t.Run("a head heard before the read began, which its head holds", func(t *testing.T) {
		t.Parallel()
		f, apply := mergeReportedWithNoPull(t)
		pushToBranchOf(t, f, apply, "m", "", branchHeadOne)
		mustTake(t, "the read of M's branch at h2 begun from h1", apply("read-h2", read(f, branchHeadTwo, branchHeadOne)))
		closedDone(t, f.pool, f.issue.Key, "a read of M's branch at h2 that holds h1, the head heard")
		if m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]; m.BranchHead != branchHeadTwo || m.BranchReadHead != branchHeadTwo {
			t.Fatalf("after the read M's branch is heard at %q and read clear at %q; want both h2", m.BranchHead, m.BranchReadHead)
		}
	})
	t.Run("no head heard", func(t *testing.T) {
		t.Parallel()
		f, apply := mergeReportedWithNoPull(t)
		mustTake(t, "the read of M's branch at h1", apply("read-h1", read(f, branchHeadOne, "")))
		closedDone(t, f.pool, f.issue.Key, "a read of M's branch at h1 with no head heard")
	})
}

// A read of M's branch that found a commit main lacks (Ahead) recorded M's pull request first, #61
// of M's branch onto main, as its opened records it (the daemon's taskBranchRead), and names it: the
// read records nothing more and asks no read again, and #61 is M's own pull request, which its
// merger merges. The fault it catches is a read that ahead of main clears the branch, or one that
// asks the read again at once, a loop of reads of GitHub.
func TestAReadOfATasksBranchThatFoundWorkAheadClearsNothingAndAsksNoReadAgain(t *testing.T) {
	t.Parallel()
	f, apply := mergeReportedWithNoPull(t)
	first := branchReadRowsOf(t, f, "m")[0]
	leaseRow(t, f, first)
	own := f.pulls["m"]
	mustTake(t, "the opened of #61, which the read of M's branch records", apply("read-ahead-opened", intake.PullRequestOpened{Repo: own.Repo,
		Number: 61, Branch: own.Branch, Base: "main", HeadSHA: branchHeadOne, UpdatedAt: stepClock.Add(time.Hour)}))
	mustTake(t, "the read of M's branch, ahead of main", apply("read-ahead", intake.TaskBranchRead{Issue: f.issue.Key,
		Generation: f.issue.Generation, Task: "m", Head: branchHeadOne, Ahead: true, PullRequest: 61}))
	stillOpen(t, f.pool, f.issue.Key, phase.Merging, "a read of M's branch that found work main lacks")
	if m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]; m.BranchReadHead != "" {
		t.Fatalf("after the read ahead of main M's branch is read clear at %q; want nowhere", m.BranchReadHead)
	}
	if reads := branchReadRowsOf(t, f, "m"); len(reads) != 1 || reads[0] != first {
		t.Fatalf("after the read ahead of main the outbox holds the reads %v of M's branch; want the running row %d alone", reads, first)
	}
	if ownNow := censusOwnPull(t, f, "m"); ownNow == nil || ownNow.Number != 61 || ownNow.State != record.PullRequestOpen {
		t.Fatalf("M's own pull request after the read ahead of main = %+v; want #61, open", ownNow)
	}
}

// A read of M's branch that answers a commit main lacks (Ahead) while the record holds no pull
// request of M's own is no answer the read gives: the read records the pull request it opened or
// found open as M's own before it answers ahead (the daemon's taskBranchRead). Taken, it would leave
// the merge waiting for a pull request the record does not hold, with no event to come. So the fact
// fails and writes nothing: the issue stands in merging, M's branch is read clear nowhere, and the
// running read's row is the one read of M's branch the outbox holds, to run again on its backoff.
// The fault it catches is an ahead read taken with no pull request of the task's own recorded.
func TestAReadOfATasksBranchAheadWithNoPullRequestOfItsOwnRecordedFails(t *testing.T) {
	t.Parallel()
	f, _ := mergeReportedWithNoPull(t)
	first := branchReadRowsOf(t, f, "m")[0]
	leaseRow(t, f, first)
	bootBefore(t, f.pool, f.engine)
	result, err := intake.ApplyFact(t.Context(), countedFixturePool(f.pool), "api", "read-ahead-unrecorded", intake.TaskBranchRead{Issue: f.issue.Key,
		Generation: f.issue.Generation, Task: "m", Head: branchHeadOne, Ahead: true}, f.engine, admissionStub{})
	if err == nil {
		t.Fatalf("the read of M's branch ahead of main with no pull request of M's own recorded = %+v, taken; want it to fail", result)
	}
	stillOpen(t, f.pool, f.issue.Key, phase.Merging, "a read of M's branch ahead of main with no pull request of M's own")
	if m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]; m.BranchReadHead != "" {
		t.Fatalf("after the failed read M's branch is read clear at %q; want nowhere", m.BranchReadHead)
	}
	if reads := branchReadRowsOf(t, f, "m"); len(reads) != 1 || reads[0] != first {
		t.Fatalf("after the failed read the outbox holds the reads %v of M's branch; want the running row %d alone", reads, first)
	}
}
