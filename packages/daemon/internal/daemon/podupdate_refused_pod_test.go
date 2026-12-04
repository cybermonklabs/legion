package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// refusedByThePod is the Sandbox runtime's refusal of token's launch into pod because the pod's
// launcher of the claim's slot was built before the credential wait (runtime.PodRefusal), at the
// launch's own generation: it names the pod by uid and by the locator a process of the claim in it
// would have had (awaitedLocator), as the runtime's relaunch names it.
func refusedByThePod(token claim.Token, pod string, generation uint64) error {
	return fmt.Errorf("launch %s: %w", token, runtime.PodRefusal{Pod: pod, Locator: awaitedLocator(token, pod, generation),
		Reason: fmt.Sprintf("launch %s: the pod %s of %s was built before its launchers waited for a start's credential", token, pod, podUpdateIssue)})
}

// A launch its pod refuses because the pod's launcher of the claim's slot was built before the
// credential wait (runtime.PodRefusal) leaves the claim suspended by the daemon, running nothing
// while that pod stands (supervise's podRefused, podStillRefuses). Here a project's pause stopped
// the implementer, the issue's only claim, and still owes its role a launch, and its hold of the
// pod stands after the pause ended; the implementer's process then dies, and its relaunch is
// refused so. The hold now stands only for a claim that no launch can bring back to that pod:
// held, it would wait for the role to be ready, and the role for the pod's replacement, which the
// hold holds back. The claim's machine keeps the refusing pod as the one its launch waits on
// (supervise.Claim.AwaitsPod), so the round reads the hold as it reads one that only its own
// waiting launch keeps (podHolds.awaited, TestARoundOpensOverAHeldPodThatOnlyItsOwnWaitingLaunchKeeps):
// standing, not held, and unused since the pause's end. The sweep opens the round over that pod,
// passes the suspended claim over, reads every head of the disk through the pod's launcher, and
// replaces the pod through the locator the refusal named, which ends the pause's hold as `deleted`.
//
// The control is a refusal that keeps no pod on the claim: the hold then reads held, and no round
// opens over the pod.
func TestARoundOpensOverAHeldPodWhoseOnlyOwedLaunchThePodRefused(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	token := rig.tokens[claim.RoleImplementer]
	rig.drifts(podUpdateDrift)
	rig.rt.OnResume = func(context.Context) error {
		resumes := rig.rt.CallsOf("Resume")
		return refusedByThePod(token, podUpdatePod, resumes[len(resumes)-1].Spec.Generation)
	}
	pause := openLegionPause(t, rig.pool, podUpdateStart.Add(-time.Hour))
	holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart.Add(-time.Hour))
	ended := podUpdateStart.Add(-time.Minute)
	if _, err := rig.pool.Exec(rig.ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, clock_at, pause_id)
		values (0, $1, $2, $3, $4, $5, $6, $6, $7)`, podUpdateProject, podUpdateIssue, string(claim.RoleImplementer), string(token),
		pods.WakePause, podUpdateStart.Add(-30*time.Minute), pause); err != nil {
		t.Fatalf("owe the implementer the pause's launch: %v", err)
	}
	endLegionPause(t, rig.pool, pause, ended)

	m, ok := rig.sup.Machine(token)
	if !ok {
		t.Fatal("the implementer is not supervised")
	}
	died := rig.claimOf(claim.RoleImplementer).Locator
	err := m.Handle(rig.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *died, Kind: runtime.Gone, At: rig.clock.Now()}})
	var refusal runtime.PodRefusal
	if !errors.As(err, &refusal) || refusal.Pod != podUpdatePod {
		t.Fatalf("the implementer's relaunch answered %v, want the pod %s's refusal", err, podUpdatePod)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByDaemon || c.Locator != nil {
		t.Fatalf("the refused implementer is %s by %q at %+v, want it suspended by the daemon with no process", c.State, c.SuspendedBy, c.Locator)
	}

	claims, err := rig.sup.Claims(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, byIssue := rig.sup.podUpdateGroups(claims)
	holds, err := rig.s.podPauseHolds(rig.ctx, byIssue[podUpdateIssue], rig.clock.Now())
	if err != nil {
		t.Fatalf("read the pause's holds: %v", err)
	}
	if of := holds[podUpdateIssue]; len(of) != 1 || !of[0].EndedAt.IsZero() || of.held() || !of[0].UnusedSince.Equal(ended) {
		t.Fatalf("the round reads the pause's holds of the pod as %+v (held=%t), want the one hold standing, not held, unused since the pause's end %s",
			of, of.held(), ended)
	}

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	replaced := rig.awaitReplacement(1, "through the refused claim, over the pause's hold")
	if got := replaced[0].Pod; got.Claim != token || got.Locator == nil || podOf(got.Locator) != podUpdatePod {
		t.Fatalf("ReplacePod was asked %+v, want the refused claim's locator in pod %s", got, podUpdatePod)
	}
	if calls := rig.rt.CallsOf("PodWorkspaceWork"); len(calls) != 1 || !calls[0].AllHeads {
		t.Fatalf("the held pod's disk was read %+v, want one read of every head through the pod's launcher", calls)
	}
	rig.awaitClaim(claim.RoleImplementer, "the round's end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if end := podHoldEnd(t, rig.pool, podUpdateIssue); end != string(store.PausePodHoldDeleted) {
		t.Fatalf("the pause's hold of the replaced pod ended %q, want %q", end, store.PausePodHoldDeleted)
	}
}
