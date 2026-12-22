package daemon

// A person's confirmation that the workspace of a pod no path can read may go
// (store.Store.ConfirmPodRelease) lets the act over that very pod go on, once, under the act's own
// fences, and is recorded as used by that act. A start or a turn after it, another pod, or a read
// that finds work ends its authority. And whatever let an act through, a clean read or a
// confirmation, the act takes the pod it read or nothing.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	// confirmedBy is the person whose word a test's confirmation records, and confirmedSource the
	// reference to that word.
	confirmedBy     = "a-person"
	confirmedSource = "dispatch://LEGION-1/ask/7"
)

// confirmationRequest is the request the operator's route makes for a person's confirmation that
// the workspace of issue's pod pod may go.
func confirmationRequest(issue, pod string) store.PodReleaseRequest {
	return store.PodReleaseRequest{Issue: issue, PodUID: pod, By: store.PauseActor{Kind: store.PauseByOperator},
		ConfirmedBy: confirmedBy, Source: confirmedSource, Reason: "The person read the pod and lets its workspace go."}
}

// confirmRelease records, as the operator's route does, that a person confirmed that the
// workspace of issue's pod may go.
func confirmRelease(t *testing.T, st *store.Store, issue, pod string) store.PodReleaseConfirmation {
	t.Helper()
	result, err := st.ConfirmPodRelease(context.Background(), "legion", confirmationRequest(issue, pod))
	if err != nil {
		t.Fatalf("confirm the release of %s's pod %s: %v", issue, pod, err)
	}
	return result.Confirmation
}

// wantPauseStoppedWarning holds a repeat confirmation of issue's pod pod to the original record
// and the warning that a recorded pause stop covers it until the pod goes.
func wantPauseStoppedWarning(t *testing.T, st *store.Store, issue, pod string) {
	t.Helper()
	ctx := context.Background()
	before, err := st.WorkspaceReleaseRecords(ctx, "legion", issue)
	if err != nil {
		t.Fatalf("read the records of %s: %v", issue, err)
	}
	if result, err := st.ConfirmPodRelease(ctx, "legion", confirmationRequest(issue, pod)); err != nil || result.Recorded || !result.PauseStopped {
		t.Fatalf("the repeat confirmation of %s's pod %s once a recorded stop covers it = %+v, %v; want the existing record with a pause-stop warning",
			issue, pod, result, err)
	}
	after, err := st.WorkspaceReleaseRecords(ctx, "legion", issue)
	if err != nil {
		t.Fatalf("read the records of %s: %v", issue, err)
	}
	if !slices.Equal(after.Confirmations, before.Confirmations) {
		t.Fatalf("the confirmations of %s after the repeat = %+v, want the original records unchanged: %+v", issue, after.Confirmations, before.Confirmations)
	}
}

// confirmationNow is the confirmation id of issue as the store's records hold it now.
func confirmationNow(t *testing.T, st *store.Store, issue string, id int64) store.PodReleaseConfirmation {
	t.Helper()
	records, err := st.WorkspaceReleaseRecords(context.Background(), "legion", issue)
	if err != nil {
		t.Fatalf("read the records of %s: %v", issue, err)
	}
	for _, c := range records.Confirmations {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("the records of %s = %+v, want confirmation %d among them", issue, records.Confirmations, id)
	return store.PodReleaseConfirmation{}
}

// wantUsed holds confirmation id of issue to one used by act, with its person and its moment.
func wantUsed(t *testing.T, st *store.Store, issue string, id int64, act store.PodReleaseAct) {
	t.Helper()
	got := confirmationNow(t, st, issue, id)
	if got.UsedAct != act || got.UsedAt.IsZero() || got.ConfirmedBy != confirmedBy || got.Source != confirmedSource || got.ConfirmedAt.IsZero() {
		t.Fatalf("the confirmation reads %+v, want it used by %s with its person %q, its reference and both moments", got, act, confirmedBy)
	}
}

// wantUnused holds confirmation id of issue to one no act used.
func wantUnused(t *testing.T, st *store.Store, issue string, id int64) {
	t.Helper()
	if got := confirmationNow(t, st, issue, id); got.UsedAct != "" || !got.UsedAt.IsZero() {
		t.Fatalf("the confirmation reads %+v, want no act to have used it", got)
	}
}

// The release of a pod no claim owns that no path can read keeps the pod until a person confirms;
// the next pass releases it, its teardown takes the pod, and the confirmation reads used by that
// release.
func TestNoReaderConfirmationAllowsTheUnownedRelease(t *testing.T) {
	t.Parallel()
	rig, out := unownedReleaseOverRead(t, readsNoReader)
	wantNoReaderKept(t, out, readerPod, store.PodReleaseIdleRelease)
	confirmed := confirmRelease(t, rig.st, rig.issue.Key, readerPod)

	rig.w.releaseUnownedPods(context.Background())
	rig.drain(t)
	if suspended := suspendedPods(rig); suspended != 1 {
		t.Fatalf("Sandbox teardowns = %d after the confirmation, want one", suspended)
	}
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"ReleaseIssue"}) {
		t.Fatalf("teardowns asked = %v, want the release's", asked)
	}
	if reads := launcherReads(rig); reads != 2 {
		t.Fatalf("the workspace was read %d times, want twice: the release reads before it goes on, the confirmation notwithstanding", reads)
	}
	wantUsed(t, rig.st, rig.issue.Key, confirmed.ID, store.PodReleaseIdleRelease)
}

