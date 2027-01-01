package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The tests in this file use the checker rig of task_check_keeps_checker_test.go for a control of its
// message check and for more cases of a done issue's checker: two open checks, open checks of two roles,
// a check of an earlier run, a launch that already ended, a cancel, a failed read of the open checks, and
// a member of a lingering tree.

// openCheckOfMerge opens a production check of the rig's issue whose role is role, of its own merge and
// opening time, waiting between its looks, and confirms that its worker is the claim task key launched.
func openCheckOfMerge(t *testing.T, c *checkerRig, key string, role claim.Role, number int, opened time.Time) record.ProductionCheck {
	t.Helper()
	issue := readIssue(t, c.st.Pool(), custodyTestIssue)
	check := openCheck(*issue, fmt.Sprintf("%040x", number))
	at := opened.UTC().Truncate(time.Microsecond)
	wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	check.Number, check.Role, check.LookOpen, check.WakeAt = number, role, false, &wake
	check.OpenedAt, check.BoundAt, check.LookIDOpenedAt, check.LookWakeAt, check.LastWakeAt = at, at.Add(336*time.Hour), at, &at, &at
	check.Generation, check.OpenedGeneration = issue.Generation, issue.Generation
	putProductionCheck(t, c.st.Pool(), record.NewStore(), check)
	worker, err := store.ReadOnly(t.Context(), c.st.Pool(), "read the check's worker", func(ctx context.Context, tx pgx.Tx) (claim.Token, error) {
		return record.CheckWorker(ctx, record.NewStore(), tx, issue.Key, issue.Project, check)
	})
	if want := c.launched[key].launch.Claim; err != nil || worker != want {
		t.Fatalf("the open %s check's worker is %s (%v), want task %s's launched claim %s", role, worker, err, key, want)
	}
	return check
}

// checkerLingerWorkers reads the workers the linger and the grant route keep for the open checks of the
// rig's issue (record.LingerCheckWorkers), for a tree no stop holds.
func checkerLingerWorkers(t *testing.T, c *checkerRig) []claim.Token {
	t.Helper()
	workers, err := store.ReadOnly(t.Context(), c.st.Pool(), "read the workers the linger keeps", func(ctx context.Context, tx pgx.Tx) ([]claim.Token, error) {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, custodyTestIssue)
		if err != nil || issue == nil {
			return nil, err
		}
		return record.LingerCheckWorkers(ctx, records, tx, *issue, false)
	})
	if err != nil {
		t.Fatal(err)
	}
	return workers
}

// TestAMessageToAReleasedCheckerReachesNoLiveProcess is the control of requireMessageReaches: once the
// done issue's reconcile has released the checker's task, the same message reaches no live process, or
// starts a new one, so the instrument would fail if the fix let the release go on.
func TestAMessageToAReleasedCheckerReachesNoLiveProcess(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask)
	rig.reconcile()
	rig.requireReleased(checkerTask.key, "the done issue's reconcile with no production check")
	if t.Failed() {
		return
	}
	launched := rig.launched[checkerTask.key]
	spawns := len(rig.r.rt.CallsOf("Spawn"))
	message := "a message to the released checker"
	err := launched.machine.Handle(t.Context(), supervise.RequestDeliver{Claim: launched.launch.Claim, Task: message,
		ID: "outbox:message-" + checkerTask.key})
	testwait.Returns(t, "the released worker's machine's decisions in flight to end", launched.machine.Wait)
	reached := slices.ContainsFunc(launched.conn.Prompts(), func(p fake.Prompt) bool { return strings.Contains(p.Message, message) })
	spawned := len(rig.r.rt.CallsOf("Spawn")) - spawns
	t.Logf("a message to the released checker: deliver error %v, prompted %t, processes started %d", err, reached, spawned)
	if err == nil && reached && spawned == 0 {
		t.Fatalf("a message to the released checker reached its process with no new start, so requireMessageReaches cannot tell a released checker from a live one")
	}
}

// TestTwoOpenChecksKeepTheCheckerUntilTheLastCloses: checks of different merges stay open together
// (concepts.md, "The production check"), and the checker's task stays until the last of them closes.
func TestTwoOpenChecksKeepTheCheckerUntilTheLastCloses(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask)
	now := time.Now()
	first := openCheckOfMerge(t, rig, checkerTask.key, checkerTask.role, 41, now.Add(-2*time.Hour))
	second := openCheckOfMerge(t, rig, checkerTask.key, checkerTask.role, 42, now.Add(-time.Hour))
	rig.reconcile()
	rig.requireLive(checkerTask.key, "the done issue's reconcile with two open checks")
	if t.Failed() {
		return
	}
	rig.closeCheck(first, record.CheckRecorded)
	rig.reconcile()
	rig.requireLive(checkerTask.key, "the reconcile after one of two open checks closed")
	rig.requireMessageReaches(checkerTask.key, "a message while one check is still open")
	if t.Failed() {
		return
	}
	rig.closeCheck(second, record.CheckDefect)
	rig.reconcile()
	rig.requireReleased(checkerTask.key, "the reconcile after the last open check closed")
	rig.requireReleaseLine("the reconcile after the last open check closed", map[string]string{checkerTask.key: "done"}, nil)
}

