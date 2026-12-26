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

func (r *busRig) todoWrites(key string) int {
	n := 0
	for _, write := range r.board.writes() {
		if write.Issue == key && write.Status == "todo" {
			n++
		}
	}
	return n
}

func TestASessionsOrAnAppsApprovalOpensNoGate(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	type gateRow struct {
		name           string
		actor          map[string]any
		stored         map[string]any
		delivered      map[string]any
		deliveredActor map[string]any
		version        int
		opens          bool
		refusedKind    string
		refusedCarry   any
	}
	rows := []gateRow{
		{name: "a session's approval", actor: busSession, version: 1, refusedKind: "person"},
		{name: "an App's approval", actor: busApp, version: 1, refusedKind: "person"},
		{name: "a plan review", actor: busPerson, stored: map[string]any{"kind": "plan_review"}, version: 1, refusedKind: "plan_review"},
		{name: "a stored carry of a plan review delivered as no carry", actor: busPerson,
			stored:    map[string]any{"kind": "plan_review", "carries_version": 1, "reason": "Kept from version 1"},
			delivered: map[string]any{"carries_version": nil}, version: 2, refusedKind: "plan_review", refusedCarry: 1},
		{name: "a stored plan review delivered as a carry", actor: busPerson, stored: map[string]any{"kind": "plan_review"},
			delivered: map[string]any{"carries_version": 1}, version: 1, refusedKind: "plan_review"},
		{name: "an approval naming nobody", actor: busNobody, version: 1, refusedKind: "person"},
		{name: "a person's approval with a session acting", actor: busPersonSession, version: 1, opens: true},
		{name: "a person's approval with no kind key", actor: busPerson, stored: map[string]any{"kind": nil}, version: 1, opens: true},
		{name: "delivered as a person's and stored as a session's", actor: busSession, deliveredActor: busPerson, version: 1, refusedKind: "person"},
		{name: "stored of kind plan_review and delivered of kind person", actor: busPerson, stored: map[string]any{"kind": "plan_review"},
			delivered: map[string]any{"kind": "person"}, version: 1, refusedKind: "plan_review"},
		{name: "stored of kind person and delivered of kind plan_review", actor: busPerson, delivered: map[string]any{"kind": "plan_review"}, version: 1, opens: true},
	}
	roots := make([]string, len(rows))
	for i := range rows {
		roots[i] = r.key(i + 1)
		r.gatedRoot(roots[i], "spec-"+roots[i], 1)
	}
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, roots...)
	for _, key := range roots {
		r.board.holdDocument("spec-" + key)
	}

	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			key, artifact := roots[i], "spec-"+roots[i]
			stored := r.approval(key, artifact, row.version, 2, row.actor).with(row.stored)
			r.store(stored)
			delivered := stored.with(row.delivered)
			if row.deliveredActor != nil {
				delivered.Actor = row.deliveredActor
				delivered = delivered.with(map[string]any{"actor": row.deliveredActor})
			}
			r.applied(delivered)
			if gate := r.gate(key); record.GateOpen(gate) != row.opens {
				t.Fatalf("the spec step of %s = %s, want open=%t on the approval Dispatch stores", key, gateShown(gate), row.opens)
			}
			refused := r.refusals(key, artifact)
			if row.opens {
				if len(refused) != 0 {
					t.Fatalf("lines %q of %s = %v, want none for a person's approval", intake.NotAPersonsApprovalLine, key, refused)
				}
				return
			}
			assertRefused(t, refused, row.version, actorName(row.actor), row.refusedKind, row.refusedCarry)
		})
	}
}

func TestAPersonsApprovalAndItsCarryOpenTheGateRegardlessOfReason(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	carried, restored := r.key(1), r.key(2)
	for _, key := range []string{carried, restored} {
		r.gatedRoot(key, "spec-"+key, 1)
	}
	const carryWords = "Carried forward from the approval of version 1: the answer to the open ask was the whole change"
	reasons := []struct {
		name    string
		payload map[string]any
		version int
	}{
		{name: "a carry whose reason does not say carried forward", payload: map[string]any{"carries_version": 1, "reason": "Kept from version 1"}, version: 2},
		{name: "null carries_version with the carry's old words", payload: map[string]any{"reason": carryWords}, version: 1},
		{name: "null carries_version with reason Approved", payload: map[string]any{"reason": "Approved"}, version: 1},
		{name: "no carries_version with the carry's old words", payload: map[string]any{"carries_version": nil, "reason": carryWords}, version: 1},
		{name: "no carries_version with reason Approved", payload: map[string]any{"carries_version": nil, "reason": "Approved"}, version: 1},
	}
	keys := []string{carried, restored}
	for i := range reasons {
		key := r.key(100 + i)
		r.gatedRoot(key, "spec-"+key, 1)
		keys = append(keys, key)
	}
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, keys...)
	for _, key := range keys {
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

	for i, row := range reasons {
		t.Run(row.name, func(t *testing.T) {
			key := keys[i+2]
			stepAt(t, key, false, 1)
			storedAndHandled(r.approval(key, "spec-"+key, row.version, 2, busPerson).with(row.payload))
			stepAt(t, key, true, row.version)
		})
	}
}
