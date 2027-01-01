//go:build testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func privateExpiryRig(t *testing.T) (*privateRig, *expiryRig) {
	t.Helper()
	access := newPrivateRigWith(t, privateRigOptions{url: expiryURL(t), clock: newAheadClock()})
	access.relays.clearOwned(nil)
	rig := expiryRigOn(t, access.relayRig)
	token := access.namedToken(privIntruder, "INFRA")
	rig.send = func(t *testing.T, body string) *httptest.ResponseRecorder {
		t.Helper()
		return access.call(t, http.MethodPost, token, "/v1/interests/subscribe", body)
	}
	rig.join(t, privIntruder)
	return access, rig
}

func (r *expiryRig) loseUnseen(t *testing.T) uint64 {
	t.Helper()
	r.storeBeside(t)
	gone := r.storeBeside(t)
	r.ageOut(t, gone)
	return gone
}

func (r *expiryRig) awaitReport(t *testing.T, sessions int) {
	t.Helper()
	testwait.Eventually(t, "the relay's run to judge the session's notice", func() bool {
		record, held := r.deps.known.Get(r.sessionID)
		return held && record.Expiry != nil && len(record.Expiry.Reports) > 0
	})
	r.awaitStartsJudged(t, sessions)
}

// awaitNoticeFrame stores mail until a frame carries a notice: no frame waits for the judgement at the relay's start.
func (r *expiryRig) awaitNoticeFrame(t *testing.T, standIn *sessionStandIn) relayedFrame {
	t.Helper()
	for range 100 {
		r.store(t, r.inbox())
		if frame := standIn.receive(t, 1)[0]; frame.msg.Header.Get(bus.RelayHeaderGap) == "true" {
			return frame
		}
	}
	t.Fatal("none of 100 frames carries the notice")
	return relayedFrame{}
}

func TestTheFrontsGapIsKeptForAHostThatConfirmsUntilItDoes(t *testing.T) {
	t.Parallel()
	t.Run("a host that confirms", func(t *testing.T) {
		t.Parallel()
		rig := newExpiryRig(t)
		back := expiryReturn{resume: &rig.resume}
		first := rig.loseUnseen(t)
		told := rig.requireFront(t, "with the walk behind the front", back, first)
		second := rig.loseUnseen(t)
		back.epoch = "epoch-2"
		rig.requireFront(t, "after the client restarted and more mail left", back, first)
		rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
		rig.takes(t)
		back.resume = &first
		rig.requireFront(t, "at the next resume point, for the mail that left since", back, second)
	})
	t.Run("a host that does not", func(t *testing.T) {
		t.Parallel()
		rig := newExpiryRig(t)
		back := expiryReturn{resume: &rig.resume}
		rig.loseUnseen(t)
		if answer := rig.comeBack(t, back); !answer.gap || answer.key != nil {
			t.Fatalf("the answer to a host that confirms nothing is %s, want a gap with no key", answer.raw)
		}
		rig.requireGaps(t, "at the same resume point", back, false, false)
	})
}

func TestAQuietHostThatConfirmsWhileTheWalkIsBehindIsToldOnce(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	back := expiryReturn{resume: &rig.resume}
	told := rig.requireFront(t, "when the front first passes it", back, rig.loseUnseen(t))
	rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
	for range 3 {
		rig.loseUnseen(t)
		rig.requireNoLoss(t, "at a heartbeat with the same resume point, after the front moved again", back)
	}
}

func TestAConfirmedFrontGapLeavesAForbiddenLossToBeTold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		gone func(t *testing.T, rig *expiryRig, forbidden uint64) uint64
	}{
		{"before the last message that left", func(t *testing.T, rig *expiryRig, _ uint64) uint64 { return rig.loseUnseen(t) }},
		{"that is the last message that left", func(t *testing.T, rig *expiryRig, forbidden uint64) uint64 {
			rig.ageOut(t, forbidden)
			rig.writePlace(t, func(walk *session.ExpiryWalk) { walk.KnownFrom = forbidden + 1 })
			return forbidden
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			access, rig := privateExpiryRig(t)
			back := expiryReturn{resume: &rig.resume}
			forbidden := rig.storeProjectMail(t, "PRIV")
			rig.pass(t, walkedAge)
			access.makePrivate(t, "PRIV")
			front := rig.requireFront(t, "with the loss forbidden", back, row.gone(t, rig, forbidden))
			rig.requireNoLoss(t, "at the confirmation", back.confirming(front))
			access.makePublic(t, "PRIV")
			rig.takes(t)
			told := rig.requireLoss(t, "once the loss is permitted again", back, forbidden)
			if *told == *front {
				t.Fatalf("the loss is told under %+v, which the host has confirmed, so it shows nothing", *told)
			}
			rig.requireNoLoss(t, "at its confirmation", back.confirming(told))
		})
	}
}

func loseBehindAnothersMail(t *testing.T) (*expiryRig, uint64, expiryReturn) {
	t.Helper()
	rig := newExpiryRig(t)
	beside := rig.storeBeside(t)
	lost := rig.store(t, rig.inbox())
	if beside != rig.resume+1 || lost != beside+1 {
		t.Fatalf("UNKNOWN: another session's message is at %d and the lost one at %d, want both in a row behind the session's position %d", beside, lost, rig.resume)
	}
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)
	rig.writePlace(t, func(walk *session.ExpiryWalk) { walk.KnownFrom = lost + 1 })
	return rig, lost, expiryReturn{resume: &rig.resume}
}

func TestALossToldByItsNumberIsNotToldAgainByTheFront(t *testing.T) {
	t.Parallel()
	type step func(t *testing.T, rig *expiryRig, back *expiryReturn)
	takes := func(t *testing.T, rig *expiryRig, _ *expiryReturn) {
		t.Helper()
		rig.takes(t)
	}
	stops := func(t *testing.T, rig *expiryRig, back *expiryReturn) {
		t.Helper()
		rig.leave(t)
		back.epoch = "epoch-2"
	}
	for _, row := range []struct {
		name            string
		again           bool
		unconfirmed, at step
	}{
		{"after the session's next answer", false, nil, takes},
		{"after the session's next answer, where a registration had repeated the notice", true, nil, takes},
		{"after the session's next answer, where it had stopped before the confirmation", true, stops, takes},
		{"at the return after a stop", false, nil, stops},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, lost, back := loseBehindAnothersMail(t)
			told := rig.requireLoss(t, "with no resume point", expiryReturn{}, lost)
			if named, want := rig.reported(t, rig.sessionID, *told), []session.ExpiryKey{{StreamID: rig.streamID(t), Sequence: lost}}; !slices.Equal(named, want) {
				t.Fatalf("UNKNOWN: the notice %+v names %+v, want the lost message alone, %+v", *told, named, want)
			}
			if row.unconfirmed != nil {
				row.unconfirmed(t, rig, &back)
			}
			if row.again {
				if again := rig.requireLoss(t, "with a resume point before the loss, unconfirmed", back, lost); *again != *told {
					t.Fatalf("the unconfirmed loss is told under %+v, want %+v", *again, *told)
				}
			}
			rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
			row.at(t, rig, &back)
			rig.requireNoLoss(t, row.name, back)
			gone := rig.loseUnseen(t)
			front := rig.requireFront(t, "after more mail left unseen", back, gone)
			rig.requireNoLoss(t, "at the front gap's confirmation", back.confirming(front))
			rig.takes(t)
			rig.requireNoLoss(t, "after the answer behind that", back)
		})
	}
	t.Run("to a host that confirms nothing", func(t *testing.T) {
		t.Parallel()
		rig, _, back := loseBehindAnothersMail(t)
		rig.requireGaps(t, "with no resume point", expiryReturn{}, true)
		rig.requireGaps(t, "with a resume point before the loss", back, false, false)
		rig.loseUnseen(t)
		rig.requireGaps(t, "after more mail left unseen", back, true, false)
	})
}

func TestANoticeGivenAgainCountsForNothingThatLeftSinceItsFirstTelling(t *testing.T) {
	t.Parallel()
	rig, lost, back := loseBehindAnothersMail(t)
	told := rig.requireLoss(t, "with no resume point", expiryReturn{}, lost)
	gone := rig.loseUnseen(t)
	if again := rig.requireLoss(t, "after more mail left unseen, with the notice unconfirmed", back, lost); *again != *told {
		t.Fatalf("the unconfirmed loss is told under %+v, want %+v, for which its client shows nothing more", *again, *told)
	}
	rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
	rig.takes(t)
	front := rig.requireFront(t, "after the session's next answer, for the mail that left since the first telling", back, gone)
	rig.requireNoLoss(t, "at the front gap's confirmation", back.confirming(front))
}

func TestAStartWhoseJudgementReadsALaterFrontCountsForWhatItsFrameTold(t *testing.T) {
	t.Parallel()
	reads := &knownLeaderReads{}
	t.Cleanup(reads.disarm)
	rig := unwalkedExpiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(reads.wrap))
	reads.open(t, rig.url)
	rig.pass(t, 0)
	rig.join(t, expirySession)
	rig.requireNoLoss(t, "before any mail left", expiryReturn{})
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", lost)
	gone, later := rig.storeBeside(t), rig.storeBeside(t)
	rig.deleteThrough(t, gone)
	moves := sync.OnceFunc(func() {
		if err := rig.harness.client.JS().DeleteMsg(bus.Stream, later); err != nil {
			t.Errorf("remove the message at %d between the relay's start and its judgement: %v", later, err)
		}
	})
	reads.arm(rig.sessionID, func(context.Context, int) error {
		if readBy("judgeExpiryNotice") {
			moves()
		}
		return nil
	}, nil)
	standIn := rig.attach(t, answerDone)
	next := rig.store(t, rig.inbox())
	frame := standIn.receive(t, 1)[0]
	told := rig.requireFrameNames(t, frame, rig.frontKey(t, gone))
	rig.awaitStartJudged(t)
	if judged := rig.readExpiry(t, rig.sessionID).Judged.Sequence; judged != later {
		t.Fatalf("UNKNOWN: the judgement at the relay's start read that the stream lost everything through %d, want through %d, past the frame's %d", judged, later, gone)
	}
	awaitAcked(t, rig.consumers, rig.sessionID, next)
	standIn.close()
	rig.relays.clearOwned(nil)
	rig.takes(t)
	back := expiryReturn{resume: &rig.resume}
	front := rig.requireFront(t, "at the confirmation of the frame's notice, for the mail that left after it", back.confirming(&told), later)
	rig.requireNoLoss(t, "at the later gap's confirmation", back.confirming(front))
}

func TestAStartAfterALossHasAKeyThatNoWaitingNoticeCountsFor(t *testing.T) {
	t.Parallel()
	rig, lost, _ := loseBehindAnothersMail(t)
	rig.requireLoss(t, "after the loss", expiryReturn{}, lost)
	streamID, made := rig.streamID(t), time.Now()
	for first, want := range map[uint64]session.ExpiryKey{lost + 1: *session.StartKey(streamID, made), lost + 2: rig.frontKey(t, lost+1)} {
		if key := rig.relays.clampedKey(rig.sessionID, streamID, first, made); key == nil || *key != want {
			t.Errorf("beside a notice told with the stream's first message at %d, a start at %d has the key %+v, want %+v", lost+1, first, key, want)
		}
	}
}

