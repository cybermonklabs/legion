package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestBothReplacementLastWordsRequireTheCurrentPauseDiskProof(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleArchitect))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleArchitect, podUpdateRound)
	rig.suspendBy(claim.RoleArchitect, supervise.SuspendedByReleased)
	rig.clock.advance(3 * podUpdateGrace)
	pause := openLegionPause(t, rig.pool, podUpdateStart)
	holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart)
	endLegionPause(t, rig.pool, pause, podUpdateStart.Add(time.Minute))
	claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	holds, err := rig.s.podPauseHolds(rig.ctx, "", claims, rig.clock.Now())
	if err != nil || len(holds[podUpdateIssue].holds) != 1 {
		t.Fatalf("round's pause holds = %+v, %v", holds, err)
	}
	if h := holds[podUpdateIssue].holds[0]; h.End != "" || !h.EndedAt.IsZero() || h.UnusedSince.IsZero() {
		t.Fatalf("unused round hold = %+v, want its durable end unchanged", h)
	}
	for _, tc := range []struct {
		name   string
		read   workspaceRead
		refuse bool
	}{
		{name: "an ordinary clean read predates the unused hold", refuse: true},
		{name: "an ordinary dirty read under breaking drift", read: workspaceRead{work: runtime.WorkspaceWork{Changed: true}}, refuse: true},
		{name: "an all-head read failed", read: workspaceRead{allHeads: true, err: errors.New("disk unreadable")}, refuse: true},
		{name: "an all-head read found work", read: workspaceRead{allHeads: true, work: runtime.WorkspaceWork{Count: 1}}, refuse: true},
		{name: "the all-head clean proof", read: workspaceRead{allHeads: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := tc.read
			read.at = rig.clock.Now()
			for _, due := range []struct {
				name  string
				check func(string, string, workspaceRead, *roundEnd) func(context.Context) error
			}{{"through a process", rig.s.replacementDue}, {"by issue", rig.s.issueReplacementDue}} {
				var ended roundEnd
				err := due.check(podUpdateIssue, podUpdateRound, read, &ended)(rig.ctx)
				if tc.refuse {
					if !errors.Is(err, errReplacementNotDue) || !strings.Contains(err.Error(), "needs an all-head clean read") {
						t.Errorf("%s last word = %v, want the missing post-pause disk proof refused", due.name, err)
					}
				} else if err != nil {
					t.Errorf("%s clean all-head last word = %v, want allowed", due.name, err)
				}
			}
		})
	}
}

// A confirmation authorizes an unread pod, not a clean read of every head. Both replacement
// last words must keep a pod covered by a recorded or owed pause stop without using that
// confirmation. A clean all-head read still replaces it, and an unused hold alone still permits
// replacement by confirmation. The store refuses a confirmation while a recorded stop covers the
// pod and the issue is in the workflow (store.ErrPodReleasePauseStopped), so a recorded stop's row
// lands after the confirmation, as the row of a stop its machine owed lands once a later decision
// repairs the write, and a confirmation after that row is refused.
func TestNoReaderConfirmationCannotReplaceAPauseStoppedPod(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"through_a_process", "by_issue"} {
		for _, tc := range []struct {
			name  string
			stop  string
			clean bool
			keeps bool
		}{
			{name: "a_recorded_stop_keeps_the_confirmed_pod", stop: "recorded", keeps: true},
			{name: "an_owed_stop_keeps_the_confirmed_pod", stop: "owed", keeps: true},
			{name: "control_a_clean_read_with_a_recorded_stop", stop: "recorded", clean: true},
			{name: "control_a_clean_read_with_an_owed_stop", stop: "owed", clean: true},
			{name: "control_an_unused_hold_without_a_stop"},
		} {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				rig, flag, _ := newOwedStopRig(t, podUpdateRigOptions{}, readyWorker(claim.RoleArchitect))
				rig.drifts(podUpdateDrift)
				rig.tick()
				rig.awaitRound(claim.RoleArchitect, podUpdateRound)
				process := podKnown(rig.machineOf(claim.RoleArchitect).Claim())
				if tc.stop == "owed" {
					pause := rig.mustPause(flag)
					rig.stopOwed(claim.RoleArchitect, pause)
					rig.resumeLegion(flag, pause)
					rig.settleAll()
				} else {
					rig.suspendBy(claim.RoleArchitect, supervise.SuspendedByReleased)
					if tc.stop == "" {
						pause := openLegionPause(t, rig.pool, podUpdateStart.Add(-time.Hour))
						holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart.Add(-time.Hour))
						endLegionPause(t, rig.pool, pause, podUpdateStart.Add(-time.Minute))
					}
				}
				rig.clock.advance(3 * podUpdateGrace)
				noReader := noReaderRead(podUpdateIssue, podUpdatePod)
				decline, err := noReaderDecline(podUpdateIssue, claim.RoleArchitect, store.PodReleaseUpdateRound, rig.clock.Now(), noReader, store.DeclinedWork{}, false)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := rig.st.DeclinePodReplacement(rig.ctx, "legion", podUpdateIssue, decline); err != nil {
					t.Fatalf("record the unread pod before the person's confirmation: %v", err)
				}
				confirmed := confirmRelease(t, rig.st, podUpdateIssue, podUpdatePod)
				if tc.stop == "recorded" {
					rig.stoppedInPod(claim.RoleArchitect, podUpdatePod)
					wantPauseStoppedRefusal(t, rig.st, podUpdateIssue, podUpdatePod)
				}
				read := workspaceRead{at: rig.clock.Now(), pod: podUpdatePod, allHeads: true}
				if !tc.clean {
					held := heldConfirmationOf(confirmed)
					read.err, read.confirmed = noReader, &held
				}
				var ended roundEnd
				if route == "through_a_process" {
					err = rig.rt.ReplacePod(rig.ctx, process, rig.s.replacementDue(podUpdateIssue, podUpdateRound, read, &ended))
				} else {
					err = rig.rt.ReplaceIssuePod(rig.ctx, podUpdateIssue, podUpdatePod,
						rig.s.issueReplacementDue(podUpdateIssue, podUpdateRound, read, &ended))
				}
				deletions := rig.podDeletions()
				if tc.keeps {
					if !errors.Is(err, errReplacementNotDue) || !strings.Contains(err.Error(), "needs a clean read of every head") {
						t.Errorf("the replacement answered %v, want the pause stop to refuse its unread disk proof", err)
					}
					if len(deletions) != 0 {
						t.Errorf("the runtime deleted the pod by %v, want it kept", deletions)
					}
					wantUnused(t, rig.st, podUpdateIssue, confirmed.ID)
					return
				}
				if err != nil || len(deletions) != 1 {
					t.Fatalf("the replacement answered %v and deleted the pod by %v, want one replacement", err, deletions)
				}
				if tc.clean {
					wantUnused(t, rig.st, podUpdateIssue, confirmed.ID)
				} else {
					wantUsed(t, rig.st, podUpdateIssue, confirmed.ID, store.PodReleaseUpdateRound)
				}
			})
		}
	}
}

