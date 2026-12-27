//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func headlessText(t *testing.T, r *rig, c *contextClient, topic, header, named string) (string, uint64) {
	t.Helper()
	key := collectionTopic(t, c.ctx, topic)
	write := bus.SubjectWrite{Subject: "$KV." + native.ContextRecordsBucket + "." + key, Data: []byte(topic)}
	if header != "" {
		write.Header = map[string][]string{header: {named}}
	}
	var revision uint64
	var err error
	operator := &bus.Client{Conn: r.operator}
	if header == "Nats-Expected-Last-Subject-Sequence-Subject" {
		revision, err = operator.PutKeyIfSubjectEmpty(testnats.Context(t), native.ContextRecordsBucket, key, []byte(topic), named)
	} else {
		revision, err = operator.PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, write, "", 0)
	}
	if err != nil {
		t.Fatal(err)
	}
	return key, revision
}

func requireNoHeadPublish(t *testing.T, a *replica, subject string, before int) {
	t.Helper()
	if n := a.count(t, subject) - before; n != 0 {
		t.Errorf("the collector published to the absent head %s %d times", subject, n)
	}
}

func TestTheCollectorDeletesNoKeysOfAContextWhoseHeadIsUnreadable(t *testing.T) {
	seam := &guardSeam{}
	r, a, clock := guardRig(t, seam)
	c, h := collectableRetirement(t, r)
	other := r.contextOf(1, rigSession, 1)
	other.registered(betaTopic)
	other.retired()
	clock.advance(73 * time.Hour)
	head, _ := native.ContextHeadKeySubject(c.sid, c.ctx)
	seam.hold(head)
	missPinnedReads(t, a, func(read bus.StreamRead) bool { return read.Subject == head })
	before, _ := unreadableSeries(t, a.service, catchuptest.ContextRecordsStream)
	published := a.count(t, head)
	collectionPass(t, passCollector(a))
	if got := r.writer.Head(c.sid, c.ctx); got.Revision != h.Revision {
		t.Errorf("the unreadable head moved from %d to %+v", h.Revision, got)
	}
	headKeysPresent(t, r, c.sid, c.ctx)
	requireNoHeadPublish(t, a, head, published)
	if after, _ := unreadableSeries(t, a.service, catchuptest.ContextRecordsStream); after != before+1 {
		t.Errorf("unreadable subjects went from %d to %d, want one more", before, after)
	}
	headMarked(t, r, other.ctx)
}

func TestTheCollectorConfirmsAnOrphanHeadWithTheThirdAndFourthReadsAndWritesNothingOnIt(t *testing.T) {
	for _, marker := range []bool{false, true} {
		t.Run(fmt.Sprintf("marker_%t", marker), func(t *testing.T) {
			seam := &guardSeam{}
			r, a, clock := guardRig(t, seam)
			c := r.contextOf(1, rigSession, 0)
			head, _ := native.ContextHeadKeySubject(c.sid, c.ctx)
			key, revision := headlessText(t, r, c, alphaTopic, contextHeadHeader, head)
			if marker {
				r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, 0)
				markKey(t, r, strings.TrimPrefix(head, "$KV."+native.ContextRecordsBucket+"."))
			}
			clock.advance(73 * time.Hour)
			if !marker {
				seam.arm(head, listedAnswer(head), noMessageAnswer, notListedAnswer)
			}
			before := a.count(t, head)
			collector := passCollector(a)
			catchup.SetCollectorDeletesForTest(collector, func(_ context.Context, subject string) {
				if subject != "$KV."+native.ContextRecordsBucket+"."+key {
					return
				}
				reads, _ := seam.readsOf("", head)
				want := 3
				if marker {
					want = 2
				}
				if len(reads) < want {
					t.Errorf("the delete preceded the guard's %d reads: %v", want, reads)
				}
				expected := uint64(0)
				if marker {
					expected = r.writer.Head(c.sid, c.ctx).Revision
				}
				requireFenceOver(t, r, c, expected)
			})
			collectionPass(t, collector)
			deleted := collectionDeleted(t, r, key, "72h")
			if got := headerValueOf(deleted.Header, "Nats-Expected-Last-Subject-Sequence"); got != strconv.FormatUint(revision, 10) {
				t.Errorf("the orphan delete expects %q, want its own revision %d", got, revision)
			}
			requireNoHeadPublish(t, a, head, before)
		})
	}
}

