package daemon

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
	confirmedBy     = "a-person"
	confirmedSource = "dispatch://LEGION-1/ask/7"
)

func confirmationRequest(issue, pod string) store.PodReleaseRequest {
	return store.PodReleaseRequest{Issue: issue, PodUID: pod, By: store.PauseActor{Kind: store.PauseByOperator},
		ConfirmedBy: confirmedBy, Source: confirmedSource, Reason: "The person read the pod and lets its workspace go.",
		OutOfWorkflow: record.OutOfWorkflow}
}

func confirmRelease(t *testing.T, st *store.Store, issue, pod string) store.PodReleaseConfirmation {
	t.Helper()
	result, err := st.ConfirmPodRelease(context.Background(), "legion", confirmationRequest(issue, pod))
	if err != nil {
		t.Fatalf("confirm the release of %s's pod %s: %v", issue, pod, err)
	}
	return result.Confirmation
}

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

func wantUsed(t *testing.T, st *store.Store, issue string, id int64, act store.PodReleaseAct) {
	t.Helper()
	got := confirmationNow(t, st, issue, id)
	if got.UsedAct != act || got.UsedAt.IsZero() || got.ConfirmedBy != confirmedBy || got.Source != confirmedSource || got.ConfirmedAt.IsZero() {
		t.Fatalf("the confirmation reads %+v, want it used by %s with its person %q, its reference and both moments", got, act, confirmedBy)
	}
}

func wantUnused(t *testing.T, st *store.Store, issue string, id int64) {
	t.Helper()
	if got := confirmationNow(t, st, issue, id); got.UsedAct != "" || !got.UsedAt.IsZero() {
		t.Fatalf("the confirmation reads %+v, want no act to have used it", got)
	}
}

func TestNoReaderConfirmationAllowsIdleRelease(t *testing.T) {
	t.Parallel()
	rig, out := idleReleaseOverRead(t, readsNoReader)
	wantNoReaderKept(t, out, readerPod, store.PodReleaseIdleRelease)
	confirmed := confirmRelease(t, rig.st, rig.issue.Key, readerPod)

	rig.w.releaseIdlePods(context.Background())
	rig.drain(t)
	if suspended := suspendedPods(rig); suspended != 1 {
		t.Fatalf("Sandbox teardowns = %d after the confirmation, want one", suspended)
	}
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"ReleaseIssue"}) {
		t.Fatalf("teardowns asked = %v, want the release's", asked)
	}
	if reads := roleReads(rig); reads != 2 {
		t.Fatalf("the workspace was read %d times, want twice: the release reads before it goes on, the confirmation notwithstanding", reads)
	}
	wantUsed(t, rig.st, rig.issue.Key, confirmed.ID, store.PodReleaseIdleRelease)
}