// The line of the teardown of the release of a pod no claim owns names the read its check made
// (teardownRead). Where a person's confirmation let the release of P go on over a check that found
// no path of P that can read it, the line says that the read failed and why, and that the
// confirmation let the release through (workspaceReadConfirmed); no line of the release says that
// the read found no work.
//
// control:_a_clean_read: the line says that the read found no work, and names no confirmation.
//
// Where the teardown names the read of a confirmed release as a clean one, its line says that the
// read found no work in a workspace that no path could read.
func TestAConfirmedReleaseLogsItsFailedReadAndNeverThatItFoundNoWork(t *testing.T) {
	t.Parallel()
	for _, confirmed := range []bool{true, false} {
		name := "a confirmation over a read that found no reader"
		if !confirmed {
			name = "control: a clean read"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, logs, _ := stopReadRig(t)
			rig.stopEveryClaim(t)
			var confirmation store.PodReleaseConfirmation
			if confirmed {
				readsNoReader(rig.rt.Runtime, rig.issue.Key, stoppedReleasePod)
				rig.w.releaseUnownedPods(ctx)
				rig.drain(t)
				wantNoReaderKept(t, readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, rig.rtSuspended() != 0), stoppedReleasePod, store.PodReleaseIdleRelease)
				confirmation = confirmRelease(t, rig.st, rig.issue.Key, stoppedReleasePod)
			} else {
				readsClean(rig.rt.Runtime, rig.issue.Key, stoppedReleasePod)
			}
			rig.w.releaseUnownedPods(ctx)
			rig.drain(t)
			if asked, suspended := rig.rt.teardownsAsked(), rig.rtSuspended(); !slices.Equal(asked, []string{"ReleaseIssue"}) || suspended != 1 {
				t.Fatalf("the runtime was asked for the teardowns %v and took %d pods, want P's one release", asked, suspended)
			}
			lines := loggedMessages(t, logs.String(), idleRigUnownedTeardown)
			if len(lines) != 1 {
				t.Fatalf("the release's teardown was logged %+v, want once", lines)
			}
			line := lines[0]
			if !confirmed {
				wantRead(t, "the release's line", line, stoppedReleasePod, shimwire.ReadScopeOrdinary, "found no work")
				if confirmedRead, named := line["workspaceReadConfirmed"]; named {
					t.Errorf("the release's line names workspaceReadConfirmed %v, want no confirmation: the read was clean", confirmedRead)
				}
				return
			}
			wantUsed(t, rig.st, rig.issue.Key, confirmation.ID, store.PodReleaseIdleRelease)
			wantRead(t, "the release's line", line, stoppedReleasePod, shimwire.ReadScopeOrdinary, "failed")
			if line["workspaceReadConfirmed"] != true || line["workspaceReadError"] != "no path of the pod could read its workspace" {
				t.Errorf("the release's line = %+v, want workspaceReadConfirmed true and the error that no path of the pod could read its workspace", line)
			}
			if found := loggedLines(t, logs.String(), `"workspaceRead":"found no work"`); len(found) != 0 {
				t.Errorf("the log holds %+v, want no line that says the read found no work: no path of P could read it", found)
			}
		})
	}
}

