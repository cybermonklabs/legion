//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"slices"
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

type racingCollectorPass struct {
	p        *catchup.CollectionPassForTest
	ctx      context.Context
	cancel   context.CancelFunc
	requests atomic.Int64
	began    time.Time
	waits    int64
	sentAt   time.Time
	hold     *testnats.Withheld
	held     *heldRequest
	done     chan error
}

func prepareRacingCollectorPass(t *testing.T, s *scaledCollection, a *replica, cid string) *racingCollectorPass {
	t.Helper()
	run := &racingCollectorPass{began: time.Now(), waits: collectorWaits(t, a)}
	run.ctx, run.cancel = context.WithCancel(context.WithValue(testnats.Context(t), scaledPassRequests{}, &run.requests))
	t.Cleanup(run.cancel)
	var err error
	run.p, err = s.collector(a).ScanContext(run.ctx, rigSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []func(context.Context) error{run.p.Prove, run.p.Fallback, run.p.Collect} {
		if err := step(run.ctx); err != nil {
			t.Fatal(err)
		}
	}
	s.r.writer.Landed(rigSession, cid, s.r.writer.Head(rigSession, cid).Revision)
	return run
}

func (p *racingCollectorPass) startFifth(t *testing.T, a *replica, held *heldRequest, subject, body string) {
	t.Helper()
	a.requireProxies(t)
	p.hold = a.pinned.Withhold(subject, body)
	t.Cleanup(p.hold.Release)
	held.at(p.hold)
	p.held = held
	p.done = make(chan error, 1)
	p.sentAt = time.Now()
	go func() { p.done <- p.p.DeleteHeads(held.step(p.ctx)) }()
	awaitHeld(t, "the fifth step's held request", p.hold, p.done)
}

func (p *racingCollectorPass) finish(t *testing.T, s *scaledCollection, a *replica) {
	p.complete(t, s, a, false)
}

func (p *racingCollectorPass) complete(t *testing.T, s *scaledCollection, a *replica, timeoutAllowed bool) {
	t.Helper()
	p.held.release()
	if err := testwait.Receive(t, "the fifth step after its hold", p.done); err != nil && !timeoutAllowed {
		t.Fatal(err)
	}
	p.cancel()
	s.record(time.Since(p.began), p.requests.Load())
	waitedAtMostTwice(t, a, "the interleaved pass", p.waits)
}

func TestAHeadDeleteLandsOverWritesOfOtherKeysMadeAfterItsReads(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) {
		r, s := newScaledCollectionRig(t, scale)
		a := s.start("a", 0, replicaConfig{})
		c := r.contextOf(1, rigSession, 0)
		r.writer.Landed(c.sid, c.ctx, collectedCreation(t, r, c.ctx))
		s.clock.hold()
		defer s.clock.release()
		run := prepareRacingCollectorPass(t, s, a, c.ctx)
		head := catchuptest.HeadKey(t, c.sid, c.ctx)
		run.startFifth(t, a, s.holds(a, bus.TimedStore, head), head, "KV-Operation: DEL\r\n")
		other := collectionTopic(t, contextIDOf(t, rigSession, 1), betaTopic)
		r.writer.WriteKey(other, []byte(betaTopic), 0)
		parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
		if err != nil {
			t.Fatal(err)
		}
		change := newChangeID()
		collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{
			{Kind: native.ContextPartTopicText, Bytes: []byte(alphaTopic)},
			{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]},
		}})
		key := collectionTopic(t, c.ctx, alphaTopic)
		written := collectionPresent(t, r, key)
		if headerValueOf(written.Header, "Nats-Expected-Last-Subject-Sequence-Subject") != head {
			t.Fatalf("the part request stored its text without the head fence: %+v", written)
		}
		run.finish(t, s, a)
		deleted := s.headMarked(c.ctx)
		digest, err := native.TopicDigest(alphaTopic)
		if err != nil {
			t.Fatal(err)
		}
		raw := collectionManifest(c, listenerwire.CatchupVerbRegister, native.ContextManifest{
			Change: change, Kind: native.ContextChangeRegistration, Parts: 1,
			Topics: []native.ContextManifestTopic{{Digest: digest, Follows: true}},
		})
		missing, err := native.DecodeContextChallenge(raw)
		if err != nil || missing.Challenge.Reason != native.ContextChallengeUnknown {
			t.Fatalf("the manifest after the head delete answered %s, %v, want the missing-head challenge", raw, err)
		}
		if h := r.writer.Head(c.sid, c.ctx); h.Value != nil {
			t.Fatalf("the manifest committed under the deleted creation record: %+v", h)
		}
		registeredInParts(t, r, c, parts, alphaTopic, missing.Challenge)
		h := r.writer.Head(c.sid, c.ctx)
		if h.Value == nil || !slices.Contains(h.Value.Follows, digest) {
			t.Fatalf("the registration under the new creation record does not name the text: %+v", h)
		}
		newCreation := false
		for _, record := range r.writer.Records(c.sid, c.ctx) {
			if record.Creation != nil && record.Revision > deleted.Sequence && record.Revision < h.Revision {
				newCreation = true
			}
			if record.Value != nil && record.Value.Change.ID == change {
				t.Fatalf("the manifest prepared under the deleted creation record committed at %d", record.Seq)
			}
		}
		if !newCreation {
			t.Fatal("the registration committed with no new creation record after the head delete")
		}
		headKeysPresent(t, r, c.sid, c.ctx)
	})
}