const idleRigConfirmedTeardown = "outbox: released the idle pod of an issue that no path could read, on a person's confirmation that its workspace could go; its roles resume in the same sessions at the next wake"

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
			var confirmation store.PodReleaseConfirmation
			if confirmed {
				readsNoReader(rig.rt.Runtime, rig.issue.Key, stoppedReleasePod)
				rig.w.releaseIdlePods(ctx)
				rig.drain(t)
				wantNoReaderKept(t, readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, rig.rtSuspended() != 0), stoppedReleasePod, store.PodReleaseIdleRelease)
				confirmation = confirmRelease(t, rig.st, rig.issue.Key, stoppedReleasePod)
			} else {
				readsClean(rig.rt.Runtime, rig.issue.Key, stoppedReleasePod)
			}
			rig.w.releaseIdlePods(ctx)
			rig.drain(t)
			if asked, suspended := rig.rt.teardownsAsked(), rig.rtSuspended(); !slices.Equal(asked, []string{"ReleaseIssue"}) || suspended != 1 {
				t.Fatalf("the runtime was asked for the teardowns %v and took %d pods, want P's one release", asked, suspended)
			}
			byConfirmation, clean := loggedMessages(t, logs.String(), idleRigConfirmedTeardown), loggedMessages(t, logs.String(), idleRigIdleTeardown)
			if !confirmed {
				if len(clean) != 1 || len(byConfirmation) != 0 {
					t.Fatalf("the release was logged %+v as clean and %+v as confirmed, want once as clean", clean, byConfirmation)
				}
				wantRead(t, "the release's line", clean[0], stoppedReleasePod, shimwire.ReadScopeOrdinary, "found no work")
				if confirmedRead, named := clean[0]["workspaceReadConfirmed"]; named {
					t.Errorf("the release's line names workspaceReadConfirmed %v, want no confirmation: the read was clean", confirmedRead)
				}
				return
			}
			wantUsed(t, rig.st, rig.issue.Key, confirmation.ID, store.PodReleaseIdleRelease)
			if len(byConfirmation) != 1 || len(clean) != 0 {
				t.Fatalf("the release was logged %+v as confirmed and %+v as clean, want once as confirmed", byConfirmation, clean)
			}
			line := byConfirmation[0]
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
			readsNoReader(rig.rt.Runtime, rig.issue.Key, stoppedReleasePod)
			rig.w.releaseIdlePods(ctx)
			rig.drain(t)
			if out := readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, rig.rtSuspended() != 0); out.acted || out.reason != pods.DeclineWorkspaceNoReader {
				t.Fatalf("the first unread release = %+v, want its pod kept for a person's confirmation", out)
			}
			var start, finish func()
			if deciding {
				start, finish = decidingStop(t, rig)
			}
			confirmed := confirmRelease(t, rig.st, rig.issue.Key, stoppedReleasePod)
			rig.w.releaseIdlePods(ctx)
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
				t.Fatalf("the runtime took %d pods and the release was committed %d times once the stop was owed, want neither: the stop covers P", suspended, commits)
			}
			if out := readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, false); out.reason != pods.DeclineWorkspaceNoReader || out.pod != stoppedReleasePod {
				t.Fatalf("the decline after the decision ended reads %q of pod %q, want %s of P", out.reason, out.pod, pods.DeclineWorkspaceNoReader)
			}
		})
	}
}

func TestNoReaderConfirmationOfAnAlreadyPauseStoppedReleaseStaysUnused(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"recorded", "owed"} {
		t.Run(stop, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, _, watch := stopReadRig(t)
			readsNoReader(rig.rt.Runtime, rig.issue.Key, stoppedReleasePod)
			rig.w.releaseIdlePods(ctx)
			rig.drain(t)
			if out := readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, rig.rtSuspended() != 0); out.acted || out.reason != pods.DeclineWorkspaceNoReader {
				t.Fatalf("the first unread release = %+v, want its pod kept for a person's confirmation", out)
			}
			rig.stopEveryClaim(t)
			at := time.Now().UTC().Add(-time.Hour)
			pause := openLegionPause(t, rig.pool, at)
			holdLegionPod(t, rig.st, pause, rig.issue.Key, at)
			endLegionPause(t, rig.pool, pause, at.Add(time.Minute))
			var stopPod func()
			if stop == "owed" {
				stopPod = owedStopDuringCheck(t, rig)
			} else {
				stopPod = func() { rig.stopRowIn(t, stoppedReleasePod) }
			}
			confirmed := confirmRelease(t, rig.st, rig.issue.Key, stoppedReleasePod)
			queued := rig.queuedBy(t, func() { rig.w.releaseUnownedPods(ctx) })
			if want := []string{"issue_bundle", "issue_release"}; !slices.Equal(queued, want) {
				t.Fatalf("queued rows = %v, want the unused pod's all-head check and its teardown", queued)
			}
			rig.wantEveryHeadMarked(t)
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
			if reads := rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 1 || !reads[0].AllHeads {
				t.Fatalf("the launcher's reads = %+v, want the confirmed attempt's one read of every head", reads)
			}
			if releases := rig.records(t).Releases; len(releases) != 0 {
				t.Fatalf("releases = %+v, want none for the pod the pause stopped a role in", releases)
			}
		})
	}
}