// A release's check that finds no reader of P, of which a person's confirmation holds, while the
// machine of a claim of the issue is in a decision at the check's reading of the claims' views,
// decides nothing (checkDecidingWait): the decision here is the pause's stop of the tester, whose
// transaction has not answered, so neither the machine's view nor the store shows the stop yet.
// The check's row waits (wait.ErrWaiting), logged as such with why: the decline of P is not
// written again, no hold is recorded, the confirmation stays unused and the release's mark stands,
// and nothing commits the release or takes P. Once the decision ends with the stop recorded,
// naming P, the row's next attempt reads that stop, and P stays with the confirmation still unused.
//
// control:_no_machine_in_a_decision: the check lets the release go on by the confirmation, which
// reads used by the release, and the teardown takes P once.
//
// Where the check declines P while a machine decides, the decline is written again and the
// release ends, with a confirmation that held left unused.
func TestANoReaderCheckWaitsWhileAMachineOfItsIssueDecides(t *testing.T) {
	t.Parallel()
	for _, deciding := range []bool{true, false} {
		name := "a machine in a decision"
		if !deciding {
			name = "control: no machine in a decision"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, logs, watch := stopReadRig(t)
			rig.stopEveryClaim(t)
			readsNoReader(rig.rt.Runtime, rig.issue.Key, stoppedReleasePod)
			rig.w.releaseUnownedPods(ctx)
			rig.drain(t)
			if out := readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, rig.rtSuspended() != 0); out.acted || out.reason != pods.DeclineWorkspaceNoReader {
				t.Fatalf("the first unread release = %+v, want its pod kept for a person's confirmation", out)
			}
			var start, finish func()
			if deciding {
				start, finish = decidingStop(t, rig)
			}
			confirmed := confirmRelease(t, rig.st, rig.issue.Key, stoppedReleasePod)
			rig.w.releaseUnownedPods(ctx)
			if !rig.marked(t) {
				t.Fatal("the pass after the confirmation marked no release of P, want the confirmed release marked")
			}
			if !deciding {
				rig.drain(t)
				wantUsed(t, rig.st, rig.issue.Key, confirmed.ID, store.PodReleaseIdleRelease)
				if asked, suspended := rig.rt.teardownsAsked(), rig.rtSuspended(); !slices.Equal(asked, []string{"ReleaseIssue"}) || suspended != 1 || watch.commits.Load() != 1 {
					t.Fatalf("the runtime was asked for the teardowns %v, took %d pods and the release was committed %d times; want P taken once by the confirmation",
						asked, suspended, watch.commits.Load())
				}
				return
			}

			version, holds := declineVersion(t, rig.pool, rig.issue.Key), len(rig.records(t).Holds)
			start()
			rig.drain(t)
			waited := false
			for _, line := range loggedMessages(t, logs.String(), "outbox row waits") {
				why, _ := line["error"].(string)
				waited = waited || (line["kind"] == string(record.OutboxKindIssueBundle) && strings.Contains(why, checkDecidingWait))
			}
			if !waited {
				t.Errorf("the check's row was logged waiting %+v, want once with why: %q", loggedMessages(t, logs.String(), "outbox row waits"), checkDecidingWait)
			}
			if got := declineVersion(t, rig.pool, rig.issue.Key); got != version {
				t.Errorf("the check wrote the decline of P (version %s, then %s) while a machine decided, want it untouched", version, got)
			}
			if got := len(rig.records(t).Holds); got != holds {
				t.Errorf("the check recorded %d holds while a machine decided, want none: %+v", got-holds, rig.records(t).Holds)
			}
			wantUnused(t, rig.st, rig.issue.Key, confirmed.ID)
			if !rig.marked(t) {
				t.Error("the release's mark is gone, want it standing: the check neither let the release go on nor declined it")
			}
			if suspended, commits := rig.rtSuspended(), watch.commits.Load(); suspended != 0 || commits != 0 {
				t.Fatalf("the runtime took %d pods and the release was committed %d times while a machine decided, want neither", suspended, commits)
			}

			finish()
			if _, err := rig.pool.Exec(ctx, `update outbox set next_at = now() where issue = $1`, rig.issue.Key); err != nil {
				t.Fatalf("make the waiting rows due: %v", err)
			}
			rig.drain(t)
			wantUnused(t, rig.st, rig.issue.Key, confirmed.ID)
			if suspended, commits := rig.rtSuspended(), watch.commits.Load(); suspended != 0 || commits != 0 {
				t.Fatalf("the runtime took %d pods and the release was committed %d times once the stop was recorded, want neither: the stop covers P", suspended, commits)
			}
			if out := readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, false); out.reason != pods.DeclineWorkspaceNoReader || out.pod != stoppedReleasePod {
				t.Fatalf("the decline after the decision ended reads %q of pod %q, want %s of P", out.reason, out.pod, pods.DeclineWorkspaceNoReader)
			}
		})
	}
}

// A pause stop that covers a release's pod before its check prevents that check from using a
// confirmation. The mark chose the ordinary read, since no stop covered P then; the stop arrives
// before the check, which finds no reader and keeps the pod with the confirmation unused.
//
// recorded: the stop's row, ended stopped, lands. owed: the pause's stop of the tester is asked and
// still open (owedStopDuringCheck), which covers P as a recorded stop does.
func TestNoReaderConfirmationOfAnAlreadyPauseStoppedReleaseStaysUnused(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"recorded", "owed"} {
		t.Run(stop, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, _, watch := stopReadRig(t)
			rig.stopEveryClaim(t)
			readsNoReader(rig.rt.Runtime, rig.issue.Key, stoppedReleasePod)
			rig.w.releaseUnownedPods(ctx)
			rig.drain(t)
			if out := readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, rig.rtSuspended() != 0); out.acted || out.reason != pods.DeclineWorkspaceNoReader {
				t.Fatalf("the first unread release = %+v, want its pod kept for a person's confirmation", out)
			}
			var stopPod func()
			if stop == "owed" {
				stopPod = owedStopDuringCheck(t, rig)
			} else {
				stopPod = func() { rig.stopRowIn(t, stoppedReleasePod) }
			}
			confirmed := confirmRelease(t, rig.st, rig.issue.Key, stoppedReleasePod)
			queued := rig.queuedBy(t, func() { rig.w.releaseUnownedPods(ctx) })
			if want := []string{"issue_bundle", "issue_release"}; !slices.Equal(queued, want) {
				t.Fatalf("queued rows = %v, want the pod's check and its teardown", queued)
			}
			stopPod()
			rig.drain(t)

			wantUnused(t, rig.st, rig.issue.Key, confirmed.ID)
			if asked := rig.rt.teardownsAsked(); len(asked) != 0 || rig.rtSuspended() != 0 || watch.commits.Load() != 0 {
				t.Fatalf("teardowns asked = %v, pods taken = %d and commits = %d, want the stop-covered pod kept at its check",
					asked, rig.rtSuspended(), watch.commits.Load())
			}
			if rig.marked(t) || !rig.declined(t) {
				t.Fatal("the unread check left a release marked or no decline, want the pod kept under its decline")
			}
			if reads := rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 2 {
				t.Fatalf("the launcher's reads = %+v, want two: the first release's and the confirmed attempt's", reads)
			}
			if releases := rig.records(t).Releases; len(releases) != 0 {
				t.Fatalf("releases = %+v, want none for the pod the pause stopped a role in", releases)
			}
		})
	}
}

