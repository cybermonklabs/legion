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