// TestEachOpenChecksWorkerKeepsItsOwnTask: open checks of two roles keep both workers' tasks, and
// the close of one releases that worker's task alone.
func TestEachOpenChecksWorkerKeepsItsOwnTask(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask, builderTask)
	now := time.Now()
	openCheckOfMerge(t, rig, checkerTask.key, checkerTask.role, 41, now.Add(-2*time.Hour))
	built := openCheckOfMerge(t, rig, builderTask.key, builderTask.role, 42, now.Add(-time.Hour))
	rig.reconcile()
	rig.requireLive(checkerTask.key, "the done issue's reconcile with open checks of two roles")
	rig.requireLive(builderTask.key, "the done issue's reconcile with open checks of two roles")
	rig.requireReleaseLine("the done issue's reconcile with open checks of two roles", nil,
		map[string]string{checkerTask.key: "open production check", builderTask.key: "open production check"})
	if t.Failed() {
		return
	}
	rig.closeCheck(built, record.CheckRecorded)
	rig.reconcile()
	rig.requireLive(checkerTask.key, "the reconcile after the implementer's check closed")
	rig.requireReleased(builderTask.key, "the reconcile after the implementer's check closed")
	rig.requireReleaseLine("the reconcile after the implementer's check closed",
		map[string]string{builderTask.key: "done"}, map[string]string{checkerTask.key: "open production check"})
	rig.requireMessageReaches(checkerTask.key, "a message to the checker whose check is still open")
}

