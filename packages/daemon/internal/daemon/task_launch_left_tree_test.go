package daemon

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// A child that becomes its own root ends each worker it still has in the tree it left before its next task
// starts, and its workers come back in its own tree. The child has a ready worker that would take the next
// task in its running process, since the task asks for the model it runs, and a second worker. The move's
// own ends have not run yet. The launch ends both workers and starts nothing in that pass. A second worker
// in a turn is not cut: the launch waits without an error, says so once, charges no failed launch and ends that
// worker after its turn. While it waits, and once it ended the workers, the issue is read again soon and not at
// the paced read, which grows to ten minutes. The close of the tree the child left is woken once nothing of the
// child runs there (outbox.stopElsewhere). The cleanup of that tree ends between the ends and the start. The
// task then starts in the child's own tree, and both claims are there.
func TestAChildThatBecomesItsOwnRootEndsItsWorkersInTheTreeItLeftBeforeItsNextTask(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		second supervise.ClaimState
	}{
		{name: "a ready worker that would take the task and a second worker that is idle", second: supervise.StateIdle},
		{name: "a ready worker that would take the task and a second worker in a turn", second: supervise.StateWorking},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newClosingTreeLaunch(t, closingTreeSetup{childOf: closingTreeMovedTo, sameModel: true, second: row.second})
			if _, err := f.st.Pool().Exec(f.ctx, `update issues set tree = key, parent = null where key = $1`, custodyTestIssue); err != nil {
				t.Fatal(err)
			}
			inTurn := row.second == supervise.StateWorking
			var logged syncBuffer
			f.w.log = slog.New(slog.NewTextHandler(&logged, nil))
			queue, err := newTaskIssueQueue(f.w, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			queue.life, queue.ready = f.ctx, make(chan struct{})
			f.w.taskIssues = queue
			prompts := len(f.conn.Prompts())
			due := time.Now().Add(time.Hour)
			enqueueOutbox(t, f.st.Pool(), record.NewStore(), mustOutboxRow(t, closingTreeMovedTo, record.SuperviseRequest{Op: "tree_close",
				Tree: closingTreeMovedTo, Role: claim.RoleArchitect, Generation: 1, Linger: 1}, due))

			err = f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot)
			testwait.Returns(t, "the ready worker to settle", f.m.Wait)
			first := movedTaskStarts(f.r.rt, f.earlier)
			given := len(f.conn.Prompts()) - prompts
			if err != nil || len(first) != 0 || given != 0 ||
				closingTreeStops(f.r.rt, f.worker) != 1 || !f.m.Claim().RunsNothing() {
				t.Fatalf("the first launch answered %v, started workers in trees %v, gave the ready worker %d prompts and stopped it %d times, and the worker is %s; want <nil>, no start, no prompt, one stop and the worker queued",
					err, movedTaskTrees(first), given, closingTreeStops(f.r.rt, f.worker), f.m.Claim().State)
			}
			if !readsSoon(queue, custodyTestIssue) {
				t.Errorf("after the first launch no read of %s comes within %s; want one", custodyTestIssue, formerAgentRetry)
			}
			if woken := leftTreeCloseWoken(t, f, due); woken == inTurn {
				t.Errorf("after the first launch the close of tree %s is woken %t, want %t: it is woken once nothing of %s runs in that tree",
					closingTreeMovedTo, woken, !inTurn, custodyTestIssue)
			}
			if inTurn {
				second := f.second.Claim()
				if second.State != supervise.StateWorking || closingTreeStops(f.r.rt, f.secondWorker) != 0 ||
					second.Budgets.LaunchFailures != 0 || f.m.Claim().Budgets.LaunchFailures != 0 {
					t.Fatalf("while its turn runs the second worker is %s and was stopped %d times; the launch failures are %d and %d; want it working, never stopped, and no launch failure",
						second.State, closingTreeStops(f.r.rt, f.secondWorker), second.Budgets.LaunchFailures, f.m.Claim().Budgets.LaunchFailures)
				}
				err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot)
				if waits := strings.Count(logged.String(), "a task waits for the workers of its issue in a tree the issue left"); err != nil || waits != 1 {
					t.Errorf("the second launch during the turn answered %v, and both launches logged the wait %d times; want <nil> and once:\n%s", err, waits, logged.String())
				}
				if err := f.second.Handle(f.ctx, supervise.StreamTurnEnd{Claim: f.secondWorker}); err != nil {
					t.Fatal(err)
				}
			}

			cleaned := false
			cleanOnce := func(int) {
				if !cleaned && closingTreeStops(f.r.rt, f.secondWorker) == 1 {
					cleaned = true
					if err := confirmTreeCleanupForTest(f.ctx, f.st, closingTreeMovedTo); err != nil {
						t.Fatal(err)
					}
				}
			}
			cleanOnce(0)
			starts, answers := f.launchUntilStarted(t, cleanOnce)
			if !cleaned {
				t.Fatalf("the passes answered %v and started workers in trees %v before the second worker ended; want its end before any start",
					answers, movedTaskTrees(starts))
			}
			if !leftTreeCloseWoken(t, f, due) {
				t.Errorf("after both workers of %s ended in tree %s the close of that tree is not woken", custodyTestIssue, closingTreeMovedTo)
			}
			stored, secondStored := f.storedTree(t, f.worker), f.storedTree(t, f.secondWorker)
			second := f.second.Claim()
			if len(starts) != 1 || starts[0].Spec.Tree != custodyTestIssue || f.m.Claim().Tree != custodyTestIssue || stored != custodyTestIssue ||
				second.Tree != custodyTestIssue || secondStored != custodyTestIssue || !second.RunsNothing() ||
				closingTreeStops(f.r.rt, f.worker) != 1 || closingTreeStops(f.r.rt, f.secondWorker) != 1 ||
				f.m.Claim().Budgets.LaunchFailures != 0 {
				t.Errorf("the passes answered %v and started workers in trees %v; the task's claim is in tree %s, stored in tree %s; the second claim is %s in tree %s, stored in tree %s; the workers were stopped %d and %d times; the task's claim has %d launch failures; want one worker, both claims and their rows in tree %s, the second queued, one stop each and no launch failure",
					answers, movedTaskTrees(starts), f.m.Claim().Tree, stored, second.State, second.Tree, secondStored,
					closingTreeStops(f.r.rt, f.worker), closingTreeStops(f.r.rt, f.secondWorker), f.m.Claim().Budgets.LaunchFailures, custodyTestIssue)
			}
		})
	}
}

func readsSoon(q *taskIssueQueue, issue string) bool {
	_, asked := q.soon.Load(issue)
	q.mu.Lock()
	defer q.mu.Unlock()
	return asked || q.issues[issue] != nil
}

func leftTreeCloseWoken(t *testing.T, f *closingTreeLaunch, due time.Time) bool {
	t.Helper()
	var next time.Time
	if err := f.st.Pool().QueryRow(f.ctx, `select next_at from outbox where payload->>'op' = 'tree_close' and payload->>'tree' = $1`,
		closingTreeMovedTo).Scan(&next); err != nil {
		t.Fatal(err)
	}
	return next.Before(due.Add(-time.Minute))
}