func TestAHeadDeleteLandsOverWritesOfOtherKeysInEveryPassForThreeHours(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) {
		r, s := newScaledCollectionRig(t, scale)
		a := s.start("a", 0, replicaConfig{})
		started := time.Now()
		for hour := range 3 {
			s.at(started, float64(hour))
			cid := contextIDOf(t, rigSession, hour)
			r.writer.Landed(rigSession, cid, collectedCreation(t, r, cid))
			s.clock.hold()
			run := prepareRacingCollectorPass(t, s, a, cid)
			head := catchuptest.HeadKey(t, rigSession, cid)
			run.startFifth(t, a, s.holds(a, bus.TimedStore, head), head, "KV-Operation: DEL\r\n")
			other := collectionTopic(t, contextIDOf(t, rigSession, 4), fmt.Sprintf("notifications.test.collect.other.%d", hour))
			r.writer.WriteKey(other, []byte("other context"), 0)
			run.finish(t, s, a)
			s.clock.release()
			s.headMarked(cid)
		}
		s.at(started, 3)
	})
}

func TestTwoInterleavedReplicasDeleteADueCreationHeadWithinTwoPairsOfPasses(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) {
		r, s := newScaledCollectionRig(t, scale)
		replicas := []*replica{s.start("a", 0, replicaConfig{}), s.start("b", 2, replicaConfig{})}
		started := time.Now()
		counted := 0
		for round := 0; time.Since(started) < 3*s.c.hour; round++ {
			cid := contextIDOf(t, rigSession, 0)
			priorHead := r.writer.Head(rigSession, cid)
			r.writer.Landed(rigSession, cid, r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, priorHead.Revision))
			seeded, err := catchup.RecordCollectionForTest(testnats.Context(t), replicas[0].service, rigSession, cid)
			if err != nil {
				t.Fatal(err)
			}
			r.writer.Landed(rigSession, cid, seeded)
			s.clock.hold()
			var prior *racingCollectorPass
			var priorReplica *replica
			qualified := true
			gone := false
		turns:
			for turn := range 4 {
				a := replicas[turn%2]
				before := r.writer.Head(rigSession, cid)
				subject := catchuptest.HeadKey(t, rigSession, cid)
				publishes := a.count(t, subject)
				run := prepareRacingCollectorPass(t, s, a, cid)
				after := r.writer.Head(rigSession, cid)
				if before.Creation == nil || before.Creation.Collect == nil || before.Revision != seeded {
					t.Fatalf("the fourth step did not start under the first replica's collection record %d: %+v", seeded, before)
				}
				if after.Revision != before.Revision || a.count(t, subject) != publishes {
					t.Fatalf("a pass choosing no key replaced the kept collection record %d with %+v", before.Revision, after)
				}
				if prior != nil {
					select {
					case err := <-prior.done:
						qualified = false
						t.Logf("the held read ended at its own timeout before the other fourth step: %v", err)
						prior.held.release()
						prior.cancel()
						prior.done <- err
					default:
					}
				}
				run.startFifth(t, a, s.holds(a, bus.TimedRead, subject), "$JS.API.STREAM.MSG.GET."+catchuptest.ContextRecordsStream, subject)
				if prior != nil {
					qualified = qualified && time.Since(prior.sentAt) < s.c.requestTimeout
					prior.complete(t, s, priorReplica, !qualified)
					if h := r.writer.Head(rigSession, cid); h.Marker {
						qualified = qualified && time.Since(run.sentAt) < s.c.requestTimeout
						// The head's absence, not a timeout, releases the other replica's read.
						select {
						case err := <-run.done:
							qualified = false
							run.done <- err
						default:
						}
						run.complete(t, s, a, !qualified)
						gone = true
						break turns
					}
				}
				prior, priorReplica = run, a
			}
			if !gone {
				prior.cancel()
				prior.held.release()
				_ = testwait.Receive(t, "the last held pass after the two pairs", prior.done)
				t.Fatalf("the due head survived the first two pairs of interleaved passes: %+v", r.writer.Head(rigSession, cid))
			}
			s.clock.release()
			if qualified {
				counted++
			}
		}
		t.Logf("the interleaving schedule ran for %s, at least three case hours of %s", time.Since(started), s.c.hour)
		if counted == 0 {
			s.judge.setAside(rigSession, "no head completed both held reads before their own timeout")
		}
		t.Logf("%d heads counted in three hours; each deleted within two pairs of passes", counted)
	})
}