// Once an unread decline covers a pause-stopped pod, confirmation cannot end that decline's
// hold in the release of a pod no claim owns. Repeated passes keep the pod without asking its disk
// again.
//
// owed: the pause's stop of the tester, asked and still open (owedStopDuringCheck), covers P from
// the first release on, whose check is the launcher's read of every head, and the confirmation
// that follows is recorded with the warning that a stop covers P.
//
// recorded: the confirmation comes first, after a first release that no stop covered, so it is
// recorded with no warning, and the stop's row lands after it. A repeat after that row keeps the
// original record and warns.
func TestNoReaderConfirmationDoesNotRetryAPauseStoppedRelease(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"recorded", "owed"} {
		t.Run(stop, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, _, watch := stopReadRig(t)
			readsNoReader(rig.rt.Runtime, rig.issue.Key, stoppedReleasePod)
			rig.stopEveryClaim(t)
			release := rig.w.releaseUnownedPods
			if stop == "owed" {
				owedStopDuringCheck(t, rig)()
			}
			if queued := rig.queuedBy(t, func() { release(ctx) }); !slices.Equal(queued, []string{"issue_bundle", "issue_release"}) {
				t.Fatalf("the first release queued %v, want the pod's check and its teardown", queued)
			}
			if stop == "owed" {
				rig.wantEveryHeadMarked(t)
			}
			rig.drain(t)
			if out := readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, rig.rtSuspended() != 0); out.acted || out.reason != pods.DeclineWorkspaceNoReader {
				t.Fatalf("the unread release = %+v, want the pod kept for its unread workspace", out)
			}
			result, err := rig.st.ConfirmPodRelease(ctx, "legion", confirmationRequest(rig.issue.Key, stoppedReleasePod))
			if err != nil || !result.Recorded || result.PauseStopped != (stop == "owed") {
				t.Fatalf("the confirmation = %+v, %v; want it recorded, with a pause-stop warning only where a stop covers P already", result, err)
			}
			confirmed := result.Confirmation
			if stop == "recorded" {
				rig.stopRowIn(t, stoppedReleasePod)
				wantPauseStoppedWarning(t, rig.st, rig.issue.Key, stoppedReleasePod)
			}
			reads := len(rig.rt.CallsOf("PodWorkspaceWork")) + len(rig.rt.CallsOf("WorkspaceWork"))
			for range 3 {
				if queued := rig.queuedBy(t, func() { release(ctx) }); len(queued) != 0 {
					t.Errorf("a later pass queued %v, want no retry of the stop-covered unread pod", queued)
				}
				rig.drain(t)
			}
			if got := len(rig.rt.CallsOf("PodWorkspaceWork")) + len(rig.rt.CallsOf("WorkspaceWork")); got != reads {
				t.Errorf("the passes after the confirmation read the pause-stopped disk %d more times, want none", got-reads)
			}
			if reads := rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 1 {
				t.Errorf("the launcher's reads after confirmation and three more passes = %+v, want only the first release's read", reads)
			}
			if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) != 0 {
				t.Errorf("role workspace reads = %+v, want none of the pause-stopped disk", reads)
			}
			if asked := rig.rt.teardownsAsked(); len(asked) != 0 || rig.rtSuspended() != 0 || watch.commits.Load() != 0 {
				t.Errorf("teardowns asked = %v, pods taken = %d and commits = %d, want the confirmed stop-covered pod kept",
					asked, rig.rtSuspended(), watch.commits.Load())
			}
			if rig.marked(t) || !rig.declined(t) {
				t.Error("the repeated passes left a mark or no decline, want the unread decline to keep the pod")
			}
			wantUnused(t, rig.st, rig.issue.Key, confirmed.ID)
		})
	}
}

// A left-pod close is outside the pause-stop clean-all-head rule. The stop must not make its
// no-reader decline ignore a valid confirmation: the close still stops the planner and takes
// the pod once. The confirmation is recorded with the warning that a recorded stop covers the
// pod, which grants and refuses nothing.
func TestNoReaderConfirmationStillClosesAPauseStoppedLeftPod(t *testing.T) {
	t.Parallel()
	rig, out := leftPodCloseOverRead(t, readsNoReader)
	if out.acted || out.reason != pods.DeclineWorkspaceNoReader {
		t.Fatalf("the first unread close = %+v, want the pod kept for a person's confirmation", out)
	}
	parked := suspendedPods(rig)
	rig.stopRowIn(t, readerPod)
	result, err := rig.st.ConfirmPodRelease(context.Background(), "legion", confirmationRequest(rig.issue.Key, readerPod))
	if err != nil || !result.Recorded || !result.PauseStopped {
		t.Fatalf("the confirmation = %+v, %v; want it recorded with a pause-stop warning", result, err)
	}
	confirmed := result.Confirmation
	idlePasses(rig)
	rig.drain(t)
	if suspended := suspendedPods(rig); suspended != parked+1 {
		t.Fatalf("Sandbox suspensions = %d, want the park's and the stop-covered left pod's confirmed close (%d)", suspended, parked+1)
	}
	if c := rig.machine.Claim(); c.State != supervise.StateQueued {
		t.Errorf("the planner = %s, want it stopped by the confirmed close", c.State)
	}
	wantUsed(t, rig.st, rig.issue.Key, confirmed.ID, store.PodReleaseLeftPodClose)
}