func TestARegistrationThatConfirmsTheFrontsGapIsNotToldItAgain(t *testing.T) {
	t.Parallel()
	t.Run("on the full path", func(t *testing.T) {
		t.Parallel()
		rig := newExpiryRig(t)
		standIn := rig.attach(t, answerDone)
		rig.store(t, rig.inbox())
		rig.finish(t, standIn)
		gone := rig.storeBeside(t)
		rig.leave(t)
		rig.ageOut(t, gone)
		told := rig.requireFront(t, "at the return with no resume point", expiryReturn{}, gone)
		_, generation := rig.deps.consumers.registrations.get(rig.sessionID)
		back := expiryReturn{epoch: "epoch-2", resume: &rig.resume}
		rig.requireNoLoss(t, "at the registration that confirms it, with a resume point before the front", back.confirming(told))
		if _, after := rig.deps.consumers.registrations.get(rig.sessionID); after == generation {
			t.Fatal("UNKNOWN: the registration took the unchanged path, want the full one")
		}
	})
	t.Run("on the unchanged path", func(t *testing.T) {
		t.Parallel()
		rig := newExpiryRig(t)
		back := expiryReturn{resume: &rig.resume}
		rig.attach(t, answerDone)
		rig.requireNoLoss(t, "at the first registration under the term, before any mail left", back)
		rig.requireNoLoss(t, "at the one that the listener keeps, before any mail left", back)
		_, generation := rig.deps.consumers.registrations.get(rig.sessionID)
		gone, streamID := rig.loseUnseen(t), rig.streamID(t)
		told := lossKey{StreamID: "a-frame's-report", Sequence: 1}
		if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
			record.Expiry.Notices = []session.ExpiryKey{{StreamID: session.FrontKeyStream(streamID), Sequence: gone}}
			record.Expiry.Reports = []session.ExpiryReport{{Key: session.ExpiryKey(told), Notices: record.Expiry.Notices}}
			return nil
		}); err != nil {
			t.Fatalf("record the notice that a frame told: %v", err)
		}
		rig.deps.consumers.heldStream.Store(&heldStreamFront{streamID: streamID, firstSeq: gone + 1})
		rig.requireNoLoss(t, "at the heartbeat that confirms it", back.confirming(&told))
		if _, after := rig.deps.consumers.registrations.get(rig.sessionID); after != generation {
			t.Fatal("UNKNOWN: the registration took the full path, want the unchanged one")
		}
	})
}

func TestAFrontGapFoundByTheConsumersCreateIsNamedByThatRead(t *testing.T) {
	t.Parallel()
	var reads atomic.Int64
	var expire atomic.Pointer[func()]
	url := expiryURL(t)
	streamReads := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream, func(request []byte) ([]byte, error) {
		if between := expire.Load(); between != nil && reads.Add(1) == 2 {
			(*between)()
		}
		return request, nil
	})
	relay := newRelayRigUnownedOn(t, relayRigClient(t, url, bus.WithKeepInterval(backgroundReadsHeld)), before(t, url, streamReads.URL()), relayPauseFirst, relayPauseMax)
	relay.url = url
	rig := expiryRigOn(t, relay)
	rig.join(t, expirySession)
	standIn := rig.attach(t, answerDone)
	rig.store(t, rig.inbox())
	rig.finish(t, standIn)
	first, second := rig.storeBeside(t), rig.storeBeside(t)
	rig.leave(t)
	rig.ageOut(t, first)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream beside the listener's connection: %v", err)
	}
	purge := func() {
		if err := js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: second + 1}); err != nil {
			t.Errorf("remove the messages through %d between two reads of one registration: %v", second, err)
		}
	}
	expire.Store(&purge)
	told := rig.requireFront(t, "at a return whose consumer is created after more mail left", expiryReturn{}, second)
	expire.Store(nil)
	if reads.Load() < 2 {
		t.Fatalf("UNKNOWN: the registration read the stream %d times, want a read before its consumer's create and one at it", reads.Load())
	}
	rig.requireNoLoss(t, "at the confirmation, with a resume point before the front", expiryReturn{epoch: "epoch-2", resume: &rig.resume}.confirming(told))
}

func TestAFrontGapWhoseNoticeCouldNotBeKeptIsToldByTheNextAnswer(t *testing.T) {
	t.Parallel()
	for _, unchanged := range []bool{false, true} {
		t.Run(fmt.Sprintf("on the unchanged path: %t", unchanged), func(t *testing.T) {
			t.Parallel()
			probe := &bucketWriteProbe{}
			rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
			rig.join(t, expirySession)
			back := expiryReturn{resume: &rig.resume}
			if unchanged {
				rig.attach(t, answerDone)
				rig.requireNoLoss(t, "at the first registration under the term, before any mail left", back)
				rig.requireNoLoss(t, "at the one that the listener keeps, before any mail left", back)
			}
			_, generation := rig.deps.consumers.registrations.get(rig.sessionID)
			gone := rig.loseUnseen(t)
			if unchanged {
				rig.deps.consumers.heldStream.Store(&heldStreamFront{streamID: rig.streamID(t), firstSeq: gone + 1})
			}
			writes := 0
			probe.set(func() {
				probe.beforeSend = func(_, key string) error {
					if key != rig.sessionID {
						return nil
					}
					if writes++; writes == 1 {
						return errWalkEnded
					}
					return nil
				}
			})
			back.confirms = true
			answer := rig.comeBack(t, back)
			probe.set(func() { probe.beforeSend = nil })
			if writes != 1 {
				t.Fatalf("UNKNOWN: the registration wrote the session's record %d times, want the notice's write alone", writes)
			}
			if _, after := rig.deps.consumers.registrations.get(rig.sessionID); unchanged && after != generation {
				t.Fatal("UNKNOWN: the registration took the full path, want the unchanged one")
			}
			if answer.gap {
				t.Errorf("the registration whose notice could not be kept answers %s, want no gap, since the next one tells it", answer.raw)
			}
			told := rig.requireFront(t, "at the next registration", back, gone)
			rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
		})
	}
}

// beatWrites lets another writer store the record of sessionID again before each of the first n writes of it that go
// through probe, and counts those writes.
func beatWrites(t *testing.T, url string, probe *bucketWriteProbe, sessionID string, n int64) *atomic.Int64 {
	t.Helper()
	other, writes := openKnownBucket(t, url), new(atomic.Int64)
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key != sessionID || writes.Add(1) > n {
				return nil
			}
			return putStoredAgain(other, key)
		}
	})
	return writes
}

func TestAStartWhoseRecordOthersWriteTellsItsLossesOnce(t *testing.T) {
	t.Parallel()
	probe := &bucketWriteProbe{}
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	rig.join(t, expirySession)
	rig.requireNoLoss(t, "before any mail left", expiryReturn{})
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", lost)
	gone := rig.storeBeside(t)
	// A purge would move the consumer past both.
	for _, sequence := range []uint64{lost, gone} {
		if err := rig.harness.client.JS().DeleteMsg(bus.Stream, sequence); err != nil {
			t.Fatalf("remove the message at %d from the stream's front: %v", sequence, err)
		}
	}

	writes := beatWrites(t, rig.url, probe, rig.sessionID, 5)
	standIn := rig.attach(t, answerReceived)
	rig.store(t, rig.inbox())
	frame := standIn.receive(t, 1)[0]
	rig.awaitStartJudged(t)
	if header := frame.msg.Header; header.Get(bus.RelayHeaderGap) != "true" {
		t.Fatalf("UNKNOWN: the first frame after the start carries the headers %v, want the front's gap", header)
	}
	if beaten := writes.Load(); beaten < 3 {
		t.Fatalf("UNKNOWN: the start wrote the session's record %d times, want each of its tries beaten", beaten)
	}
	front := rig.frontKey(t, gone)
	rig.requireNoLoss(t, "at the confirmation of the frame's notice, which came after both losses",
		expiryReturn{}.confirming(&lossKey{StreamID: front.StreamID, Sequence: front.Sequence}))
}

func TestAnAnswerWhoseRecordOthersWriteIsAcknowledgedAtOnce(t *testing.T) {
	t.Parallel()
	probe := &bucketWriteProbe{}
	rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(probe.wrap))
	rig.join(t, expirySession)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)
	rig.requireLoss(t, "after the loss", expiryReturn{resume: &rig.resume}, lost)
	standIn := rig.attach(t, nil)
	next := rig.store(t, rig.inbox())
	frame := standIn.receive(t, 1)[0]
	rig.awaitStartJudged(t)

	writes := beatWrites(t, rig.url, probe, rig.sessionID, 5)
	standIn.reply(frame, bus.RelayReplyDone)
	testwait.Eventually(t, "the answer's write to meet another writer three times", func() bool { return writes.Load() >= 3 })
	rig.awaitWorkAfterReplies(t)
	rig.relays.framesMu.Lock()
	held := len(rig.relays.heldAnswers[rig.sessionID])
	rig.relays.framesMu.Unlock()
	if held > 0 {
		t.Fatalf("the listener holds the answer to the message at %d until the server sends that message again, want it acknowledged", next)
	}
	awaitAcked(t, rig.consumers, rig.sessionID, next)
}

func TestALossTheSessionMayReadIsToldBesideAReportItMayNot(t *testing.T) {
	t.Parallel()
	for _, framed := range []bool{false, true} {
		t.Run(fmt.Sprintf("by a frame: %t", framed), func(t *testing.T) {
			t.Parallel()
			access, rig := privateExpiryRig(t)
			back := expiryReturn{resume: &rig.resume}
			lose := func(project string) uint64 {
				t.Helper()
				lost := rig.storeProjectMail(t, project)
				rig.pass(t, walkedAge)
				rig.ageOut(t, lost)
				return lost
			}
			silent := lose("PRIV")
			rig.requireLoss(t, "while PRIV is permitted", back, silent)
			access.makePrivate(t, "PRIV")
			permitted := lose("INFRA")
			rig.takes(t)
			if framed {
				standIn := rig.attach(t, answerDone)
				frame := rig.awaitNoticeFrame(t, standIn)
				rig.requireFrameNames(t, frame, rig.lossKeys(t, permitted)...)
				awaitAcked(t, rig.consumers, rig.sessionID, frame.seq)
				standIn.close()
				rig.relays.clearOwned(nil)
			}
			told := rig.requireLoss(t, "with PRIV forbidden", back, permitted)
			later := lose("PRIV")
			rig.requireLoss(t, "after a second loss of PRIV", back, permitted)
			rig.requireNoLoss(t, "at the permitted loss's confirmation, with PRIV forbidden", back.confirming(told))
			access.makePublic(t, "PRIV")
			told = rig.requireLoss(t, "with PRIV permitted again", back, silent)
			rig.takes(t)
			told = rig.requireLoss(t, "at the first loss's confirmation", back.confirming(told), later)
			rig.requireNoLoss(t, "at the last confirmation", back.confirming(told))
		})
	}
}

func TestWhatTheFrontTakesAfterItsNoticeIsToldOnceTogether(t *testing.T) {
	t.Parallel()
	restarts := func(t *testing.T, rig *expiryRig, back *expiryReturn) {
		rig.leave(t)
		back.epoch = "epoch-2"
	}
	killed := func(t *testing.T, rig *expiryRig, back *expiryReturn) {
		registry := rig.deps.registry
		testwait.Eventually(t, "the listener to mark the session whose host is gone as stopped", func() bool {
			gone := func(string) (bool, error) { return false, nil }
			if _, err := registry.Reap(testwait.Context(t), gone, interestLastWrite(registry), -store.InterestRefreshAge-time.Hour); err != nil {
				t.Fatalf("mark the session whose host is gone as stopped: %v", err)
			}
			row, held := registry.Cached(rig.sessionID)
			return held && row.Stopped
		})
		back.epoch = "epoch-2"
	}
	for _, row := range []struct {
		name       string
		reconnects int
		then       func(t *testing.T, rig *expiryRig, back *expiryReturn)
	}{
		{"at the session's start after a stop", 0, restarts},
		{"after two reconnects and the session's next message", 2, func(t *testing.T, rig *expiryRig, _ *expiryReturn) { rig.takes(t) }},
		{"after two reconnects and a stop", 2, restarts},
		{"at the session's start after its host was killed", 1, killed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			topic := "notifications.team.expiry-front"
			rig.join(t, "ses_expiry_front", topic)
			back := expiryReturn{resume: &rig.resume, topics: []string{topic}}
			told := rig.requireFront(t, "when the front first passes the session", back, rig.loseUnseen(t))
			rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
			for range row.reconnects {
				rig.loseUnseen(t)
				rig.requireNoLoss(t, "at a reconnect after the front moved again, with no message taken since the notice", back)
			}
			gone := rig.loseUnseen(t)
			row.then(t, rig, &back)
			told = rig.requireFront(t, row.name, back, gone)
			rig.requireNoLoss(t, "at the second confirmation", back.confirming(told))
			rig.requireNoLoss(t, "at the registration after that", back)
		})
	}
}

