package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The worker of an open step finished its phase's task and answered an update round from its idle
// session with no act. The round replaces the pod, and the worker resumes its session in the pod
// that replaced it, ready with nothing owed: its completion stands, so its ready queues no task
// (workflow's readyWorkerTask), and its own reminder is what takes it back to work. The worker
// stays quiet past the quiet period while the daemon's pod passes run, and the pod and the worker's
// process are kept, so the reminder's turn runs in the pod that replaced the old one: the daemon
// launches the role no third time.
func TestAReplacedWorkerWhoseTaskIsCompleteWorksAgainInTheReplacementPod(t *testing.T) {
	t.Parallel()
	rig, _ := aWorkerWithItsPhasesTask(t)
	worker := claim.RoleImplementer
	token := rig.tokens[worker]
	delivery := rig.claimOf(worker).Pending.ID
	rig.handle(worker, supervise.StreamTurnStart{Claim: token})
	rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
	rig.handle(worker, supervise.StreamPromptResult{Claim: token, DeliveryID: delivery, AgentInvoked: true, Status: "completed"})
	rig.awaitClaim(worker, "the completed assignment to retire", func(c supervise.Claim) bool {
		return c.Pending == nil && c.CompletedPhase.Session != ""
	})
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.signal(worker, "a1b2c3d")
	rig.replacedAndBack(worker)
	rig.reportsNothingRunning(worker)
	rig.drain()
	rig.settle(worker)
	if starts := rig.starts(); len(starts) != 0 {
		t.Fatalf("the replacement's ready queued %+v, want nothing: the worker's completion stands", starts)
	}
	launches := len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume"))

	rig.quietPodPasses()

	if c := rig.claimOf(worker); c.State != supervise.StateReady || podOf(c.Locator) != podUpdateReplacementPod {
		t.Fatalf("after the quiet period the worker is %s by %q at %+v, want it ready in the replacement pod %s",
			c.State, c.SuspendedBy, c.Locator, podUpdateReplacementPod)
	}
	if teardowns := rig.rt.CallsOf("Suspend"); len(teardowns) != 0 {
		t.Fatalf("the runtime was asked to stop %d processes, want none: %+v", len(teardowns), teardowns)
	}
	rig.handle(worker, supervise.StreamTurnStart{Claim: token})
	if c := rig.claimOf(worker); c.State != supervise.StateWorking || podOf(c.Locator) != podUpdateReplacementPod {
		t.Fatalf("at its reminder's turn the worker is %s at %+v, want it working in the replacement pod %s",
			c.State, c.Locator, podUpdateReplacementPod)
	}
	if after := len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume")); after != launches {
		t.Fatalf("the daemon launched the worker %d more times after the replacement, want none", after-launches)
	}
}

// quietPodPasses leaves the issue's pod quiet for half an hour on the rig's clock, past the
// daemon's quiet period, runs the daemon's pod passes over it on that clock for half a second, and
// drains the outbox.
func (r *podUpdateRig) quietPodPasses() {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `update claims set updated_at = $2 where issue = $1`, podUpdateIssue,
		r.clock.Now().UTC().Add(-30*time.Minute)); err != nil {
		r.t.Fatalf("leave the pod quiet: %v", err)
	}
	if _, err := r.pool.Exec(r.ctx, `insert into listener_reports (project, ready_at) values ($1, $2)
		on conflict (project) do update set ready_at = excluded.ready_at`, podUpdateProject, r.clock.Now().UTC()); err != nil {
		r.t.Fatalf("seed the listener's report: %v", err)
	}
	w := podUpdateWorkflow(r.pool, r.records, r.clock, r.log)
	w.projectID, w.now = podUpdateProject, r.clock.Now
	w.idleStore = r.st
	w.idleRuntime = &releaseRuntime{Runtime: r.rt, image: runtime.PodImageConfigured,
		sandboxName: sandbox.SandboxName(r.tokens[claim.RoleImplementer])}
	w.idlePeriod = 10 * time.Minute
	w.idleTick = 10 * time.Millisecond
	ctx, cancel := context.WithTimeout(r.ctx, 500*time.Millisecond)
	defer cancel()
	w.tickIdle(ctx)
	runner := &outbox{pool: r.pool, records: r.records, project: podUpdateProject, dispatchProject: "LEGION",
		supervisor: r.sup, trees: r.st, notices: &outboxPublisher{}, log: quietLogger(),
		now: func() time.Time { return time.Now().Add(time.Hour) }}
	for range 6 {
		if err := runner.RunOnce(r.ctx); err != nil {
			r.t.Fatalf("run the outbox: %v", err)
		}
	}
	r.settle(claim.RoleImplementer)
}