// The release of a pod no claim owns, which no stop covers at its mark, makes the launcher's
// ordinary read. Its unread check genuinely uses the confirmation, but that is not a clean read of
// every head: a stop that lands before the teardown must still keep the pod (store.PauseStopFence).
// The teardown waits until after the check so its next run reloads the persisted confirmation
// marker rather than using an in-memory payload.
func TestAPauseStopAfterAConfirmedCheckCancelsTheRelease(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stop  string
		pod   string
		keeps bool
	}{
		{name: "a_recorded_stop_just_before_commit", stop: "recorded", pod: stoppedReleasePod, keeps: true},
		{name: "a_recorded_stop_with_no_pod_just_before_commit", stop: "recorded", keeps: true},
		{name: "an_owed_stop_between_check_and_teardown", stop: "owed", keeps: true},
		{name: "control_a_recorded_stop_of_another_pod", stop: "recorded", pod: stoppedReleaseOtherPod},
		{name: "control_no_stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, logs, watch := stopReadRig(t)
			rig.stopEveryClaim(t)
			readsNoReader(rig.rt.Runtime, rig.issue.Key, stoppedReleasePod)
			rig.w.releaseUnownedPods(ctx)
			rig.drain(t)
			if out := readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, rig.rtSuspended() != 0); out.acted || out.reason != pods.DeclineWorkspaceNoReader {
				t.Fatalf("the first unread release = %+v, want its pod kept for a person's confirmation", out)
			}
			// Launch the owed-stop fixture before consent, but stop it only after the check has
			// used that consent. No stop covers P while the release chooses its read.
			var afterCheck func()
			if tc.stop == "owed" {
				afterCheck = owedStopDuringCheck(t, rig)
			}
			confirmed := confirmRelease(t, rig.st, rig.issue.Key, stoppedReleasePod)
			queued := rig.queuedBy(t, func() { rig.w.releaseUnownedPods(ctx) })
			if want := []string{"issue_bundle", "issue_release"}; !slices.Equal(queued, want) {
				t.Fatalf("queued rows = %v, want the pod's check and its teardown", queued)
			}
			holdTeardownBack(t, rig)
			rig.drain(t)

			wantUsed(t, rig.st, rig.issue.Key, confirmed.ID, store.PodReleaseIdleRelease)
			var teardown record.IssueRelease
			rig.queuedPayload(t, record.OutboxKindIssueRelease, &teardown)
			if teardown.PodUID != stoppedReleasePod || teardown.ReadScope != shimwire.ReadScopeOrdinary || !teardown.ReadConfirmed {
				t.Fatalf("the teardown reloaded after its check = %+v, want P's confirmed ordinary read, not a clean-read proof", teardown)
			}
			if reads := rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 2 {
				t.Fatalf("the launcher's reads = %+v, want two: the first release's and the confirmed check's", reads)
			}
			if asked := rig.rt.teardownsAsked(); len(asked) != 0 {
				t.Fatalf("the runtime was asked for %v before the held-back teardown, want the confirmation used by the check alone", asked)
			}
			landed := false
			if tc.stop == "recorded" {
				watch.before = func() {
					if views := rig.runner.stopViewsOf(rig.issue.Key); views.deciding.token != "" {
						t.Errorf("the claims' views before the commit = %+v, want the late stop to land in the store alone", views)
					}
					rig.stopRowIn(t, tc.pod)
					landed = true
				}
			} else if afterCheck != nil {
				afterCheck()
			}
			teardownDueAgain(t, rig, false)
			rig.drain(t)

			if tc.stop == "recorded" && !landed {
				t.Fatal("the teardown never reached its commit, so no stop landed between its views and its commit")
			}
			wantUsed(t, rig.st, rig.issue.Key, confirmed.ID, store.PodReleaseIdleRelease)
			asked, suspended, commits := rig.rt.teardownsAsked(), rig.rtSuspended(), watch.commits.Load()
			if !slices.Equal(asked, []string{"ReleaseIssue"}) || rig.marked(t) {
				t.Fatalf("teardowns asked = %v and mark stands = %t, want one completed teardown decision", asked, rig.marked(t))
			}
			if tc.keeps {
				if suspended != 0 || commits != 0 || rig.rt.refusals() != 1 {
					t.Fatalf("pods taken = %d, commits = %d and refusals = %d, want the confirmed read's late-stop fence to take nothing",
						suspended, commits, rig.rt.refusals())
				}
				records := rig.records(t)
				hold := workflow.IdleHoldPauseStoppedAfterCheck.String()
				holds := 0
				for _, recorded := range records.Holds {
					if recorded.Reason == hold {
						holds++
					}
				}
				if len(records.Releases) != 0 || holds != 1 {
					t.Errorf("releases = %+v and holds = %+v, want no release and one %s after the initial no-reader hold", records.Releases, records.Holds, hold)
				}
				if lines := loggedMessages(t, logs.String(), pauseStoppedAfterCheckLine); len(lines) != 1 ||
					lines[0]["pod"] != stoppedReleasePod || lines[0]["workspaceReadScope"] != shimwire.ReadScopeOrdinary || lines[0]["hold"] != hold {
					t.Errorf("the teardown's pause-stop lines = %+v, want one cancel of P after its confirmed check", lines)
				}
				if lines := loggedMessages(t, logs.String(), idleRigUnownedCancel); len(lines) != 1 || lines[0]["hold"] != hold {
					t.Errorf("the release's cancel lines = %+v, want one naming %s", lines, hold)
				}
				return
			}
			if suspended != 1 || commits != 1 || rig.rt.refusals() != 0 {
				t.Fatalf("pods taken = %d, commits = %d and refusals = %d, want the confirmed release of P to proceed once",
					suspended, commits, rig.rt.refusals())
			}
			if records := rig.records(t); len(records.Releases) != 1 {
				t.Errorf("releases = %+v, want P's one completed confirmed release", records.Releases)
			}
			if lines := loggedMessages(t, logs.String(), pauseStoppedAfterCheckLine); len(lines) != 0 {
				t.Errorf("the teardown's pause-stop lines = %+v, want none: no stop covers P", lines)
			}
		})
	}
}