func TestAQuietSessionHearsNothingMoreWhereTheWalkHasSeenWhatLeft(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	back := expiryReturn{resume: &rig.resume}
	told := rig.requireFront(t, "when the front first passes the session", back, rig.loseUnseen(t))
	rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
	for start := 2; start <= 5; start++ {
		seen := rig.storeBeside(t)
		rig.storeBeside(t)
		rig.pass(t, walkedAge)
		rig.ageOut(t, seen)
		rig.leave(t)
		back.epoch = fmt.Sprintf("epoch-%d", start)
		rig.requireNoLoss(t, fmt.Sprintf("at start %d, with only others' mail gone and the walk past it", start), back)
	}
}

func TestARegistrationSentAgainAfterALostAnswerTellsTheSameNotice(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	back := expiryReturn{resume: &rig.resume}
	gone := rig.loseUnseen(t)
	first := rig.requireFront(t, "at the registration whose answer is lost", back, gone)
	if again := rig.requireFront(t, "at the same registration", back, gone); *again != *first {
		t.Fatalf("the same registration tells the notice %+v, want %+v, which its host may have shown", *again, *first)
	}
	rig.requireNoLoss(t, "at the confirmation", back.confirming(first))
	rig.requireNoLoss(t, "at the registration after that", back)
}

func TestAFrontGapBesideAReportThatCannotBeToldIsToldOnce(t *testing.T) {
	t.Parallel()
	access, rig := privateExpiryRig(t)
	back := expiryReturn{resume: &rig.resume, confirms: true}
	lost := rig.storeProjectMail(t, "PRIV")
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)
	told := rig.requireLoss(t, "while PRIV is permitted", back, lost)
	access.makePrivate(t, "PRIV")
	gone := rig.loseUnseen(t)
	front := rig.requireFront(t, "with the loss forbidden and more mail gone unseen", back, gone)
	rig.requireNoLoss(t, "at the front gap's confirmation", back.confirming(front))
	access.makePublic(t, "PRIV")
	if again := rig.requireLoss(t, "with PRIV permitted again", back, lost); *again != *told {
		t.Fatalf("the loss is told under %+v, want the key it was told under before, %+v", *again, *told)
	}
	rig.requireNoLoss(t, "at the loss's confirmation", back.confirming(told))
	rig.requireNoLoss(t, "at the next heartbeat", back)
}

func TestAReportStaysWhileItsSessionMayNotReadItsLoss(t *testing.T) {
	t.Parallel()
	access, rig := privateExpiryRig(t)
	back := expiryReturn{resume: &rig.resume}
	lose := func() uint64 {
		t.Helper()
		lost := rig.storeProjectMail(t, "PRIV")
		rig.pass(t, walkedAge)
		rig.ageOut(t, lost)
		return lost
	}
	told := rig.requireLoss(t, "while PRIV is permitted", back, lose())
	access.makePrivate(t, "PRIV")
	rig.requireNoLoss(t, "with PRIV forbidden", back)
	second := lose()
	rig.requireNoLoss(t, "after a second loss, with PRIV forbidden", back)
	access.makePublic(t, "PRIV")
	rig.requireNoLoss(t, "at the first notice's confirmation, with PRIV permitted again", back.confirming(told))
	rig.takes(t)
	told = rig.requireLoss(t, "once the session has taken a message", back, second)
	rig.requireNoLoss(t, "at the second notice's confirmation", back.confirming(told))
}

func TestAFrameCarriesNoNoticeOfALossItsSessionMayNoLongerRead(t *testing.T) {
	t.Parallel()
	access, rig := privateExpiryRig(t)
	back := expiryReturn{resume: &rig.resume}
	rig.requireNoLoss(t, "before the loss", back)
	lost := rig.storeProjectMail(t, "PRIV")
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)
	standIn := rig.attach(t, answerDone)
	rig.awaitReport(t, 1)
	access.makePrivate(t, "PRIV")
	rig.storeProjectMail(t, "INFRA")
	requireFrameWithoutGap(t, standIn.receive(t, 1)[0])
	access.makePublic(t, "PRIV")
	rig.requireLoss(t, "once PRIV is permitted again", back, lost)
}

func TestALossForbiddenWhileItsReportIsToldAgainIsToldOnceItMayBeRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		forbid func(t *testing.T, access *privateRig, rig *expiryRig, lost []session.ExpiryKey)
	}{
		{"after an answer that was lost", func(t *testing.T, access *privateRig, rig *expiryRig, lost []session.ExpiryKey) {
			answer := rig.comeBack(t, expiryReturn{resume: &rig.resume, confirms: true})
			if answer.key == nil {
				t.Fatalf("UNKNOWN: the answer that is lost told no loss: %s", answer.raw)
			}
			if named := rig.reported(t, rig.sessionID, *answer.key); !slices.Equal(named, lost) {
				t.Fatalf("UNKNOWN: the answer that is lost named %+v, want %+v", named, lost)
			}
			access.makePrivate(t, "PRIV")
		}},
		{"before a first frame", func(t *testing.T, access *privateRig, rig *expiryRig, _ []session.ExpiryKey) {
			standIn := rig.attach(t, answerDone)
			rig.awaitReport(t, 1)
			access.makePrivate(t, "PRIV")
			rig.storeProjectMail(t, "INFRA")
			frame := standIn.receive(t, 1)[0]
			requireFrameWithoutGap(t, frame)
			awaitAcked(t, rig.consumers, rig.sessionID, frame.seq)
			standIn.close()
			rig.relays.clearOwned(nil)
		}},
		{"before a frame that is sent again", func(t *testing.T, access *privateRig, rig *expiryRig, lost []session.ExpiryKey) {
			fake := clocktest.New(rig.now())
			rig.relays.clock = fake
			standIn := rig.attach(t, func(relayedFrame) []string { return nil })
			rig.awaitReport(t, 1)
			rig.storeProjectMail(t, "INFRA")
			frame := standIn.receive(t, 1)[0]
			rig.requireFrameNames(t, frame, lost...)
			awaitSessionConsumerStored(t, rig.harness.client.Conn, rig.sessionID)
			backoff := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
			access.makePrivate(t, "PRIV")
			fake.Set(backoff)
			resent := standIn.receive(t, 1)[0]
			if resent.seq != frame.seq || resent.msg.Reply != frame.msg.Reply {
				t.Fatalf("UNKNOWN: the copy after the pause is %d on %s, want the probe's resend of %d on %s", resent.seq, resent.msg.Reply, frame.seq, frame.msg.Reply)
			}
			requireFrameWithoutGap(t, resent)
			standIn.close()
			rig.relays.clearOwned(nil)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			access, rig := privateExpiryRig(t)
			back := expiryReturn{resume: &rig.resume}
			rig.requireNoLoss(t, "before the losses", back)
			permitted, forbidden := rig.storeProjectMail(t, "INFRA"), rig.storeProjectMail(t, "PRIV")
			rig.pass(t, walkedAge)
			rig.ageOut(t, permitted)
			rig.ageOut(t, forbidden)
			streamID := rig.streamID(t)
			row.forbid(t, access, rig, []session.ExpiryKey{{StreamID: streamID, Sequence: permitted}, {StreamID: streamID, Sequence: forbidden}})
			told := rig.requireLoss(t, "with PRIV forbidden", back, permitted)
			if named := rig.reported(t, rig.sessionID, *told); slices.Contains(named, session.ExpiryKey{StreamID: streamID, Sequence: forbidden}) {
				t.Errorf("with PRIV forbidden, the notice %+v names %+v, want no loss that the session may not read", *told, named)
			}
			rig.requireNoLoss(t, "at its confirmation, with PRIV forbidden", back.confirming(told))
			access.makePublic(t, "PRIV")
			rig.takes(t)
			again := rig.requireLoss(t, "with PRIV permitted again", back, forbidden)
			if *again == *told {
				t.Errorf("the loss is told under %+v, which the host has confirmed, so it shows nothing", *again)
			}
			rig.requireNoLoss(t, "at the last confirmation", back.confirming(again))
		})
	}
}

// The notice of a start's gap is chosen once, with the report that names it. Where the walk covers
// that gap before the first frame, the frame tells none: not an earlier start's gap in its place,
// which no report names and which waits for the next start. The host confirms nothing, since to one
// that does, the start's standing report tells the earlier gap too. Control: a frame that chooses
// anew tells that one.
func TestAFrameTellsNoOtherGapWhereTheWalkCoversItsStarts(t *testing.T) {
	t.Parallel()
	rig := expiryRigOn(t, expiryRelay(t))
	var last uint64
	for range 3 {
		last = rig.storeBeside(t)
	}
	rig.join(t, expirySession)
	rig.comeBack(t, expiryReturn{})
	gone := rig.storeBeside(t)
	for seq := uint64(1); seq <= gone; seq++ {
		if err := rig.harness.client.JS().DeleteMsg(bus.Stream, seq); err != nil {
			t.Fatalf("remove the message at %d from the stream's front: %v", seq, err)
		}
	}
	standIn := rig.attach(t, answerDone)
	rig.awaitReport(t, 1)
	chosen := session.ExpiryKey{StreamID: session.FrontKeyStream(rig.streamID(t)), Sequence: gone}
	if record, _ := rig.deps.known.Get(rig.sessionID); len(record.Expiry.Reports) != 1 || record.Expiry.Reports[0].Key != chosen {
		t.Fatalf("UNKNOWN: the record names the reports %+v, want its start's gap alone, %+v", record.Expiry.Reports, chosen)
	}
	earlier := relayStartGap{position: 0, first: 2}
	held := func(change func(record *relayRecord)) (gaps []relayStartGap) {
		rig.relays.framesMu.Lock()
		defer rig.relays.framesMu.Unlock()
		for record := range rig.relays.records {
			if record.sessionID == rig.sessionID {
				change(record)
				gaps = slices.Clone(record.gaps)
			}
		}
		return gaps
	}
	own := held(func(record *relayRecord) { record.gaps = append(record.gaps, earlier) })
	if len(own) != 2 || own[0] != (relayStartGap{position: last, first: gone + 1}) {
		t.Fatalf("UNKNOWN: the relay holds the gaps %+v, want its start's, from %d to %d, beside the planted one", own, last, gone+1)
	}
	rig.writePlace(t, func(walk *session.ExpiryWalk) {
		*walk = session.ExpiryWalk{StreamID: rig.streamID(t), KnownFrom: own[0].position + 1, Through: gone}
	})
	testwait.Eventually(t, "the listener's copy of the walk's place to cover the start's gap", func() bool {
		return !rig.relays.frontGap(rig.sessionID, rig.streamID(t), own[0].position, own[0].first, nil)
	})
	if !rig.relays.frontGap(rig.sessionID, rig.streamID(t), earlier.position, earlier.first, nil) {
		t.Fatal("UNKNOWN: the walk covers the earlier gap too")
	}
	rig.store(t, rig.inbox())
	frame := standIn.receive(t, 1)[0]
	requireFrameWithoutGap(t, frame)
	if key := frame.msg.Header.Get(bus.RelayHeaderGapStreamSeq); key != "" {
		t.Errorf("the frame names the notice %q, want none: the only report names %d", key, chosen.Sequence)
	}
	if gaps := held(func(*relayRecord) {}); !slices.Contains(gaps, earlier) {
		t.Errorf("after the frame without a gap the relay holds %+v, want the earlier gap still", gaps)
	}
}

