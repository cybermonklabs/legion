package daemon

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func podlessKeptVolumeRound(t *testing.T) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateQueued, session: true,
		contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: roundBreakingDrift, unasked: true})
	rig.drifts(roundBreakingDrift)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.rt.ScriptKeptVolume(podUpdateIssue, podUpdateStart.Add(-time.Hour))
	return rig
}

func withPodTaken(r *podUpdateRig, operation string) runtime.TakenPod {
	return runtime.TakenPod{Operation: operation, Claim: r.tokens[claim.RoleImplementer], Issue: podUpdateIssue, PodUID: podUpdatePod,
		Why: "the issue's Sandbox has a disk shape that this launch does not render", Act: runtime.VolumeAct(keptSandboxUID), WithPod: true}
}

func (r *podUpdateRig) recordRoundByIssue() {
	r.t.Helper()
	replace := podReplacement{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod, reasons: roundBreakingDrift, by: viaIssue}
	if _, ok := r.s.recordRoundReplacement(r.ctx, replace); !ok {
		r.t.Fatal("record the round's replacement by issue")
	}
}

func (r *podUpdateRig) wantLaunchSettlement(what string) {
	r.t.Helper()
	for range roundSweeps {
		r.tick()
	}
	if messages := r.messages(); len(messages) != 0 {
		r.t.Fatalf("unexpected pod disappearance was reported %s: %q", what, messages)
	}
	if records := r.replacementRecords(); records != 0 {
		r.t.Fatalf("the store holds %d records %s, want none", records, what)
	}
}

func TestARoundYieldsToTheLaunchUntilTheSandboxIsGone(t *testing.T) {
	t.Parallel()
	rig := podlessKeptVolumeRound(t)
	taken := withPodTaken(rig, "launch-volume-1")
	launched := false
	rig.rt.HoldReplaceIssuePod(func() {
		if launched {
			return
		}
		launched = true
		if err := rig.s.recordLaunchTakes(rig.ctx, taken); err != nil {
			t.Errorf("record the launch's act: %v", err)
		}
		rig.rt.ScriptSuspendedOver(podUpdatePod)
		rig.rt.ScriptKeptVolume(podUpdateIssue, time.Time{})
	})
	rig.awaitSwept(claim.RoleImplementer, "its round to end once the launch took its pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if !launched {
		t.Fatal("the sweep asked for no replacement by issue, so this case proves nothing")
	}
	if asked := rig.byIssueAsks(); len(asked) != 1 || asked[0].Method != "ReplaceIssuePodNoPod" {
		t.Fatalf("the replacement by issue was asked %+v, want one that found the pod taken", asked)
	}
	for range roundSweeps {
		rig.tick()
	}
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("pending replacements while the Sandbox still exists = %d, want the launch's record alone", records)
	}

	rig.rt.ScriptSandboxGone(keptSandboxUID)
	rig.wantLaunchSettlement("once the Sandbox is gone")
}

func TestASandboxDeletionSettlesItsRoundAfterARestart(t *testing.T) {
	t.Parallel()
	rig := podlessKeptVolumeRound(t)
	if err := rig.s.recordLaunchTakes(rig.ctx, withPodTaken(rig, "launch-volume-1")); err != nil {
		t.Fatalf("record the launch's act: %v", err)
	}
	rig.recordRoundByIssue()

	next := rig.restart()
	next.rt.ScriptIssuePod(podUpdateIssue, "")
	next.rt.ScriptSuspendedOver(podUpdatePod)
	next.rt.ScriptSandboxGone(keptSandboxUID)
	next.awaitSwept(claim.RoleImplementer, "its round to end with the launch's act", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	next.wantLaunchSettlement("after the restart")
}

const unfinishedHoldLine = "supervise: the record of a replacement of this issue's pod stands unfinished; no update round of the issue is decided this sweep"

func TestAPendingSandboxDeletionDoesNotHoldTheWalkAfterTheRoundYields(t *testing.T) {
	t.Parallel()
	rig := podlessKeptVolumeRound(t)
	taken := withPodTaken(rig, "launch-volume-1")
	launched := false
	rig.rt.HoldReplaceIssuePod(func() {
		if launched {
			return
		}
		launched = true
		if err := rig.s.recordLaunchTakes(rig.ctx, taken); err != nil {
			t.Errorf("record the launch's act: %v", err)
		}
		rig.rt.ScriptSuspendedOver(podUpdatePod)
		rig.rt.ScriptKeptVolume(podUpdateIssue, time.Time{})
	})
	rig.awaitSwept(claim.RoleImplementer, "its round to end once the launch took its pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if !launched {
		t.Fatal("the sweep asked for no replacement by issue, so this case proves nothing")
	}
	if asked := rig.byIssueAsks(); len(asked) != 1 || asked[0].Method != "ReplaceIssuePodNoPod" {
		t.Fatalf("the replacement by issue was asked %+v, want one that found the pod taken", asked)
	}
	for range roundSweeps {
		rig.tick()
	}
	if records := rig.replacementRecords(); records != 1 {
		t.Errorf("pending replacements after the round yielded = %d, want the launch's record alone", records)
	}
	if held := loggedLines(t, rig.logs.String(), unfinishedHoldLine); len(held) != 0 {
		t.Errorf("the sweep held the issue's rounds %d times for a standing record, want never: no record of the round stands", len(held))
	}

	rig.rt.ScriptSandboxGone(keptSandboxUID)
	for range roundSweeps {
		rig.tick()
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("unexpected pod disappearance was reported: %q", messages)
	}
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("pending records after the suspended Sandbox resumed = %d, want none", records)
	}
}