// The close of a left pod no path can read keeps the pod until a person confirms; the next passes
// stop its planner and suspend its Sandbox, and the confirmation reads used by the close.
func TestNoReaderConfirmationAllowsLeftPodClose(t *testing.T) {
	t.Parallel()
	rig, out := leftPodCloseOverRead(t, readsNoReader)
	wantNoReaderKept(t, out, readerPod, store.PodReleaseLeftPodClose)
	parked := suspendedPods(rig)
	confirmed := confirmRelease(t, rig.st, rig.issue.Key, readerPod)

	idlePasses(rig)
	rig.drain(t)
	if suspended := suspendedPods(rig); suspended != parked+1 {
		t.Fatalf("Sandbox suspensions = %d after the confirmation, want the park's and the close's (%d)", suspended, parked+1)
	}
	if got := rig.machine.Claim(); got.State != supervise.StateQueued {
		t.Fatalf("the planner = %s, want it stopped by the close", got.State)
	}
	wantUsed(t, rig.st, rig.issue.Key, confirmed.ID, store.PodReleaseLeftPodClose)
}

// The controller's round over a drift that does not break the pod keeps a pod no path can read
// until a person confirms; the next round the controller asks for replaces it, the confirmation
// reads used by the update round, and the architect's workspace-taken notice says the replacement
// went on by that person's confirmation, naming the person and the reference, not a clean read.
func TestNoReaderConfirmationAllowsNonbreakingReplacement(t *testing.T) {
	t.Parallel()
	rig, out := controllersRoundOverRead(t, readsNoReader)
	wantNoReaderKept(t, out, podUpdatePod, store.PodReleaseUpdateRound)
	// The sweeps after the keep settle the round's end, and the implementer's turn after them lets
	// the next round's ask reach its session again, as in round_unread_disk_test.go; the person
	// confirms after that turn, so it is no turn after the confirmation. This rig's asks start no
	// turn of their own, which a live session's would.
	rig.noRoundOver("after the keep", claim.RoleImplementer, claim.RoleTester)
	rig.turn(claim.RoleImplementer, nil)
	confirmed := confirmRelease(t, rig.st, podUpdateIssue, podUpdatePod)

	rig.answerControllersRound(claim.RoleImplementer, claim.RoleTester)
	rig.awaitReplacement(1, "by the person's confirmation")
	rig.roundEnded(claim.RoleImplementer)
	wantUsed(t, rig.st, podUpdateIssue, confirmed.ID, store.PodReleaseUpdateRound)
	taken := rig.architectNotices(record.WorkspaceTakenNotice)
	if len(taken) != 1 {
		t.Fatalf("workspace-taken notices = %+v, want one", taken)
	}
	for _, want := range []string{"a person confirmed that the workspace can go", confirmedBy, confirmedSource} {
		if !strings.Contains(taken[0].Reason, want) {
			t.Fatalf("the workspace-taken notice reads %q, want it to say %q", taken[0].Reason, want)
		}
	}
}

// A confirmation is consent to the pod as the person saw it, so what comes after it ends its
// authority, and the next pass keeps the pod: a start of a role's process, another pod in the old
// pod's place, and a later read that finds work. In each the confirmation stays on record unused.
// A turn is not among them here: only a live claim's turn ends a decline (pods.IdleDecline.Stands),
// and a pod a live claim holds is no pod the release of a pod no claim owns decides.
func TestPodReleaseConfirmationCannotAuthorizeLaterWorkOrAnotherPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		after func(t *testing.T, rig *idleRig)
		// check holds what the pass after it left beside the kept pod and the unused confirmation.
		check func(t *testing.T, rig *idleRig, out readerOutcome)
	}{
		{name: "a_new_start", after: func(t *testing.T, rig *idleRig) {
			// A start row below the next release's own rows, above the one the confirmation was
			// taken at, as a start that ran between the two does.
			if _, err := rig.pool.Exec(context.Background(), `update claims set last_start_row = $2 where token = $1`,
				string(rig.token), rig.sequenceValue(t, "outbox")); err != nil {
				t.Fatalf("record a start of %s: %v", rig.token, err)
			}
		}},
		{name: "another_pod", after: func(t *testing.T, rig *idleRig) {
			rig.rt.ScriptIssuePod(rig.issue.Key, readerOtherPod)
			readsNoReader(rig.rt.Runtime, rig.issue.Key, readerOtherPod)
		}, check: func(t *testing.T, rig *idleRig, out readerOutcome) {
			if out.reason != pods.DeclineWorkspaceNoReader || out.pod != readerOtherPod || len(out.records.Observations) != 2 {
				t.Fatalf("the decline reads %q of pod %q and the records are %+v, want the new pod %s declined and recorded as a read of its own",
					out.reason, out.pod, out.records.Observations, readerOtherPod)
			}
		}},
		{name: "a_later_read_that_finds_work", after: func(t *testing.T, rig *idleRig) {
			readsUnpushed(rig.rt.Runtime, rig.issue.Key, readerPod)
		}, check: func(t *testing.T, rig *idleRig, out readerOutcome) {
			if out.reason != pods.DeclineUnpushedWork {
				t.Fatalf("the decline reads %q, want %s: a read that finds work keeps the pod whatever a person confirmed", out.reason, pods.DeclineUnpushedWork)
			}
			if _, err := rig.st.ConfirmPodRelease(context.Background(), "legion", store.PodReleaseRequest{Issue: rig.issue.Key, PodUID: readerPod,
				By: store.PauseActor{Kind: store.PauseByOperator}, Reason: "again"}); !errors.Is(err, store.ErrPodReleaseNotNoReader) {
				t.Fatalf("a confirmation over the read that found work = %v, want %v", err, store.ErrPodReleaseNotNoReader)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, out := unownedReleaseOverRead(t, readsNoReader)
			wantNoReaderKept(t, out, readerPod, store.PodReleaseIdleRelease)
			confirmed := confirmRelease(t, rig.st, rig.issue.Key, readerPod)
			tc.after(t, rig)
			rig.w.releaseUnownedPods(context.Background())
			rig.drain(t)
			if reads := launcherReads(rig); reads != 2 {
				t.Fatalf("the workspace was read %d times, want twice: the pass after the change reads the pod again", reads)
			}
			out = readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, suspendedPods(rig) > 0)
			if out.acted {
				t.Fatal("the release took the pod by a confirmation that no longer holds")
			}
			wantUnused(t, rig.st, rig.issue.Key, confirmed.ID)
			if tc.check != nil {
				tc.check(t, rig, out)
				return
			}
			if out.reason != pods.DeclineWorkspaceNoReader || out.pod != readerPod || len(out.records.Observations) != 1 {
				t.Fatalf("the decline reads %q of pod %q and the records are %+v, want the pod kept again with no second record",
					out.reason, out.pod, out.records.Observations)
			}
		})
	}
}

