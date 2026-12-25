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

// A due retired head's slot entry goes before its head does. Where the stream refuses the entry's
// removal, the pass leaves the context to the next pass: it sends the removal once and no delete of
// the head.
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
			if err := p.DeleteHeads(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			if refused {
				if n := attempts.Load(); n != 1 {
					t.Errorf("the pass sent %d removals of the slot entry, want one, which was refused", n)
				}
				if h := r.writer.Head(c.sid, c.ctx); h.Marker || a.count(t, head) != sent {
					t.Fatalf("a refused slot removal deleted the retired head at %d: %+v", original, h)
				}
				return
			}
			headMarked(t, r, c.ctx)
			listsExactly(t, r, "after collection", c.sid, kept)
			if attempts.Load() == 0 {
				t.Fatal("the pass sent no slot-entry removal")
			}
		})
	}
}

func TestTheCollectorFencesARetirementBeforeRemovingAReusedContextIDsSlot(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now, env: capOf2})
	c := r.contextOf(1, rigSession, 0)
	answer, original := c.admit(c.registerRequest(alphaTopic))
	admitted(t, "the original registration", answer)
	c.retired()
	kept := r.contextOf(1, rigSession, 1)
	kept.registered(betaTopic)
	clock.advance(73 * time.Hour)
	collector := passCollector(a)
	p := collectedPass(t, r, collector, c)
	stale := headMessage(t, r, c)
	expire := r.writer.Landed(c.sid, c.ctx, stale.Sequence)
	resolutionState{expireThrough: expire}.expireRecords(t, r)
	intervening := c.registered(alphaTopic)
	if intervening.Commit.Change == original.Change {
		t.Fatal("the intervening registration reused the original change id")
	}
	c.retired()
	clock.advance(73 * time.Hour)
	collectedPass(t, r, passCollector(a), c)
	retry := retryOf(original)
	retry.Acknowledges = nil
	probe := c.registerWith(retry)
	for range unavailableRetries {
		if probe.Refusal == nil || probe.Refusal.Refused != native.ContextRefusalUnavailable {
			break
		}
		probe = c.registerWith(retry)
	}
	challenge := challenged(t, "the aged-out registration retry", probe)
	bindsHead(t, r, c, "the aged-out registration retry", challenge)
	if challenge.Challenge.Revision <= stale.Sequence {
		t.Fatalf("the retry's challenge names revision %d, want a recovery head newer than the stale retirement at %d", challenge.Challenge.Revision, stale.Sequence)
	}
	retry.RequestID, retry.Acknowledges = newRequestID(), &challenge.Challenge
	var reused atomic.Bool
	var staleReads atomic.Int64
	var active atomic.Bool
	restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if active.Load() && read.Stream == catchuptest.ContextRecordsStream && read.Subject == stale.Subject && read.Seq == 0 {
			staleReads.Add(1)
			if reused.CompareAndSwap(false, true) {
				active.Store(false)
				again := c.registerWith(retry)
				for range unavailableRetries {
					if again.Refusal == nil || again.Refusal.Refused != native.ContextRefusalUnavailable {
						break
					}
					again = c.registerWith(retry)
				}
				registered := admitted(t, "the reused registration id", again)
				if registered.Commit.Change != original.Change {
					t.Fatalf("the registration reused change %s, want %s", registered.Commit.Change, original.Change)
				}
				active.Store(true)
			}
			return stale, nil
		}
		return leader()
	})
	active.Store(true)
	left := p.DeleteHeads(testnats.Context(t))
	restore()
	if !reused.Load() || staleReads.Load() < 2 {
		t.Fatalf("the collector took %d stale retirement reads and reused=%v, want both retirement reads after the live-key check", staleReads.Load(), reused.Load())
	}
	if left == nil {
		t.Error("the collector accepted the stale retirement's head revision")
	}
	listsExactly(t, r, "after the stale retirement's refused fence", c.sid, c, kept)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Status != listenerwire.CatchupStatusRegistered {
		t.Fatalf("the reused context lost its registration: %+v", h)
	}
	third := r.contextOf(1, rigSession, 2)
	refused, _ := third.admit(third.registerRequest(gammaTopic))
	if refused.Refusal == nil || refused.Refusal.Refused != native.ContextRefusalTooManyContexts {
		t.Fatalf("the registration at the cap answered %+v, want too_many_contexts", refused)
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
	collector := passCollector(a)
	head := catchuptest.HeadKey(t, c.sid, c.ctx)
	catchup.SetCollectorDeletesForTest(collector, func(_ context.Context, key string) {
		if key == head {
			if err := purgeKey(testnats.Context(t), r, catchuptest.ContextRecordsStream, fence); err != nil {
				t.Fatal(err)
			}
		}
	})
	p := collectionAttempt(t, collector, c.ctx)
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

// An answer older than the slot record frees no slot of it. A context registers once the collector,
// having deleted the session's last head, has read the session's read-fence key, so the slot record
// that the collector then reads lists that context. Where both listings of the session's head keys
// come from before the registration, as a deposed leader answers them, the collector leaves the
// session. So it does where the listing is current and the read of the context's head key answers
// the delete marker that stood before the context registered again.
func TestAnAnswerOlderThanTheSlotRecordFreesNoSlot(t *testing.T) {
	for _, older := range []string{"listing", "marker"} {
		t.Run(older, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			fence := "$KV." + native.ContextRecordsBucket + "." + fenceKeyOf(t, rigSession)
			var armed atomic.Bool
			var register func()
			var listings atomic.Pointer[olderListing]
			a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{
				HeadsListing: olderListings(&listings),
				EvidenceStatus: func(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
					if subject == fence && armed.Swap(false) {
						register()
					}
					return status, nil
				},
			}})
			gone, _ := collectableRetirement(t, r)
			clock.advance(73 * time.Hour)
			c := gone
			if older == "listing" {
				c = r.contextOf(1, rigSession, 1)
			}
			headKey, err := native.ContextHeadKey(c.sid, c.ctx)
			if err != nil {
				t.Fatal(err)
			}
			var marker atomic.Pointer[bus.SubjectMessage]
			answered, restore := keySeam(t, a, catchuptest.ContextRecordsStream, catchuptest.HeadKey(t, c.sid, c.ctx),
				func() bool { return marker.Load() != nil },
				func(int64, func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
					return *marker.Load(), nil
				})
			before := &olderListing{omit: catchuptest.HeadKey(t, c.sid, c.ctx)}
			before.left.Store(2)
			var slotted uint64
			register = func() {
				var stood bus.SubjectMessage
				if older == "marker" {
					stood = collectionDeleted(t, r, headKey, "72h")
				}
				c.registered(betaTopic)
				_, slotted = slotMessage(t, r, rigSession)
				if older == "marker" {
					marker.Store(&stood)
					return
				}
				before.below = slotted - 1
				listings.Store(before)
			}
			collector := passCollector(a)
			goneHead := catchuptest.HeadKey(t, gone.sid, gone.ctx)
			catchup.SetCollectorDeletesForTest(collector, func(_ context.Context, key string) {
				if key == goneHead {
					if err := purgeKey(testnats.Context(t), r, catchuptest.ContextRecordsStream, fence); err != nil {
						t.Fatal(err)
					}
				}
			})
			p := collectionAttempt(t, collector, gone.ctx)
			if err := p.Collect(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			if err := purgeKey(testnats.Context(t), r, catchuptest.ContextRecordsStream, fence); err != nil {
				t.Fatal(err)
			}
			armed.Store(true)
			left := p.DeleteHeads(testnats.Context(t))
			restore()
			listings.Store(nil)
			if slotted == 0 {
				t.Fatal("the collector read no read-fence key of the session after the session's last head went")
			}
			if _, now := slotMessage(t, r, rigSession); now != slotted {
				t.Fatalf("the collector, answered by an older %s, wrote the slot record that lists the registered %s: it moved from %d to %d", older, c.ctx, slotted, now)
			}
			listsExactly(t, r, "after the session's last head went", rigSession, c)
			if older == "marker" {
				if left != nil || answered.Load() == 0 {
					t.Errorf("the pass left the session with %v after %d older markers, want no error after one or more", left, answered.Load())
				}
				return
			}
			if left == nil || before.listed.Load() != 2 || before.answered.Load() != 2 {
				t.Errorf("the pass left the session with %v after %d listings, %d of them older, want an error after one listing read again once", left, before.listed.Load(), before.answered.Load())
			}
		})
	}
}

