package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Two acts that one confirmation lets through record their uses in the order they commit. That can
// be the reverse of the order they decided in: each act decides in a transaction of its own, and
// the act that decided later can commit first. The record names the newest decision in both orders
// (PodReleaseConfirmation.UsedAt, UsedAct). In decision order, the idle release's use and then the
// left pod close's use leave the close's. In the reverse order, the update round's use commits
// first, and the idle release's use, which decided before it, commits after it. The record keeps
// the round's use. The idle release's use still answers that the confirmation let its act through,
// because the confirmation holds. A record that names the older decision fails the step, and so
// does a use of a holding confirmation that answers false.
func TestAConfirmationsUseRecordsItsNewestDecisionInEitherSaveOrder(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	at := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at, PodReleaseIdleRelease)); err != nil {
		t.Fatalf("the read of pod-a that no path can read: %v", err)
	}
	result, err := st.ConfirmPodRelease(ctx, "legion", PodReleaseRequest{Issue: rootIssue, PodUID: "pod-a",
		By: PauseActor{Kind: PauseByOperator}, Reason: "The person read the reader evidence and lets the workspace go."})
	confirmed, recorded := result.Confirmation, result.Recorded
	if err != nil || !recorded {
		t.Fatalf("the confirmation of pod-a recorded %t, %v; want it recorded", recorded, err)
	}
	use := func(act PodReleaseAct, decided time.Time) {
		t.Helper()
		if used, err := st.UsePodReleaseConfirmation(ctx, "legion", rootIssue, "pod-a", confirmed.ID, act, decided); err != nil || !used {
			t.Fatalf("the use of confirmation %d by the %s that decided at %s = %t, %v; want it to let the act through: the confirmation holds",
				confirmed.ID, act, decided, used, err)
		}
	}
	wantUse := func(when string, act PodReleaseAct, decided time.Time) {
		t.Helper()
		got := releaseRecordsOf(t, st).Confirmations
		if len(got) != 1 || got[0].ID != confirmed.ID || got[0].UsedAct != act || !got[0].UsedAt.Equal(decided) {
			t.Fatalf("%s: the confirmations = %+v; want confirmation %d used by the %s at %s, the newest decision",
				when, got, confirmed.ID, act, decided)
		}
	}

	use(PodReleaseIdleRelease, at.Add(time.Minute))
	use(PodReleaseLeftPodClose, at.Add(2*time.Minute))
	wantUse("in decision order", PodReleaseLeftPodClose, at.Add(2*time.Minute))

	use(PodReleaseUpdateRound, at.Add(4*time.Minute))
	use(PodReleaseIdleRelease, at.Add(3*time.Minute))
	wantUse("after a use that decided before the use on record and committed after it", PodReleaseUpdateRound, at.Add(4*time.Minute))

	acts := []PodReleaseAct{PodReleaseIdleRelease, PodReleaseLeftPodClose, PodReleaseUpdateRound}
	next := 5 * time.Minute
	for _, earlier := range acts {
		for _, later := range acts {
			for _, reverse := range []bool{false, true} {
				earlierAt, laterAt := at.Add(next), at.Add(next+time.Minute)
				next += 2 * time.Minute
				if reverse {
					use(later, laterAt)
					use(earlier, earlierAt)
				} else {
					use(earlier, earlierAt)
					use(later, laterAt)
				}
				wantUse("after both uses", later, laterAt)
			}
		}
	}
}

