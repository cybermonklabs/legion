package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestLegacyChildWaitDeathStartsNoWorkerUntilTheChildCloses(t *testing.T) {
	t.Parallel()
	const session = "ses-implementer-stopped"
	r := newLeftRig(t)
	r.implementingRecord()
	token := r.launch(leftRoot, leftRoot, claim.RoleImplementer)
	r.bringUp(token, session)
	r.runStarts(leftRoot, claim.RoleImplementer)
	delivered := r.machine(token).Claim().Pending
	if delivered == nil || delivered.Phase != phase.Implementing {
		t.Fatalf("the implementer holds %+v after its start ran, want its implementing task", delivered)
	}
	r.must(token, supervise.StreamTurnStart{Claim: token, DeliveryID: delivered.ID})
	if got := r.machine(token).Claim(); got.State != supervise.StateWorking || got.Pending == nil || got.Pending.ID != delivered.ID {
		t.Fatalf("the implementer is %s holding %+v, want it working on %s", got.State, got.Pending, delivered.ID)
	}

	putLegacyChildWait(t, r)

	calls, sent := len(r.rt.Calls()), len(r.conns[token].Prompts())
	machine := r.machine(token)
	gone := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}})
	machine.Wait()
	r.settle()
	got := r.machine(token).Claim()
	if launches := launchesSince(r.rt, token, calls); len(launches) != 0 || got.State != supervise.StateSuspended ||
		got.SuspendedBy != supervise.SuspendedByDaemon || got.Session != session {
		t.Fatalf("the earlier release's process of %s was reported gone while %s waits on its open child %s: the claim is %s (suspended by %q) on session %q after %d launches (report answered %v); want it suspended for the daemon on %s with no launch",
			token, leftRoot, leftChild, got.State, got.SuspendedBy, got.Session, len(launches), gone, session)
	}
	if gone != nil {
		t.Fatalf("the report of the dead process answered %v", gone)
	}
	if got.Pending != nil {
		t.Fatalf("the suspended worker still holds %s of %s, want the stopped phase's task gone with the suspension", got.Pending.ID, got.Pending.Phase)
	}

	legacyChildMirror(t, r, "done", 2)
	r.admitPass()
	if parent := r.issue(leftRoot); parent.ChildrenWait != nil {
		t.Fatalf("%s still waits %+v after its child closed", leftRoot, parent.ChildrenWait)
	}
	r.runStarts(leftRoot, claim.RoleImplementer)
	if launches := launchesSince(r.rt, token, calls); len(launches) != 1 {
		t.Fatalf("the return launched %s %d times, want once", token, len(launches))
	}
	r.bringUp(token, session)
	r.settle()
	prompts := r.conns[token].Prompts()[sent:]
	want := fmt.Sprintf("%s%d", outboxDeliveryPrefix, r.ran[leftRoot+"/"+string(claim.RoleImplementer)])
	if len(prompts) != 1 || prompts[0].DeliveryID != want {
		t.Fatalf("after the return %s was sent %+v, want the return's start %s once", token, prompts, want)
	}
}

func TestLegacyChildWaitDoesNotRefreshAWorkerWithNoTask(t *testing.T) {
	t.Parallel()
	const session = "ses-legacy-idle"
	r := newLeftRig(t)
	r.implementingRecord()
	token := r.launch(leftRoot, leftRoot, claim.RoleImplementer)
	r.bringUp(token, session)
	machine := r.machine(token)
	if c := machine.Claim(); c.Pending != nil || c.PluginContract == r.sup.deps.PluginContract {
		t.Fatalf("need a stale worker with no task, got pending=%+v plugin=%d", c.Pending, c.PluginContract)
	}
	putLegacyChildWait(t, r)

	calls := len(r.rt.Calls())
	r.must(token, supervise.StalePlugin{Claim: token, Trigger: "sweep"})
	if c := machine.Claim(); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByDaemon ||
		c.Session != session || c.Pending != nil || c.Locator != nil || len(launchesSince(r.rt, token, calls)) != 0 {
		t.Fatalf("refresh left the waiting role %s by %q on session %q, with task %v and process %v; want daemon suspension with the session and no launch",
			c.State, c.SuspendedBy, c.Session, c.Pending, c.Locator)
	}
	if c, found, err := r.st.ReadClaim(r.ctx, token); err != nil || !found || c.State != supervise.StateSuspended ||
		c.SuspendedBy != supervise.SuspendedByDaemon || c.Session != session || c.Pending != nil {
		t.Fatalf("stored claim after refresh = %+v (found %t, error %v), want the suspended claim without a task", c, found, err)
	}
}

func TestAWorkerWhoseStepStillStandsRelaunchesAfterDeath(t *testing.T) {
	t.Parallel()
	const session = "ses-active-implementer"
	r := newLeftRig(t)
	r.implementingRecord()
	token := r.launch(leftRoot, leftRoot, claim.RoleImplementer)
	r.bringUp(token, session)
	r.runStarts(leftRoot, claim.RoleImplementer)
	machine := r.machine(token)
	task := machine.Claim().Pending
	if task == nil || task.Phase != phase.Implementing {
		t.Fatalf("implementer has %+v, want its implementing delivery", task)
	}
	r.must(token, supervise.StreamTurnStart{Claim: token, DeliveryID: task.ID})

	calls := len(r.rt.Calls())
	r.must(token, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}})
	if launched := launchesSince(r.rt, token, calls); len(launched) != 1 || launched[0].Method != "Resume" ||
		launched[0].Spec.ResumeSessionFile != leftSessionFile(session) {
		t.Fatalf("the active implementer launched %+v, want one resume of %s", launched, session)
	}
	if got := machine.Claim().Pending; got == nil || got.ID != task.ID {
		t.Fatalf("the active implementer holds %+v, want its original delivery %s", got, task.ID)
	}
}

func putLegacyChildWait(t *testing.T, r *leftRig) {
	t.Helper()
	legacyChildMirror(t, r, "in_progress", 1)
	waited := time.Now().UTC().Add(-time.Minute)
	r.put(record.Issue{Key: leftRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: leftRoot, Title: "root", Phase: phase.AwaitingChildren, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true,
		LastDispatchSeq: 5, ChildrenWaitedAt: &waited, ChildrenWait: &record.ChildrenWait{Start: phase.Implementing, Task: leftTask,
			Reason: "The implementing start waits for an open child.", Since: waited, Children: []string{leftChild}}})
}

func legacyChildMirror(t *testing.T, r *leftRig, status string, seq int64) {
	t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: leftChild, Project: "LEGION", Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(leftRoot)})
	}); err != nil {
		t.Fatalf("write Dispatch's %s of %s at %d: %v", status, leftChild, seq, err)
	}
}