// A confirmation moves no project pause's fence: while the project is paused, no release of a pod
// no claim owns is marked, so the confirmed pod stays and the confirmation is unused; once the
// pause ends, the next pass releases the pod by it.
func TestNoReaderConfirmationPreservesThePausesFence(t *testing.T) {
	t.Parallel()
	rig, _ := unownedReleaseOverRead(t, readsNoReader)
	confirmed := confirmRelease(t, rig.st, rig.issue.Key, readerPod)
	pause := openLegionPause(t, rig.pool, time.Now().UTC())
	rig.w.releaseUnownedPods(context.Background())
	rig.drain(t)
	if suspended := suspendedPods(rig); suspended != 0 {
		t.Fatalf("Sandbox teardowns while the project is paused = %d, want none", suspended)
	}
	wantUnused(t, rig.st, rig.issue.Key, confirmed.ID)
	endLegionPause(t, rig.pool, pause, time.Now().UTC())
	rig.w.releaseUnownedPods(context.Background())
	rig.drain(t)
	if suspended := suspendedPods(rig); suspended != 1 {
		t.Fatalf("Sandbox teardowns once the pause ended = %d, want one", suspended)
	}
	wantUsed(t, rig.st, rig.issue.Key, confirmed.ID, store.PodReleaseIdleRelease)
}

// holdPodSwap has rig's runtime hold readerOtherPod in place of readerPod just before its next
// teardown or suspension asks the store, under the pod lock the act takes, as a relaunch that
// replaced the pod after the check leaves it.
func holdPodSwap(rig *idleRig) {
	rig.rt.mu.Lock()
	defer rig.rt.mu.Unlock()
	rig.rt.beforeAuthorize = func() { rig.rt.ScriptIssuePod(rig.issue.Key, readerOtherPod) }
}

// wantPodSwapSpared holds rig to an act that took nothing once the pod it read was replaced: no
// teardown or suspension past baseline carried out, the store asked and refused, and the runtime
// still holding the pod that arrived after the check.
func wantPodSwapSpared(t *testing.T, rig *idleRig, baseline int) {
	t.Helper()
	if suspended := suspendedPods(rig); suspended != baseline {
		t.Fatalf("Sandbox teardowns and suspensions = %d, want %d: the pod that arrived after the check was taken", suspended, baseline)
	}
	if refused := rig.rt.refusals(); refused == 0 {
		t.Fatal("the act's teardown never asked the store under the pod lock, so this case proves nothing")
	}
	if pod, read := rig.rt.IssuePod(rig.issue.Key); !read || pod != readerOtherPod {
		t.Fatalf("the runtime holds pod %q, want %s, the pod that arrived after the check, standing", pod, readerOtherPod)
	}
}