// TestAnOpenCheckOfAnEarlierRunKeepsNoChecker: a check that cannot run in the issue
// (ProductionCheck.CanRunIn), as one of an earlier run, keeps no task: the exception is the linger's.
func TestAnOpenCheckOfAnEarlierRunKeepsNoChecker(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask)
	rig.openCheck(checkerTask.role)
	worker := rig.launched[checkerTask.key].launch.Claim
	if workers := checkerLingerWorkers(t, rig); !slices.Contains(workers, worker) {
		t.Fatalf("before the issue runs again the linger keeps %v, want the checker %s", workers, worker)
	}
	if _, err := rig.st.Pool().Exec(t.Context(), `update issues set generation = generation + 1 where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	if workers := checkerLingerWorkers(t, rig); len(workers) != 0 {
		t.Fatalf("the open check of the earlier run keeps %v, want no worker (ProductionCheck.CanRunIn)", workers)
	}
	rig.reconcile()
	rig.requireReleased(checkerTask.key, "the done issue's reconcile with an open check of an earlier run")
	rig.requireReleaseLine("the done issue's reconcile with an open check of an earlier run", map[string]string{checkerTask.key: "done"}, nil)
}

// TestACheckerWhoseLaunchEndedKeepsItsTaskUntilTheCheckCloses: the task of an open check's worker
// stays while the check is open even where the process its launch ran has already ended, and is released
// when the check closes.
func TestACheckerWhoseLaunchEndedKeepsItsTaskUntilTheCheckCloses(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask, builderTask)
	check := rig.openCheck(checkerTask.role)
	launch := rig.launched[checkerTask.key].launch
	if _, err := rig.st.Pool().Exec(t.Context(), `update task_agent_launches set ended_at = now()
		where issue = $1 and task_key = $2 and attempt = $3::uuid and launch = $4`,
		launch.Issue, launch.Task, launch.Attempt, int64(launch.Launch)); err != nil {
		t.Fatal(err)
	}
	rig.reconcile()
	if closes := rig.client.closes(checkerTask.key); closes != 0 {
		t.Errorf("the daemon asked Dispatch %d times to close the task of the open check's worker whose launch ended, want none", closes)
	}
	if stops := rig.stopsOf(launch.ProcessLocator); stops != 0 {
		t.Errorf("the daemon made %d stops of the checker's process, want none", stops)
	}
	rig.requireReleased(builderTask.key, "the done issue's reconcile with an open check whose worker's launch ended")
	rig.requireReleaseLine("the done issue's reconcile with an open check whose worker's launch ended",
		map[string]string{builderTask.key: "done"}, map[string]string{checkerTask.key: "open production check"})
	rig.closeCheck(check, record.CheckNotRun)
	rig.reconcile()
	if closes := rig.client.closes(checkerTask.key); closes != 1 {
		t.Errorf("after the check closed the daemon asked Dispatch %d times to close the checker's task, want once", closes)
	}
}

// TestACancelReleasesTheCheckerOfAnOpenProductionCheck: Dispatch's cancel of the checker's task
// still releases it while its check is open (its process stops and its end is recorded; a cancelled
// slot gets no close), and the release line says so.
func TestACancelReleasesTheCheckerOfAnOpenProductionCheck(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask)
	rig.openCheck(checkerTask.role)
	for i := range rig.snapshot.Tasks {
		if rig.snapshot.Tasks[i].Key == checkerTask.key {
			rig.snapshot.Tasks[i].Cancelled = true
		}
	}
	rig.reconcile()
	rig.requireCancelReleased(checkerTask.key, "the done issue's reconcile of a cancelled checker task")
	rig.requireReleaseLine("the done issue's reconcile of a cancelled checker task", map[string]string{checkerTask.key: "cancelled"}, nil)
}

// TestAFailedReadOfTheOpenChecksReleasesNoChecker: a done issue's reconcile that cannot read its
// open checks returns the error and does not release the checker; the next reconcile decides as usual.
func TestAFailedReadOfTheOpenChecksReleasesNoChecker(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask, builderTask)
	rig.openCheck(checkerTask.role)
	if _, err := rig.st.Pool().Exec(t.Context(), `alter table production_checks rename to production_checks_hidden`); err != nil {
		t.Fatal(err)
	}
	err := rig.w.applyTaskSnapshot(t.Context(), rig.snapshot, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "open production checks") {
		t.Fatalf("the reconcile whose read of the open checks failed returned %v, want that read's error", err)
	}
	rig.requireLive(checkerTask.key, "the done issue's reconcile whose read of the open checks failed")
	t.Logf("the failed reconcile asked Dispatch %d times to close the builder's task", rig.client.closes(builderTask.key))
	if _, err := rig.st.Pool().Exec(t.Context(), `alter table production_checks_hidden rename to production_checks`); err != nil {
		t.Fatal(err)
	}
	rig.reconcile()
	rig.requireLive(checkerTask.key, "the reconcile after the read of the open checks recovered")
	rig.requireReleased(builderTask.key, "the reconcile after the read of the open checks recovered")
}

// TestAMemberOfALingeringTreeKeepsItsChecker: the rig's issue as a member of another root's tree.
// A lingering root, and a lingering root a stop holds (record.LingerHolds), keep a done member's checker,
// as the grant route does (api.lingerKeeps); a stop that reached the member releases it.
func TestAMemberOfALingeringTreeKeepsItsChecker(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	for _, tc := range []struct {
		name                    string
		rootStatus, rootStopped string
		memberStopped           string
		kept                    bool
	}{
		{name: "a lingering root", rootStatus: "done", kept: true},
		{name: "a lingering root a stop holds", rootStatus: "in_progress", rootStopped: root, kept: true},
		{name: "a stop that reached the member", rootStatus: "in_progress", rootStopped: root, memberStopped: root},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckerRig(t, checkerTask)
			pool := rig.st.Pool()
			if _, err := pool.Exec(t.Context(), `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, 'LEGION', $1, 'The tree''s root', 'implementing', 1, $2, 'B', 1)`, root, tc.rootStatus); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(t.Context(), `update issues set linger_until = now() + interval '1 hour', stopped_by = $2 where key = $1`,
				root, tc.rootStopped); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(t.Context(), `update issues set tree = $2, stopped_by = $3 where key = $1`,
				custodyTestIssue, root, tc.memberStopped); err != nil {
				t.Fatal(err)
			}
			rig.openCheck(checkerTask.role)
			rig.reconcile()
			if !tc.kept {
				rig.requireReleased(checkerTask.key, "the reconcile of a done member the root's stop reached")
				rig.requireReleaseLine("the reconcile of a done member the root's stop reached", map[string]string{checkerTask.key: "stopped"}, nil)
				return
			}
			rig.requireLive(checkerTask.key, "the reconcile of a done member of "+tc.name)
			rig.requireReleaseLine("the reconcile of a done member of "+tc.name, nil, map[string]string{checkerTask.key: "open production check"})
			rig.requireMessageReaches(checkerTask.key, "a message to the checker of a done member of "+tc.name)
		})
	}
}