// A no-reader keep already told the controller about a held pod whose launch waits on it.
// Once a recorded pause stop covers that pod, confirmation must not reopen the round on each
// sweep: its unread disk still cannot satisfy the stop's clean-all-head requirement. The store
// refuses a confirmation once that stop's row is recorded while the issue is in the workflow
// (store.ErrPodReleasePauseStopped), so the person confirms first and the row lands after it.
func TestNoReaderConfirmationDoesNotRetryAPauseStoppedRound(t *testing.T) {
	t.Parallel()
	rig := heldWaitingLaunchRig(t, readsNoReader)
	rig.tick()
	rig.awaitSwept(claim.RoleImplementer, "the first all-head no-reader round to end",
		func(c supervise.Claim) bool {
			return len(rig.rt.CallsOf("PodWorkspaceWork")) == 1 && c.UpdateRound == ""
		})
	confirmed := confirmRelease(t, rig.st, podUpdateIssue, podUpdatePod)
	rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
	wantPauseStoppedRefusal(t, rig.st, podUpdateIssue, podUpdatePod)
	for range 3 {
		rig.tick()
		rig.settleAll()
	}
	if reads := rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 1 || !reads[0].AllHeads {
		t.Errorf("the launcher's reads after confirmation and three more sweeps = %+v, want only the first all-head read", reads)
	}
	if deletions := rig.podDeletions(); len(deletions) != 0 {
		t.Errorf("the runtime deleted the pod by %v, want the stop-covered unread pod kept", deletions)
	}
	if c := rig.machineOf(claim.RoleImplementer).Claim(); c.UpdateRound != "" {
		t.Errorf("the waiting implementer holds round %q, want the unread keep to suppress another round", c.UpdateRound)
	}
	wantUnused(t, rig.st, podUpdateIssue, confirmed.ID)
}

func TestAPostPauseDeclineNamesThePodActuallyReadWithoutWakingIt(t *testing.T) {
	t.Parallel()
	for _, pod := range []string{"", "read-pod"} {
		payload := record.IssueWorkspaceCheck{Launcher: true, AllHeads: true, PodUID: "queued-pod"}
		work := runtime.WorkspaceWork{PodUID: pod, Count: 1}
		o := &outbox{}
		decline, _, _, err := o.declineFor(context.Background(), "LEGION-208", payload, false, o.checkRead("LEGION-208", payload, time.Now(), work, nil))
		want := pod
		if want == "" {
			want = "queued-pod"
		}
		if err != nil || decline.PodUID != want || !decline.Kept || decline.Message != nil {
			t.Fatalf("post-pause decline = %+v, %v, want pod %s retained with no notice", decline, err, want)
		}
	}
}
