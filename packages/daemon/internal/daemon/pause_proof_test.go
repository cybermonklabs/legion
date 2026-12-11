package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

// A round over P, or a launch into the round's pod, whose read of every head of P's disk finds no
// reader while a recorded stop of a project's pause covers P and a person's confirmation of P
// holds, keeps P by the round's own keep (keepPodForRound): only a clean read of every head lets
// such a pod go, so the confirmation decides nothing. The store refuses a confirmation once such
// a stop is recorded while the issue is in the workflow (store.ErrPodReleasePauseStopped), so the
// person confirms first, over the round's earlier keep of P (the round) or a decline of P that no
// path can read (a launch), and the stop's row lands after the confirmation, as the row of a stop
// its machine owed lands once a later decision repairs the write. The keep writes the decline of
// P again, logs the keep of a stopped pod that no path can read, and ends the round; the
// confirmation stays unused, and no replacement is recorded, fenced or asked of the runtime. The
// notices of P were queued once, at the first read of P (store's recordNoReader), so this keep
// queues none and its notices' case is not read here.
//
// control:_no_stop: the round's replacement, and the launch's, goes on by the confirmation, which
// reads used by the update round.
//
// Where a confirmation that holds skips the keep over a pod a stop covers, nothing records or logs
// the keep: the round's replacement record reads the stop and is fenced, and the round stays open;
// the launch keeps the pod for the refusal of its read again alone.
func TestARoundKeepsAPodAPauseStopCoversOverAConfirmationThatHolds(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"the round", "a launch"} {
		for _, stop := range []bool{true, false} {
			name := at + "/a recorded stop covers the pod"
			if !stop {
				name = at + "/control: no stop"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				if at == "a launch" {
					launchOverAConfirmedPodAStopCovers(t, stop)
					return
				}
				roundOverAConfirmedPodAStopCovers(t, stop)
			})
		}
	}
}

// roundOverAConfirmedPodAStopCovers is the round of TestARoundKeepsAPodAPauseStopCoversOverAConfirmationThatHolds:
// the controller's round over P, live in the implementer and the tester, keeps P over its read
// that found no reader (controllersRoundOverRead); the implementer's turn ends that keep's
// decline, so the next round's ask reaches its session, and a person confirms; with stop, a stop
// of the tester in P is recorded after the confirmation. The controller then asks for the round
// again, and both roles answer it.
func roundOverAConfirmedPodAStopCovers(t *testing.T, stop bool) {
	t.Helper()
	const implementer, tester = claim.RoleImplementer, claim.RoleTester
	rig, out := controllersRoundOverRead(t, readsNoReader)
	wantNoReaderKept(t, out, podUpdatePod, store.PodReleaseUpdateRound)
	rig.noRoundOver("after the first keep", implementer, tester)
	rig.turn(implementer, nil)
	confirmed := confirmRelease(t, rig.st, podUpdateIssue, podUpdatePod)
	if !stop {
		rig.answerControllersRound(implementer, tester)
		rig.awaitReplacement(1, "by the person's confirmation")
		wantUsed(t, rig.st, podUpdateIssue, confirmed.ID, store.PodReleaseUpdateRound)
		return
	}
	rig.stoppedInPod(tester, podUpdatePod)
	wantPauseStoppedRefusal(t, rig.st, podUpdateIssue, podUpdatePod)
	version := declineVersion(t, rig.pool, podUpdateIssue)
	rig.answerControllersRound(implementer, tester)
	ended := func() bool {
		return rig.claimOf(implementer).UpdateRound == "" && rig.claimOf(tester).UpdateRound == ""
	}
	testwait.Eventually(t, "the round over P to end, or its replacement to be fenced or asked of the runtime", func() bool {
		rig.tick()
		rig.settleAll()
		return ended() || rig.replacementAsked() || len(loggedMessages(t, rig.logs.String(), replacementFencedLine)) > 0
	})
	if !ended() {
		t.Errorf("the round over P stays open, want it ended by its keep of P")
	}
	rig.wantKeptOverAStopAndAConfirmation(version, confirmed.ID)
}

