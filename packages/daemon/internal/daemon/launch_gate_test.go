package daemon

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// newOwedRelaunchRig is ownedWaitRig's implementer claim as a daemon's boot restores a launch the
// previous daemon left unfinished (supervise.Claim.UnfinishedLaunch): launching at generation 1
// with no process, raised by an operator's spawn, so no workflow start's work judges its relaunch
// (supervise.Claim.Start is empty). The outbox holds no row of it.
func newOwedRelaunchRig(t *testing.T) *ownedWaitRig {
	t.Helper()
	r := &ownedWaitRig{t: t, ctx: context.Background(), pool: isolatedOutboxPool(t), records: record.NewStore(),
		store: &ownedWaitStore{outboxClaimStore: &outboxClaimStore{}}, clock: &heldClock{at: time.Now().UTC().Truncate(time.Microsecond)}}
	r.issue = record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, r.pool, r.records, r.issue)
	openTree(t, r.pool, "LEGION", r.issue.Tree)
	holdSlot(t, r.pool, r.issue.Key)
	r.token = mustClaimToken(t, r.issue.Key, claim.RoleImplementer)
	r.sup, r.rt = r.boot()
	row := supervise.Claim{Token: r.token, Project: "legion", Tree: r.issue.Tree, Issue: r.issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: 1, LaunchFrom: supervise.LaunchFrom{Origin: "asked"}}
	if _, err := r.store.PutClaim(r.ctx, row); err != nil {
		t.Fatalf("store the unfinished launch: %v", err)
	}
	if _, err := r.sup.restore(r.ctx, []supervise.Claim{row}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	m, ok := r.sup.Machine(r.token)
	if !ok {
		t.Fatal("the boot built no machine of the restored claim")
	}
	r.machine = m
	return r
}

// A child moved to Dispatch backlog while the boot's relaunch of its claim waits launches nothing,
// and the backlog stop the move queues (record.BacklogStop, the outbox's stopForBacklog) ends the
// claim's session, which ends the boot's relaunch owed in the row (supervise.Claim.RelaunchOwedAt):
// a restart then reads no relaunch owed either. The boot released the claim's unfinished launch to
// queued with the mark, and its relaunch's admission got no answer, so the machine waits to make it
// again (TimerBootRelaunch). The claim is queued and runs nothing, which is no reason for the
// stop's end to change nothing.
//
// The negative control is the machine's end of a claim that runs nothing changing nothing
// (supervise's endRunsNothing returning before its write), under which the relaunch the boot owed
// starts a process in the backlog (this rig's store reads no issue at the launch gate) and the row
// keeps the mark.
func TestABacklogMoveWhileTheBootsRelaunchWaitsLaunchesNothingAndEndsTheMark(t *testing.T) {
	t.Parallel()
	r := newOwedRelaunchRig(t)
	if released, err := r.machine.ReleaseUnfinishedLaunch(r.ctx); !released || err != nil {
		t.Fatalf("the boot's release = %t, %v; want it released", released, err)
	}
	r.store.admitUnanswered.Store(true)
	if err := r.machine.Handle(r.ctx, supervise.RequestSpawn{Claim: r.token, Unfinished: true}); err == nil {
		t.Fatal("the boot's relaunch whose admission got no answer answered nil, want the admission's failure")
	}
	r.store.admitUnanswered.Store(false)
	r.machine.Wait()
	if n := r.clock.liveOfKind(supervise.TimerBootRelaunch); n != 1 {
		t.Fatalf("%d retries of the boot's relaunch are armed after its admission got no answer, want one", n)
	}

	moved := r.clock.Now()
	if _, err := r.pool.Exec(r.ctx, `update issues set dispatch_status = 'backlog', backlog_at = $2, backlog_stopped = false where key = $1`,
		r.issue.Key, moved); err != nil {
		t.Fatalf("move %s to Dispatch backlog: %v", r.issue.Key, err)
	}
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, r.issue.Key, record.BacklogStop{Tree: r.issue.Tree,
		Generation: r.issue.Generation, At: moved}, r.clock.Now()))
	r.runOutbox()
	r.clock.advance(time.Hour)
	r.clock.fireKind(supervise.TimerBootRelaunch)
	r.machine.Wait()

	if n, calls := r.launches(r.rt); n != 0 {
		t.Fatalf("after the backlog move the claim whose boot relaunch waited started %d processes (%v), want none", n, calls)
	}
	row, held, err := r.store.ReadClaim(r.ctx, r.token)
	if err != nil || !held {
		t.Fatalf("read the claim back: held %t, %v", held, err)
	}
	if row.State != supervise.StateQueued || row.OwedBootRelaunch() {
		t.Fatalf("after the backlog move the row is %s with the boot's relaunch owed since %v, want it queued with none owed",
			row.State, row.RelaunchOwedAt)
	}
}

// refuseProcessRecord has the store refuse every write of token's claim that records a process,
// as a store that does not answer refuses a launch's record of the process it started, until the
// returned function lets it through.
func refuseProcessRecord(t *testing.T, cfg config.Config, token claim.Token) func() {
	t.Helper()
	return refuseClaimWrites(t, cfg, token, "new.locator is not null")
}

