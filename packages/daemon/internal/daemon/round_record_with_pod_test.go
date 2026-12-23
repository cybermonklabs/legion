package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const launchWithPodSentence = "The Sandbox ran pod " + podUpdatePod + ", and the pod went with it."

func podlessKeptVolumeRound(t *testing.T) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateSuspended, session: true,
		contract: api.DaemonAPIVersion(), suspendedBy: supervise.SuspendedByDaemon, round: podUpdateRound, reasons: roundBreakingDrift, unasked: true})
	rig.drifts(roundBreakingDrift)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	rig.rt.ScriptKeptVolume(podUpdateIssue, podUpdateStart.Add(-time.Hour))
	return rig
}

func withPodTaken(r *podUpdateRig, operation string) runtime.TakenPod {
	return runtime.TakenPod{Operation: operation, Claim: r.tokens[claim.RoleImplementer], Issue: podUpdateIssue, PodUID: podUpdatePod,
		Why: "the issue's Sandbox has a disk shape that this launch does not render", Act: runtime.VolumeAct(keptSandboxUID), WithPod: true,
		Work: runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{launchReadCommit}, Count: 1}}
}

func (r *podUpdateRig) recordRoundOverAFailedRead() {
	r.t.Helper()
	read := workspaceRead{round: podUpdateRound, by: viaIssue, at: r.clock.Now(), err: errRoundRead}
	if _, err := r.s.recordRoundReplacement(r.ctx, podUpdateIssue, podUpdateRound, podUpdatePod, roundBreakingDrift, read); err != nil {
		r.t.Fatalf("record the round's replacement by issue: %v", err)
	}
}

func (r *podUpdateRig) wantToldOnceByTheLaunch(what string) {
	r.t.Helper()
	for range roundSweeps {
		r.tick()
	}
	told := r.architectNotices(record.WorkspaceTakenNotice)
	if len(told) != 1 || !strings.Contains(told[0].Reason, "deleted the Sandbox of "+podUpdateIssue+" (uid "+keptSandboxUID+")") ||
		!strings.Contains(told[0].Reason, launchWithPodSentence) || !strings.Contains(told[0].Reason, launchReadCommit) {
		r.t.Fatalf("the architect was told %+v %s, want one workspace-taken notice, the launch's, naming the Sandbox it deleted, the pod that went with it and the commit %s its read found",
			told, what, launchReadCommit)
	}
	if messages := r.messages(); len(messages) != 0 {
		r.t.Fatalf("the issue was written %q %s, want nothing: the launch's notice is the one word of the act", messages, what)
	}
	if records := r.replacementRecords(); records != 0 {
		r.t.Fatalf("the store holds %d records %s, want none", records, what)
	}
}

func TestALaunchThatFailedAfterItTookARoundsPodTellsTheArchitectOnce(t *testing.T) {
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
	if told := rig.architectNotices(record.WorkspaceTakenNotice); len(told) != 0 {
		t.Fatalf("the architect was told %+v while the Sandbox and its kept volume stand, want nothing yet: the act is the launch's, and its record tells once the Sandbox is gone", told)
	}
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("the store holds %d records while the Sandbox and its kept volume stand, want the launch's alone: the round's call yielded to it, and its read moved onto it where it weighed more", records)
	}

	rig.rt.ScriptSandboxGone(keptSandboxUID)
	rig.wantToldOnceByTheLaunch("once the Sandbox is gone")
}

