package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *busRig) parkedRoot(key, primary string) {
	r.board.placeParked(key, "backlog", primary)
}

func (r *busRig) todoWrites(key string) int {
	n := 0
	for _, write := range r.board.writes() {
		if write.Issue == key && write.Status == "todo" {
			n++
		}
	}
	return n
}

func (r *busRig) waitDelivered(keys ...string) {
	r.t.Helper()
	for _, key := range keys {
		testwait.Eventually(r.t, "the status writes of "+key+" to reach the board", func() bool {
			return r.outboxCount(key, record.OutboxKindDispatchStatus) == 0
		})
	}
}

func TestAPersonsApprovalIsToldFromACarryByDispatchsRecordNotItsReason(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	const carryWords = "Carried forward from the approval of version 1: the answer to the open ask was the whole change"
	type parkedRow struct {
		name    string
		payload map[string]any
		version int
		queued  bool
	}
	parked := []parkedRow{
		{name: "a carry, whose reason names no carry", payload: map[string]any{"carries_version": 1, "reason": "Kept from version 1"}, version: 2},
		{name: "the person's approval, carry_version null, with the carry's old words", payload: map[string]any{"reason": carryWords}, version: 1, queued: true},
		{name: "the person's approval, carry_version null, reason Approved", payload: map[string]any{"reason": "Approved"}, version: 1, queued: true},
		{name: "the person's approval, no carries_version key, with the carry's old words", payload: map[string]any{"carries_version": nil, "reason": carryWords}, version: 1, queued: true},
		{name: "the person's approval, no carries_version key, reason Approved", payload: map[string]any{"carries_version": nil, "reason": "Approved"}, version: 1, queued: true},
	}
	parkedKeys := make([]string, len(parked))
	for i := range parked {
		parkedKeys[i] = r.key(100 + i)
		r.parkedRoot(parkedKeys[i], "spec-"+parkedKeys[i])
	}
	r.boot()
	release := r.board.holdWrites()
	for i, row := range parked {
		key := parkedKeys[i]
		stored := r.approval(key, "spec-"+key, row.version, 2, busPerson).with(row.payload)
		r.store(stored)
		r.handled(r.publish(stored))
	}
	for i, row := range parked {
		t.Run(row.name, func(t *testing.T) {
			if pending := r.handoverPending(parkedKeys[i]); pending != row.queued {
				t.Fatalf("a person's handover of %s pending = %t, want %t", parkedKeys[i], pending, row.queued)
			}
		})
	}
	release()
	r.waitDelivered(parkedKeys...)
	for i, row := range parked {
		t.Run(row.name+", once the writes are released", func(t *testing.T) {
			want := 0
			if row.queued {
				want = 1
			}
			if got := r.todoWrites(parkedKeys[i]); got != want {
				t.Fatalf("todo writes of %s = %d, want %d", parkedKeys[i], got, want)
			}
		})
	}
}
