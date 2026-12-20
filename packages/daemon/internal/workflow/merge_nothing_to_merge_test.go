package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A implements; B, the task that merges, needs A and implements nothing: a planner, then the
// owner's acceptance. A person merges A's pull request into main before B's join, so B's branch
// holds nothing main lacks and the outbox opens no pull request of B (daemon/outbox_task_branch.go's
// openTaskPullRequest), which the deleted row stands for. The owner signs B off, B waits at its
// merge's gate until the outbox's read of its head (proveTaskHead), then reaches its merge, and the
// outbox runs its merger's start. B has no pull request of its own, so the merger's
// report is refused 409 MERGE_NO_PULL_REQUEST, unspent, and B stays owed to its merger. The
// refusal tells the merger to open the pull request of that work or name the one that holds it;
// GitHub opens no pull request of a branch that holds nothing its base lacks, and handoff_complete
// names no pull request. After the refusal the merger reports again, as the refusal tells it, and
// the boot's sweep takes each merge made. The test fails where B is then left running at its merge
// with no wait, no outbox row queued since its merger's start ran, and no pull request of its own.
//
// The control opens a pull request of B's branch onto main after those, which a branch holding a
// commit main lacks would let GitHub open: B then has a pull request of its own and its merger is
// told of it, so the check finds a next move where one exists.
func TestAMergeWithNothingToMergeHasANextMoveAfterItsMergersRefusedReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		opens bool
	}{
		{name: "nothing to merge"},
		{name: "control: a pull request of B's branch opens after the refusal", opens: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"planner", "acceptance:owner"}, agents: []claim.Agent{"planner-b", "owner"},
					needs: []string{"a"}, state: record.TaskWaiting})
			key, pullB := f.issue.Key, f.pulls["b"]
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return record.NewStore().DeletePullRequest(t.Context(), tx, pullB.Repo, pullB.Number)
			})
			apply := applyFactsRaw(t, f.pool, f.engine)
			trace := func(event string) record.PlanTask {
				t.Helper()
				b := tasksOf(t, f.pool, f.engine, key)["b"]
				own := "none"
				if pr := nothingToMergeOwnPull(t, f, "b"); pr != nil {
					own = fmt.Sprintf("%s#%d %s", pr.Repo, pr.Number, pr.State)
				}
				t.Logf("after %s: issue in %s; B = state %s, place %+v, wait %q, passed head %q, joined head %q; B's own pull request %s; "+
					"merger starts of B queued %d; merger runs open %d", event, issueAt(t, f.pool, key), b.State, b.Place, b.StepWait,
					b.PassedHead, b.JoinedHead, own, len(startsOfTask(t, f.pool, key, claim.RoleMerger, "b")), len(nothingToMergeMergerRuns(t, f.pool, key)))
				return b
			}

			mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
			trace("A's implementation")
			pullA := f.pulls["a"]
			mustTake(t, "a person's merge of A's pull request into main", apply("merged-a", intake.PullRequestMerged{
				Repo: pullA.Repo, Number: pullA.Number, HeadSHA: "head-a", MergeSHA: "merge-a", Base: "main", MergedAt: stepClock.Add(time.Hour)}))
			trace("the merge of A's pull request into main")
			joinsEndAll(t, f.pool, f.engine)
			trace("B's join")
			deliverStart(t, f.pool, key, "b", claim.RolePlanner)
			planned := completedBy(t, key, claim.RolePlanner, "planner-b", "b", "")
			planned.Commit, planned.HandoffRecord = "", "b-planner"
			planned.Entry = taskRoleRun(t, f.pool, f.engine, key, "b", claim.RolePlanner).Entry.Entry
			mustTake(t, "B's planner step", completeRaw(t, f.pool, f.engine, "b-planner", planned))
			if b := trace("B's planner step"); b.State != record.TaskRunning || b.Place != stepPlace(2) || b.StepWait != record.StepWaitNone {
				t.Fatalf("B before the sign-off = state %s, place %+v, wait %q; want it running at its acceptance %+v", b.State, b.Place, b.StepWait, stepPlace(2))
			}

			by, generation, entry := treeArchitectsRead(t, f.pool, f.engine, key)
			beforeSignOff := nothingToMergeOutboxTop(t, f.pool, key)
			signed := apply("sign-off-b", intake.SignOff{Issue: key, By: by, Generation: generation, Entry: entry, Task: "b"})
			b := trace("the owner's sign-off of B")
			for _, row := range nothingToMergeOutboxSince(t, f.pool, key, beforeSignOff) {
				t.Logf("outbox row the sign-off queued: %s", row)
			}
			if signed.Refusal != nil || signed.Unspent {
				t.Fatalf("the owner's sign-off of B = %+v (refusal %+v); want it taken", signed, signed.Refusal)
			}
			if b.StepWait != record.StepWaitAttestation {
				t.Fatalf("after the sign-off B waits %q; want it waiting at its merge's gate for the read of its head", b.StepWait)
			}
			proveTaskHead(t, f.pool, f.engine, key, "b")
			b = trace("the outbox's read of B's head")
			merge := record.TaskPlace{Kind: record.PlaceMerge}
			if at := issueAt(t, f.pool, key); at != phase.Merging || b.State != record.TaskRunning || b.Place != merge ||
				len(startsOfTask(t, f.pool, key, claim.RoleMerger, "b")) != 1 {
				t.Fatalf("after the read of B's head the issue stands in %s and B is %s at %+v with %d merger starts; want merging, B running at its merge %+v, one start",
					at, b.State, b.Place, len(startsOfTask(t, f.pool, key, claim.RoleMerger, "b")), merge)
			}

			start := deliverStart(t, f.pool, key, "b", claim.RoleMerger)
			run := taskRoleRun(t, f.pool, f.engine, key, "b", claim.RoleMerger)
			t.Logf("the merger's start task (%d bytes, names a pull request %t): %s", len(start.Task),
				strings.Contains(start.Task, "#"), start.Task)
			t.Logf("the merger's run: step %+v, entry %d, claim %s, pull request %+v", run.Ref, run.Entry.Entry, run.Claim, run.PullRequest)
			trace("the outbox's run of the merger's start")
			since := nothingToMergeOutboxTop(t, f.pool, key)

			report := completedBy(t, key, claim.RoleMerger, "merger", "b", "")
			report.Claim, report.Entry, report.Commit = run.Claim, run.Entry.Entry, b.PassedHead
			report.HandoffRecord, report.HandoffVersion = "", 0
			report.Summary = "Task b has no pull request of its own: its branch holds nothing main lacks."
			first := apply("merger-report", report)
			t.Logf("the merger's report: refusal %+v, unspent %t, duplicate %t", first.Refusal, first.Unspent, first.Duplicate)
			trace("the merger's report")
			if first.Refusal == nil || first.Refusal.Code != "MERGE_NO_PULL_REQUEST" || !first.Unspent {
				t.Fatalf("the merger's report of B, which has no pull request of its own, = %+v (refusal %+v); want 409 MERGE_NO_PULL_REQUEST, unspent",
					first, first.Refusal)
			}

			again := apply("merger-report", report)
			t.Logf("the merger's report sent again: refusal %+v, unspent %t, duplicate %t", again.Refusal, again.Unspent, again.Duplicate)
			trace("the merger's report sent again")
			sweepInTx(t, f.pool, f.engine)
			b = trace("the boot's sweep of merges made")
			if tc.opens {
				mustTake(t, "a pull request of B's branch opened onto main", apply("opened-b", intake.PullRequestOpened{Repo: pullB.Repo, Number: 60,
					Branch: pullB.Branch, Base: "main", HeadSHA: "head-b2", UpdatedAt: stepClock.Add(2 * time.Hour)}))
				b = trace("the open of a pull request of B's branch")
			}

			queued := nothingToMergeOutboxSince(t, f.pool, key, since)
			for _, row := range queued {
				t.Logf("outbox row queued since the merger's start ran: %s", row)
			}
			at := issueAt(t, f.pool, key)
			if at == phase.Merging && b.State == record.TaskRunning && b.Place == merge && b.StepWait == record.StepWaitNone &&
				len(queued) == 0 && nothingToMergeOwnPull(t, f, "b") == nil {
				t.Fatalf("B, whose merge has nothing to merge, has no next move after its merger's refused report: the issue stands in merging, "+
					"B runs at its merge with no wait and no pull request of its own, and nothing was queued since its merger's start ran "+
					"(the report sent again: refusal %+v)", again.Refusal)
			}
		})
	}
}

