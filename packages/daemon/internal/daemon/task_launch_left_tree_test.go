package daemon

import (
	"cmp"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

// A child leaves its tree between two tasks of one agent key. The launch of the second task ends the ready worker in
// the tree the child left (stopTaskIssueElsewhere), and that end lets the process go and keeps the session and the role
// (supervise letGo): the worker is queued with no process and no recorded end. The next passes start the task in the
// child's own tree as the task needs (INFRA-9239, the architect's orders A and B on #18515):
//   - a task of another role starts in a fresh session of its own role. The kept session is compared with the task
//     (keptSession, taskSessionMismatch), as after a stop on request; before, the worker resumed the old session as
//     the old role;
//   - a launch that Dispatch confirmed in the worker's session, whose answer was lost, resumes that session and
//     records it on the launch. Before, each pass returned at the check that the binding carries Dispatch's session.
func TestAChildThatLeavesItsTreeBetweenTwoTasksOfOneAgentStartsTheSecondAsItNeeds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		setup closingTreeSetup
		lost  bool
	}{
		{name: "a task of another role after the move", setup: closingTreeSetup{childOf: closingTreeMovedTo, nextRole: string(claim.RoleReviewer)}},
		{name: "a launch whose confirmed session the daemon did not record, the worker ended by the move",
			setup: closingTreeSetup{childOf: closingTreeMovedTo, sameModel: true}, lost: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newClosingTreeLaunch(t, row.setup)
			held := f.m.Claim()
			if held.State != supervise.StateReady || held.Session == "" || held.SessionRun.Role != claim.RoleImplementer {
				t.Fatalf("setup: the first worker is %s with session %q of role %q, want it ready in a session of role %s",
					held.State, held.Session, held.SessionRun.Role, claim.RoleImplementer)
			}
			if row.lost {
				f.client.loseAt = 1
				lost := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot)
				testwait.Returns(t, "the launch whose answer was lost to settle", f.m.Wait)
				saved, found, err := f.st.LatestTaskLaunch(f.ctx, custodyTestIssue, f.slot.Key, custodyTestAttempt)
				launches := f.client.launches(closingTreeAgent, nil)
				if !errors.Is(lost, io.ErrUnexpectedEOF) || err != nil || !found || saved.Launch != 1 || saved.Session != "" ||
					saved.ProcessGeneration != 0 || len(launches) != 1 || launches[0].Session != held.Session {
					t.Fatalf("setup: the launch whose answer was lost answered %v; launch %d holds session %q at process generation %d (found %t, %v); Dispatch's launches %+v; want Dispatch alone to hold session %q on launch 1",
						lost, saved.Launch, saved.Session, saved.ProcessGeneration, found, err, launches, held.Session)
				}
			}
			if _, err := f.st.Pool().Exec(f.ctx, `update issues set tree = key, parent = null where key = $1`, custodyTestIssue); err != nil {
				t.Fatal(err)
			}
			prompts := len(f.conn.Prompts())
			r := f.r.rt
			starts, answers := f.launchUntilStarted(t, nil)
			now := f.m.Claim()
			saved, found, err := f.st.LatestTaskLaunch(f.ctx, custodyTestIssue, f.slot.Key, custodyTestAttempt)
			t.Logf("the passes after the move answered %v and started %s; the claim is %s as role %s in tree %s, session %q (abandoned %q); launch %d holds session %q at process generation %d (found %t, %v)",
				answers, roleSessionStarts(starts), now.State, now.Role, now.Tree, now.Session, now.Abandoned.Session,
				saved.Launch, saved.Session, saved.ProcessGeneration, found, err)
			if closingTreeStops(r, f.worker) != 1 || len(starts) != 1 || starts[0].Spec.Tree != custodyTestIssue || now.Tree != custodyTestIssue ||
				len(f.conn.Prompts()) != prompts {
				t.Fatalf("after the move the worker was stopped %d times, the passes started workers in trees %v, the claim is in tree %s and the old session got %d prompts; want one stop in the tree the child left, then one start in tree %s and no prompt",
					closingTreeStops(r, f.worker), movedTaskTrees(starts), now.Tree, len(f.conn.Prompts())-prompts, custodyTestIssue)
			}
			if !row.lost {
				if starts[0].Method != "Spawn" || starts[0].Spec.Role != claim.RoleReviewer || starts[0].Spec.ResumeSessionID != "" ||
					starts[0].Spec.ResumeSessionFile != "" || starts[0].Spec.ResumeSession != "" || now.Role != claim.RoleReviewer ||
					now.Abandoned.Session != held.Session {
					t.Fatalf("the reviewer task after the move started %s and left the claim as role %s with session %q abandoned; want one fresh Spawn as role %s, resuming no session, and the kept session %q of role %s abandoned",
						roleSessionStarts(starts), now.Role, now.Abandoned.Session, claim.RoleReviewer, held.Session, claim.RoleImplementer)
				}
				return
			}
			resumed := cmp.Or(starts[0].Spec.ResumeSessionID, starts[0].Spec.ResumeSession)
			if starts[0].Method != "Resume" || resumed != held.Session || err != nil || !found || saved.Launch != 1 ||
				saved.Session != held.Session || saved.ProcessGeneration != now.Generation {
				t.Fatalf("the passes after the move started %s; launch %d holds session %q at process generation %d (found %t, %v); want one Resume of session %q, recorded on launch 1 with the new process at generation %d",
					roleSessionStarts(starts), saved.Launch, saved.Session, saved.ProcessGeneration, found, err, held.Session, now.Generation)
			}
		})
	}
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