func TestAFrameTellsNoFrontGapItsSessionHasConfirmed(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	back := expiryReturn{resume: &rig.resume}
	rig.requireNoLoss(t, "before any mail left", back)
	gone := rig.storeBeside(t)
	if err := rig.harness.client.JS().DeleteMsg(bus.Stream, gone); err != nil {
		t.Fatalf("remove the message at %d from the stream's front: %v", gone, err)
	}
	standIn := rig.attach(t, answerDone)
	rig.awaitReport(t, 1)
	told := rig.requireFront(t, "at a registration before the first frame", back, gone)
	rig.requireNoLoss(t, "at the confirmation", back.confirming(told))
	rig.store(t, rig.inbox())
	requireFrameWithoutGap(t, standIn.receive(t, 1)[0])
}

func TestAResentFrameCarriesNoNoticeItsSessionHasConfirmed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lose func(t *testing.T, rig *expiryRig) session.ExpiryKey
	}{
		{"a loss the walk recorded", func(t *testing.T, rig *expiryRig) session.ExpiryKey {
			lost := rig.store(t, rig.inbox())
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			return session.ExpiryKey{StreamID: rig.streamID(t), Sequence: lost}
		}},
		{"the front's gap", func(t *testing.T, rig *expiryRig) session.ExpiryKey {
			gone := rig.storeBeside(t)
			if err := rig.harness.client.JS().DeleteMsg(bus.Stream, gone); err != nil {
				t.Fatalf("remove the message at %d from the stream's front: %v", gone, err)
			}
			return rig.frontKey(t, gone)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relay, fake := expiryRelay(t), clocktest.New(time.Now().Truncate(time.Millisecond))
			relay.relays.clock = fake
			holdRouteBounds(relay.deps)
			rig := expiryRigOn(t, relay)
			rig.join(t, expirySession)
			rig.requireNoLoss(t, "before the loss", expiryReturn{})
			lost := row.lose(t, rig)
			standIn := rig.attach(t, func(relayedFrame) []string { return nil })
			rig.awaitReport(t, 1)
			rig.store(t, rig.inbox())
			frame := standIn.receive(t, 1)[0]
			told := rig.requireFrameNames(t, frame, lost)
			awaitSessionConsumerStored(t, rig.harness.client.Conn, rig.sessionID)
			backoff := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
			if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
				record.Expiry.Confirm(session.ExpiryKey(told))
				return nil
			}); err != nil {
				t.Fatalf("confirm the notice: %v", err)
			}
			fake.Set(backoff)
			resent := standIn.receive(t, 1)[0]
			if resent.seq != frame.seq || resent.msg.Reply != frame.msg.Reply {
				t.Fatalf("UNKNOWN: the copy after the pause is %d on %s, want the probe's resend of %d on %s", resent.seq, resent.msg.Reply, frame.seq, frame.msg.Reply)
			}
			requireFrameWithoutGap(t, resent)
		})
	}
}

func TestAFrameWithNoRoomForTheKeyLosesTheNoticeAlone(t *testing.T) {
	t.Parallel()
	const sessionID, streamID = "ses_expiry_no_room", "0123456789abcdef0123456789abcdef"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	met := countOutcomes(rig)
	reader := testnats.Connect(t, rig.url)
	frames, err := reader.SubscribeSync(bus.DeliverSubject(sessionID))
	if err != nil {
		t.Fatalf("subscribe to the session's frames: %v", err)
	}
	if err := reader.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	for i, row := range []struct {
		name   string
		reason bus.RelayGapReason
		owed   string
		front  bool
		want   []string
	}{
		{"beside a repository gap", bus.RelayGapRepositoryWithheld, "a-mark", false, []string{"true", "repository_withheld"}},
		{"beside a repository gap that the notice's own gap had joined", bus.RelayGapRetention, "a-mark", false, []string{"true", "repository_withheld"}},
		{"beside the front's gap", bus.RelayGapRetention, "", true, []string{"", ""}},
		{"alone", bus.RelayGapRetention, "", false, []string{"", ""}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			msg := bus.SessionMessage{Subject: contracts.LegacyAgentSubject(sessionID), StreamSeq: uint64(i) + 1, Delivered: 1, StoredAt: time.Now(), SessionAcker: &tokenRowAcker{}}
			kept := row.reason
			if row.owed != "" {
				kept = bus.RelayGapRepositoryWithheld
			}
			header := bus.RelayFrameHeader(msg.Subject, msg.StreamSeq, streamID, msg.Delivered, msg.StoredAt, true, kept)
			msg.Data = bytes.Repeat([]byte("x"), int(rig.harness.client.Conn.MaxPayload())-bus.MessageBytes(&natsgo.Msg{Header: header}))
			notice := &expiryNotice{key: session.ExpiryKey{StreamID: streamID, Sequence: 7}, confirms: true, front: row.front}
			told := seriesValue(t, met, gapSeries)
			if row.want[0] == "true" {
				told++
			}
			run := &relayRun{sessionID: sessionID, relay: &relayRecord{sessionID: sessionID, gapStream: streamID, gaps: []relayStartGap{{position: 3, first: 8}}}}
			if err := rig.relays.publishFrame(ctx, run, msg, frameSource{streamID: streamID}, true, row.reason, row.owed, notice, nil); err != nil {
				t.Fatalf("publish the frame: %v", err)
			}
			frame, err := frames.NextMsgWithContext(ctx)
			if err != nil {
				t.Fatalf("read the frame: %v", err)
			}
			if len(frame.Data) != len(msg.Data) || frame.Header.Get(bus.RelayHeaderGapStreamSeq) != "" {
				t.Fatalf("UNKNOWN: the frame holds %d bytes and the key %q, want the whole message's %d bytes and no key", len(frame.Data), frame.Header.Get(bus.RelayHeaderGapStreamSeq), len(msg.Data))
			}
			if mark := []string{frame.Header.Get(bus.RelayHeaderGap), frame.Header.Get(bus.RelayHeaderGapReason)}; !slices.Equal(mark, row.want) {
				t.Errorf("the frame carries the gap and the reason %q, want %q", mark, row.want)
			}
			requireCounts(t, met, outcomeCounts{gapSeries: told})
			if held := run.relay.gaps; run.relay.gapStream != streamID || !slices.Equal(held, []relayStartGap{{position: 3, first: 8}}) {
				t.Errorf("after a frame without the notice the relay holds the gaps %+v of %q, want its start's still, from 3 to 8", held, run.relay.gapStream)
			}
		})
	}
}

type unsentAnswer struct {
	*httptest.ResponseRecorder
	write, flush error
}

func (a unsentAnswer) Write(body []byte) (int, error) {
	if a.write != nil {
		return 0, a.write
	}
	return a.ResponseRecorder.Write(body)
}

func (a unsentAnswer) FlushError() error { return a.flush }

func lostMailRig(t *testing.T) (*expiryRig, *metrics.Registry) {
	t.Helper()
	relay := expiryRelay(t)
	met := countOutcomes(relay)
	rig := expiryRigOn(t, relay)
	rig.join(t, expirySession)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)
	return rig, met
}

func (r *expiryRig) requireTold(t *testing.T, back expiryReturn) lossKey {
	t.Helper()
	answer := r.comeBack(t, back)
	if !answer.gap || answer.key == nil {
		t.Fatalf("UNKNOWN: the registration of a session that lost a message tells no keyed gap: %s", answer.raw)
	}
	return *answer.key
}

func (r *expiryRig) tellOnFrame(t *testing.T) {
	t.Helper()
	msg := bus.SessionMessage{Subject: r.inbox(), StreamSeq: 99, Delivered: 1, StoredAt: time.Now(), Data: []byte("{}"), SessionAcker: &tokenRowAcker{}}
	notice := &expiryNotice{key: session.ExpiryKey{StreamID: r.streamID(t), Sequence: 7}, confirms: true}
	if err := r.relays.publishFrame(testwait.Context(t), &relayRun{sessionID: r.sessionID}, msg, frameSource{streamID: notice.key.StreamID}, true, bus.RelayGapRetention, "", notice, nil); err != nil {
		t.Errorf("publish the frame that tells the notice: %v", err)
	}
}