// Whatever let an act through — a clean read, made through the fallback reader of the pod and
// naming it, or a person's confirmation over a read that found no reader — the act takes the pod
// it read or nothing. Each row replaces the pod after the check and before the act's last word:
//
//   - the release of a pod no claim owns, whose teardown is bound to the pod the release was
//     marked over (record.IssueRelease.PodUID), cancels and takes nothing;
//   - the close of a left pod, whose suspension is bound to the pod the check read
//     (record.IssueSuspend.PodUID), takes nothing;
//   - the round over a drift that does not break the pod: a replacement by issue asks the runtime
//     for the round's pod alone (runtime.IssuePodReplacer), and a replacement through a process
//     the process's own pod, so the runtime replaces nothing of the pod in its place, and the last
//     word that would use the confirmation is never asked.
func TestAWorkspaceReleaseProofCannotDeleteAPodThatArrivedAfterTheCheck(t *testing.T) {
	t.Parallel()
	t.Run("unowned_release_after_a_clean_fallback_read", func(t *testing.T) {
		t.Parallel()
		rig, _ := noRoleRig(t, false)
		rig.rt.ScriptIssuePod(rig.issue.Key, readerPod)
		readsClean(rig.rt.Runtime, rig.issue.Key, readerPod)
		holdPodSwap(rig)
		rig.w.releaseUnownedPods(context.Background())
		rig.drain(t)
		wantPodSwapSpared(t, rig, 0)
		if rig.marked(t) {
			t.Fatal("the release's mark outlived its cancelled teardown")
		}
	})
	t.Run("unowned_release_by_a_confirmation", func(t *testing.T) {
		t.Parallel()
		rig, _ := unownedReleaseOverRead(t, readsNoReader)
		confirmRelease(t, rig.st, rig.issue.Key, readerPod)
		holdPodSwap(rig)
		rig.w.releaseUnownedPods(context.Background())
		rig.drain(t)
		wantPodSwapSpared(t, rig, 0)
	})
	t.Run("left_pod_close_after_a_clean_fallback_read", func(t *testing.T) {
		t.Parallel()
		rig := leftPodCloseRig(t)
		parked := suspendedPods(rig)
		readsClean(rig.rt.Runtime, rig.issue.Key, readerPod)
		holdPodSwap(rig)
		idlePasses(rig)
		rig.drain(t)
		wantPodSwapSpared(t, rig, parked)
	})
	t.Run("left_pod_close_by_a_confirmation", func(t *testing.T) {
		t.Parallel()
		rig, _ := leftPodCloseOverRead(t, readsNoReader)
		parked := suspendedPods(rig)
		confirmRelease(t, rig.st, rig.issue.Key, readerPod)
		holdPodSwap(rig)
		idlePasses(rig)
		rig.drain(t)
		wantPodSwapSpared(t, rig, parked)
	})
	t.Run("nonbreaking_replacement_after_a_clean_read", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, controllers(answeredThenSuspended(claim.RoleTester)),
			controllers(podlessMember(claim.RoleReviewer, supervise.StateQueued, false)))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		readsClean(rig.rt, podUpdateIssue, podUpdatePod)
		rig.rt.HoldReplaceIssuePod(func() { rig.rt.ScriptIssuePod(podUpdateIssue, readerOtherPod) })
		testwait.Eventually(t, "the replacement by issue to ask the runtime", func() bool {
			rig.tick()
			return len(rig.byIssueAsks()) > 0
		})
		if made := rig.rt.CallsOf("ReplaceIssuePod"); len(made) != 0 {
			t.Fatalf("the runtime replaced %+v, want nothing: the pod in the round pod's place arrived after the read", made)
		}
		if pod, read := rig.rt.IssuePod(podUpdateIssue); !read || pod != readerOtherPod {
			t.Fatalf("the issue's Sandbox holds pod %q, want %s standing", pod, readerOtherPod)
		}
	})
	t.Run("nonbreaking_replacement_by_a_confirmation", func(t *testing.T) {
		t.Parallel()
		rig, _ := controllersRoundOverRead(t, readsNoReader)
		rig.noRoundOver("after the keep", claim.RoleImplementer, claim.RoleTester)
		rig.turn(claim.RoleImplementer, nil)
		confirmed := confirmRelease(t, rig.st, podUpdateIssue, podUpdatePod)
		rig.rt.HoldReplacePod(func() { rig.rt.FindNoPodToReplace(true) })
		rig.answerControllersRound(claim.RoleImplementer, claim.RoleTester)
		testwait.Eventually(t, "the replacement through a process to ask the runtime", func() bool {
			if len(rig.rt.CallsOf("ReplacePodNoPod")) > 0 {
				return true
			}
			rig.tick()
			return len(rig.rt.CallsOf("ReplacePodNoPod")) > 0
		})
		if made := rig.replacements(); len(made) != 0 {
			t.Fatalf("the runtime replaced %+v, want nothing: the process's pod was no longer there", made)
		}
		wantUnused(t, rig.st, podUpdateIssue, confirmed.ID)
	})
}

// A round over live roles asks each role, and the ask starts a turn of the role's session before
// the round's read, so a confirmation a person gave before that round is no consent to it: the
// controller's round keeps a pod no path can read; a person confirms; the implementer's turn
// stands for the next round's ask reaching its session; that round keeps the pod, replaces
// nothing, leaves the confirmation unused, and writes no second record of the read, so no second
// pair of notices.
func TestALiveRoundKeepsAStaleConfirmation(t *testing.T) {
	t.Parallel()
	t.Run("a_round_over_live_roles_keeps_the_pod", func(t *testing.T) {
		t.Parallel()
		rig, out := controllersRoundOverRead(t, readsNoReader)
		wantNoReaderKept(t, out, podUpdatePod, store.PodReleaseUpdateRound)
		rig.noRoundOver("after the keep", claim.RoleImplementer, claim.RoleTester)
		stale := confirmRelease(t, rig.st, podUpdateIssue, podUpdatePod)
		rig.turn(claim.RoleImplementer, nil)
		rig.answerControllersRound(claim.RoleImplementer, claim.RoleTester)
		rig.roundEndsKept("over a confirmation a turn made stale", claim.RoleImplementer, claim.RoleTester)
		if got := rig.workspaceReads(); got != 2 {
			t.Fatalf("the rounds read the workspace %d times, want twice", got)
		}
		out = readerOutcomeOf(t, rig.pool, rig.st, podUpdateIssue, roundActed(rig))
		wantNoReaderKept(t, out, podUpdatePod, store.PodReleaseUpdateRound)
		if queued := noReaderRows(t, rig.pool, podUpdateIssue); queued != 2 {
			t.Fatalf("workspace-no-reader rows = %d, want the first pair alone", queued)
		}
		wantUnused(t, rig.st, podUpdateIssue, stale.ID)
	})
}