func TestALaunchThatStoppedAfterItsDeleteTellsTheArchitectOnceAfterARestart(t *testing.T) {
	t.Parallel()
	rig := podlessKeptVolumeRound(t)
	if err := rig.s.recordLaunchTakes(rig.ctx, withPodTaken(rig, "launch-volume-1")); err != nil {
		t.Fatalf("record the launch's act: %v", err)
	}
	rig.recordRoundOverAFailedRead()

	next := rig.restart()
	next.rt.ScriptIssuePod(podUpdateIssue, "")
	next.rt.ScriptSuspendedOver(podUpdatePod)
	next.rt.ScriptSandboxGone(keptSandboxUID)
	next.awaitSwept(claim.RoleImplementer, "its round to end with the launch's act", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	next.wantToldOnceByTheLaunch("after the restart")
}

func TestARoundsCallThatYieldedIsToldFromItsReadByTheLaunchsNotice(t *testing.T) {
	t.Parallel()
	rig := podlessKeptVolumeRound(t)
	taken := withPodTaken(rig, "launch-volume-1")
	taken.Work, taken.Err = runtime.WorkspaceWork{}, errors.New("the pod's launchers are not bound to it, so no launcher of the pod can read the workspace")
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
		t.Errorf("the store holds %d records while the Sandbox and its kept volume stand, want the launch's alone, holding the round's read", records)
	}
	rewalk := make(chan struct{}, 1)
	rig.s.walkAndStart(rig.ctx, rig.snapshot(), rewalk, func(op func()) { op() }, true)
	select {
	case <-rewalk:
	default:
		t.Fatal("the finish of the launch's record asked for no walk, though that record holds no round")
	}
	standing, err := rig.s.standingReplacements(rig.ctx, rig.snapshot())
	if err != nil {
		t.Fatalf("read the standing records: %v", err)
	}
	if standing.held[podUpdateIssue] || len(standing.finishing) != 0 {
		t.Errorf("after a finish left only the launch's record standing, the walk it asked for held the issue %t and handed on %+v, want neither: no record of the round stands",
			standing.held[podUpdateIssue], standing.finishing)
	}

	rig.rt.ScriptSandboxGone(keptSandboxUID)
	for range roundSweeps {
		rig.tick()
	}
	told := rig.architectNotices(record.WorkspaceTakenNotice)
	if len(told) != 1 || !strings.Contains(told[0].Reason, "deleted the Sandbox of "+podUpdateIssue+" (uid "+keptSandboxUID+")") ||
		!strings.Contains(told[0].Reason, passedOverCommit) || strings.Contains(told[0].Reason, "No read of the workspace could be made") {
		t.Fatalf("the architect was told %+v, want one workspace-taken notice, the launch's, naming the commit %s the round's read found, and not that no read could be made",
			told, passedOverCommit)
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written %q, want nothing: the launch's notice is the one word of the act", messages)
	}
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d records once the notice is queued, want none", records)
	}
}

func TestARoundsCallThatYieldedToALaunchsActThatWasNotMadeTellsNobody(t *testing.T) {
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
	if told := rig.architectNotices(record.WorkspaceTakenNotice); len(told) != 0 {
		t.Fatalf("the architect was told %+v, want nothing: the launch's delete was not made, the Sandbox's new pod mounts the kept volume, and the round's call took nothing", told)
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
		says    string
		records int
		open    bool
	}{
		{
			name: "gone", says: launchWithPodSentence,
			rig: func(t *testing.T) *podUpdateRig { return newPodUpdateRig(t, readyWorker(claim.RoleImplementer)) },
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
				r.recordRoundOverAFailedRead()
				r.rt.ScriptSuspendedOver(podUpdatePod)
			},
		},
		{
			name: "the_walk's", says: launchReadCommit, rig: podlessBreakingRound,
			write: func(r *podUpdateRig) {
				r.recordRoundOverAFailedRead()
				r.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{launchReadCommit}, Count: 1})
				if ends, err := r.s.roundPodEndsAtLaunch(r.ctx, r.tokens[claim.RoleImplementer], podUpdatePod, roundTestRepository); err != nil || !ends {
					r.t.Fatalf("the launch's reading of the round = %t, %v; want the pod replaced", ends, err)
				}
				r.rt.ScriptSuspendedOver(podUpdatePod)
				r.rt.ScriptIssuePod(podUpdateIssue, "")
			},
		},
		{
			name: "another_round's", says: launchWithPodSentence, rig: podlessBreakingRound,
			write: func(r *podUpdateRig) {
				if err := r.s.recordLaunchTakes(r.ctx, withPodTaken(r, "launch-volume-1")); err != nil {
					r.t.Fatalf("record the launch's act: %v", err)
				}
				r.recordRoundOverAFailedRead()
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
				rig.awaitSweptWithin(claim.RoleImplementer, "its round to end", time.Minute, func(c supervise.Claim) bool { return c.UpdateRound == "" })
			}
			for range roundSweeps {
				rig.tick()
			}
			rig.settleAll()
			told := rig.architectNotices(record.WorkspaceTakenNotice)
			if want := map[bool]int{true: 1, false: 0}[tc.says != ""]; len(told) != want || want == 1 && !strings.Contains(told[0].Reason, tc.says) {
				t.Fatalf("the architect was told %+v, want %d workspace-taken notice(s), naming %q", told, want, tc.says)
			}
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
