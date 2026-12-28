package api

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestClaimTaskIsNoResumeTaskWhileAReplacementOfItsPodHoldsTheClaim(t *testing.T) {
	t.Parallel()
	const key, pod = "LEGION-208", "7a51c0de-2b4e-4f6a-9d3c-0e8f1b2a3c4d"
	h, engine, _ := newEntryHarness(t)
	seedIssueAt(t, h, key, phase.Testing)
	seedEntry(t, h, key, claim.RoleTester, 1)
	token, err := claim.NewToken(testProject, key, claim.RoleTester)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	h.runtime.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(pod, 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-208", PodUID: pod,
			Container: runtime.IssuePodContainer, Generation: 1},
	}})
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	takeTask(t, h, tester.token, "outbox:entry-1", "test LEGION-208", 1, 1)
	tester.betweenTurns(t)
	tester.owes(t, "the testing phase of LEGION-208")
	machine := machineOf(t, tester)
	loc := tester.claimNow(t).Locator
	if loc == nil || loc.Sandbox == nil || loc.Sandbox.PodUID != pod {
		t.Fatalf("premise: the tester runs in %+v, want pod %s", loc, pod)
	}
	if err := machine.HoldForPodReplacement(context.Background(), supervise.PodRound(pod), time.Time{}, loc.Incarnation, "launch:test"); err != nil {
		t.Fatalf("hold the tester for a replacement of its pod: %v", err)
	}
	if got := tester.task(t); got != (taskAnswer{}) {
		t.Fatalf("the tester held for a replacement of its pod was answered %+v, want no task: the agent would start a turn the act cuts", got)
	}
	if err := machine.Handle(context.Background(), supervise.RoundHoldReleased{Claim: tester.token, Hold: tester.claimNow(t).PodReplacement}); err != nil {
		t.Fatalf("release the hold: %v", err)
	}
	machine.Wait()
	if got, want := tester.task(t), resumeTaskOf(t, h, engine, key); got.Task == "" || got.Task != want {
		t.Fatalf("the tester once the hold was released was answered %+v, want the phase's resume task %q", got, want)
	}
}