// A notice of a loss counts one gap each time it goes out: in each answer that tells it, though the
// key is the same, and at the next listener too. It counts none when it is recorded, none for an
// answer whose write or flush fails, and none for a frame that is not published. Of a frame's copies
// only the first that tells the notice counts, and a probe that tells it again leaves an answer's pair
// to the next frame. Controls: a count at the record counts the unsent ones, one that remembers the
// key misses the repeats, a probe that counts what it carries counts the repeats, and one that takes a
// notice left out for told misses its first telling.
func TestANoticeOfALossCountsEachTimeItGoesOut(t *testing.T) {
	t.Parallel()
	back := expiryReturn{confirms: true}
	t.Run("each answer that tells it", func(t *testing.T) {
		t.Parallel()
		rig, met := lostMailRig(t)
		first := rig.requireTold(t, back)
		requireCounts(t, met, outcomeCounts{gapSeries: 1})
		if again := rig.requireTold(t, back); again != first {
			t.Fatalf("UNKNOWN: the second answer tells the key %v, want the first one's %v", again, first)
		}
		requireCounts(t, met, outcomeCounts{gapSeries: 2})
		confirming := back
		confirming.confirmed = &first
		if answer := rig.comeBack(t, confirming); answer.gap {
			t.Fatalf("UNKNOWN: the registration that confirms the notice tells one more: %s", answer.raw)
		}
		requireCounts(t, met, outcomeCounts{gapSeries: 2})
	})
	t.Run("the next listener's answer", func(t *testing.T) {
		t.Parallel()
		rig, met := lostMailRig(t)
		first := rig.requireTold(t, back)
		client := relayRigClient(t, rig.url, bus.WithKeepInterval(backgroundReadsHeld))
		relay := newRelayRigUnownedOn(t, client, rig.url, relayPauseFirst, relayPauseMax)
		nextMet := countOutcomes(relay)
		next := unwalkedExpiryRigOn(t, relay)
		next.sessionID, next.resume = rig.sessionID, rig.resume
		if again := next.requireTold(t, back); again != first {
			t.Fatalf("UNKNOWN: the next listener tells the key %v, want the first one's %v", again, first)
		}
		requireCounts(t, met, outcomeCounts{gapSeries: 1})
		requireCounts(t, nextMet, outcomeCounts{gapSeries: 1})
	})
	t.Run("an answer that did not go out", func(t *testing.T) {
		t.Parallel()
		rig, met := lostMailRig(t)
		gone := errors.New("the client has left")
		for _, answer := range []unsentAnswer{{write: gone}, {flush: gone}} {
			answer.ResponseRecorder = httptest.NewRecorder()
			rig.mux.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(rig.registration(t, back))))
			if record, _ := rig.deps.known.Get(rig.sessionID); record.Expiry == nil || len(record.Expiry.Reports) == 0 {
				t.Fatal("UNKNOWN: the registration whose answer did not go out recorded no notice")
			}
			requireCounts(t, met, outcomeCounts{gapSeries: 0})
		}
		rig.requireTold(t, back)
		requireCounts(t, met, outcomeCounts{gapSeries: 1})
	})
	t.Run("the relay's frames", func(t *testing.T) {
		t.Parallel()
		rig, met := lostMailRig(t)
		var refused atomic.Bool
		refused.Store(true)
		unpublished := make(chan struct{}, 64)
		rig.deps.consumers.relayPublish = func(ctx context.Context, msg *natsgo.Msg) error {
			if refused.Load() && msg.Header.Get(bus.RelayHeaderGap) == "true" {
				select {
				case unpublished <- struct{}{}:
				default:
				}
				return errors.New("the frame was not published")
			}
			return rig.deps.consumers.consumers.Publish(ctx, msg, nil)
		}
		standIn := rig.attach(t, answerDone)
		rig.awaitReport(t, 1)
		rig.store(t, rig.inbox())
		testwait.Receive(t, "a frame with the notice that is not published", unpublished)
		requireCounts(t, met, outcomeCounts{gapSeries: 0})
		refused.Store(false)
		rig.awaitNoticeFrame(t, standIn)
		awaitCounts(t, met, outcomeCounts{gapSeries: 1})
	})
	t.Run("a notice due only once its registration is under way", func(t *testing.T) {
		t.Parallel()
		relay := expiryRelay(t)
		met := countOutcomes(relay)
		rig := expiryRigOn(t, relay)
		rig.join(t, expirySession)
		began := false
		rig.deps.consumers.beforeRegister = sync.OnceFunc(func() {
			if record, _ := rig.deps.known.Get(rig.sessionID); expiryPending(record.Expiry, nil) {
				t.Errorf("UNKNOWN: a notice is due before the registration begins: %+v", record.Expiry)
			}
			lost := rig.store(t, rig.inbox())
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			rig.tellOnFrame(t)
			began = true
		})
		rig.requireTold(t, expiryReturn{confirms: true, epoch: "epoch-2"})
		if !began {
			t.Fatal("UNKNOWN: the registration took the path that leaves the relay as it is")
		}
		requireCounts(t, met, outcomeCounts{gapSeries: 1})
		rig.tellOnFrame(t)
		requireCounts(t, met, outcomeCounts{gapSeries: 2})
	})
	t.Run("the probes of a frame", func(t *testing.T) {
		t.Parallel()
		rig, met := lostMailRig(t)
		told := rig.requireTold(t, back)
		const small = 2
		var last natsgo.Header
		var failed bool
		rig.deps.consumers.relayPublish = func(_ context.Context, msg *natsgo.Msg) error {
			if failed {
				return errors.New("the copy was not published")
			}
			if len(msg.Data) > small && msg.Header.Get(bus.RelayHeaderGapStreamSeq) != "" {
				return &bus.MessageTooLargeError{Size: small + 1, MaxPayload: small}
			}
			last = msg.Header
			return nil
		}
		notice := &expiryNotice{key: session.ExpiryKey{StreamID: told.StreamID, Sequence: told.Sequence}, confirms: true}
		message := func(data string) bus.SessionMessage {
			return bus.SessionMessage{Subject: rig.inbox(), StreamSeq: 99, Delivered: 1, StoredAt: time.Now(), Data: []byte(data), SessionAcker: &tokenRowAcker{}}
		}
		require := func(when string, carries bool, want float64) {
			t.Helper()
			if key := last.Get(bus.RelayHeaderGapStreamSeq); (key == strconv.FormatUint(told.Sequence, 10)) != carries {
				t.Fatalf("UNKNOWN: %s carries the key %q, want the notice's %d: %t", when, key, told.Sequence, carries)
			}
			requireCounts(t, met, outcomeCounts{gapSeries: want})
		}
		send := func(data, mark string) *relayFrame {
			t.Helper()
			run := &relayRun{sessionID: rig.sessionID}
			if err := rig.relays.publishFrame(testwait.Context(t), run, message(data), frameSource{streamID: told.StreamID}, true, bus.RelayGapRetention, mark, notice, nil); err != nil {
				t.Fatalf("publish a frame: %v", err)
			}
			return run.unanswered[0]
		}
		probe := func(frame *relayFrame, data string) error {
			ctx := testwait.Context(t)
			_, err := rig.relays.sendProbe(ctx, ctx, frame.run, frame, message(data), framePasses())
			return err
		}
		requireProbe := func(frame *relayFrame, data string) {
			t.Helper()
			if err := probe(frame, data); err != nil {
				t.Fatalf("send a probe: %v", err)
			}
		}
		carried := send("{}", "")
		require("the frame after the answer", true, 1)
		requireProbe(carried, "{}")
		require("the probe of a frame that told the notice", true, 1)
		rig.requireTold(t, back)
		requireProbe(carried, "{}")
		require("that frame's probe after one more answer", true, 2)
		send("{}", "")
		require("the next frame, which takes that answer's pair", true, 2)
		stripped := send(`{"large":1}`, "")
		require("a frame too large for its notice", false, 2)
		requireProbe(stripped, `{"large":1}`)
		require("its probe, as large", false, 2)
		failed = true
		if err := probe(stripped, "{}"); err == nil {
			t.Fatal("UNKNOWN: the probe that was not published failed for no cause")
		}
		failed = false
		requireCounts(t, met, outcomeCounts{gapSeries: 2})
		requireProbe(stripped, "{}")
		require("the first of its copies to tell the notice", true, 3)
		requireProbe(stripped, "{}")
		require("the copy after that", true, 3)
		marked := send(`{"large":1}`, "mark-1")
		require("a frame that tells only its repository mark", false, 4)
		requireProbe(marked, "{}")
		require("its first copy to tell the notice", true, 5)
		requireProbe(marked, "{}")
		require("its next copy", true, 5)
	})
	for _, end := range []struct {
		name   string
		answer unsentAnswer
	}{
		{"write", unsentAnswer{write: errors.New("the client has left")}},
		{"flush", unsentAnswer{flush: errors.New("the client has left")}},
	} {
		for _, during := range []bool{false, true} {
			t.Run(fmt.Sprintf("a second answer whose %s fails, the frame during it: %t", end.name, during), func(t *testing.T) {
				t.Parallel()
				rig, met := lostMailRig(t)
				rig.requireTold(t, back)
				if during {
					rig.deps.consumers.beforeAnswer = func() { rig.tellOnFrame(t) }
				}
				answer := end.answer
				answer.ResponseRecorder = httptest.NewRecorder()
				rig.mux.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(rig.registration(t, back))))
				if !during {
					rig.tellOnFrame(t)
				}
				requireCounts(t, met, outcomeCounts{gapSeries: 1})
				rig.tellOnFrame(t)
				requireCounts(t, met, outcomeCounts{gapSeries: 2})
			})
		}
	}
	for _, row := range []struct {
		name          string
		frameBehind   bool
		answers, want int
		framesAfter   int
	}{
		{"an answer and the next frame", false, 1, 1, 1},
		{"a frame and the answer behind it", true, 1, 1, 0},
		{"two answers and the next frame", false, 2, 2, 1},
		{"an answer, the next frame and one more", false, 1, 2, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, met := lostMailRig(t)
			if row.frameBehind {
				rig.deps.consumers.beforeAnswer = func() { rig.tellOnFrame(t) }
			}
			for range row.answers {
				rig.requireTold(t, back)
			}
			for range row.framesAfter {
				rig.tellOnFrame(t)
			}
			requireCounts(t, met, outcomeCounts{gapSeries: float64(row.want)})
		})
	}
}

// An answer that told a gap leaves its pair open for the session's next frame, whatever the
// registrations after it do, and the frame takes the oldest open pair. A pass that rejects an entry
// closes the pair of the answer that wrote it or an earlier one, and that answer opens none where it
// is still under way. Each row ends with no pair open, so one more frame counts. Controls: a
// registration that drops the earlier pair counts the frame again, and one whose entry was rejected
// and that still opens a pair misses the frame.
func TestAnAnswersPairWaitsForItsFrameBesideLaterRegistrations(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_pair_kept"
	for _, row := range []struct {
		steps string
		want  float64
	}{
		{"answer, begins, tells none, frame", 1},
		{"answer, begins, fails, frame", 1},
		{"answer, begins, frame, fails", 1},
		{"answer, begins, frame, tells none", 1},
		{"answer, begins, tells, frame", 2},
		{"answer, begins, frame, tells, frame", 2},
		{"answer, begins, frame, frame, fails", 2},
		{"answer, begins, frame, frame, tells", 2},
		{"answer, begins, plain frame, fails, frame", 2},
		{"answer, new binding, frame", 2},
		{"answer, begins, new binding, frame, fails", 2},
		{"answer, begins, new binding, fails, frame", 2},
		{"answer, rejects the last entry, frame", 2},
		{"answer, begins, rejects the last entry, writes, fails, frame", 2},
		{"answer, begins, writes, rejects the entry before, fails, frame", 2},
		{"answer, begins, writes, rejects the entry before, tells, frame", 2},
		{"answer, begins, writes, rejects the last entry, tells, frame", 3},
		{"begins, writes, rejects the last entry, tells, frame", 2},
		{"begins, writes, rejects the last entry, frame, tells", 1},
		{"begins, rejects the last entry, writes, tells, frame", 1},
		{"begins, frame, tells", 1},
		{"begins, frame, tells none", 1},
		{"begins, frame, fails", 1},
		{"begins, tells, frame", 1},
		{"begins, tells none", 0},
		{"begins, fails", 0},
	} {
		t.Run(row.steps, func(t *testing.T) {
			t.Parallel()
			met := metrics.New()
			delivery := &sessionDelivery{outcomes: newDeliveryOutcomes(met)}
			binding, entry := uint64(1), uint64(1)
			gaps := &gapNotices{delivery: delivery, epoch: func() uint64 { return binding }}
			delivery.gaps = gaps
			var current *registrationGap
			begin := func() { current = delivery.registrationGap(sessionID) }
			write := func() {
				entry++
				current.recorded(nil, entry)
			}
			steps := map[string]func(){
				"begins":                   begin,
				"writes":                   write,
				"tells":                    func() { current.answeredOK(true) },
				"tells none":               func() { current.answeredOK(false) },
				"fails":                    func() { current.refused(logging.New("test")) },
				"answer":                   func() { begin(); write(); current.answeredOK(true) },
				"frame":                    func() { gaps.frameSent(sessionID, true) },
				"plain frame":              func() { gaps.frameSent(sessionID, false) },
				"rejects the last entry":   func() { gaps.notWanted(sessionID, relayCancelSessionGone, entry) },
				"rejects the entry before": func() { gaps.notWanted(sessionID, relayCancelNotOurs, entry-1) },
				"new binding":              func() { binding++ },
			}
			for step := range strings.SplitSeq(row.steps, ", ") {
				steps[step]()
			}
			requireCounts(t, met, outcomeCounts{gapSeries: row.want})
			gaps.frameSent(sessionID, true)
			requireCounts(t, met, outcomeCounts{gapSeries: row.want + 1})
			if len(gaps.sessions) != 0 {
				t.Errorf("with no pair and no registration open the listener still holds %+v", gaps.sessions)
			}
		})
	}
}

// Each answer that tells a session a notice of mail that expired unread writes one gap line, of that
// session, also where a later registration's answer repeats the notice.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestANoticeOfExpiredMailWritesOneGapLineOfItsSession(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "expiry-notice", time.Hour)
	rig := newExpiryRig(t)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)
	var want []any
	for _, when := range []string{"at the first registration after the loss", "at a registration that repeats the notice"} {
		rig.requireLoss(t, when, expiryReturn{}, lost)
		want = append(want, expirySession, float64(1))
		var told []any
		for _, line := range lines.Entries(t) {
			if line["event"] == "envoy.delivery" && line["outcome"] == "gap" {
				told = append(told, line["recipient"], line["messages"])
			}
		}
		if !slices.Equal(told, want) {
			t.Fatalf("%s the gap lines name the sessions and messages %v, want %v", when, told, want)
		}
	}
}