func TestAHeadlessKeyGoesOnlyByTheHeadItsHeaderNames(t *testing.T) {
	for _, name := range []string{"envoy_context_head", "expectation_subject", "no_header", "other_ckey"} {
		t.Run(name, func(t *testing.T) {
			seam := &guardSeam{}
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			logs := &logtest.Recorder{}
			a := r.start("a", 0, replicaConfig{now: clock.now, logger: slog.New(logs), hooks: catchup.Hooks{GuardReads: seam.api}})
			c := r.contextOf(1, rigSession, 0)
			head, _ := native.ContextHeadKeySubject(c.sid, c.ctx)
			header, named := contextHeadHeader, head
			if name == "expectation_subject" {
				header = "Nats-Expected-Last-Subject-Sequence-Subject"
			}
			if name == "no_header" {
				header = ""
			}
			if name == "other_ckey" {
				named, _ = native.ContextHeadKeySubject(c.sid, contextIDOf(t, c.sid, 1))
			}
			key, revision := headlessText(t, r, c, alphaTopic, header, named)
			clock.advance(73 * time.Hour)
			collector := passCollector(a)
			var readHeader atomic.Bool
			answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Subject == "$KV."+native.ContextRecordsBucket+"."+key && read.Seq == 0 {
					readHeader.Store(true)
				}
				return leader()
			})
			catchup.SetCollectorDeletesForTest(collector, func(_ context.Context, subject string) {
				if subject == "$KV."+native.ContextRecordsBucket+"."+key {
					reads, _ := seam.readsOf("", head)
					if !readHeader.Load() || len(reads) == 0 {
						t.Errorf("the delete preceded the header read or the head guard: header=%t reads=%v", readHeader.Load(), reads)
					}
				}
			})
			err := collector.Pass(testnats.Context(t))
			if name == "no_header" || name == "other_ckey" {
				if msg := collectionPresent(t, r, key); msg.Sequence != revision {
					t.Errorf("the unnamed key moved from %d to %d", revision, msg.Sequence)
				}
				logged := false
				for _, record := range logs.Records() {
					logged = logged || record.Message == "catch-up's collection pass leaves a key whose headers name no head of its ckey"
				}
				if err == nil || !logged {
					t.Errorf("the unnamed key was not counted (%v) and logged (%t)", err, logged)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			collectionDeleted(t, r, key, "72h")
		})
	}
}

func TestAHeadlessDeleteMeetsANewHead(t *testing.T) {
	for _, storeFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "store_first", false: "delete_first"}[storeFirst], func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			hold := newStepHold("$KV." + native.ContextRecordsBucket + "." + collectionTopic(t, contextIDOf(t, rigSession, 0), alphaTopic))
			a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{BucketWriting: hold.at}})
			c := r.contextOf(1, rigSession, 0)
			head, _ := native.ContextHeadKeySubject(c.sid, c.ctx)
			key, revision := headlessText(t, r, c, alphaTopic, contextHeadHeader, head)
			clock.advance(73 * time.Hour)
			collector := passCollector(a)
			var once atomic.Bool
			var done <-chan asked[registrationReply]
			catchup.SetCollectorDeletesForTest(collector, func(_ context.Context, subject string) {
				if subject != hold.subject || !once.CompareAndSwap(false, true) {
					return
				}
				r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, 0)
				if storeFirst {
					c.registered(alphaTopic)
					return
				}
				request := acknowledged(t, c, alphaTopic)
				hold.arm()
				done = askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, request))
				testwait.Receive(t, "step two's store after reading the old text", hold.reached)
			})
			collectionPass(t, collector)
			if !storeFirst {
				hold.let()
				answer := testwait.Receive(t, "the registration after the delete", done)
				if answer.answer.Result == nil {
					t.Fatalf("the registration answered %+v", answer)
				}
			}
			msg := collectionPresent(t, r, key)
			if !once.Load() || msg.Sequence <= revision || !bytes.Equal(msg.Data, []byte(alphaTopic)) {
				t.Fatalf("the registration lost the old bytes: %+v, delete reached %t", msg, once.Load())
			}
			headKeysPresent(t, r, c.sid, c.ctx)
		})
	}
}

