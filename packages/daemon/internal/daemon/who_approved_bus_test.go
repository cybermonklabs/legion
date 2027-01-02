package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (r *busRig) refusals(issue, artifact string) []map[string]any {
	return r.lines(intake.NotAPersonsApprovalLine, map[string]any{"issue": issue, "artifact": artifact})
}

func assertRefused(t *testing.T, lines []map[string]any, version int, actor, kind string, carries any) {
	t.Helper()
	if len(lines) != 1 {
		t.Fatalf("lines %q = %v, want exactly one naming the review", intake.NotAPersonsApprovalLine, lines)
	}
	line := lines[0]
	if fmt.Sprint(line["version"]) != fmt.Sprint(version) || fmt.Sprint(line["actor"]) != actor || fmt.Sprint(line["review_kind"]) != kind ||
		fmt.Sprint(line["carries_version"]) != fmt.Sprint(carries) {
		t.Fatalf("line %q = %v, want version %d, actor %q, review_kind %q, carries_version %v", intake.NotAPersonsApprovalLine, line, version, actor, kind, carries)
	}
}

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

func TestAPersonsApprovalIsToldFromACarryByDispatchsRecordNotItsReason(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	carried, restored := r.key(1), r.key(2)
	for _, key := range []string{carried, restored} {
		r.gatedRoot(key, "spec-"+key, 1)
	}
	r.serveStoredHistory(carried, restored)
	const carryWords = "Carried forward from the approval of version 1: the answer to the open ask was the whole change"
	type parkedRow struct {
		name    string
		payload map[string]any
		version int
	}
	parked := []parkedRow{
		{name: "a carry, whose reason names no carry", payload: map[string]any{"carries_version": 1, "reason": "Kept from version 1"}, version: 2},
		{name: "the person's approval, carry_version null, with the carry's old words", payload: map[string]any{"reason": carryWords}, version: 1},
		{name: "the person's approval, carry_version null, reason Approved", payload: map[string]any{"reason": "Approved"}, version: 1},
		{name: "the person's approval, no carries_version key, with the carry's old words", payload: map[string]any{"carries_version": nil, "reason": carryWords}, version: 1},
		{name: "the person's approval, no carries_version key, reason Approved", payload: map[string]any{"carries_version": nil, "reason": "Approved"}, version: 1},
	}
	parkedKeys := make([]string, len(parked))
	for i := range parked {
		parkedKeys[i] = r.key(100 + i)
		r.parkedRoot(parkedKeys[i], "spec-"+parkedKeys[i])
	}
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, carried, restored)
	for _, key := range []string{carried, restored} {
		r.board.holdDocument("spec-" + key)
	}
	stepAt := func(t *testing.T, key string, open bool, latest int) {
		t.Helper()
		if gate := r.gate(key); record.GateOpen(gate) != open || gate.LatestVersion != latest {
			t.Fatalf("the spec step of %s = %s, want open=%t at version %d", key, gateShown(gate), open, latest)
		}
	}
	storedAndHandled := func(event busEvent) {
		r.store(event)
		r.handled(r.publish(event))
	}

	t.Run("a carry opens the gate as the approval it carries did", func(t *testing.T) {
		artifact := "spec-" + carried
		storedAndHandled(r.approval(carried, artifact, 1, 2, busPerson))
		stepAt(t, carried, true, 1)
		storedAndHandled(r.version(carried, artifact, 2, 3))
		stepAt(t, carried, false, 2)
		carry := r.approval(carried, artifact, 2, 4, busPerson).with(map[string]any{"carries_version": 1, "reason": "Kept from version 1"})
		storedAndHandled(carry)
		stepAt(t, carried, true, 2)
		if seeds := r.outboxCount(carried, record.OutboxKindGateSeed); seeds != 0 {
			t.Fatalf("%s holds %d gate seeds, want none: the carry's delivery opened the step", carried, seeds)
		}
	})

	t.Run("a carry delivered before its restored version", func(t *testing.T) {
		artifact := "spec-" + restored
		storedAndHandled(r.approval(restored, artifact, 1, 2, busPerson))
		stepAt(t, restored, true, 1)
		storedAndHandled(r.version(restored, artifact, 2, 3))
		stepAt(t, restored, false, 2)
		carry := r.approval(restored, artifact, 3, 4, busPerson).with(map[string]any{"carries_version": 1, "reason": "Kept from version 1"})
		version := r.version(restored, artifact, 3, 5)
		r.store(carry)
		r.store(version)
		r.handled(r.publish(carry))
		stepAt(t, restored, true, 3)
		r.handled(r.publish(version))
		stepAt(t, restored, true, 3)
	})

	t.Run("parked labelled roots", func(t *testing.T) {
		for i, row := range parked {
			t.Run(row.name, func(t *testing.T) {
				key := parkedKeys[i]
				storedAndHandled(r.approval(key, "spec-"+key, row.version, 2, busPerson).with(row.payload))
				if r.handoverPending(key) || r.todoWrites(key) != 0 {
					t.Fatalf("approval queued or wrote a todo for %s; want it left in backlog", key)
				}
			})
		}
	})
}