// A read of a pod that found no reader can commit after a newer read of the same pod, as two acts
// that read one pod at once can. The decline on record then keeps the newer read's check
// (checked_at, pods.IdleDecline.CheckedAt), so a turn that started before the newer read does not
// end the decline or its hold of the work:
//
//   - after_a_newer_read_that_found_work: a turn starts at +1m, a read at +2m finds commit C, and a
//     read that began at 0 and found no reader commits after it. The decline keeps C, keeps the
//     check of +2m, and holds the pod for C, since the turn came before the read that found C. A
//     confirmation is refused;
//   - after_a_newer_no_reader_read: reads that found no reader begin at 0, at +1h and at +30m, and
//     commit in that order. The decline keeps its first moment and the check of +1h, so a turn at
//     +45m is no turn after the last check.
//     An earlier read saved after the first read leaves its original moment, act and evidence.
//     The decline keeps the first read's moment and check until a newer read is saved.
//
// A check that moves back to the older read's moment fails its case.
func TestAnOlderNoReaderReadSavedLastKeepsTheNewerReadsCheckAndWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("after_a_newer_read_that_found_work", func(t *testing.T) {
		st := migratedStore(t)
		openRunningTree(t, st)
		implementer := claim.Token("legion-legion-legion-208-implementer")
		if _, err := st.PutClaim(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: rootIssue, Issue: rootIssue,
			Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateFailed}); err != nil {
			t.Fatal(err)
		}
		at := time.Now().UTC().Truncate(time.Microsecond)
		const commitC = "3f2a9c41d0b7e6a85c1f4d2e9b0a7c6d5e4f3a2b"
		if _, err := st.Pool().Exec(ctx, `update claims set last_turn_start = $2 where token = $1`, string(implementer), at.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		found := at.Add(2 * time.Minute)
		if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, IdleReleaseDecline{At: found, Role: claim.RoleImplementer,
			Reason: pods.DeclineUnpushedWork, Head: commitC, Commits: 1, Changed: true, PodUID: "pod-a"}); err != nil {
			t.Fatalf("the read that found C: %v", err)
		}
		if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at, PodReleaseIdleRelease)); err != nil {
			t.Fatalf("the older read that found no reader: %v", err)
		}
		if reason, head, commits := declineRow(t, st); reason != pods.DeclineWorkspaceNoReader || head != commitC || commits != 1 {
			t.Fatalf("the decline = %s, head %q, %d commits; want %s keeping C and one commit", reason, head, commits, pods.DeclineWorkspaceNoReader)
		}
		if work, err := st.DeclinedWorkOf(ctx, "legion", rootIssue, "pod-a"); err != nil || work != (DeclinedWork{Head: commitC, Commits: 1, Changed: true}) {
			t.Fatalf("the stored work = %+v, %v; want C, one commit and a working-copy change", work, err)
		}
		v := idleViewOf(t, st, rootIssue)
		v.PodUID = "pod-a"
		if !v.Declined.CheckedAt.Equal(found) || !v.Declined.Work || !v.Declined.HoldsUnpushedWork(v) {
			t.Fatalf("the idle view's decline = %+v; want it checked at %s, the read that found C, and holding the pod for C: the turn at %s came before that read",
				v.Declined, found, at.Add(time.Minute))
		}
		if confirmed, err := st.ConfirmPodRelease(ctx, "legion", PodReleaseRequest{Issue: rootIssue, PodUID: "pod-a",
			By: PauseActor{Kind: PauseByOperator}, Reason: "The person read the reader evidence and lets the workspace go."}); !errors.Is(err, ErrPodReleaseNotNoReader) {
			t.Fatalf("the confirmation of pod-a = %+v, %v; want it refused with %v while the decline keeps C", confirmed, err, ErrPodReleaseNotNoReader)
		}
	})

	t.Run("after_a_newer_no_reader_read", func(t *testing.T) {
		st := migratedStore(t)
		openRunningTree(t, st)
		at := time.Now().UTC().Truncate(time.Microsecond)
		first := noReaderDecline(t, "pod-a", at, PodReleaseLeftPodClose)
		if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, first); err != nil || !told {
			t.Fatalf("the first read of pod-a = %t, %v; want its notices queued", told, err)
		}
		earlier := noReaderDecline(t, "pod-a", at.Add(-30*time.Minute), PodReleaseUpdateRound)
		earlier.NoReader.Evidence = []string{"implementer: a read that began before the first read"}
		if _, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, earlier); err != nil {
			t.Fatalf("save the read that began before the first read: %v", err)
		}
		if declined := idleViewOf(t, st, rootIssue).Declined; !declined.At.Equal(at) || !declined.CheckedAt.Equal(at) {
			t.Fatalf("the decline = %+v; want the first saved read's moment and check at %s", declined, at)
		}
		observations := releaseRecordsOf(t, st).Observations
		if len(observations) != 1 {
			t.Fatalf("the observations = %+v; want the first read of pod-a", observations)
		}
		observed := observations[0]
		if !observed.ObservedAt.Equal(at) || observed.Operation != first.NoReader.Operation || !reflect.DeepEqual(observed.Evidence, first.NoReader.Evidence) {
			t.Fatalf("the observation of pod-a = %+v; want the first read's moment %s, act %s and evidence %q",
				observed, at, first.NoReader.Operation, first.NoReader.Evidence)
		}
		for _, read := range []struct {
			began time.Time
			act   PodReleaseAct
		}{{at.Add(time.Hour), PodReleaseUpdateRound}, {at.Add(30 * time.Minute), PodReleaseIdleRelease}} {
			if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", read.began, read.act)); err != nil {
				t.Fatalf("the read of pod-a that began at %s: %v", read.began, err)
			}
		}
		declined := idleViewOf(t, st, rootIssue).Declined
		if !declined.At.Equal(at) || !declined.CheckedAt.Equal(at.Add(time.Hour)) || declined.TurnedSince(at.Add(45*time.Minute)) {
			t.Fatalf("the decline = %+v; want its first moment %s and its last check %s, the newest read, so a turn at %s is before it",
				declined, at, at.Add(time.Hour), at.Add(45*time.Minute))
		}
	})
}