// nothingToMergeOwnPull is task's own pull request as the record ranks it (record.Store.PullRequestRowOfTask),
// nil for none.
func nothingToMergeOwnPull(t *testing.T, f *attestationFixture, task string) *record.PullRequest {
	t.Helper()
	var own *record.PullRequest
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		stored, err := f.engine.store.Plan(t.Context(), tx, f.issue.Key, f.issue.Generation)
		if err != nil {
			return err
		}
		row, _ := stored.TaskOf(task)
		own, err = f.engine.store.PullRequestRowOfTask(t.Context(), tx, row.ID)
		return err
	})
	return own
}

// nothingToMergeMergerRuns is each open run of the merger on key (record.Store.OpenRuns).
func nothingToMergeMergerRuns(t *testing.T, pool *pgxpool.Pool, key string) []record.Run {
	t.Helper()
	var runs []record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		all, err := record.NewStore().OpenRuns(context.Background(), tx, []string{key})
		for _, run := range all {
			if run.Role == claim.RoleMerger {
				runs = append(runs, run)
			}
		}
		return err
	})
	return runs
}

// nothingToMergeOutboxTop is the id of key's newest outbox row, 0 for none.
func nothingToMergeOutboxTop(t *testing.T, pool *pgxpool.Pool, key string) int64 {
	t.Helper()
	var top int64
	if err := pool.QueryRow(t.Context(), "select coalesce(max(id), 0) from outbox where issue = $1", key).Scan(&top); err != nil {
		t.Fatalf("read the newest outbox row of %s: %v", key, err)
	}
	return top
}

// nothingToMergeOutboxSince is each outbox row of key queued after the row of id since, oldest
// first, as its kind and payload.
func nothingToMergeOutboxSince(t *testing.T, pool *pgxpool.Pool, key string, since int64) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select kind || ' ' || payload::text from outbox where issue = $1 and id > $2 order by id", key, since)
	if err != nil {
		t.Fatalf("read the outbox rows of %s: %v", key, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the outbox rows of %s: %v", key, err)
	}
	return got
}