func TestARoundThatYieldsDoesNotRetryAfterTheSandboxResumes(t *testing.T) {
	t.Parallel()
	rig := podlessKeptVolumeRound(t)
	launched := false
	rig.rt.HoldReplaceIssuePod(func() {
		if launched {
			return
		}
		launched = true
		if err := rig.s.recordLaunchTakes(rig.ctx, withPodTaken(rig, "launch-volume-1")); err != nil {
			t.Errorf("record the launch's act: %v", err)
		}
		rig.rt.ScriptSuspendedOver(podUpdatePod)
	})
	rig.awaitSwept(claim.RoleImplementer, "its round to end once the launch took its pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if !launched {
		t.Fatal("the sweep asked for no replacement by issue, so this case proves nothing")
	}
	if asked := rig.byIssueAsks(); len(asked) != 1 || asked[0].Method != "ReplaceIssuePodNoPod" {
		t.Fatalf("the replacement by issue was asked %+v, want one that found the pod taken", asked)
	}
	if records := rig.replacementRecords(); records != 1 {
		t.Errorf("the store holds %d records once the round's call yielded, want the launch's alone", records)
	}

	rig.drifts()
	rig.rt.ScriptIssuePod(podUpdateIssue, "pod-of-the-resumed-sandbox")
	for range roundSweeps {
		rig.tick()
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written %q, want nothing", messages)
	}
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d records once the launch's act read not made, want none", records)
	}
}

func TestTheSweepDecidesARecordOfATargetItDecidedByWhatThatRecordDid(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		rig     func(*testing.T) *podUpdateRig
		write   func(*podUpdateRig)
		records int
		open    bool
	}{
		{
			name: "gone",
			rig:  func(t *testing.T) *podUpdateRig { return newPodUpdateRig(t, readyWorker(claim.RoleImplementer)) },
			write: func(r *podUpdateRig) {
				if err := r.s.recordLaunchTakes(r.ctx, volumeResetTaken(r, "launch-reset-1", "")); err != nil {
					r.t.Fatalf("record the earlier launch's act: %v", err)
				}
				if err := r.s.recordLaunchTakes(r.ctx, withPodTaken(r, "launch-volume-1")); err != nil {
					r.t.Fatalf("record the launch's act: %v", err)
				}
				r.rt.ScriptSuspendedOver(podUpdatePod)
				r.rt.ScriptSandboxGone(keptSandboxUID)
			},
		},
		{
			name: "stands", records: 2, open: true, rig: podlessBreakingRound,
			write: func(r *podUpdateRig) {
				if err := r.s.recordLaunchTakes(r.ctx, withPodTaken(r, "launch-volume-1")); err != nil {
					r.t.Fatalf("record the launch's act: %v", err)
				}
				r.recordRoundByIssue()
				r.rt.ScriptSuspendedOver(podUpdatePod)
			},
		},
		{
			name: "settled by the walk", rig: podlessBreakingRound,
			write: func(r *podUpdateRig) {
				r.recordRoundByIssue()
				if ends, err := r.s.roundPodEndsAtLaunch(r.ctx, r.tokens[claim.RoleImplementer], podUpdatePod, roundTestRepository); err != nil || !ends {
					r.t.Fatalf("the launch's reading of the round = %t, %v; want the pod replaced", ends, err)
				}
				r.rt.ScriptSuspendedOver(podUpdatePod)
				r.rt.ScriptIssuePod(podUpdateIssue, "")
			},
		},
		{
			name: "takes the round's record", rig: podlessBreakingRound,
			write: func(r *podUpdateRig) {
				if err := r.s.recordLaunchTakes(r.ctx, withPodTaken(r, "launch-volume-1")); err != nil {
					r.t.Fatalf("record the launch's act: %v", err)
				}
				r.recordRoundByIssue()
				r.rt.ScriptSuspendedOver(podUpdatePod)
				r.rt.ScriptSandboxGone(keptSandboxUID)
				r.rt.ScriptIssuePod(podUpdateIssue, "")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := tc.rig(t)
			tc.write(rig)
			if !tc.open {
				rig.awaitSwept(claim.RoleImplementer, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			}
			for range roundSweeps {
				rig.tick()
			}
			rig.settleAll()
			if records := rig.replacementRecords(); records != tc.records {
				t.Fatalf("the store holds %d records after the sweeps, want %d", records, tc.records)
			}
			if open := rig.claimOf(claim.RoleImplementer).UpdateRound != ""; open != tc.open {
				t.Fatalf("the implementer's round is open = %t after the sweeps, want %t", open, tc.open)
			}
			if messages := rig.messages(); len(messages) != 0 {
				t.Fatalf("the issue was written %q, want nothing", messages)
			}
		})
	}
}
