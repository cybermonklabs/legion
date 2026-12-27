package record

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestTheOriginalCheckStartKeepsItsRoundAcrossAnOutboxRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	now := time.Unix(1_800_000_000, 0).UTC()
	const issue = "LEGION-301"
	const project = "legion"
	const handoff = "test the recorded protected revision"
	const look = "open-look"
	worker, err := claim.AgentToken(project, issue, "production-fixture")
	must(t, err)
	start := SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleTester, Generation: 8,
		CheckLook: 3, CheckOpenedAt: now, LookID: look, Task: handoff, Claim: worker}
	queue := func(payload OutboxPayload) int64 {
		t.Helper()
		row, err := NewOutboxRow(issue, payload, now)
		must(t, err)
		var id int64
		inTx(t, st, func(tx pgx.Tx) { id, err = records.EnqueueID(ctx, tx, row) })
		must(t, err)
		return id
	}
	take := func(id int64) OutboxRow {
		t.Helper()
		var row OutboxRow
		inTx(t, st, func(tx pgx.Tx) {
			var ok bool
			var err error
			row, ok, err = records.ClaimRow(ctx, tx, id, now, time.Minute)
			must(t, err)
			if !ok {
				t.Fatalf("could not lease row %d", id)
			}
		})
		return row
	}
	put := func(lease OutboxRow, id int64, old *CheckStartRound, next CheckStartRound, want bool) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			changed, err := PutCheckStartRound(ctx, tx, project, issue, id, lease, now, old, next)
			must(t, err)
			if changed != want {
				t.Fatalf("write fence to start %d under row %d's lease = %t; want %t", id, lease.ID, changed, want)
			}
		})
	}
	check := func(id int64, want *CheckStartRound) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			got, err := FencedCheckStart(ctx, tx, project, issue, id)
			must(t, err)
			if want == nil {
				if got != nil {
					t.Fatalf("start %d acquired another start's fence: %+v", id, got)
				}
				return
			}
			if got == nil || got.RoundFence == nil || *got.RoundFence != *want || got.LookID != look || got.Task != handoff {
				t.Fatalf("original start %d = %+v; want the original look and fence %+v", id, got, want)
			}
		})
	}

	initial := take(queue(start))
	otherID := queue(start)
	unmarked := CheckStartRound{TreeGeneration: 7}
	marked := CheckStartRound{TreeGeneration: 7, PodUID: "original-pod", Operation: "original-start"}
	check(initial.ID, nil)
	put(initial, otherID, nil, unmarked, false)
	put(initial, initial.ID, nil, unmarked, true)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.RetryOutbox(ctx, tx, initial.ID, initial.LeaseToken, now, "waiting for the check's pod", &now))
	})
	replacement := take(queue(IssueSuspend{Tree: issue, Generation: 8, TreeGeneration: 7, PodUID: marked.PodUID,
		TurnStart: &now, CheckReplacement: &CheckPodReplacement{StartRow: initial.ID, OpenedAt: now, OpenedGeneration: 8,
			Look: 3, LookID: look, Task: "left", MergeSHA: "417a7cee591c6cd99e92d6ba2f2fad2ec0bfe69a", Role: claim.RoleTester,
			Claim: worker}}))
	put(replacement, otherID, nil, marked, false)
	put(replacement, initial.ID, &unmarked, marked, true)
	check(initial.ID, &marked)
	check(otherID, nil)
	inTx(t, st, func(tx pgx.Tx) {
		_, leased, err := records.ClaimRow(ctx, tx, initial.ID, now, time.Minute)
		must(t, err)
		if leased {
			t.Fatal("the start ran while its replacement still held the issue's lifecycle lane")
		}
		must(t, records.FinishLeasedOutbox(ctx, tx, replacement.ID, replacement.LeaseToken))
	})
	retry := take(initial.ID)
	put(initial, initial.ID, &marked, unmarked, false)
	put(retry, initial.ID, &unmarked, unmarked, false)
	check(initial.ID, &marked)
	put(retry, initial.ID, &marked, unmarked, true)
	check(initial.ID, &unmarked)
	inTx(t, st, func(tx pgx.Tx) { must(t, records.FinishLeasedOutbox(ctx, tx, retry.ID, retry.LeaseToken)) })
	check(initial.ID, nil)
	check(otherID, nil)
}