// launchOverAConfirmedPodAStopCovers is the launch of TestARoundKeepsAPodAPauseStopCoversOverAConfirmationThatHolds:
// the tester, which the daemon released before the controller's round over P asked it, is
// launched into P, which no role process runs in (launchRoundOverRead's round), and the launch
// reads the round (roundPodEndsAtLaunch). Before it, a decline of P that no path can read stands,
// with its record, as a keep of P records it, and a person confirms; with stop, a stop of the
// implementer in P is recorded after the confirmation.
func launchOverAConfirmedPodAStopCovers(t *testing.T, stop bool) {
	t.Helper()
	const launching = claim.RoleTester
	rig := newPodUpdateRig(t, controllers(releasedUnasked(launching)), controllers(answeredThenSuspended(claim.RoleImplementer)),
		controllers(podlessMember(claim.RoleReviewer, supervise.StateSuspended, supervise.SuspendedByReleased, false)))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	readsNoReader(rig.rt, podUpdateIssue, podUpdatePod)
	decline, err := noReaderDecline(podUpdateIssue, claim.RoleArchitect, store.PodReleaseUpdateRound, rig.clock.Now(),
		noReaderRead(podUpdateIssue, podUpdatePod), store.DeclinedWork{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.st.DeclinePodReplacement(rig.ctx, "legion", podUpdateIssue, decline); err != nil {
		t.Fatalf("record the unread pod before the person's confirmation: %v", err)
	}
	confirmed := confirmRelease(t, rig.st, podUpdateIssue, podUpdatePod)
	if stop {
		rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
		wantPauseStoppedRefusal(t, rig.st, podUpdateIssue, podUpdatePod)
	}
	version := declineVersion(t, rig.pool, podUpdateIssue)
	ends, err := rig.s.roundPodEndsAtLaunch(rig.ctx, rig.tokens[launching], podUpdatePod)
	if err != nil {
		t.Fatalf("the launch's reading of the round: %v", err)
	}
	if !stop {
		if !ends {
			t.Fatal("the launch kept P, want it replaced by the person's confirmation: no stop covers P")
		}
		wantUsed(t, rig.st, podUpdateIssue, confirmed.ID, store.PodReleaseUpdateRound)
		if records := rig.replacementRecords(); records != 1 {
			t.Errorf("the store holds %d records of the replacement, want the launch's one", records)
		}
		return
	}
	if ends {
		t.Fatal("the launch replaced P, want it kept: a stop of a project's pause covers P and its read found no reader")
	}
	kept := loggedMessages(t, rig.logs.String(), "supervise: a launch goes into the pod of an update round that keeps its pod")
	if len(kept) != 1 {
		t.Fatalf("the launch logged its keep %d times, want once: %+v", len(kept), kept)
	}
	if reason, _ := kept[0]["reason"].(string); !strings.Contains(reason, "found no path of the pod that can read it") {
		t.Errorf("the launch kept P because %q, want because its read found no path of the pod that can read it", reason)
	}
	rig.wantKeptOverAStopAndAConfirmation(version, confirmed.ID)
}

// replacementAsked is whether the runtime was asked to replace the round's pod, whatever it
// answered: through a process, by issue, or at a launch, and refused by the last word or not.
func (r *podUpdateRig) replacementAsked() bool {
	return len(r.podDeletions())+len(r.rt.CallsOf("ReplacePodNotDue"))+len(r.byIssueAsks()) > 0
}

// wantKeptOverAStopAndAConfirmation holds the rig to the round's keep of P over its read that
// found no reader, while a recorded stop covers P and the person's confirmation confirmed holds
// (keepPodForRound): one keep line of a stopped pod that no path can read, naming P and the cause
// pause_stopped_round_keep; the decline of P that no path can read written again since version,
// with the one record of P's reads; no replacement recorded, fenced or asked of the runtime; and
// the confirmation unused.
func (r *podUpdateRig) wantKeptOverAStopAndAConfirmation(version string, confirmed int64) {
	r.t.Helper()
	if kept := loggedMessages(r.t, r.logs.String(), noReaderStoppedKeptLine); len(kept) != 1 || kept[0]["pod"] != podUpdatePod ||
		kept[0]["cause"] != "pause_stopped_round_keep" {
		r.t.Errorf("the keep of P was logged %+v, want once, naming P and the cause pause_stopped_round_keep", kept)
	}
	if fenced := loggedMessages(r.t, r.logs.String(), replacementFencedLine); len(fenced) != 0 {
		r.t.Errorf("the replacement's record was fenced %+v, want no record tried: the round keeps P", fenced)
	}
	if reason, pod := r.keptReason(); reason != pods.DeclineWorkspaceNoReader || pod != podUpdatePod {
		r.t.Errorf("the decline row reads %q of pod %q, want %s of P", reason, pod, pods.DeclineWorkspaceNoReader)
	}
	if got := declineVersion(r.t, r.pool, podUpdateIssue); got == version {
		r.t.Errorf("the decline of P stands at version %s as before the read, want the keep to write it again", got)
	}
	if records, err := r.st.WorkspaceReleaseRecords(r.ctx, podUpdateProject, podUpdateIssue); err != nil || len(records.Observations) != 1 {
		r.t.Errorf("the records of %s = %+v, %v; want the one record of P's reads", podUpdateIssue, records, err)
	}
	if records := r.replacementRecords(); records != 0 || r.replacementAsked() {
		r.t.Errorf("the store holds %d records of a replacement and the runtime was asked %v, want neither: the round keeps P", records, r.rt.Calls())
	}
	wantUnused(r.t, r.st, podUpdateIssue, confirmed)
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