func TestAHiddenHeadRefusesAnOrphanDeleteAndTheNextPassMeetsIt(t *testing.T) {
	for _, path := range []string{"orphan_scan", "context_pass", "orphan_follower_index", "orphan_pattern_index", "orphan_follower_index_fence_withheld"} {
		t.Run(path, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			seam := &guardSeam{}
			var hidden atomic.Bool
			var head string
			a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{
				GuardReads: seam.api,
				HeadsListing: func(_ context.Context, sid string, list func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
					status, err := list()
					if hidden.Load() && sid == "" && path != "context_pass" {
						status.Subjects = nil
					}
					return status, err
				},
				EvidenceStatus: func(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
					if hidden.Load() && subject == head {
						status.Subjects = nil
					}
					return status, nil
				},
			}})
			c := r.contextOf(1, rigSession, 0)
			topic := alphaTopic
			if path == "orphan_pattern_index" {
				topic = patternTopic
			}
			c.registered(topic)
			landedHead(t, r, c)
			head = catchuptest.HeadKey(t, c.sid, c.ctx)
			current := r.writer.Head(c.sid, c.ctx).Revision
			key := collectionTopic(t, c.ctx, topic)
			text := collectionPresent(t, r, key)
			if strings.HasPrefix(path, "orphan_follower_index") || path == "orphan_pattern_index" {
				follower, pattern := indexKeysOf(t, c, topic, path == "orphan_pattern_index")
				key = follower
				if path == "orphan_pattern_index" {
					key = pattern
				}
			}
			before := collectionPresent(t, r, key)
			fence := collectionPresent(t, r, fenceKeyOf(t, c.sid))
			published := a.count(t, fenceSubject(t, c.sid))
			clock.advance(73 * time.Hour)
			var script []guardStep
			for range 64 {
				script = append(script, notListedAnswer)
			}
			seam.arm(head, script...)
			operator := &bus.Client{Conn: r.operator}
			answer := func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if !hidden.Load() || read.Stream != catchuptest.ContextRecordsStream {
					return leader()
				}
				if read.Subject == head && read.Seq == 0 {
					return bus.SubjectMessage{}, noMessage
				}
				msg, err := leader()
				for read.Seq != 0 && err == nil && msg.Subject == head {
					msg, err = operator.NextBySubject(testnats.Context(t), read.Stream, read.Subject, msg.Sequence+1)
				}
				return msg, err
			}
			restoreScan := catchup.AnswerStoreReadsForTest(a.service, answer)
			t.Cleanup(restoreScan)
			restorePinned := answerPinnedReads(t, a, answer)
			hidden.Store(true)
			collector := passCollector(a)
			if path == "context_pass" {
				p, err := collector.ScanContext(testnats.Context(t), c.sid, c.ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := p.Prove(testnats.Context(t)); err != nil {
					t.Fatal(err)
				}
				if err := p.Collect(testnats.Context(t)); err == nil {
					t.Error("the pass accepted the hidden head's absence instead of its refused fence")
				}
			} else if path == "orphan_follower_index_fence_withheld" {
				send := a.pinned.Withhold(fenceSubject(t, c.sid), "")
				defer send.Drop()
				done := make(chan error, 1)
				go func() { done <- collector.Pass(testnats.Context(t)) }()
				awaitHeld(t, "the hidden head's unanswered orphan fence at the pinned proxy", send, done)
				if kept := collectionPresent(t, r, key); kept.Sequence != before.Sequence || !bytes.Equal(kept.Data, before.Data) {
					t.Errorf("the needed index moved while its orphan fence was unanswered: %+v", kept)
				}
				if kept := collectionPresent(t, r, collectionTopic(t, c.ctx, topic)); kept.Sequence != text.Sequence || !bytes.Equal(kept.Data, text.Data) {
					t.Errorf("the needed text moved while its orphan fence was unanswered: %+v", kept)
				}
				if err := testwait.Receive(t, "the pass whose hidden-head fence gets no answer", done); err != nil {
					t.Fatal(err)
				}
				send.Drop()
			} else {
				collectionPass(t, collector)
			}
			if n := a.count(t, fenceSubject(t, c.sid)) - published; n == 0 {
				t.Error("the collector published no conditional read fence for the hidden head")
			}
			if kept := collectionPresent(t, r, key); kept.Sequence != before.Sequence || !bytes.Equal(kept.Data, before.Data) {
				t.Errorf("the deposed server's absent head lost the needed key: before %+v, after %+v", before, kept)
			}
			if kept := collectionPresent(t, r, collectionTopic(t, c.ctx, topic)); kept.Sequence != text.Sequence || !bytes.Equal(kept.Data, text.Data) {
				t.Errorf("the deposed server's absent head lost the needed text: before %+v, after %+v", text, kept)
			}
			if kept := collectionPresent(t, r, fenceKeyOf(t, c.sid)); kept.Sequence != fence.Sequence {
				t.Errorf("the hidden head's failed fence moved the read-fence key from %d to %d", fence.Sequence, kept.Sequence)
			}
			if got := r.writer.Head(c.sid, c.ctx).Revision; got != current {
				t.Errorf("the hidden head moved from %d to %d", current, got)
			}
			hidden.Store(false)
			seam.arm(head)
			restorePinned()
			restoreScan()
			collectionPass(t, collector)
			if refreshed := collectionPresent(t, r, key); refreshed.Sequence <= before.Sequence || !bytes.Equal(refreshed.Data, before.Data) {
				t.Errorf("the next pass did not refresh the needed key: %+v", refreshed)
			}
			registeredTail(t, "the context after its head reads again", c.tailCheck())
		})
	}
}