// A slot record that still lists a context whose head is gone goes at a later pass. The record is
// newer than the delete marker of the context's head, as the registration of another context makes
// it, so a pass cannot tell that marker from one of before the context's registration and keeps the
// record while the marker stands. Once the marker has expired, a pass over the session, which holds
// no head, deletes the record; the first listing it takes is older than the record, and it reads the
// listing once more.
func TestASlotRecordThatListsAGoneContextGoesOnceItsMarkerExpired(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var listings atomic.Pointer[olderListing]
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{HeadsListing: olderListings(&listings)}})
	c := r.contextOf(1, rigSession, 0)
	head := catchuptest.HeadKey(t, c.sid, c.ctx)
	marker, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream,
		bus.SubjectWrite{Subject: head, Header: map[string][]string{"KV-Operation": {"DEL"}}}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.ContextSlotKey(rigSession)
	if err != nil {
		t.Fatal(err)
	}
	slotted := r.writer.WriteKey(key, encode(t, listenerwire.CatchupSlotRecord{Slots: []listenerwire.CatchupSlot{{Context: c.ctx, Change: newChangeID()}}}), 0)
	if slotted <= marker {
		t.Fatalf("the slot record stands at %d, want it above the head's marker at %d", slotted, marker)
	}
	clock.advance(73 * time.Hour)
	collector := passCollector(a)
	collectionPass(t, collector)
	if now := collectionPresent(t, r, key).Sequence; now != slotted {
		t.Fatalf("a pass moved the slot record from %d to %d while the older marker of the context it lists stood", slotted, now)
	}
	if err := purgeKey(testnats.Context(t), r, catchuptest.ContextRecordsStream, head); err != nil {
		t.Fatal(err)
	}
	once := &olderListing{below: slotted - 1}
	once.left.Store(1)
	listings.Store(once)
	collectionPass(t, collector)
	collectionDeleted(t, r, key, "72h")
	if once.answered.Load() != 1 || once.listed.Load() < 2 {
		t.Errorf("the pass took %d listings of the session's heads, %d of them older than the slot record, want the older one read again", once.listed.Load(), once.answered.Load())
	}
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
