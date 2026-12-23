package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheStallBackstopTellsNobodyOfAnAgentThePauseStopped(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	stopped := rig.claim(claim.RoleImplementer, "LEGION-218", backstopBound+time.Hour, true)
	stopped.State, stopped.SuspendedBy, stopped.Locator = supervise.StateSuspended, supervise.SuspendedByReleased, nil
	claims := rig.supervising(stopped)

	rig.sweep(claims)
	rig.settled(stopped)

	if told := rig.reported(); told != 0 {
		t.Fatalf("the machines' reports = %d, want none: an agent the pause stopped is in no turn, so no owner is told of a stall", told)
	}
	if notices := rig.notices(stopped.Issue); len(notices) != 0 {
		t.Fatalf("notices = %+v, want nobody told of a stall", notices)
	}
	if resumes := rig.resumes(stopped.Token); len(resumes) != 0 {
		t.Fatalf("resumes = %d, want the agent the pause stopped left alone", len(resumes))
	}
}

func TestPodUpdateTellsNobodyOfARoundWhoseRoleThePauseStopped(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)

	pause := openLegionPause(t, rig.pool, podUpdateStart.Add(time.Minute))
	holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart.Add(time.Minute))
	rig.handle(claim.RoleImplementer, supervise.RequestSuspend{
		Claim: rig.tokens[claim.RoleImplementer], By: supervise.SuspendedByReleased, Reason: "the project is paused",
	})
	rig.awaitClaim(claim.RoleImplementer, "the pause's stop to let its process go", func(c supervise.Claim) bool {
		return c.State == supervise.StateSuspended && c.Locator == nil
	})

	rig.clockAt(podUpdateBound.Add(time.Hour))
	rig.tick()
	rig.tick()

	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v of a round whose role the pause stopped", notices)
	}
	if rows := rig.rows(record.OutboxKindNotice); len(rows) != 0 {
		t.Fatalf("an architect was told %d notices of a round whose role the pause stopped, want none", len(rows))
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times over a pod the pause holds", len(calls))
	}
}

func TestTheResumeLetsAnArchitectOnlyPodsOpenRoundReleaseItsCleanDisk(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	r.o.orphanSweep = 200 * time.Millisecond
	issue := r.issue(1)
	architect := r.token(issue, claim.RoleArchitect)
	running := inPodRound(r.running(issue, claim.RoleArchitect, supervise.StateIdle), r.clock.Now().Add(-time.Minute))
	r.seed(r.root(issue, phase.Implementing), running)
	r.rt.ScriptIssuePod(issue, running.Locator.Sandbox.PodUID)
	trace := r.traced()
	r.boot()
	r.pauseProject()
	r.awaitState(architect, supervise.StateSuspended, "the pause stops the architect")
	r.advanceTicked(trace, pauseRigPodUpdateGrace+time.Minute)
	if n := r.replacedPods(issue); n != 0 || !r.openPodHold(issue) {
		t.Fatalf("paused pod: replacements=%d, held=%t; want none and a standing hold", n, r.openPodHold(issue))
	}
	before := len(r.rt.launchesOf(architect))
	r.resumeProject()
	r.advanceTicked(trace, pauseRigPodUpdateGrace+time.Minute)
	testwait.Eventually(t, "the architect-only pod's open round to replace its clean disk after the resume", func() bool {
		return r.replacedPods(issue) == 1 && !r.openPodHold(issue)
	})
	if got := len(r.rt.launchesOf(architect)); got != before {
		t.Fatalf("the resume or round launched the architect %d times, want none", got-before)
	}
	reads := r.rt.CallsOf("PodWorkspaceWork")
	if len(reads) == 0 || !reads[0].AllHeads {
		t.Fatalf("disk reads = %+v, want the round's read before its replacement to read every head", reads)
	}
	if c := r.claim(architect); c.UpdateRound != "" {
		t.Fatalf("the architect still records round %q after the replacement", c.UpdateRound)
	}
}