// A boot whose orphan reconciliation fails holds no launch the previous daemon left unfinished, so
// none waits for that reconciliation; later in the run a launch starts a process whose record the
// store refuses, which leaves its row launching with no process. Nothing may relaunch that row
// before the reconciliation proves no process of a launch the previous daemon left still runs
// (supervise.Deps.BootReconciled). The reconciliation is tried again until it succeeds, and the
// machine holding the launch no process carries is armed then, so the claim is launched once more,
// without a restart.
//
// The negative control is the boot's reconciliation tried no more after its first failure, under
// which the claim stays launching with no process and nothing launches it.
func TestALaunchWhoseRecordTheStoreRefusedBeforeTheBootReconciledLaunchesOnceItReconciles(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	rt := fake.NewRuntime()
	rt.FailReconcileOrphans(errors.New("tmux list-panes: no server running"))
	o := fakeRuntime(rt, &built{})
	o.orphanSweep = 20 * time.Millisecond
	clock := relaunchClock()
	o.clock = clock
	d := startDaemon(t, cfg, o)
	project, _ := claim.ProjectToken(cfg.Project)
	token, _ := claim.NewToken(project, "LEGION-1", claim.RoleArchitect)
	letRecord := refuseProcessRecord(t, cfg, token)

	d.request(http.MethodPost, "/legion/v1/operator/claims", architect(), true)
	testwait.Eventually(t, "the operator's spawn to start a process whose record the store refuses", func() bool {
		return len(rt.CallsOf("Spawn")) == 1 && d.claim(token).Locator == nil
	})
	if c := storedClaim(t, cfg, token); c.State != supervise.StateLaunching || c.Locator != nil {
		t.Fatalf("after the refused record the store holds %s with locator %+v, want launching with none", c.State, c.Locator)
	}
	letRecord()
	rt.FailReconcileOrphans(nil)

	relaunch(t, clock, cfg.ProbeInterval, "the claim to be launched again once the boot's reconciliation succeeds", func() bool {
		c := d.claim(token)
		return claimHeldIn(c, supervise.StateLaunching, nil) && c.Locator != nil
	})
	if spawns := rt.CallsOf("Spawn"); len(spawns) != 2 || spawns[1].Spec.Generation != 2 {
		t.Fatalf("spawns = %+v, want the refused one and one launch again at generation 2", spawns)
	}
}

// spawnHeldRuntime is the fake runtime whose first Spawn waits, once it has been asked, until the
// test lets it through: entered closes when it is asked, and release lets it on.
type spawnHeldRuntime struct {
	*fake.Runtime
	entered, release chan struct{}
	once             sync.Once
}

func (r *spawnHeldRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	first := false
	r.once.Do(func() { first = true; close(r.entered) })
	if first {
		<-r.release
	}
	return r.Runtime.Spawn(ctx, spec)
}

// A move of the issue to Dispatch backlog that commits while its claim's start is being spawned,
// after the launch gate read the issue in the workflow (supervise's gateTry), is met by the move's
// own stop: the backlog stop the move queues (record.BacklogStop) runs through the outbox after the
// start and ends the claim's session, which stops the process the start launched, so the claim is
// queued with no process.
//
// The negative control is the outbox's backlog stop asking no claim of the issue to end
// (stopForBacklog's ends). The backlog move still commits, but the process the start launched
// keeps running.
func TestABacklogMoveAfterALaunchsGateReadStopsTheProcessItStarted(t *testing.T) {
	t.Parallel()
	held := &spawnHeldRuntime{entered: make(chan struct{}), release: make(chan struct{})}
	r := newOwnedWaitRigOn(t, implementTask, func(rt *fake.Runtime) runtime.Runtime {
		held.Runtime = rt
		return held
	})
	r.runner.trees = outboxTreeStore(t, r.pool)
	engine := workflow.New(r.records, workflow.Config{Project: r.issue.Project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: r.clock.Now}, quietLogger(), workflowtest.Core)
	admission := admit.New(r.records, engine, 1, r.issue.Project, quietLogger())
	admission.UseClock(r.clock.Now)

	release := sync.OnceFunc(func() { close(held.release) })
	defer release()
	ran := make(chan error, 1)
	go func() { ran <- r.runner.RunOnce(r.ctx) }()
	select {
	case <-held.entered:
	case err := <-ran:
		t.Fatalf("the start row returned before asking the runtime to spawn: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("the start row never asked the runtime for its process")
	}

	ctx, cancel := context.WithTimeout(r.ctx, time.Minute)
	defer cancel()
	move := intake.DispatchIssue{Key: r.issue.Key, Seq: 2, Type: "issue.updated", Status: "backlog",
		ResolvedRepo: r.issue.Repo, Title: r.issue.Title, Rank: "U", PersonActor: "a-person", StatusChanged: true}
	result, err := intake.ApplyFact(ctx, r.pool, "dispatch", "move-to-backlog", move, engine, admission)
	release()
	if err := <-ran; err != nil {
		t.Fatalf("run the start row: %v", err)
	}
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the backlog move: refusal %+v, error %v", result.Refusal, err)
	}
	if got := readIssue(t, r.pool, r.issue.Key); got == nil || got.DispatchStatus != "backlog" || got.BacklogAt == nil {
		t.Fatalf("the move recorded %+v, want the issue in Dispatch backlog with its stop open", got)
	}
	r.machine.Wait()
	launched := r.machine.Claim().Locator
	if launched == nil {
		t.Fatal("the start recorded no process before its outbox lane could run the move's end")
	}

	r.runOutbox()
	if n, calls := r.launches(r.rt); n != 1 {
		t.Fatalf("the claim launched %d processes (%v), want only the start the move overlapped", n, calls)
	}
	stops := 0
	for _, call := range r.rt.CallsOf("Stop") {
		if call.Locator.Claim == r.token {
			if call.Locator.Incarnation != launched.Incarnation {
				t.Fatalf("the move stopped process %s, want the original process %s", call.Locator.Incarnation, launched.Incarnation)
			}
			stops++
		}
	}
	if got := r.machine.Claim(); got.State != supervise.StateQueued || got.Locator != nil || stops != 1 {
		t.Fatalf("after the move's end the claim is %s with process %+v after %d stops, want it queued with its process stopped once",
			got.State, got.Locator, stops)
	}
}