// Requests from the controller and operator can reach one fence in either order.
// The first saved request keeps every field, including a use saved before the repeat.
func TestTheFirstPodReleaseConfirmationSurvivesEitherRequestSaveOrder(t *testing.T) {
	t.Parallel()
	for _, controllerFirst := range []bool{false, true} {
		name := "operator_first"
		if controllerFirst {
			name = "controller_first"
		}
		t.Run(name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			at := time.Now().UTC().Truncate(time.Microsecond)
			if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at, PodReleaseLeftPodClose)); err != nil {
				t.Fatal(err)
			}
			operator := PodReleaseRequest{Issue: rootIssue, PodUID: "pod-a", By: PauseActor{Kind: PauseByOperator},
				ConfirmedBy: "operator-person", Source: "operator-reference", Reason: "The operator records consent to delete the workspace."}
			controller := PodReleaseRequest{Issue: rootIssue, PodUID: "pod-a", By: PauseActor{Kind: PauseByController, Session: "ses_controller"},
				ConfirmedBy: "controller-person", Source: "controller-reference", Reason: "The controller records consent to delete the workspace."}
			firstRequest, repeat := operator, controller
			if controllerFirst {
				firstRequest, repeat = controller, operator
			}
			firstResult, err := st.ConfirmPodRelease(ctx, "legion", firstRequest)
			first, recorded := firstResult.Confirmation, firstResult.Recorded
			if err != nil || !recorded {
				t.Fatalf("the first confirmation = %+v, recorded %t, %v", first, recorded, err)
			}
			if used, err := st.UsePodReleaseConfirmation(ctx, "legion", rootIssue, "pod-a", first.ID, PodReleaseLeftPodClose, at.Add(time.Minute)); err != nil || !used {
				t.Fatalf("use the first confirmation = %t, %v", used, err)
			}
			first = releaseRecordsOf(t, st).Confirmations[0]
			if !first.UsedAt.Equal(at.Add(time.Minute)) || first.UsedAct != PodReleaseLeftPodClose {
				t.Fatalf("the first confirmation = %+v; want its saved use before the repeat", first)
			}
			againResult, err := st.ConfirmPodRelease(ctx, "legion", repeat)
			again, recorded := againResult.Confirmation, againResult.Recorded
			if err != nil || recorded || !reflect.DeepEqual(again, first) {
				t.Fatalf("the repeat = %+v, recorded %t, %v; want the first record unchanged: %+v", again, recorded, err, first)
			}
			if got := releaseRecordsOf(t, st).Confirmations; len(got) != 1 || !reflect.DeepEqual(got[0], first) {
				t.Fatalf("the saved confirmations = %+v; want only the first record: %+v", got, first)
			}
		})
	}
}

// Every decline writer can save a read that began before a no-reader check already on record.
// Its reason still describes that writer's result, but checked_at keeps the newest check.
// An unread read, a read of different work and a read of the same work exercise each write.
func TestAReadSavedAfterANewerNoReaderCheckCannotMoveThatCheckBack(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{pods.DeclineWorkspaceUnread, pods.DeclineUnpushedWork, "same_work"} {
		t.Run(reason, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			at := time.Now().UTC().Truncate(time.Microsecond)
			older := IdleReleaseDecline{At: at, Role: claim.RoleArchitect, PodUID: "pod-a", Reason: reason}
			if reason != pods.DeclineWorkspaceUnread {
				older.Reason, older.Head, older.Commits, older.Changed = pods.DeclineUnpushedWork, "commit-c", 1, true
			}
			if reason == "same_work" {
				seed := older
				seed.At = at.Add(-2 * time.Minute)
				if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, seed); err != nil {
					t.Fatal(err)
				}
			}
			for _, began := range []time.Time{at.Add(-time.Minute), at.Add(time.Minute)} {
				if _, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", began, PodReleaseUpdateRound)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, older); err != nil {
				t.Fatalf("save the older read: %v", err)
			}
			got := idleViewOf(t, st, rootIssue).Declined
			if !got.CheckedAt.Equal(at.Add(time.Minute)) || got.Reason != older.Reason || got.Work != (older.Commits > 0 || older.Changed) {
				t.Fatalf("the decline = %+v; want reason %s, work %t and the newer check at %s", got, older.Reason, older.Commits > 0 || older.Changed, at.Add(time.Minute))
			}
		})
	}
}