func TestARecordTheWalkCouldNotReadTellsItsSessionOnce(t *testing.T) {
	t.Parallel()
	_, url := recordSizeBus(t, 0)
	rig := expiryRigOn(t, expiryRelayOn(t, timedURL(t, url)))
	wide := wideTopics(recordTestTopicCount, recordTestLongToken, "legion-controller")
	wide = wide[:len(wide)-1]
	rig.join(t, expirySession, wide...)
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	keys, err := kv.Keys()
	if err != nil {
		t.Fatalf("list the known-session keys: %v", err)
	}
	removed := false
	for _, key := range keys {
		if !removed && kvchunk.IsChunkKey(key) {
			removed = true
			if err := kv.Purge(key); err != nil {
				t.Fatalf("remove a chunk of the session's record: %v", err)
			}
		}
	}
	if !removed {
		t.Fatal("UNKNOWN: the session's record is not stored in chunks")
	}
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	if place := rig.readPlace(t); place.Through < lost {
		t.Fatalf("UNKNOWN: the walk stands at %+v, before the message at %d", place, lost)
	}
	first := rig.comeBack(t, expiryReturn{topics: wide})
	rig.pass(t, walkedAge+time.Hour)
	rig.ageOut(t, lost)
	second := rig.comeBack(t, expiryReturn{topics: wide})
	if first.gap == second.gap {
		t.Errorf("the walk passed the message at %d over a record it could not read; the session's next two registrations tell gaps %t and %t, want exactly one", lost, first.gap, second.gap)
	}
}

func (r *expiryRig) entryConfirms(t *testing.T) bool {
	t.Helper()
	kv, err := r.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	stored, err := kv.Get(r.sessionID)
	if err != nil {
		t.Fatalf("read the entry of %s: %v", r.sessionID, err)
	}
	var entry struct {
		ConfirmsGap bool `json:"confirms_gap"`
	}
	if err := json.Unmarshal(stored.Value(), &entry); err != nil {
		t.Fatalf("decode the entry of %s: %v", r.sessionID, err)
	}
	return entry.ConfirmsGap
}

func TestARelayThatStartsBeforeTheAnswerKnowsItsNewHostsWord(t *testing.T) {
	t.Parallel()
	beforeRecord := func(rig *expiryRig, hold func()) { rig.deps.consumers.beforeAnswer = hold }
	for _, row := range []struct {
		name  string
		away  bool
		lands bool
		at    func(rig *expiryRig, hold func())
	}{
		{"by the registration's call", false, false, beforeRecord},
		{"by the change of the session's entry", true, false, func(rig *expiryRig, hold func()) {
			rig.deps.afterRegistrationUnlock = func(string) { hold() }
		}},
		{"by a create that lands after its grace", true, true, beforeRecord},
	} {
		for _, confirms := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, for a host that confirms: %t", row.name, confirms), func(t *testing.T) {
				t.Parallel()
				rig := newExpiryRig(t)
				rig.relays.receiptWait = time.Hour
				if !confirms {
					rig.requireNoLoss(t, "from the old host, which confirms", expiryReturn{})
				}
				silent := func(relayedFrame) []string { return nil }
				var standIn *sessionStandIn
				if row.away {
					rig.leave(t)
				}
				lost := rig.store(t, rig.inbox())
				rig.pass(t, walkedAge)
				rig.requireOwed(t, "before the loss", lost)
				if !row.away {
					standIn = rig.attach(t, silent)
					standIn.reply(standIn.receive(t, 1)[0], bus.RelayReplyReceived)
					rig.awaitStartJudged(t)
				}
				rig.ageOut(t, lost)
				next := rig.store(t, rig.inbox())
				if row.away {
					standIn = rig.attach(t, silent)
				} else {
					standIn.receive(t, 1)
				}

				held, release := make(chan struct{}), make(chan struct{})
				let := sync.OnceFunc(func() { close(release) })
				t.Cleanup(let)
				row.at(rig, sync.OnceFunc(func() {
					close(held)
					<-release
				}))
				fake := clocktest.New(time.Now())
				var create *heldCreates
				if row.lands {
					rig.deps.clock, rig.deps.consumers.clock = fake, fake
					create = holdCreates(t, rig.sessionConsumerRig, rig.sessionID, nil)
				}
				back := expiryReturn{epoch: "epoch-2", confirms: confirms}
				body, answers := rig.registration(t, back), make(chan *httptest.ResponseRecorder, 1)
				go func() { answers <- rig.send(t, body) }()
				if row.lands {
					testwait.Receive(t, "the registration's create to reach the hub", create.entered)
					grace := fake.Now().Add(consumerCreateGrace)
					fake.AwaitArmedAt(t, "the registration's grace for its create", grace)
					fake.Set(grace)
				}
				testwait.Receive(t, "the registration to be held before it writes the session's record", held)
				if row.lands {
					create.let()
				}

				frame := standIn.receive(t, 1)[0]
				if frame.seq != next {
					t.Fatalf("UNKNOWN: the frame before the answer is of %d, want %d", frame.seq, next)
				}
				if frame.msg.Header.Get(bus.RelayHeaderGap) == "" {
					standIn.reply(frame, bus.RelayReplyReceived)
					frame = rig.awaitNoticeFrame(t, standIn)
				}
				var told lossKey
				if confirms {
					told = rig.requireFrameNames(t, frame, rig.lossKeys(t, lost)...)
				} else {
					if header := frame.msg.Header; header.Get(bus.RelayHeaderGap) != "true" || header.Get(bus.RelayHeaderGapStreamSeq) != "" {
						t.Fatalf("the frame carries the headers %v, want a gap without a key", header)
					}
					testwait.Eventually(t, "the told loss to leave the session's record", func() bool {
						record, found := rig.deps.known.Get(rig.sessionID)
						return found && len(record.Expiry.Reports)+len(record.Expiry.Lost) == 0
					})
				}
				let()
				answer := expiryAnswerOf(t, testwait.Receive(t, "the registration's answer", answers))
				if !confirms {
					if answer.gap {
						t.Fatalf("the answer tells the loss of %d again: %s", lost, answer.raw)
					}
					rig.requireGaps(t, "after the frame told the loss", back, false, false)
					return
				}
				if answer.key == nil || *answer.key != told {
					t.Fatalf("the answer is %s, want the frame's key %+v", answer.raw, told)
				}
				back.epoch = "epoch-3"
				if again := rig.requireLoss(t, "to the host that follows one that showed nothing", back, lost); *again != told {
					t.Fatalf("the next host is told under %+v, want %+v", *again, told)
				}
				rig.requireNoLoss(t, "at the confirmation", back.confirming(&told))
			})
		}
	}
}

func TestAReturningSessionIsToldWhatItWasOwedBeforeItsRelayStartedAndNotThatRelaysFrontGap(t *testing.T) {
	t.Parallel()
	earlier := lossKey{StreamID: "an-earlier-report", Sequence: 1}
	for _, row := range []struct {
		name   string
		owe    func(expiry *session.KnownExpiry, lost session.ExpiryCandidate)
		under  *lossKey
		framed bool
	}{
		{"an expired message", func(expiry *session.KnownExpiry, lost session.ExpiryCandidate) { expiry.Lose(lost) }, nil, false},
		{"an earlier report of an expired message, without the front that it was told with", func(expiry *session.KnownExpiry, lost session.ExpiryCandidate) {
			expiry.Lose(lost)
			expiry.Reports = append(expiry.Reports, session.ExpiryReport{Key: session.ExpiryKey(earlier), Losses: []session.ExpiryKey{lost.Key()}})
			expiry.Told = true
		}, &earlier, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newFrontGapTwiceRig(t)
			rig.away(t)
			lost := session.ExpiryCandidate{StreamID: rig.streamID(t), Sequence: rig.deletePastTheFloor(t), AccessFacts: session.ExpiryAccessFacts{Asks: &session.ExpiryAsks{}}}
			if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
				if record.Expiry == nil {
					record.Expiry = &session.KnownExpiry{StreamID: lost.StreamID}
				}
				row.owe(record.Expiry, lost)
				return nil
			}); err != nil {
				t.Fatalf("record what %s is owed before it returns: %v", rig.sessionID, err)
			}
			front := session.FrontKeyStream(lost.StreamID)
			held, release := make(chan struct{}), make(chan struct{})
			let := sync.OnceFunc(func() { close(release) })
			t.Cleanup(let)
			rig.deps.consumers.beforeAnswer = sync.OnceFunc(func() {
				close(held)
				<-release
			})
			body, answers := rig.registration(t, expiryReturn{confirms: true}), make(chan *httptest.ResponseRecorder, 1)
			go func() { answers <- rig.send(t, body) }()
			testwait.Receive(t, "the registration to be held before it writes the session's record", held)
			frontGapStep(t, "the front report of the relay that the registration started to land in the record", func() (string, bool) {
				record, found, err := rig.deps.known.Read(testwait.Context(t), rig.sessionID)
				if err != nil || !found || record.Expiry == nil {
					return fmt.Sprintf("found %t: %v", found, err), false
				}
				return fmt.Sprintf("%+v", record.Expiry.Reports), slices.ContainsFunc(record.Expiry.Reports, func(report session.ExpiryReport) bool {
					return report.Key.StreamID == front
				})
			})
			let()
			answer := expiryAnswerOf(t, testwait.Receive(t, "the registration's answer", answers))
			rig.deps.consumers.beforeAnswer = nil
			rig.store(t, rig.inbox())
			requireFrameGap(t, frontGapReceive(t, "the relay's first frame after the answer", rig.standIn.frames), row.framed)
			if !answer.gap || answer.key == nil || answer.key.StreamID == front {
				t.Fatalf("the answer to %s's return is %s, want a gap under a key other than its relay's front gap", rig.sessionID, answer.raw)
			}
			if row.under != nil && *answer.key != *row.under {
				t.Fatalf("the answer to %s's return tells %+v, want the earlier report %+v", rig.sessionID, *answer.key, *row.under)
			}
			if named := rig.reported(t, rig.sessionID, *answer.key); !slices.Contains(named, lost.Key()) {
				t.Fatalf("the notice %+v that the answer tells names %+v, want the message at %d that %s was owed before its relay started", *answer.key, named, lost.Sequence, rig.sessionID)
			}
			if !row.framed {
				rig.requireNoLoss(t, "at the confirmation of the one notice", expiryReturn{confirmed: answer.key})
			}
		})
	}
}

func TestTheSessionsEntryHoldsTheWordOfItsLastRegistration(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	rig.attach(t, answerDone)
	for step, confirms := range []bool{false, true, true, false, false} {
		if answer := rig.comeBack(t, expiryReturn{confirms: confirms}); answer.gap {
			t.Fatalf("UNKNOWN: registration %d tells a gap: %s", step, answer.raw)
		}
		if word := rig.entryConfirms(t); word != confirms {
			t.Errorf("after registration %d the entry says that its host confirms: %t, want %t", step, word, confirms)
		}
	}
}

func TestARoleClaimKeepsTheWordOfTheSessionsHost(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	rig.requireNoLoss(t, "before the loss, from a host that confirms", expiryReturn{})
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)
	rig.post(t, "/v1/roles/set", `{"session_id":"`+rig.sessionID+`","role":"expiry-claimant"}`)
	if !rig.entryConfirms(t) {
		t.Errorf("the claim's rewrite of the entry says that the host does not confirm")
	}
	standIn := rig.attach(t, answerDone)
	rig.awaitReport(t, 1)
	rig.store(t, rig.inbox())
	rig.requireFrameNames(t, standIn.receive(t, 1)[0], rig.lossKeys(t, lost)...)
}

func TestATellingToASessionWithNoEntryClearsNothing(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)
	notice, err := rig.relays.judgeExpiryNotice(testwait.Context(t), rig.sessionID, rig.streamID(t), expiryAsk{})
	if err != nil || notice == nil {
		t.Fatalf("UNKNOWN: the relay's notice of the loss is %+v (%v)", notice, err)
	}
	rig.leave(t)
	rig.relays.expiryTold(testwait.Context(t), rig.sessionID, notice.key)
	rig.requireLoss(t, "to the next host", expiryReturn{epoch: "epoch-2"}, lost)
}