func TestNoReaderConfirmationDoesNotRetryAPauseStoppedRelease(t *testing.T) {
	t.Parallel()
	for _, pass := range []string{"idle", "unowned"} {
		for _, stop := range []string{"recorded", "owed"} {
			t.Run(pass+"/"+stop, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				rig, _, watch := stopReadRig(t)
				readsNoReader(rig.rt.Runtime, rig.issue.Key, stoppedReleasePod)
				release := rig.w.releaseIdlePods
				wantRows := []string{"issue_bundle", "supervise:release", "issue_release"}
				if pass == "unowned" {
					rig.stopEveryClaim(t)
					release = rig.w.releaseUnownedPods
					wantRows = []string{"issue_bundle", "issue_release"}
				}
				if stop == "owed" {
					owedStopDuringCheck(t, rig)()
				}
				if queued := rig.queuedBy(t, func() { release(ctx) }); !slices.Equal(queued, wantRows) {
					t.Fatalf("the first release queued %v, want %v", queued, wantRows)
				}
				if stop == "owed" {
					rig.wantEveryHeadMarked(t)
				}
				rig.drain(t)
				if out := readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, rig.rtSuspended() != 0); out.acted || out.reason != pods.DeclineWorkspaceNoReader {
					t.Fatalf("the unread release = %+v, want the pod kept for its unread workspace", out)
				}
				result, err := rig.st.ConfirmPodRelease(ctx, "legion", confirmationRequest(rig.issue.Key, stoppedReleasePod))
				if err != nil || !result.Recorded || result.PauseStopped {
					t.Fatalf("the confirmation before any recorded stop = %+v, %v; want it recorded without a warning, including an owed-only stop", result, err)
				}
				confirmed := result.Confirmation
				if stop == "recorded" {
					rig.stopRowIn(t, stoppedReleasePod)
					wantPauseStoppedWarning(t, rig.st, rig.issue.Key, stoppedReleasePod)
				}
				reads := len(rig.rt.CallsOf("PodWorkspaceWork")) + len(rig.rt.CallsOf("WorkspaceWork"))
				for range 3 {
					if queued := rig.queuedBy(t, func() { release(ctx) }); len(queued) != 0 {
						t.Errorf("a later %s pass queued %v, want no retry of the stop-covered unread pod", pass, queued)
					}
					rig.drain(t)
				}
				if got := len(rig.rt.CallsOf("PodWorkspaceWork")) + len(rig.rt.CallsOf("WorkspaceWork")); got != reads {
					t.Errorf("the passes after the confirmation read the pause-stopped disk %d more times, want none", got-reads)
				}
				if stop == "owed" {
					if reads := rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 1 || !reads[0].AllHeads {
						t.Errorf("the launcher's reads after confirmation and three more passes = %+v, want only the first all-head read", reads)
					}
					if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) != 0 {
						t.Errorf("role workspace reads = %+v, want none of the pause-stopped disk", reads)
					}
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
}

func TestNoReaderConfirmationStillClosesAPauseStoppedLeftPod(t *testing.T) {
	t.Parallel()
	rig, out := leftPodCloseOverRead(t, readsNoReader)
	if out.acted || out.reason != pods.DeclineWorkspaceNoReader {
		t.Fatalf("the first unread close = %+v, want the pod kept for a person's confirmation", out)
	}
	parked := suspendedPods(rig)
	rig.stopRowIn(t, readerPod)
	noRule := confirmationRequest(rig.issue.Key, readerPod)
	noRule.OutOfWorkflow = nil
	control, err := rig.st.ConfirmPodRelease(context.Background(), "legion", noRule)
	if err != nil || !control.Recorded || !control.PauseStopped {
		t.Fatalf("control: the confirmation that names no rule = %+v, %v; want it recorded with a pause-stop warning: it reads the child as in the workflow",
			control, err)
	}
	result, err := rig.st.ConfirmPodRelease(context.Background(), "legion", confirmationRequest(rig.issue.Key, readerPod))
	if err != nil || result.Recorded || result.PauseStopped || result.Confirmation != control.Confirmation {
		t.Fatalf("the confirmation with the workflow rule = %+v, %v; want the original record without a warning", result, err)
	}
	confirmed := result.Confirmation
	idlePasses(rig)
	rig.drain(t)
	if suspended := suspendedPods(rig); suspended != parked+1 {
		t.Fatalf("Sandbox suspensions = %d, want the park's and the stop-covered left pod's confirmed close (%d)", suspended, parked+1)
	}
	if c := rig.machine.Claim(); c.State != supervise.StateSuspended {
		t.Errorf("the planner = %s, want it stopped by the confirmed close", c.State)
	}
	wantUsed(t, rig.st, rig.issue.Key, confirmed.ID, store.PodReleaseLeftPodClose)
}

func TestAPauseStopAfterAConfirmedAllHeadsCheckCancelsTheRelease(t *testing.T) {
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
			readsNoReader(rig.rt.Runtime, rig.issue.Key, stoppedReleasePod)
			rig.w.releaseIdlePods(ctx)
			rig.drain(t)
			if out := readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, rig.rtSuspended() != 0); out.acted || out.reason != pods.DeclineWorkspaceNoReader {
				t.Fatalf("the first unread release = %+v, want its pod kept for a person's confirmation", out)
			}
			rig.stopEveryClaim(t)
			at := time.Now().UTC().Add(-time.Hour)
			pause := openLegionPause(t, rig.pool, at)
			holdLegionPod(t, rig.st, pause, rig.issue.Key, at)
			endLegionPause(t, rig.pool, pause, at.Add(time.Minute))
			var afterCheck func()
			if tc.stop == "owed" {
				afterCheck = owedStopDuringCheck(t, rig)
			}
			confirmed := confirmRelease(t, rig.st, rig.issue.Key, stoppedReleasePod)
			queued := rig.queuedBy(t, func() { rig.w.releaseUnownedPods(ctx) })
			if want := []string{"issue_bundle", "issue_release"}; !slices.Equal(queued, want) {
				t.Fatalf("queued rows = %v, want the unused pod's all-head check and its teardown", queued)
			}
			rig.wantEveryHeadMarked(t)
			holdTeardownBack(t, rig)
			rig.drain(t)

			wantUsed(t, rig.st, rig.issue.Key, confirmed.ID, store.PodReleaseIdleRelease)
			var teardown record.IssueRelease
			rig.queuedPayload(t, record.OutboxKindIssueRelease, &teardown)
			if teardown.PodUID != stoppedReleasePod || teardown.ReadScope != shimwire.ReadScopeAllHeads || !teardown.ReadConfirmed {
				t.Fatalf("the teardown reloaded after its check = %+v, want P's confirmed all-head read, not a clean-read proof", teardown)
			}
			if reads := rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 1 || !reads[0].AllHeads {
				t.Fatalf("the launcher's reads = %+v, want the confirmed check's one read of every head", reads)
			}
			if asked := rig.rt.teardownsAsked(); len(asked) != 0 {
				t.Fatalf("the runtime was asked for %v before the held-back teardown, want the confirmation used by the check alone", asked)
			}
			landed := false
			if tc.stop == "recorded" {
				watch.before = func() {
					if views := rig.runner.stopViewsOf(rig.issue.Key); views.deciding.token != "" || views.owed.Covers(stoppedReleasePod) {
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
					lines[0]["pod"] != stoppedReleasePod || lines[0]["workspaceReadScope"] != shimwire.ReadScopeAllHeads || lines[0]["hold"] != hold {
					t.Errorf("the teardown's pause-stop lines = %+v, want one cancel of P after its confirmed all-head check", lines)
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
	if got := rig.machine.Claim(); got.State != supervise.StateSuspended {
		t.Fatalf("the planner = %s, want it stopped by the close", got.State)
	}
	wantUsed(t, rig.st, rig.issue.Key, confirmed.ID, store.PodReleaseLeftPodClose)
}

func TestNoReaderConfirmationAllowsNonbreakingReplacement(t *testing.T) {
	t.Parallel()
	rig, out := controllersRoundOverRead(t, readsNoReader)
	wantNoReaderKept(t, out, podUpdatePod, store.PodReleaseUpdateRound)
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

func TestPodReleaseConfirmationCannotAuthorizeLaterWorkOrAnotherPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		after func(t *testing.T, rig *idleRig)
		check func(t *testing.T, rig *idleRig, out readerOutcome)
	}{
		{name: "a_new_turn", after: turnSinceTheDecline},
		{name: "a_new_start", after: func(t *testing.T, rig *idleRig) {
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
			rig, out := idleReleaseOverRead(t, readsNoReader)
			wantNoReaderKept(t, out, readerPod, store.PodReleaseIdleRelease)
			confirmed := confirmRelease(t, rig.st, rig.issue.Key, readerPod)
			tc.after(t, rig)
			rig.w.releaseIdlePods(context.Background())
			rig.drain(t)
			if reads := roleReads(rig); reads != 2 {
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

func TestNoReaderConfirmationPreservesPauseAndAllHeadsFences(t *testing.T) {
	t.Parallel()
	t.Run("a_pause_holds_a_confirmed_release", func(t *testing.T) {
		t.Parallel()
		rig, _ := idleReleaseOverRead(t, readsNoReader)
		confirmed := confirmRelease(t, rig.st, rig.issue.Key, readerPod)
		pause := openLegionPause(t, rig.pool, time.Now().UTC())
		rig.w.releaseIdlePods(context.Background())
		rig.drain(t)
		if suspended := suspendedPods(rig); suspended != 0 {
			t.Fatalf("Sandbox teardowns while the project is paused = %d, want none", suspended)
		}
		wantUnused(t, rig.st, rig.issue.Key, confirmed.ID)
		endLegionPause(t, rig.pool, pause, time.Now().UTC())
		rig.w.releaseIdlePods(context.Background())
		rig.drain(t)
		if suspended := suspendedPods(rig); suspended != 1 {
			t.Fatalf("Sandbox teardowns once the pause ended = %d, want one", suspended)
		}
		wantUsed(t, rig.st, rig.issue.Key, confirmed.ID, store.PodReleaseIdleRelease)
	})

	t.Run("an_unused_disk_needs_an_all_heads_read", func(t *testing.T) {
		t.Parallel()
		clock := roundClock{now: podUpdateStart, holds: podHolds{{UnusedSince: podUpdateStart.Add(-time.Minute)}}}
		noReader := noReaderRead(podUpdateIssue, podUpdatePod)
		confirmation := &heldConfirmation{ID: 1, ConfirmedBy: confirmedBy, Source: confirmedSource, ConfirmedAt: podUpdateStart}
		for _, tc := range []struct {
			name    string
			read    workspaceRead
			refused bool
		}{
			{name: "an_ordinary_read_with_a_confirmation", read: workspaceRead{err: noReader, confirmed: confirmation}, refused: true},
			{name: "an_all_heads_read_with_no_confirmation", read: workspaceRead{allHeads: true, err: noReader}, refused: true},
			{name: "an_all_heads_ordinary_failed_read_with_a_confirmation", read: workspaceRead{allHeads: true,
				err: errors.New("the launcher answered nothing"), confirmed: confirmation}, refused: true},
			{name: "an_all_heads_read_that_found_no_reader_with_a_confirmation", read: workspaceRead{allHeads: true, err: noReader, confirmed: confirmation}},
			{name: "control:_an_all_heads_clean_read", read: workspaceRead{allHeads: true}},
		} {
			err := unusedDiskRefusal(podUpdateIssue, clock, tc.read)
			if refused := errors.Is(err, errReplacementNotDue); refused != tc.refused {
				t.Errorf("%s: the last word answered %v, want it refused %t", tc.name, err, tc.refused)
			}
		}
	})

	t.Run("a_confirmed_all_heads_round_replaces_the_held_pod", func(t *testing.T) {
		t.Parallel()
		rig := heldWaitingLaunchRig(t, readsNoReader)
		reads := func() int { return len(rig.rt.CallsOf("PodWorkspaceWork")) }
		rig.tick()
		rig.awaitSwept(claim.RoleImplementer, "the round to read the held pod's disk and keep it",
			func(c supervise.Claim) bool { return reads() == 1 && c.UpdateRound == "" })
		out := readerOutcomeOf(t, rig.pool, rig.st, podUpdateIssue, roundActed(rig))
		wantNoReaderKept(t, out, podUpdatePod, store.PodReleaseUpdateRound)
		for _, notice := range rig.notices() {
			if notice.Kind == record.UpdateStalledNotice {
				t.Fatalf("the sweep queued %+v, want no update-stalled notice: the no-reader notice takes its place", notice)
			}
		}
		if notices := rig.architectNotices(record.WorkspaceNoReaderNotice); len(notices) != 1 {
			t.Fatalf("the sweep queued %+v to the architect, want one no-reader notice", notices)
		}
		rig.tick()
		rig.tick()
		if got := reads(); got != 1 {
			t.Fatalf("the held pod's disk was read %d times after two more sweeps, want once: no timer reads it again", got)
		}
		confirmed := confirmRelease(t, rig.st, podUpdateIssue, podUpdatePod)
		rig.awaitReplacement(1, "by the person's confirmation of the held pod")
		if calls := rig.rt.CallsOf("PodWorkspaceWork"); len(calls) != 2 || !calls[1].AllHeads {
			t.Fatalf("the held pod's disk was read %+v, want a second read of every head before the replacement", calls)
		}
		wantUsed(t, rig.st, podUpdateIssue, confirmed.ID, store.PodReleaseUpdateRound)
		if end := podHoldEnd(t, rig.pool, podUpdateIssue); end != string(store.PausePodHoldDeleted) {
			t.Fatalf("the pause's hold of the replaced pod ended %q, want %q", end, store.PausePodHoldDeleted)
		}
	})
}

func holdPodSwap(rig *idleRig) {
	rig.rt.mu.Lock()
	defer rig.rt.mu.Unlock()
	rig.rt.beforeAuthorize = func() { rig.rt.ScriptIssuePod(rig.issue.Key, readerOtherPod) }
}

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

func TestAWorkspaceReleaseProofCannotDeleteAPodThatArrivedAfterTheCheck(t *testing.T) {
	t.Parallel()
	t.Run("idle_release_after_a_clean_fallback_read", func(t *testing.T) {
		t.Parallel()
		rig := newIdleRig(t)
		rig.rt.ScriptIssuePod(rig.issue.Key, readerPod)
		readsClean(rig.rt.Runtime, rig.issue.Key, readerPod)
		holdPodSwap(rig)
		rig.w.releaseIdlePods(context.Background())
		rig.drain(t)
		wantPodSwapSpared(t, rig, 0)
		if rig.marked(t) {
			t.Fatal("the release's mark outlived its cancelled teardown")
		}
	})
	t.Run("idle_release_by_a_confirmation", func(t *testing.T) {
		t.Parallel()
		rig, _ := idleReleaseOverRead(t, readsNoReader)
		confirmRelease(t, rig.st, rig.issue.Key, readerPod)
		holdPodSwap(rig)
		rig.w.releaseIdlePods(context.Background())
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
			controllers(podlessMember(claim.RoleReviewer, supervise.StateSuspended, supervise.SuspendedByReleased, false)))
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

func TestALiveRoundKeepsAStaleConfirmationAndTheIdleReleaseTakesAFreshOne(t *testing.T) {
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
		if queued := noReaderRows(t, rig.pool, podUpdateIssue); queued != 1 {
			t.Fatalf("workspace-no-reader rows = %d, want the first notice alone", queued)
		}
		wantUnused(t, rig.st, podUpdateIssue, stale.ID)
	})
	t.Run("the_idle_release_takes_the_pod_by_a_fresh_confirmation", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		rig := newIdleRig(t)
		rig.rt.ScriptIssuePod(rig.issue.Key, readerPod)
		readsNoReader(rig.rt.Runtime, rig.issue.Key, readerPod)
		kept, err := noReaderDecline(rig.issue.Key, claim.RoleImplementer, store.PodReleaseUpdateRound, time.Now().UTC().Add(-time.Hour),
			noReaderRead(rig.issue.Key, readerPod), store.DeclinedWork{}, false,
			roundNoReaderFacts(supervise.PodRound(readerPod), requestedPodUpdateReasons, workspaceRead{}, nil)...)
		if err != nil {
			t.Fatal(err)
		}
		if told, err := rig.st.DeclinePodReplacement(ctx, "legion", rig.issue.Key, kept); err != nil || !told {
			t.Fatalf("record the round's keep = %t, %v; want it recorded with its pair of notices", told, err)
		}
		rig.drain(t)
		stale := confirmRelease(t, rig.st, rig.issue.Key, readerPod)
		turnSinceTheDecline(t, rig)
		rig.w.releaseIdlePods(ctx)
		rig.drain(t)
		out := readerOutcomeOf(t, rig.pool, rig.st, rig.issue.Key, suspendedPods(rig) > 0)
		if out.acted || out.reason != pods.DeclineWorkspaceNoReader || len(out.records.Observations) != 1 ||
			out.records.Observations[0].Operation != store.PodReleaseUpdateRound {
			t.Fatalf("the release deleted the pod %t, the decline reads %q and the records are %+v; want the pod kept with the round's one record",
				out.acted, out.reason, out.records.Observations)
		}
		if reads := roleReads(rig); reads != 1 {
			t.Fatalf("the workspace was read %d times, want once by the release's check; holds %+v, rows %v", reads, rig.records(t).Holds, rig.rows(t))
		}
		wantUnused(t, rig.st, rig.issue.Key, stale.ID)

		fresh := confirmRelease(t, rig.st, rig.issue.Key, readerPod)
		rig.w.releaseIdlePods(ctx)
		rig.drain(t)
		if suspended := suspendedPods(rig); suspended != 1 {
			t.Fatalf("Sandbox teardowns = %d after the fresh confirmation, want one", suspended)
		}
		wantUsed(t, rig.st, rig.issue.Key, fresh.ID, store.PodReleaseIdleRelease)
		wantUnused(t, rig.st, rig.issue.Key, stale.ID)
	})
}