func TestAnUnacknowledgedOrphanFenceKeepsTheKeyUntilTheNextPass(t *testing.T) {
	for _, path := range []string{"orphan_scan", "context_pass"} {
		t.Run(path, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			head := catchuptest.HeadKey(t, c.sid, c.ctx)
			key, revision := headlessText(t, r, c, alphaTopic, contextHeadHeader, head)
			clock.advance(73 * time.Hour)
			collector := passCollector(a)
			collect := collector.Pass
			if path == "context_pass" {
				p, err := collector.ScanContext(testnats.Context(t), c.sid, c.ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := p.Prove(testnats.Context(t)); err != nil {
					t.Fatal(err)
				}
				collect = p.Collect
			}
			send := a.pinned.Withhold(fenceSubject(t, c.sid), "")
			defer send.Drop()
			done := make(chan error, 1)
			go func() { done <- collect(testnats.Context(t)) }()
			awaitHeld(t, "the orphan's read fence at the pinned proxy", send, done)
			next := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq + 1
			ack := a.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, next)
			defer ack.Drop()
			send.Release()
			awaitHeld(t, "the stored orphan fence's acknowledgement at the pinned proxy", ack, done)
			unacknowledged := requireFenceOver(t, r, c, 0).Sequence
			if unacknowledged != next {
				t.Fatalf("the unacknowledged fence was stored at %d, want %d", unacknowledged, next)
			}
			if kept := collectionPresent(t, r, key); kept.Sequence != revision || !bytes.Equal(kept.Data, []byte(alphaTopic)) {
				t.Errorf("the orphan moved before the fence was acknowledged: %+v", kept)
			}
			err := testwait.Receive(t, "the collector after its read-fence acknowledgement is withheld", done)
			ack.Drop()
			if path == "context_pass" {
				if err == nil {
					t.Error("the pass accepted an unacknowledged orphan fence")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if kept := collectionPresent(t, r, key); kept.Sequence != revision || !bytes.Equal(kept.Data, []byte(alphaTopic)) {
				t.Errorf("the unacknowledged fence moved the orphan from %d to %+v", revision, kept)
			}
			var deleted atomic.Bool
			catchup.SetCollectorDeletesForTest(collector, func(_ context.Context, subject string) {
				if subject != "$KV."+native.ContextRecordsBucket+"."+key {
					return
				}
				deleted.Store(true)
				if fence := requireFenceOver(t, r, c, 0); fence.Sequence <= unacknowledged {
					t.Errorf("the next pass deleted the orphan under the earlier unacknowledged fence at %d: %+v", unacknowledged, fence)
				}
			})
			collectionPass(t, collector)
			collectionDeleted(t, r, key, "72h")
			if !deleted.Load() {
				t.Error("the next pass did not meet the retained orphan for deletion")
			}
			collectionPass(t, collector)
			fence := collectionDeleted(t, r, fenceKeyOf(t, c.sid), "72h")
			reads := recordReads(t, r, a)
			collectionPass(t, collector)
			if kept := collectionDeleted(t, r, fenceKeyOf(t, c.sid), "72h"); kept.Sequence != fence.Sequence {
				t.Errorf("a later pass rewrote the collected read-fence key from %d to %d", fence.Sequence, kept.Sequence)
			}
			for _, filter := range reads.requestFilters(t) {
				if filter == "$KV."+native.ContextRecordsBucket+".h."+rigSession+".*" {
					t.Errorf("a later pass visited the session after its read-fence key was collected: %s", filter)
				}
			}
		})
	}
}