func TestAListenerWhoseCopyOfTheEntryIsOldClearsNoLossOfAHostThatConfirms(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)

	entry := rig.entry(t, rig.sessionID)
	rig.deps.sessions.StopWatch()
	kv, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	entry.ConfirmsGap = true
	if _, err := kv.Put(rig.sessionID, mustJSON(t, entry)); err != nil {
		t.Fatalf("write the entry as another listener: %v", err)
	}
	if stored := rig.entryConfirms(t); !stored || rig.entry(t, rig.sessionID).ConfirmsGap {
		t.Fatalf("UNKNOWN: the bucket's entry confirms: %t, and this listener's copy is not older", stored)
	}

	standIn := rig.attach(t, func(relayedFrame) []string { return nil })
	rig.awaitReport(t, 1)
	rig.store(t, rig.inbox())
	first := standIn.receive(t, 1)[0]
	if header := first.msg.Header; header.Get(bus.RelayHeaderGap) != "true" || header.Get(bus.RelayHeaderGapStreamSeq) != "" {
		t.Fatalf("UNKNOWN: the first frame carries the headers %v, want a gap without a key", header)
	}
	standIn.reply(first, bus.RelayReplyReceived)
	rig.store(t, rig.inbox())
	requireFrameWithoutGap(t, standIn.receive(t, 1)[0])
	rig.requireLoss(t, "to the host that follows one that showed nothing", expiryReturn{epoch: "epoch-2"}, lost)
}

func TestATellingClearsNothingWhereTheLeaderHasNoAnswer(t *testing.T) {
	t.Parallel()
	url := expiryURL(t)
	leader := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket)
	client := relayRigClient(t, leader.URL(), bus.WithKeepInterval(backgroundReadsHeld))
	rig := expiryRigOn(t, newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax))
	rig.join(t, expirySession)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.ageOut(t, lost)
	notice, err := rig.relays.judgeExpiryNotice(testwait.Context(t), rig.sessionID, rig.streamID(t), expiryAsk{})
	if err != nil || notice == nil || notice.confirms {
		t.Fatalf("UNKNOWN: the relay's notice of the loss is %+v (%v), want one without a key", notice, err)
	}
	leader.Misdirect(0, 100, leader.Subject()+"_MISDIRECTED")
	rig.relays.expiryTold(testwait.Context(t), rig.sessionID, notice.key)
	asked := leader.Sent()
	leader.Arm(0)
	rig.requireLoss(t, "to the next host", expiryReturn{epoch: "epoch-2"}, lost)
	if asked == 0 {
		t.Fatal("UNKNOWN: the telling did not ask the leader for the entry")
	}
	warned := map[string]any{"level": "WARN", "session_id": rig.sessionID}
	if lines := linesIn(rig.harness.logs.String(), "listener could not record that a session was told of missing messages; it can be told again", warned); len(lines) != 1 {
		t.Fatalf("the listener warned %d times that it could not record the telling, want 1", len(lines))
	}
}

func TestAClientHasTheWholeAnswerBeforeItsNoticeEnds(t *testing.T) {
	t.Parallel()
	answer := listenerwire.SubscribeResponse{Interest: listenerwire.Interest{SessionID: expirySession}}
	read := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeToldAnswer(w, r, answer, func(bool) {}, func() {
			select {
			case <-read:
			case <-r.Context().Done():
			}
		})
	}))
	t.Cleanup(server.Close)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("the client read %d bytes and waits for the end of its answer while the notice ends: %v", len(body), err)
	}
	close(read)
	var got listenerwire.SubscribeResponse
	if err := json.Unmarshal(body, &got); err != nil || got.SessionID != expirySession {
		t.Fatalf("the client read %s (%v), want the answer of %s", body, err, expirySession)
	}
}

func TestAPositionReadAcrossAReplacedStreamSettlesNothing(t *testing.T) {
	t.Parallel()
	for _, before := range []int32{1, 2} {
		t.Run(fmt.Sprintf("replaced before read %d of the stream", before), func(t *testing.T) {
			t.Parallel()
			url := expiryURL(t)
			js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream beside the listener's connections: %v", err)
			}
			var armed atomic.Bool
			var reads atomic.Int32
			relayed := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream, func(data []byte) ([]byte, error) {
				if armed.Load() && reads.Add(1) == before {
					replaceStream(t, js)
				}
				return data, nil
			}).URL()
			client := relayRigClient(t, relayed, bus.WithKeepInterval(backgroundReadsHeld))
			rig := expiryRigOn(t, newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax))
			rig.join(t, expirySession)
			standIn := rig.attach(t, answerDone)
			for range 3 {
				rig.store(t, rig.inbox())
				rig.finish(t, standIn)
			}
			rig.relays.clearOwned(nil)
			awaitSessionConsumerStored(t, testnats.Connect(t, url), rig.sessionID)
			old := rig.streamID(t)
			if err := rig.harness.sessions.Delete(testwait.Context(t), rig.sessionID); err != nil {
				t.Fatalf("remove the entry of the session that stops: %v", err)
			}
			armed.Store(true)
			evidence := rig.relays.watchStop(rig.sessionID)
			registered, err := rig.deps.consumers.keepSettledPosition(testwait.Context(t), rig.deps.sessions.RefreshFromLeader, rig.sessionID, evidence)
			evidence.release()
			if registered || err != nil {
				t.Fatalf("the save found the stopped session registered: %t, %v", registered, err)
			}
			armed.Store(false)
			if rig.streamID(t) == old {
				t.Fatalf("UNKNOWN: the stream was read %d times, and never replaced", reads.Load())
			}
			rig.pass(t, 0)
			lost := rig.store(t, rig.inbox())
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			rig.requireLoss(t, "after the loss of the new stream's first message", expiryReturn{epoch: "epoch-2"}, lost)
		})
	}
}

func TestALateDeleteLeavesTheRecordAndTheConsumerOfARestartedSession(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  consumerDelete
		hold func(t *testing.T, late *expiryRig, known *bucketWriteProbe, pause *causePause)
	}{
		{"it restarts before the delete reads where its consumer stands", consumerHeld, func(_ *testing.T, late *expiryRig, _ *bucketWriteProbe, pause *causePause) {
			late.deps.consumers.beforeConsumerDelete = pause.hold
		}},
		{"it restarts between that read and the write of its record", consumerHeld, func(_ *testing.T, _ *expiryRig, known *bucketWriteProbe, pause *causePause) {
			known.set(func() {
				known.beforeSend = func(_, key string) error {
					pause.hold(key)
					return nil
				}
			})
		}},
		{"it restarts before a second read of its entry that has no answer", consumerUnread, func(t *testing.T, late *expiryRig, _ *bucketWriteProbe, pause *causePause) {
			var unanswered atomic.Bool
			faultSessionReads(t, late.deps.consumers, late.deps.sessions, func(key string) error {
				if key == late.sessionID && unanswered.CompareAndSwap(true, false) {
					return errors.New("the session bucket's leader did not answer")
				}
				return nil
			})
			late.deps.consumers.beforeConsumerDelete = func(sessionID string) {
				pause.hold(sessionID)
				unanswered.Store(true)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			known := &bucketWriteProbe{}
			late := rig.nextListener(t, session.WithKnownSessionBucketWrap(known.wrap))
			late.deps.consumers.clock = clocktest.New(time.Now())
			lost := rig.store(t, rig.inbox())
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			again, last := rig.store(t, rig.inbox()), rig.store(t, rig.inbox())
			rig.settle(t, rig.sessionID, 2)
			records, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatalf("open the known-session bucket: %v", err)
			}
			state := func() (natsgo.KeyValueEntry, time.Time) {
				t.Helper()
				record, err := records.Get(rig.sessionID)
				if err != nil {
					t.Fatalf("read the record of %s: %v", rig.sessionID, err)
				}
				info, err := rig.consumers.Info(testwait.Context(t), rig.sessionID)
				if err != nil {
					t.Errorf("read the consumer of %s: %v", rig.sessionID, err)
					return record, time.Time{}
				}
				return record, info.Created
			}

			pause := newCausePause(t, rig.sessionID)
			row.hold(t, late, known, pause)
			ctx := testwait.Context(t)
			if err := rig.harness.sessions.Delete(ctx, rig.sessionID); err != nil {
				t.Fatalf("remove the entry of the session that stops: %v", err)
			}
			var end consumerDelete
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				end = late.deps.consumers.tryDelete(ctx, late.deps, rig.sessionID, nil, nil)
			}()
			if !pause.reachedBefore(t, "the other listener's delete to reach the restart", ended) {
				t.Fatalf("UNKNOWN: the delete ended as %d before the restart", end)
			}
			if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, rig.sessionID)); err != nil {
				t.Fatalf("delete the stopped session's consumer: %v", err)
			}
			back := expiryReturn{epoch: "epoch-2", resume: &rig.resume}
			told := rig.requireLoss(t, "at the restart", back, lost)
			awaitSessionConsumerStored(t, testnats.Connect(t, rig.url), rig.sessionID)
			record, created := state()
			pause.release()
			testwait.Receive(t, "the other listener's delete to end", ended)

			if end != row.end {
				t.Errorf("the late delete ended as %d, want %d", end, row.end)
			}
			if kept := len(late.deps.consumers.failed.take(1)) == 1; kept != (row.end == consumerUnread) {
				t.Errorf("the late delete is kept for another try: %t, want %t", kept, row.end == consumerUnread)
			}
			after, made := state()
			if after.Revision() != record.Revision() || !bytes.Equal(after.Value(), record.Value()) {
				t.Errorf("the late delete wrote the restarted session's record: revision %d\n%s\nwant revision %d\n%s", after.Revision(), after.Value(), record.Revision(), record.Value())
			}
			if !made.Equal(created) {
				t.Errorf("the late delete left the consumer made at %s, want the restarted session's, made at %s", made, created)
			}
			rig.pass(t, walkedAge)
			rig.ageOut(t, last)
			rig.requireNoLoss(t, "at the notice's confirmation, before the session answers a message", back.confirming(told))
			rig.takes(t)
			rig.requireLoss(t, "once it has answered one", back, again)
		})
	}
}

func replaceStream(t *testing.T, js natsgo.JetStreamContext) {
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Errorf("read the stream: %v", err)
		return
	}
	info.Config.Metadata[bus.StreamIDMetadataKey] = strings.Repeat("ab", 16)
	if err := js.DeleteStream(bus.Stream); err != nil {
		t.Errorf("delete the stream: %v", err)
	}
	if _, err := js.AddStream(&info.Config); err != nil {
		t.Errorf("create the stream again: %v", err)
	}
}

func (r *expiryRig) relayReported(streamID string, front session.ExpiryKey, at uint64) {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	for record := range r.relays.expiryRecordsLocked(r.sessionID, streamID) {
		record.expiry.reported = frontReport{key: front, at: at}
	}
}

