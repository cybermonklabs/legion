package daemon

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type steppedNotificationClock struct {
	stillClock
	ahead *atomic.Int64
}

func (c steppedNotificationClock) Now() time.Time {
	return time.Now().Add(time.Duration(c.ahead.Load()))
}

func readbackOwedRows(t *testing.T, r *busRig) int {
	t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events where source = $1`, dispatchOwedSource).Scan(&count); err != nil {
		t.Fatalf("count the notices kept for a read-back: %v", err)
	}
	return count
}

type readbackLaggingNotice struct {
	r       *busRig
	key     string
	event   busEvent
	stream  uint64
	lagging *atomic.Bool
	lookups *atomic.Int64
}

func newReadbackLaggingNotice(t *testing.T) *readbackLaggingNotice {
	t.Helper()
	r := newBusRig(t)
	key := r.key(1)
	artifact := "spec-" + key
	r.gatedRoot(key, artifact, 1)
	n := &readbackLaggingNotice{r: r, key: key, event: r.approval(key, artifact, 1, 2, busPerson), lagging: new(atomic.Bool), lookups: new(atomic.Int64)}
	n.lagging.Store(true)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if readbackExactRead(req, key, n.event.ID) {
			n.lookups.Add(1)
		}
		if n.lagging.Load() && cutoverSnapshot(req, key) {
			writeCutoverSnapshot(t, w, r.cfg.Project, key, 1)
			return true
		}
		return false
	})
	ahead := new(atomic.Int64)
	r.boot(func(o *overrides) { o.clock = steppedNotificationClock{ahead: ahead} })
	r.waitSeeded(record.OutboxKindGateSeed, key)
	r.board.holdDocument(artifact)
	n.stream = r.publish(n.event)
	if !testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool { return n.lookups.Load() >= 2 }) {
		t.Fatalf("the notice of event %d was read %d times while its issue's workflow lagged, want at least two tries", n.event.ID, n.lookups.Load())
	}
	subject := dispatchSubject(key, n.event.Type)
	info := readbackConsumer(t, r)
	if info.AckFloor.Stream >= n.stream || r.processed(n.event.ID) || record.GateOpen(r.gate(key)) || readbackOwedRows(t, r) != 0 ||
		len(r.notStoredLines(subject, n.event.ID)) != 0 || len(r.lines(intake.DispatchNoticeOwedLine, nil)) != 0 {
		t.Fatalf("before the notice of event %d was old enough, it was acknowledged, applied, kept or warned about: ack floor %d, notice %d, receipt %t, gate %s, kept %d",
			n.event.ID, info.AckFloor.Stream, n.stream, r.processed(n.event.ID), gateShown(r.gate(key)), readbackOwedRows(t, r))
	}
	ahead.Store(int64(time.Minute))
	if !readbackSettled(t, r, n.stream) {
		t.Fatalf("the notice of event %d stayed unacknowledged once it was older than %s", n.event.ID, time.Minute)
	}
	kept := r.lines(intake.DispatchNoticeOwedLine, map[string]any{"event_id": intake.DispatchEventID(n.event.ID)})
	if len(kept) != 1 || kept[0]["subject"] != subject || kept[0]["project"] != "" || readbackOwedRows(t, r) != 1 {
		t.Fatalf("the notice of event %d was acknowledged with kept lines %+v and %d notices kept for a read-back; want one line naming %s and one kept notice",
			n.event.ID, kept, readbackOwedRows(t, r), subject)
	}
	if r.processed(n.event.ID) || record.GateOpen(r.gate(key)) {
		t.Fatalf("keeping the notice of event %d applied it: receipt %t, gate %s", n.event.ID, r.processed(n.event.ID), gateShown(r.gate(key)))
	}
	return n
}

func TestReadbackANoticeKeptWhileItsWorkflowLagsTakesEffectOnceTheWorkflowReachesIt(t *testing.T) {
	t.Parallel()
	n := newReadbackLaggingNotice(t)
	r := n.r
	r.store(n.event)
	r.board.feed(n.key, n.event.Seq)
	n.lagging.Store(false)
	if !testwait.Holds(3*taskCutoverObservation, testwait.Poll, func() bool { return record.GateOpen(r.gate(n.key)) && readbackOwedRows(t, r) == 0 }) {
		t.Fatalf("the kept notice of event %d left %s's gate at %s with %d notices kept, %s after its workflow reached revision %d",
			n.event.ID, n.key, gateShown(r.gate(n.key)), readbackOwedRows(t, r), 3*taskCutoverObservation, n.event.Seq)
	}
	readbackRequireReceipts(t, r, n.event.ID, 1)
	if taken := r.lines(owedNoticeTakenLine, map[string]any{"event_id": intake.DispatchEventID(n.event.ID)}); len(taken) != 1 {
		t.Errorf("the kept notice of event %d logged %d lines of %q, want one", n.event.ID, len(taken), owedNoticeTakenLine)
	}
	if warnings := r.notStoredLines(dispatchSubject(n.key, n.event.Type), n.event.ID); len(warnings) != 0 {
		t.Errorf("the stored event %d was warned about as absent: %+v", n.event.ID, warnings)
	}
	reads := len(r.board.idReadsOf(n.event.ID))
	if !readbackSettled(t, r, r.publish(n.event)) {
		t.Fatalf("a duplicate of event %d stayed unacknowledged", n.event.ID)
	}
	if again := len(r.board.idReadsOf(n.event.ID)); again != reads {
		t.Errorf("a duplicate of event %d after it took effect read it again: %d reads, then %d", n.event.ID, reads, again)
	}
	readbackRequireReceipts(t, r, n.event.ID, 1)
}

func TestReadbackAKeptNoticeWhoseEventStaysAbsentIsWarnedOnceTheWorkflowReachesIt(t *testing.T) {
	t.Parallel()
	n := newReadbackLaggingNotice(t)
	r := n.r
	readbackFillHistory(r, n.key, 2, 2)
	n.lagging.Store(false)
	subject := dispatchSubject(n.key, n.event.Type)
	if !testwait.Holds(3*taskCutoverObservation, testwait.Poll, func() bool {
		return readbackOwedRows(t, r) == 0 && len(r.notStoredLines(subject, n.event.ID)) > 0
	}) {
		t.Fatalf("the kept notice of absent event %d was not warned about and forgotten within %s after its workflow reached revision %d: %d kept",
			n.event.ID, 3*taskCutoverObservation, n.event.Seq, readbackOwedRows(t, r))
	}
	warnings := r.notStoredLines(subject, n.event.ID)
	if len(warnings) != 1 || warnings[0]["project"] != "" || warnings[0]["dispatch_answer"] != "[]" || warnings[0]["level"] != "WARN" {
		t.Errorf("the warnings for the kept notice of absent event %d = %+v, want one WARN with an empty project field and the read result []", n.event.ID, warnings)
	}
	if gate := r.gate(n.key); record.GateOpen(gate) {
		t.Errorf("the absent approval %d opened %s's gate: %s", n.event.ID, n.key, gateShown(gate))
	}
	readbackRequireReceipts(t, r, n.event.ID, 0)
}
