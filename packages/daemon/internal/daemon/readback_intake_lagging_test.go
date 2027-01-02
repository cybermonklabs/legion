package daemon

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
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

const (
	readbackNoticeReadFails int32 = iota
	readbackNoticeReadsLag
	readbackNoticeVisible
)

type readbackLaggingNotice struct {
	r       *busRig
	key     string
	event   busEvent
	phase   *atomic.Int32
	lookups *atomic.Int64
}

func newReadbackLaggingNotice(t *testing.T) *readbackLaggingNotice {
	t.Helper()
	r := newBusRig(t)
	key := r.key(1)
	artifact := "spec-" + key
	r.gatedRoot(key, artifact, 1)
	n := &readbackLaggingNotice{r: r, key: key, event: r.approval(key, artifact, 1, 2, busPerson), phase: new(atomic.Int32), lookups: new(atomic.Int64)}
	n.phase.Store(readbackNoticeReadsLag)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		phase := n.phase.Load()
		if phase == readbackNoticeVisible {
			return false
		}
		switch {
		case readbackExactRead(req, key, n.event.ID):
			n.lookups.Add(1)
			if phase == readbackNoticeReadFails {
				http.Error(w, "a planted outage", http.StatusServiceUnavailable)
				return true
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[],"next":null}`))
			return true
		case cutoverSnapshot(req, key):
			writeCutoverSnapshot(t, w, r.cfg.Project, key, 1)
			return true
		}
		return false
	})
	return n
}

func (n *readbackLaggingNotice) tries(t *testing.T, stream uint64, more int64, during string) {
	t.Helper()
	from := n.lookups.Load()
	testwait.Holds(2*taskCutoverObservation, testwait.Poll, func() bool {
		return n.lookups.Load() >= from+more || readbackConsumer(t, n.r).AckFloor.Stream >= stream
	})
	n.requireUnsettled(t, stream, during)
	if tried := n.lookups.Load() - from; tried < more {
		t.Fatalf("the notice of event %d was read %d more times %s, want at least %d more tries", n.event.ID, tried, during, more)
	}
}

func (n *readbackLaggingNotice) requireUnsettled(t *testing.T, stream uint64, when string) {
	t.Helper()
	info := readbackConsumer(t, n.r)
	if info.AckFloor.Stream >= stream || n.r.processed(n.event.ID) || record.GateOpen(n.r.gate(n.key)) ||
		len(n.r.notStoredLines(dispatchSubject(n.key, n.event.Type), n.event.ID)) != 0 {
		t.Fatalf("%s, the notice of event %d was acknowledged, applied or warned about after %d empty lookups: ack floor %d, notice %d, receipt %t, gate %s",
			when, n.event.ID, n.lookups.Load(), info.AckFloor.Stream, stream, n.r.processed(n.event.ID), gateShown(n.r.gate(n.key)))
	}
}

func (n *readbackLaggingNotice) release() {
	n.r.store(n.event)
	n.r.board.feed(n.key, n.event.Seq)
	n.phase.Store(readbackNoticeVisible)
}

func (n *readbackLaggingNotice) requireTakenOnce(t *testing.T, stream uint64) {
	t.Helper()
	r := n.r
	if !testwait.Holds(2*taskCutoverObservation, testwait.Poll, func() bool { return readbackConsumer(t, r).AckFloor.Stream >= stream }) {
		t.Fatalf("the notice of event %d stayed unacknowledged %s after its event and revision were visible", n.event.ID, 2*taskCutoverObservation)
	}
	if gate := r.gate(n.key); !record.GateOpen(gate) {
		t.Errorf("the stored person approval %d left %s's gate at %s", n.event.ID, n.key, gateShown(gate))
	}
	readbackRequireReceipts(t, r, n.event.ID, 1)
	if warnings := r.notStoredLines(dispatchSubject(n.key, n.event.Type), n.event.ID); len(warnings) != 0 {
		t.Errorf("the stored event %d was warned about as absent: %+v", n.event.ID, warnings)
	}
	reads := len(r.board.idReadsOf(n.event.ID))
	if !readbackSettled(t, r, r.publish(n.event)) {
		t.Fatalf("a duplicate of event %d stayed unacknowledged", n.event.ID)
	}
	if again := len(r.board.idReadsOf(n.event.ID)); again != reads {
		t.Errorf("a duplicate of event %d read it again: %d reads, then %d", n.event.ID, reads, again)
	}
	readbackRequireReceipts(t, r, n.event.ID, 1)
}

func TestReadbackALaggingNoticeStaysUnacknowledgedUntilItsEventTakesEffect(t *testing.T) {
	t.Parallel()
	n := newReadbackLaggingNotice(t)
	r := n.r
	ahead := new(atomic.Int64)
	r.boot(func(o *overrides) { o.clock = steppedNotificationClock{ahead: ahead} })
	r.waitSeeded(record.OutboxKindGateSeed, n.key)
	r.board.holdDocument("spec-" + n.key)
	n.phase.Store(readbackNoticeReadFails)
	stream := r.publish(n.event)
	n.tries(t, stream, 1, "while its lookup failed")
	n.phase.Store(readbackNoticeReadsLag)
	n.tries(t, stream, 1, "while both reads lagged")
	ahead.Store(int64(time.Minute))
	n.tries(t, stream, 2, "a minute after the notice arrived, with both reads still lagging")
	n.release()
	n.requireTakenOnce(t, stream)
}

func TestReadbackARestartDuringTheRetryLosesNoNotice(t *testing.T) {
	t.Parallel()
	n := newReadbackLaggingNotice(t)
	r := n.r
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, n.key)
	r.board.holdDocument("spec-" + n.key)
	stream := r.publish(n.event)
	n.tries(t, stream, 2, "before the restart, while both reads lagged")
	r.restart(n.release)
	n.requireTakenOnce(t, stream)
}

func TestReadbackARetryingNoticeHoldsNoLaterUnrelatedAdmission(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	forgedKey, held := r.key(1), r.key(2)
	r.seedRoot(r.rootAt(forgedKey, phase.Implementing))
	r.board.feed(forgedKey, 1)
	queued := r.rootAt(held, phase.Admitted)
	queued.Status, queued.DispatchStatus = "todo", "todo"
	r.seedRoot(queued)
	r.board.feed(held, 2)
	r.board.listing()
	forged := r.issueUpdated(forgedKey, "in_progress", 50)
	listed, releaseListing, releaseRead := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var listOnce, releaseOnce, readOnce sync.Once
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(releaseListing) })
		readOnce.Do(func() { close(releaseRead) })
	})
	var forgedReads atomic.Int64
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues" && req.URL.Query().Get("parent") == "" {
			listOnce.Do(func() { close(listed) })
			select {
			case <-releaseListing:
			case <-req.Context().Done():
				return true
			}
			return false
		}
		if readbackExactRead(req, forgedKey, forged.ID) && forgedReads.Add(1) == 1 {
			select {
			case <-releaseRead:
			case <-req.Context().Done():
				return true
			}
		}
		return false
	})
	_, cancel, done := runTo(t, r.cfg, r.bootOverrides(), r.logs)
	t.Cleanup(func() { stopRun(t, cancel, done, r.logs, stopHangGuard(stopBudget)) })
	testwait.ReceiveWithin(t, taskCutoverObservation, "the boot's roster listing", "the forged notice goes out while the listing is held", listed)
	forgedStream := r.publish(forged)
	testwait.WithinPolling(t, taskCutoverObservation, testwait.Poll, "JetStream to deliver the forged notice while the listing is held", func() bool {
		return readbackConsumer(t, r).Delivered.Stream >= forgedStream
	})
	before := readbackConsumer(t, r)
	releaseOnce.Do(func() { close(releaseListing) })
	if !testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool { return len(r.lines(holdingMessage, nil)) > 0 }) {
		info := readbackConsumer(t, r)
		t.Fatalf("the boot's admission held no root while the notice of absent event %d at stream message %d was unread, want %s held behind the stream; "+
			"%d reads of it; consumer before the listing: delivered %d, ack floor %d, pending %d, awaiting ack %d; now: delivered %d, ack floor %d, pending %d, awaiting ack %d",
			forged.ID, forgedStream, held, forgedReads.Load(), before.Delivered.Stream, before.AckFloor.Stream, before.NumPending, before.NumAckPending,
			info.Delivered.Stream, info.AckFloor.Stream, info.NumPending, info.NumAckPending)
	}
	readOnce.Do(func() { close(releaseRead) })
	if !testwait.Holds(2*taskCutoverObservation, testwait.Poll, func() bool { return len(r.lines(releaseMessage, nil)) > 0 }) {
		t.Fatalf("the admission hold of %s did not release while the notice of absent event %d claiming sequence %d retried after %d reads",
			held, forged.ID, forged.Seq, forgedReads.Load())
	}
	release := r.lines(releaseMessage, nil)[0]
	if count, _ := release["count"].(float64); count < 1 {
		t.Errorf("the release line %+v released no root, want %s released", release, held)
	}
	info := readbackConsumer(t, r)
	if info.AckFloor.Stream >= forgedStream {
		t.Errorf("the notice of absent event %d at stream message %d was acknowledged (ack floor %d); want it still retrying when the hold released",
			forged.ID, forgedStream, info.AckFloor.Stream)
	}
	if forgedReads.Load() < 1 {
		t.Errorf("the notice of absent event %d was never read before the hold released", forged.ID)
	}
	if !testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool { return len(r.lines(slotTakenMessage, map[string]any{"issue": held})) > 0 }) {
		t.Errorf("%s took no admission slot after its hold released while the notice of absent event %d retried", held, forged.ID)
	}
	readbackRequireReceipts(t, r, forged.ID, 0)
	if got := r.recorded(forgedKey).LastDispatchSeq; got >= forged.Seq {
		t.Errorf("%s records sequence %d, the false sequence of the notice of absent event %d", forgedKey, got, forged.ID)
	}
}