func TestARegistrationThatLeavesAFrontReportToTheRelayKeepsWhatTheRecordHoldsOfIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		told, lost bool
		wantTold   bool
	}{
		{"the session has answered nothing since", true, false, true},
		{"the wait for a further notice is over", false, false, false},
		{"the registration tells a loss of its own", false, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			before := rig.store(t, rig.inbox())
			standIn := rig.attach(t, answerReceived)
			standIn.receive(t, 1)
			rig.awaitStartJudged(t)
			waiting := rig.store(t, rig.inbox())
			standIn.receive(t, 1)
			stream := rig.streamID(t)
			relay := rig.relays.expiryRelay(rig.sessionID, stream)
			if relay == nil || relay.Began().IsZero() {
				t.Fatalf("UNKNOWN: the relay of %s names no consumer: %+v", rig.sessionID, relay)
			}
			front, earlier := session.ExpiryKey{StreamID: session.FrontKeyStream(stream), Sequence: 1}, relay.Began().Add(-time.Hour)
			mail := func(sequence uint64) session.ExpiryCandidate {
				return session.ExpiryCandidate{StreamID: stream, Sequence: sequence, StoredAt: rig.storedAt(t, sequence).UnixMilli()}
			}
			held := session.KnownExpiry{
				StreamID: stream, Owed: []session.ExpiryCandidate{mail(waiting)}, Notices: []session.ExpiryKey{front},
				Reports: []session.ExpiryReport{{Key: front, Notices: []session.ExpiryKey{front}}}, Told: row.told, ToldUnder: earlier,
			}
			if row.lost {
				held.Lost = []session.ExpiryCandidate{{StreamID: stream, Sequence: waiting + 1000, StoredAt: 1}}
			}
			if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
				expiry := held
				record.Expiry = &expiry
				return nil
			}); err != nil {
				t.Fatalf("write the record of a front told under an earlier consumer: %v", err)
			}
			testwait.Eventually(t, "the listener's copy of the record to hold the front report", func() bool {
				record, _ := rig.deps.known.Get(rig.sessionID)
				return record.Expiry != nil && len(record.Expiry.Reports) == 1
			})
			const heard = 1
			rig.relayReported(stream, front, heard+1)

			notice, err := rig.relays.judgeExpiryNotice(testwait.Context(t), rig.sessionID, stream, expiryAsk{heard: heard, made: relay.Began()})
			if err != nil || (notice != nil) != row.lost {
				t.Fatalf("the registration's notice is %+v (%v), want one: %t", notice, err, row.lost)
			}
			after := rig.readExpiry(t, rig.sessionID)
			if !slices.ContainsFunc(after.Reports, func(report session.ExpiryReport) bool { return report.Key == front }) || !slices.Contains(after.Notices, front) {
				t.Errorf("the record holds the reports %+v and the notices %+v, want the front report %+v back", after.Reports, after.Notices, front)
			}
			if after.Told != row.wantTold {
				t.Errorf("the record says that the session waits for its answer before a further notice: %t, want %t", after.Told, row.wantTold)
			}
			if row.lost {
				if !after.ToldUnder.Equal(relay.Began()) {
					t.Errorf("the registration told a loss under the consumer of %s, and the record names %s", relay.Began(), after.ToldUnder)
				}
				return
			}
			if !after.ToldUnder.Equal(earlier) {
				t.Errorf("the front was told under the consumer of %s, and the record names %s", earlier, after.ToldUnder)
			}
			after.Owed = []session.ExpiryCandidate{mail(before)}
			after.Reconcile(session.ExpiryRead{
				StreamID: stream, First: 1, MaxAge: 72 * time.Hour, Now: rig.now(),
				Proof:    session.ExpiryProof{Began: relay.Began(), From: waiting, CaughtUp: true},
				Answered: func(session.ExpiryCandidate) bool { return false },
			})
			if !slices.ContainsFunc(after.Lost, func(lost session.ExpiryCandidate) bool { return lost.Key() == mail(before).Key() }) {
				t.Errorf("the message at %d was owed from before the consumer that the session has now, and the record drops it untold: lost %+v, owed %+v", before, after.Lost, after.Owed)
			}
		})
	}
}

func TestAnAnswerThatSaysAFrontGapHasTheKeyUnderWhichItsRelayReportedIt(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	standIn := rig.attach(t, answerDone)
	rig.store(t, rig.inbox())
	rig.finish(t, standIn)
	rig.awaitStartJudged(t)
	stream, front := rig.streamID(t), rig.frontKey(t, rig.loseUnseen(t))
	rig.relays.beforeExpiryNotice = func(sessionID string) {
		if err := rig.deps.known.UpdateExpiry(testwait.Context(t), sessionID, func(record *session.KnownSession, _ uint64) error {
			if record.Expiry == nil {
				record.Expiry = &session.KnownExpiry{StreamID: stream}
			}
			record.Expiry.ReportFront(rig.relays.permitsExpiry(sessionID), front, false, time.Time{})
			return nil
		}); err != nil {
			t.Errorf("write the relay's report of its front gap: %v", err)
		}
		rig.relayReported(stream, front, rig.deps.consumers.mark())
	}
	told := rig.requireFront(t, "after the relay reported the gap that the answer says", expiryReturn{resume: &rig.resume}, front.Sequence)
	if session.ExpiryKey(*told) != front {
		t.Errorf("the answer tells the front gap under %+v, and the relay's first frame under %+v: a host shows one loss twice", *told, front)
	}
	if reports := rig.readExpiry(t, rig.sessionID).Reports; len(reports) != 1 {
		t.Errorf("the record holds the reports %+v, want the relay's alone", reports)
	}
}

func awayWithItsConsumer(t *testing.T) (rig *expiryRig, standIn *sessionStandIn, back expiryReturn) {
	t.Helper()
	url, clock := expiryURL(t), &stateClock{}
	rig = expiryRigOn(t, newRelayRigUnownedOnAs(t, relayRigClient(t, url, bus.WithKeepInterval(backgroundReadsHeld)), url, relayPauseFirst, relayPauseMax, nil,
		session.WithSessionTTL(2*session.GoneHorizon), session.WithSessionClock(clock.Now)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.join(t, "ses_front_one_key")
	standIn = rig.attach(t, answerDone)
	var finished uint64
	for range 2 {
		rig.store(t, rig.inbox())
		finished = rig.finish(t, standIn)
	}
	clock.advance(3 * session.GoneHorizon)
	rig.harness.sessions.PruneLapsed()
	testwait.Eventually(t, "the relay to end as the session's entry lapses", func() bool {
		rig.relays.framesMu.Lock()
		defer rig.relays.framesMu.Unlock()
		for record := range rig.relays.records {
			if record.sessionID == rig.sessionID && !record.ending && !record.ended {
				return false
			}
		}
		return true
	})
	clock.advance(-3 * session.GoneHorizon)
	if _, err := rig.consumers.Info(testwait.Context(t), rig.sessionID); err != nil {
		t.Fatalf("UNKNOWN: the consumer of %s after its entry lapsed: %v, want it standing", rig.sessionID, err)
	}
	return rig, standIn, expiryReturn{confirms: true, resume: &finished}
}

func (r *expiryRig) deleteThrough(t *testing.T, through uint64) {
	t.Helper()
	info, err := r.harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream's front: %v", err)
	}
	for sequence := info.State.FirstSeq; sequence <= through; sequence++ {
		if err := r.harness.client.JS().DeleteMsg(bus.Stream, sequence); err != nil {
			t.Fatalf("remove the message at %d from the stream's front: %v", sequence, err)
		}
	}
}

func (r *expiryRig) comeBackBeforeItsRelay(t *testing.T, back expiryReturn) expiryAnswer {
	t.Helper()
	r.relays.clearOwned(nil)
	defer r.relays.setOwned(endlessTerm())
	return r.comeBack(t, back)
}

func (r *expiryRig) comeBackBehindItsRelay(t *testing.T, back expiryReturn, held, reported func()) expiryAnswer {
	t.Helper()
	holds, release := make(chan struct{}), make(chan struct{})
	letAnswer := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letAnswer)
	r.deps.consumers.beforeAnswer = sync.OnceFunc(func() {
		close(holds)
		<-release
	})
	front, body := session.FrontKeyStream(r.streamID(t)), r.registration(t, back)
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() { answers <- r.send(t, body) }()
	testwait.Receive(t, "the registration to come to its record's write", holds)
	held()
	testwait.Eventually(t, "the relay's report of its front gap to be on the record", func() bool {
		record, known := r.deps.known.Get(r.sessionID)
		return known && record.Expiry != nil && slices.ContainsFunc(record.Expiry.Reports, func(report session.ExpiryReport) bool {
			return report.Key.StreamID == front
		})
	})
	reported()
	letAnswer()
	return expiryAnswerOf(t, testwait.Receive(t, "the registration to answer", answers))
}

func requireOneFrontKey(t *testing.T, front session.ExpiryKey, answer expiryAnswer, frame relayedFrame) {
	t.Helper()
	header := frame.msg.Header
	sequence, _ := strconv.ParseUint(header.Get(bus.RelayHeaderGapStreamSeq), 10, 64)
	framed := session.ExpiryKey{StreamID: header.Get(bus.RelayHeaderGapStreamID), Sequence: sequence}
	if answer.key == nil || session.ExpiryKey(*answer.key) != front || framed != front {
		t.Fatalf("the front gap under %+v has the key %+v on the frame at %d, and its registration answers %s: a host shows one loss for each key", front, framed, frame.seq, answer.raw)
	}
}

func TestAFrontGapHasOneKeyOnTheAnswerAndOnTheFrameThatTellIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		tell func(t *testing.T, rig *expiryRig, standIn *sessionStandIn, back expiryReturn) (answer expiryAnswer, frame relayedFrame)
	}{
		{"a message waits at the registration", func(t *testing.T, rig *expiryRig, standIn *sessionStandIn, back expiryReturn) (expiryAnswer, relayedFrame) {
			rig.store(t, rig.inbox())
			answer := rig.comeBackBeforeItsRelay(t, back)
			return answer, standIn.receive(t, 1)[0]
		}},
		{"the next message comes after the answer", func(t *testing.T, rig *expiryRig, standIn *sessionStandIn, back expiryReturn) (expiryAnswer, relayedFrame) {
			answer := rig.comeBackBeforeItsRelay(t, back)
			rig.store(t, rig.inbox())
			return answer, standIn.receive(t, 1)[0]
		}},
		{"the relay's report and its frame come before the answer", func(t *testing.T, rig *expiryRig, standIn *sessionStandIn, back expiryReturn) (answer expiryAnswer, frame relayedFrame) {
			answer = rig.comeBackBehindItsRelay(t, back, func() {}, func() {
				rig.store(t, rig.inbox())
				frame = standIn.receive(t, 1)[0]
			})
			return answer, frame
		}},
		{"the relay's report comes before the answer, and its frame after it", func(t *testing.T, rig *expiryRig, standIn *sessionStandIn, back expiryReturn) (expiryAnswer, relayedFrame) {
			answer := rig.comeBackBehindItsRelay(t, back, func() {}, func() {})
			rig.store(t, rig.inbox())
			return answer, standIn.receive(t, 1)[0]
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, standIn, back := awayWithItsConsumer(t)
			rig.store(t, rig.inbox())
			gone := rig.storeBeside(t)
			rig.storeBeside(t)
			rig.deleteThrough(t, gone)
			answer, frame := row.tell(t, rig, standIn, back)
			requireOneFrontKey(t, rig.frontKey(t, gone), answer, frame)
			rig.store(t, rig.inbox())
			next := standIn.receive(t, 1)[0]
			requireFrameWithoutGap(t, next)
			awaitAcked(t, rig.consumers, rig.sessionID, next.seq)
			rig.requireNoLoss(t, "at the confirmation", back.confirming(answer.key))
		})
	}
}

func TestAFrontGapBehindTheOneThatTheRelayToldIsNotToldAfterIt(t *testing.T) {
	t.Parallel()
	rig, standIn, back := awayWithItsConsumer(t)
	found, told := rig.storeBeside(t), rig.storeBeside(t)
	rig.storeBeside(t)
	rig.deleteThrough(t, found)
	rig.relays.clearOwned(nil)
	answer := rig.comeBackBehindItsRelay(t, back, func() {
		rig.deleteThrough(t, told)
		rig.relays.setOwned(endlessTerm())
	}, func() {})
	rig.store(t, rig.inbox())
	frame := standIn.receive(t, 1)[0]
	requireOneFrontKey(t, rig.frontKey(t, told), answer, frame)
	awaitAcked(t, rig.consumers, rig.sessionID, frame.seq)
	rig.requireNoLoss(t, "at the confirmation of the later gap, which covers the one that the registration found", back.confirming(answer.key))
}
