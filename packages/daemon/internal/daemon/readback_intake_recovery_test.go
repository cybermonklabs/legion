package daemon

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReadbackDuplicateAfterCatchUpMakesNoLookupOrEffect(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	key := r.key(1)
	artifact := "spec-" + key
	r.gatedRoot(key, artifact, 1)
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, key)
	r.board.holdDocument(artifact)
	stored := r.approval(key, artifact, 1, 2, busPerson)
	r.store(stored)
	r.board.feed(key, 2)
	subject := dispatchSubject(key, stored.Type)
	envelope := dispatchEnvelope(subject, stored.ID, stored.raw())
	first := r.publishEnvelope(subject, envelope)
	if !readbackSettled(t, r, first) || !r.processed(stored.ID) || !record.GateOpen(r.gate(key)) {
		t.Fatalf("the genuine approval %d did not settle before its duplicate", stored.ID)
	}
	beforeReads := r.board.idReadsOf(stored.ID)
	beforeGate := gateShown(r.gate(key))
	if len(beforeReads) != 1 || beforeReads[0].Issue != key {
		t.Fatalf("the reads of approval %d before its duplicate = %+v, want one, under %s", stored.ID, beforeReads, key)
	}
	second := r.publishEnvelope(subject, envelope)
	if second <= first || !readbackSettled(t, r, second) {
		t.Fatalf("the duplicate of %d was not a second settled delivery: first %d, second %d", stored.ID, first, second)
	}
	afterReads := r.board.idReadsOf(stored.ID)
	t.Logf("event=%d streams=%d,%d reads %d -> %d gate %s -> %s", stored.ID, first, second, len(beforeReads), len(afterReads), beforeGate, gateShown(r.gate(key)))
	if len(afterReads) != len(beforeReads) {
		t.Errorf("the duplicate of approval %d read it again: %+v", stored.ID, afterReads)
	}
	if after := gateShown(r.gate(key)); after != beforeGate {
		t.Errorf("the duplicate of approval %d changed %s's gate from %s to %s", stored.ID, key, beforeGate, after)
	}
	readbackRequireReceipts(t, r, stored.ID, 1)
}

func TestReadbackRetriesAFailedEventLookup(t *testing.T) {
	t.Parallel()
	readbackRecovery(t, "lookup")
}

func TestReadbackRetriesAFailedHistoryRead(t *testing.T) {
	t.Parallel()
	readbackRecovery(t, "history")
}

func TestReadbackRetriesWhileTheSnapshotLags(t *testing.T) {
	t.Parallel()
	readbackRecovery(t, "snapshot")
}

func TestReadbackRetriesWhileBothReadsLag(t *testing.T) {
	t.Parallel()
	readbackRecovery(t, "both")
}

func readbackRecovery(t *testing.T, block string) {
	t.Helper()
	r := newBusRig(t)
	key := r.key(1)
	artifact := "spec-" + key
	r.gatedRoot(key, artifact, 1)
	seq := int64(2)
	if block == "history" {
		seq = 3
		r.store(r.issueUpdated(key, "in_progress", 2).with(map[string]any{"changed": []string{"title"}}))
	}
	stored := r.approval(key, artifact, 1, seq, busPerson)
	var armed, released atomic.Bool
	var held, emptyLookups, lookupsAfter, historyAfter atomic.Int64
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if !armed.Load() {
			return false
		}
		lookup, history := readbackExactRead(req, key, stored.ID), readbackHistoryRead(req, key)
		if released.Load() {
			if lookup {
				lookupsAfter.Add(1)
			}
			if history {
				historyAfter.Add(1)
			}
			return false
		}
		switch {
		case (block == "snapshot" || block == "both") && cutoverSnapshot(req, key):
			held.Add(1)
			writeCutoverSnapshot(t, w, r.cfg.Project, key, seq-1)
			return true
		case block == "both" && lookup:
			emptyLookups.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[],"next":null}`))
			return true
		case block == "lookup" && lookup, block == "history" && history:
			held.Add(1)
			http.Error(w, "one planted outage", http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, key)
	r.board.holdDocument(artifact)
	if block != "both" {
		r.store(stored)
	}
	r.board.feed(key, seq)
	armed.Store(true)
	stream := r.publish(stored)
	acknowledged := func() bool { return readbackConsumer(t, r).AckFloor.Stream >= stream }
	testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool { return held.Load() >= 2 || acknowledged() })
	before := readbackConsumer(t, r)
	if before.Delivered.Stream < stream || before.AckFloor.Stream >= stream || r.processed(stored.ID) || record.GateOpen(r.gate(key)) {
		t.Fatalf("while the %s read was held, event %d was acknowledged or applied after %d held reads and %d empty lookups: delivered %d, ack floor %d, notice %d, receipt %t, gate %s, kept lines %d",
			block, stored.ID, held.Load(), emptyLookups.Load(), before.Delivered.Stream, before.AckFloor.Stream, stream, r.processed(stored.ID), gateShown(r.gate(key)),
			len(r.lines(intake.DispatchNoticeOwedLine, nil)))
	}
	if held.Load() < 2 {
		t.Fatalf("the %s read of event %d was held %d times, want the notice tried at least twice while it was held", block, stored.ID, held.Load())
	}
	if warnings := r.notStoredLines(dispatchSubject(key, stored.Type), stored.ID); len(warnings) != 0 {
		t.Errorf("while the %s read was held, event %d was warned about as absent: %+v", block, stored.ID, warnings)
	}
	if block == "both" {
		if emptyLookups.Load() == 0 {
			t.Errorf("no lookup of event %d answered empty while the snapshot lagged", stored.ID)
		}
		r.store(stored)
	}
	released.Store(true)
	if !readbackSettled(t, r, stream) {
		t.Fatalf("event %d stayed unacknowledged once the %s read recovered", stored.ID, block)
	}
	after := readbackConsumer(t, r)
	t.Logf("block=%s event=%d stream=%d held=%d empty_lookups=%d lookups_after=%d history_after=%d deliveries %d -> %d ack floor %d -> %d",
		block, stored.ID, stream, held.Load(), emptyLookups.Load(), lookupsAfter.Load(), historyAfter.Load(),
		before.Delivered.Consumer, after.Delivered.Consumer, before.AckFloor.Stream, after.AckFloor.Stream)
	if lookupsAfter.Load() == 0 || block == "history" && historyAfter.Load() == 0 {
		t.Errorf("the recovered reads of event %d: %d lookups, %d history reads", stored.ID, lookupsAfter.Load(), historyAfter.Load())
	}
	if gate := r.gate(key); !record.GateOpen(gate) {
		t.Errorf("the stored person approval %d left %s's gate at %s once the %s read recovered", stored.ID, key, gateShown(gate), block)
	}
	readbackRequireReceipts(t, r, stored.ID, 1)
}
