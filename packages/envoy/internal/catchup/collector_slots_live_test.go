//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestTheCollectorRemovesAnEntryBeforeItDeletesTheRetiredHead(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("removal_refused_%t", refused), func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			c, _ := collectableRetirement(t, r)
			kept := r.contextOf(1, rigSession, 1)
			kept.registered(betaTopic)
			clock.advance(73 * time.Hour)
			collector := passCollector(a)
			subject := slotSubject(t, c.sid)
			var attempts atomic.Int64
			catchup.SetCollectorSlotWritingForTest(collector, func(_ context.Context, key string) {
				if key == subject {
					attempts.Add(1)
					if refused {
						slots, revision := slotRecord(t, r, c.sid)
						slotKey, _ := native.ContextSlotKey(c.sid)
						r.writer.WriteKey(slotKey, encode(t, slots), revision)
					}
				}
			})
			head, _ := native.ContextHeadKeySubject(c.sid, c.ctx)
			catchup.SetCollectorDeletesForTest(collector, func(_ context.Context, key string) {
				if key != head {
					return
				}
				slots, _ := slotRecord(t, r, c.sid)
				for _, slot := range slots.Slots {
					if slot.Context == c.ctx {
						t.Error("the head delete was sent while the context's slot entry stood")
					}
				}
			})
			p := collectionAttempt(t, collector, c.ctx)
			if err := p.Collect(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			original := r.writer.Head(c.sid, c.ctx).Revision
			sent := a.count(t, head)
			ctx, cancel := context.WithCancel(testnats.Context(t))
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- p.DeleteHeads(ctx) }()
			if refused {
				testwait.Until(t, "two refused entry removals", func() (int64, bool) { n := attempts.Load(); return n, n >= 2 })
				cancel()
				_ = testwait.Receive(t, "the refused removal's end", done)
				if h := r.writer.Head(c.sid, c.ctx); h.Marker || a.count(t, head) != sent {
					t.Fatalf("a refused slot removal deleted the retired head at %d: %+v", original, h)
				}
				return
			}
			if err := testwait.Receive(t, "the retired head's collection", done); err != nil {
				t.Fatal(err)
			}
			headMarked(t, r, c.ctx)
			listsExactly(t, r, "after collection", c.sid, kept)
			if attempts.Load() == 0 {
				t.Fatal("the pass sent no slot-entry removal")
			}
		})
	}
}

