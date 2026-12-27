package admit

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const closeObservationSequence int64 = 2

func TestCancelledDoneKeepsLegacyDeliveryBlockerThroughIntake(t *testing.T) {
	t.Parallel()
	const dependent = "LEGION-9"
	for _, tc := range []struct {
		name      string
		cancelled bool
	}{
		{name: "ordinary_live"},
		{name: "cancelled_live", cancelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := seedOwnerTree(t, nil)
			rig.mirrored = true
			seedWaiting(t, rig.pool, dependent, "Z")
			seedMirror(t, rig.pool, dependent, "todo", ownerChild)
			seedMirror(t, rig.pool, ownerChild, "in_progress")
			if slices.ContainsFunc(slots(t, rig.pool), func(slot record.Slot) bool { return slot.Issue == dependent }) {
				t.Fatalf("the dependent %s already has a slot before the blocker closes", dependent)
			}
			wantSequence := int64(0)
			if tc.cancelled {
				wantSequence = closeObservationSequence
			}
			rig.applyEvent("child-close-pair", decodeCancellationObservation(t, ownerChild, ownerRoot, tc.cancelled))
			var status string
			var mirroredSequence, cancelledSequence int64
			if err := rig.pool.QueryRow(t.Context(), `select status, status_seq, cancelled_close_seq
				from dispatch_issues where key = $1`, ownerChild).Scan(&status, &mirroredSequence, &cancelledSequence); err != nil {
				t.Fatalf("read the exact blocker row: %v", err)
			}
			if status != "done" || mirroredSequence != closeObservationSequence || cancelledSequence != wantSequence {
				t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL mirror-cancellation-sequence mirror read status=%s sequence=%d cancelled-sequence=%d, want done at %d with cancellation sequence %d",
					status, mirroredSequence, cancelledSequence, closeObservationSequence, wantSequence)
			}
			current, line := slots(t, rig.pool), waitingLine(t, rig.pool, testProject, nil)
			t.Logf("CAPACITY_NOTICE_SUBJECT claim=intake-dependent-slot case=%s size=%d waiting=%d", tc.name, len(current), len(line))
			if len(current) == 0 {
				t.Fatalf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=intake-dependent-slot case=%s: the seeded tree holds no slot", tc.name)
			}
			slotted := slices.ContainsFunc(current, func(slot record.Slot) bool { return slot.Issue == dependent })
			waiting := slices.Contains(line, dependent)
			if slotted == tc.cancelled || waiting != tc.cancelled {
				t.Errorf("CAPACITY_NOTICE_PRODUCT_FAIL legacy-blocker-delivery %s after close of %s: slotted=%t waiting=%t, want slotted=%t waiting=%t", dependent, ownerChild, slotted, waiting, !tc.cancelled, tc.cancelled)
			}
		})
	}
}

func TestCancellingAnUnrecordedLastChildWakesItsVerifyingParentThroughIntakeAndListing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		wakes    bool
		listed   bool
		recorded bool
	}{
		{name: "cancelled_unrecorded_live", wakes: true},
		{name: "cancelled_unrecorded_listing", wakes: true, listed: true},
		{name: "ordinary_recorded_echo_live", recorded: true},
		{name: "ordinary_recorded_echo_listing", recorded: true, listed: true},
		{name: "ordinary_unrecorded_live"},
		{name: "ordinary_unrecorded_listing", listed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := quiet(t, 2)
			putIssue(t, pool, *ownedMember(ownerRoot, "", "A", phase.Verifying, "testing"))
			if tc.recorded {
				putIssue(t, pool, *ownedMember(ownerChild, ownerRoot, "B", phase.Done, "done"))
			}
			var childPresent bool
			if err := pool.QueryRow(t.Context(), `select exists(select from issues where key = $1)`, ownerChild).Scan(&childPresent); err != nil || childPresent != tc.recorded {
				t.Fatalf("fixture child present=%t, want %t: %v", childPresent, tc.recorded, err)
			}
			var prior int
			if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = $2`, ownerRoot, string(record.OutboxKindCloseRead)).Scan(&prior); err != nil || prior != 0 {
				t.Fatalf("fixture parent already had %d close reads: %v", prior, err)
			}
			if tc.listed {
				var closeSeq int64
				if tc.wakes {
					closeSeq = closeObservationSequence
				}
				refused := reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{{
					Key: ownerChild, ResolvedRepo: "acme/widgets", Status: "done", Parent: new(ownerRoot), Rank: "B",
					LastSeq: closeObservationSequence, CancelledCloseSeq: closeSeq,
				}}, 10, 10, true)
				if len(refused) != 0 {
					t.Fatalf("CAPACITY_NOTICE_INCOMPLETE listing refused the child control: %v", refused)
				}
			} else {
				applyMirrored(t, pool, admission, "last-child-close", decodeCancellationObservation(t, ownerChild, ownerRoot, tc.wakes), admission.engine)
			}
			var count int
			var due *time.Time
			if err := pool.QueryRow(t.Context(), `select count(*), min(next_at) from outbox
				where issue = $1 and kind = $2`, ownerRoot, string(record.OutboxKindCloseRead)).Scan(&count, &due); err != nil {
				t.Fatalf("read the parent's close-read queue: %v", err)
			}
			if tc.wakes && (count != 1 || due == nil || !due.Equal(fixedNow)) || !tc.wakes && count != 0 {
				t.Errorf("CAPACITY_NOTICE_PRODUCT_FAIL parent-wake parent close reads after the observed child event: count=%d due=%v, want one immediate read=%t", count, due, tc.wakes)
			}
		})
	}
}

func decodeCancellationObservation(t *testing.T, key, parent string, cancelled bool) intake.DispatchIssue {
	t.Helper()
	actor := map[string]string{"kind": "user", "id": "alice"}
	close := map[string]any{"disposition": "ordinary", "request_id": nil, "actor": actor}
	if cancelled {
		actor = map[string]string{"kind": "session", "id": rootArchitect}
		close = map[string]any{"disposition": "cancelled", "request_id": "11608042-ed78-4d1c-80ac-29396d6e843d", "actor": actor, "reason": "There will be no delivery from this child."}
	}
	wire, err := json.Marshal(map[string]any{
		"id": 41, "type": "issue.closed", "issue_key": key, "seq": closeObservationSequence, "notify": true,
		"actor": actor, "created_at": fixedNow,
		"payload": map[string]any{"key": key, "status": "done", "parent": parent, "rank": "B", "close": close, "resolved_repo": "acme/widgets"},
	})
	if err != nil {
		t.Fatalf("encode the loader fixture: %v", err)
	}
	fact, _, err := intake.DecodeDispatchEvent(testProject, key, wire)
	closed, ok := fact.(intake.DispatchIssue)
	if err != nil || !ok || closed.Key != key || closed.Status != "done" || closed.Seq != closeObservationSequence || (closed.CancelledCloseSeq > 0) != cancelled {
		t.Fatalf("CAPACITY_NOTICE_PRODUCT_FAIL decoder-cancellation-sequence the live decoder did not observe the intended %s close: fact=%+v err=%v", key, fact, err)
	}
	return closed
}