// A registration of a new context that commits while the collector, having deleted the session's
// last head, reads the session's keys keeps its slot entry: the collector writes the slot record
// only on the revision it read before it lists the session's heads, so the registration's head,
// which commits in the slot record's batch, either stands in that listing or moves that revision.
// The registration commits during the collector's read of the session's read-fence key, which holds
// no message.
func TestARegistrationDuringTheCollectorsSessionReadsKeepsItsSlot(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	fence := "$KV." + native.ContextRecordsBucket + "." + fenceKeyOf(t, rigSession)
	var armed atomic.Bool
	var late *contextClient
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{EvidenceStatus: func(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
		if subject == fence && armed.Swap(false) {
			late.registered(betaTopic)
		}
		return status, nil
	}}})
	c, _ := collectableRetirement(t, r)
	clock.advance(73 * time.Hour)
	late = r.contextOf(1, rigSession, 1)
	p := collectionAttempt(t, passCollector(a), c.ctx)
	if err := p.Collect(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := purgeKey(testnats.Context(t), r, catchuptest.ContextRecordsStream, fence); err != nil {
		t.Fatal(err)
	}
	armed.Store(true)
	if err := p.DeleteHeads(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if armed.Load() {
		t.Fatal("the collector read no read-fence key of the session after the session's last head went")
	}
	headMarked(t, r, c.ctx)
	listsExactly(t, r, "after the session's last head went", c.sid, late)
}

var latchChanges = []string{"wall_clock", "identity", "transfer", "revision", "restart", "activated", "purge", "no_message"}

func TestALatchStaysUntilTwoReadsAnHourApartOnOneReplicaPart1Of3(t *testing.T) {
	latchesStay(t, 1, 3)
}

func TestALatchStaysUntilTwoReadsAnHourApartOnOneReplicaPart2Of3(t *testing.T) {
	latchesStay(t, 2, 3)
}

func TestALatchStaysUntilTwoReadsAnHourApartOnOneReplicaPart3Of3(t *testing.T) {
	latchesStay(t, 3, 3)
}

func latchesStay(t *testing.T, part, parts int) {
	for i, change := range latchChanges {
		if i%parts != part-1 {
			continue
		}
		t.Run(change, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			timers := newPassTimers()
			a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{PassTimer: timers.hook}})
			key, _ := native.ContextSlotKey(rigSession)
			transfer := newChangeID()
			slots := listenerwire.CatchupSlotRecord{Slots: []listenerwire.CatchupSlot{}, Latch: &listenerwire.CatchupSlotLatch{Transfer: transfer, Place: 1}}
			r.writer.WriteKey(key, encode(t, slots), 0)
			clock.advance(73 * time.Hour)
			config := r.streamInfo("KV_" + native.TransfersBucket).Config
			if config.Metadata == nil {
				config.Metadata = map[string]string{}
			}
			config.Metadata[bus.StreamIDMetadataKey] = "transfers-before"
			if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
				t.Fatal(err)
			}
			subject, _ := native.TransferKeySubject(rigSession)
			operator := &bus.Client{Conn: r.operator}
			write := func(operation string, expected uint64) uint64 {
				t.Helper()
				header := map[string][]string{}
				if operation != "" {
					header["KV-Operation"] = []string{operation}
				}
				data := []byte(nil)
				if operation == "" {
					g := &gate{t: t, r: r, sid: rigSession}
					encoded, err := native.EncodeTransfer(g.key(native.TransferActivated, transfer, ""))
					if err != nil {
						t.Fatal(err)
					}
					data = encoded
				}
				revision, err := operator.PublishIfLastSubjectSequence(testnats.Context(t), "KV_"+native.TransfersBucket, bus.SubjectWrite{Subject: subject, Header: header, Data: data}, "", expected)
				if err != nil {
					t.Fatal(err)
				}
				return revision
			}
			revision := write("DEL", 0)
			collector := passCollector(a)
			monotonic := time.Now()
			catchup.SetCollectorClockForTest(collector, func() time.Time { return monotonic })
			unfinished := func() int64 { return scrape(t, a.service).values[catchup.CollectionPassesUnfinishedSeries] }
			before := unfinished()
			runCtx, cancel := context.WithCancel(testnats.Context(t))
			ran := make(chan error, 1)
			go func() { ran <- collector.Run(runCtx) }()
			mark := timers.take(t, "the latch pass's hour mark")
			timers.take(t, "the wait after the first latch read, which no hour holds")
			if mark.fireWithin(time.Second) {
				t.Error("the first latch pass still waited on its hour mark")
			}
			cancel()
			_ = testwait.Receive(t, "the latch collection run's end", ran)
			if got := unfinished(); got != before {
				t.Fatalf("the latch read held its pass past the hour: unfinished passes %d, want %d", got, before)
			}
			collectionPresent(t, r, key)
			monotonic = monotonic.Add(59 * time.Minute)
			clock.advance(time.Hour)
			switch change {
			case "identity":
				config := r.streamInfo("KV_" + native.TransfersBucket).Config
				config.Metadata[bus.StreamIDMetadataKey] = "transfers-restored"
				if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
					t.Fatal(err)
				}
			case "transfer":
				slots.Latch.Transfer = newChangeID()
				rewriteKey(t, r, key, encode(t, slots))
			case "revision":
				revision = write("DEL", revision)
			case "restart":
				stopReplica(t, a)
				a = r.start("restarted", 2, replicaConfig{now: clock.now})
				collector = passCollector(a)
				catchup.SetCollectorClockForTest(collector, func() time.Time { return monotonic })
			case "activated":
				revision = write("", revision)
			case "purge":
				revision = write("PURGE", revision)
			case "no_message":
				if err := purgeKey(testnats.Context(t), r, "KV_"+native.TransfersBucket, subject); err != nil {
					t.Fatal(err)
				}
			}
			collectionPass(t, collector)
			collectionPresent(t, r, key)
			monotonic = monotonic.Add(time.Minute)
			collectionPass(t, collector)
			if change == "wall_clock" {
				collectionDeleted(t, r, key, "72h")
				return
			}
			collectionPresent(t, r, key)
			if change == "activated" || change == "purge" || change == "no_message" {
				monotonic = monotonic.Add(time.Hour)
				collectionPass(t, collector)
				collectionPresent(t, r, key)
				if change == "no_message" {
					revision = 0
				}
				write("DEL", revision)
				collectionPass(t, collector)
			}
			monotonic = monotonic.Add(time.Hour)
			collectionPass(t, collector)
			collectionDeleted(t, r, key, "72h")
			if got := headerValueOf(collectionDeleted(t, r, key, "72h").Header, "Nats-Expected-Last-Sequence"); got != "" {
				t.Errorf("slot delete carries whole-bucket expectation %s", got)
			}
		})
	}
}
