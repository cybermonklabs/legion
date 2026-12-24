//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

func init() {
	scaledCases["TestACreationHeadNoOlderThan72HoursKeepsItsKeysUntilItIsDue"] = hourCase(150*time.Minute, 3*time.Hour)
	scaledCases["TestACreationHeadNoOlderThan72HoursKeepsItsKeysUntilItIsDueWithACommit"] = hourCase(2*time.Hour, 4*time.Hour)
	scaledCases["TestCollectionKeepsItsBoundsAcrossA150HourOwnerOutage"] = hourCase(75*time.Minute, 210*time.Minute)
	scaledCases["TestAKeyWithNoHeadGoesWithin74HoursOfItsWriteUnlessItsHeadersNameAHeadThatNeedsIt"] = hourCase(2*time.Hour, 4*time.Hour)
	scaledCases["TestAKeyWithNoHeadGoesWithin74HoursOfItsWriteWhileItsHeadMarkerStands"] = hourCase(2*time.Hour, 288*time.Minute)
	scaledCases["TestATextStoredAgainByTheCollectorGoesWithin74HoursOfThatStoreOnceItsHeadIsPurged"] = hourCase(2*time.Hour, 4*time.Hour)
	scaledCases["TestAHeadDeleteLandsOverWritesOfOtherKeysMadeAfterItsReads"] = hourCase(2*time.Hour, 4*time.Hour)
	scaledCases["TestAHeadDeleteLandsOverWritesOfOtherKeysInEveryPassForThreeHours"] = hourCase(2*time.Hour, 4*time.Hour)
	scaledCases["TestACollectionStepAcrossAWriterHoldEndsWithItsPinnedConnectionAfterTheFifthStepsWait"] = hourCase(2*time.Hour, 4*time.Hour)
	scaledCases["TestAKeyWhoseScanMissedItsRetiredHeadKeepsItsNeededText"] = hourCase(2*time.Hour, 4*time.Hour)
	// The other replica's whole fourth step runs while this held read waits, so the read's own
	// timeout must outlast that step for any head to count.
	interleaved := hourCase(2*time.Hour, 4*time.Hour)
	interleaved.requestTimeout = time.Second
	scaledCases["TestTwoInterleavedReplicasDeleteADueCreationHeadWithinTwoPairsOfPasses"] = interleaved
}

func heldStagedPart(t *testing.T, s *scaledCollection, a *replica, c *contextClient) (string, *testnats.Withheld) {
	t.Helper()
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	change := newChangeID()
	key, err := native.ContextStagedKey(c.sid, c.ctx, change, 0)
	if err != nil {
		t.Fatal(err)
	}
	hold := a.pinned.Withhold("$KV."+native.ContextRecordsBucket+"."+key, "")
	t.Cleanup(hold.Release)
	held := s.holds(a, "$KV."+native.ContextRecordsBucket+"."+key)
	ctx, cancel := context.WithCancel(held.step(testnats.Context(t)))
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := catchup.ContextPartForTest(ctx, a.service, c.sid, c.ctx, listenerwire.CatchupVerbRegister, native.ContextPartRequest{
			Change: change, Items: []native.ContextPartItem{{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]}},
		})
		done <- err
	}()
	testwait.Receive(t, "the staged part sent before the head's collection", hold.Held())
	cancel()
	if err := testwait.Receive(t, "the interrupted part request", done); err == nil {
		t.Fatal("the part request whose send is held was acknowledged")
	}
	return key, hold
}

func TestACreationHeadNoOlderThan72HoursKeepsItsKeysUntilItIsDue(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) { youngCreationSchedule(t, scale, false) })
}

func TestACreationHeadNoOlderThan72HoursKeepsItsKeysUntilItIsDueWithACommit(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) { youngCreationSchedule(t, scale, true) })
}

func youngCreationSchedule(t *testing.T, scale time.Duration, commits bool) {
	r, s := newScaledCollectionRig(t, scale)
	a := s.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	r.writer.Landed(c.sid, c.ctx, collectedCreation(t, r, c.ctx))
	started := time.Now()
	key, hold := heldStagedPart(t, s, a, c)
	s.pass(a)
	s.headMarked(c.ctx)
	s.at(started, 1)
	hold.Release()
	testwait.Until(t, "the late staged part's store", func() (bool, bool) {
		msg, held := collectionKey(t, r, key)
		present := held && headerValueOf(msg.Header, "KV-Operation") == ""
		return present, present
	})
	old := collectionPresent(t, r, key)
	s.at(started, s.deleteHours())
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]}}})
	created := r.writer.Head(c.sid, c.ctx)
	if created.Creation == nil || created.Creation.Collect != nil {
		t.Fatalf("the first part request at the delete age after the head's delete left %+v, want a fresh creation record", created)
	}
	r.writer.Landed(c.sid, c.ctx, created.Revision)
	headKey, err := native.ContextHeadKey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	creationAt := collectionPresent(t, r, headKey).Time
	bindingRaw := collectionManifest(c, listenerwire.CatchupVerbRegister, native.ContextManifest{Change: newChangeID(), Kind: native.ContextChangeRegistration, Parts: 1, Topics: []native.ContextManifestTopic{}})
	binding, err := native.DecodeContextChallenge(bindingRaw)
	if err != nil || binding.Challenge.Revision != created.Revision || binding.Challenge.Reason != native.ContextChallengeUnknown {
		t.Fatalf("the creation head's binding is %s, %v, want its revision %d", bindingRaw, err, created.Revision)
	}
	registration := newChangeID()
	digest, err := native.TopicDigest(alphaTopic)
	if err != nil {
		t.Fatal(err)
	}
	due := int(s.deleteHours())
	textHour, commitHour := due-2, due-1
	for hour := 1; hour <= due; hour++ {
		s.at(creationAt, float64(hour))
		if hour == textHour {
			collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: registration, Items: []native.ContextPartItem{
				{Kind: native.ContextPartTopicText, Bytes: []byte(alphaTopic)},
				{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]},
			}})
		}
		if commits && hour == commitHour {
			raw := collectionManifest(c, listenerwire.CatchupVerbRegister, native.ContextManifest{
				Change: registration, Kind: native.ContextChangeRegistration, Parts: 1,
				Topics: []native.ContextManifestTopic{{Digest: digest, Follows: true}}, Acknowledges: &binding.Challenge,
			})
			if challenge, err := native.DecodeContextChallenge(raw); err == nil {
				t.Fatalf("the manifest bound to the young creation head met a new challenge an hour short of its delete age: %+v", challenge)
			}
			result, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](raw)
			if err != nil || result.Commit.Change != registration {
				t.Fatalf("the manifest an hour short of the creation record's delete age answered %s, %v, want its commit with no new challenge", raw, err)
			}
		}
		before := a.count(t, "$KV."+native.ContextRecordsBucket+"."+native.ContextSyncKey)
		s.pass(a)
		// A pass at hour h starts just after h hours, so the pass at the delete age already finds the
		// creation record older than it, and the head due.
		if hour < due && (!commits || hour < commitHour) {
			if h := r.writer.Head(c.sid, c.ctx); h.Revision != created.Revision || h.Creation == nil || h.Creation.Collect != nil {
				t.Fatalf("%d hours into the creation record the young creation head moved: %+v", hour, h)
			}
			if a.count(t, "$KV."+native.ContextRecordsBucket+"."+native.ContextSyncKey) != before {
				t.Errorf("a fallback sync joined the young creation head %d hours into its creation record", hour)
			}
			if msg := collectionPresent(t, r, key); msg.Sequence != old.Sequence {
				t.Fatalf("the young creation head lost the older part %d hours into its creation record: %+v", hour, msg)
			}
		}
	}
	if commits {
		headKeysPresent(t, r, c.sid, c.ctx)
		return
	}
	text := collectionTopic(t, c.ctx, alphaTopic)
	written := collectionPresent(t, r, text)
	follower, _ := indexKeysOf(t, c, alphaTopic, false)
	s.deleted(key)
	collectionPresent(t, r, text)
	if h := r.writer.Head(c.sid, c.ctx); h.Marker || h.Creation == nil || h.Creation.Collect == nil {
		t.Fatalf("the due head did not keep its young text: %+v", h)
	}
	for hour := due + 1 - textHour; ; hour++ {
		s.at(written.Time, float64(hour))
		s.pass(a)
		marked := r.writer.Head(c.sid, c.ctx).Marker
		// The pass at the delete age starts just after it, when the text is older than the delete age.
		if hour < due {
			collectionPresent(t, r, text)
			collectionPresent(t, r, follower)
			if marked {
				t.Fatalf("the head went while its text was only %d hours old", hour)
			}
			continue
		}
		if marked || hour >= due+2 {
			break
		}
	}
	s.deleted(text)
	s.deleted(follower)
	s.headMarked(c.ctx)
}

func TestAKeyWithNoHeadGoesWithin74HoursOfItsWriteUnlessItsHeadersNameAHeadThatNeedsIt(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) {
		r, s := newScaledCollectionRig(t, scale)
		a := s.start("a", 0, replicaConfig{})
		c := r.contextOf(1, rigSession, 0)
		r.writer.Landed(c.sid, c.ctx, collectedCreation(t, r, c.ctx))
		key, hold := heldStagedPart(t, s, a, c)
		s.pass(a)
		deleted := s.headMarked(c.ctx)
		s.at(deleted.Time, 1)
		hold.Release()
		testwait.Until(t, "the part whose original request ended to land late", func() (bool, bool) {
			msg, held := collectionKey(t, r, key)
			present := held && headerValueOf(msg.Header, "KV-Operation") == ""
			return present, present
		})
		written := collectionPresent(t, r, key)
		for hour := 1; float64(hour) <= s.deleteHours()+2; hour++ {
			s.at(written.Time, float64(hour))
			s.pass(a)
			// The first pass at or past the delete age starts just after its hour: the key is older.
			if float64(hour) < s.deleteHours() {
				collectionPresent(t, r, key)
			}
		}
		s.deleted(key)
		headKey, _ := native.ContextHeadKey(c.sid, c.ctx)
		if msg, held := collectionKey(t, r, headKey); held {
			t.Errorf("the head's marker of the delete age did not expire before the orphan's deletion: %+v", msg)
		}
	})
}

func TestAKeyWithNoHeadGoesWithin74HoursOfItsWriteWhileItsHeadMarkerStands(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) {
		r, s := newScaledCollectionRig(t, scale)
		a := s.start("a", 0, replicaConfig{})
		c := r.contextOf(1, rigSession, 0)
		r.writer.Landed(c.sid, c.ctx, collectedCreation(t, r, c.ctx))
		p := s.attempt(a, c.ctx)
		if err := p.Collect(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		head, _ := native.ContextHeadKeySubject(c.sid, c.ctx)
		hold := a.pinned.Withhold(head, "KV-Operation: DEL\r\n")
		defer hold.Release()
		held := s.holds(a, head)
		ctx, cancel := context.WithCancel(held.step(testnats.Context(t)))
		done := make(chan error, 1)
		go func() { done <- p.DeleteHeads(ctx) }()
		testwait.Receive(t, "the head delete after its live-key reads", hold.Held())
		cancel()
		if err := testwait.Receive(t, "the head-delete attempt whose send is held", done); err == nil {
			t.Fatal("the held head delete was acknowledged before it reached the server")
		}
		collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: []byte(alphaTopic)}}})
		key := collectionTopic(t, c.ctx, alphaTopic)
		written := collectionPresent(t, r, key)
		if headerValueOf(written.Header, contextHeadHeader) != "" || headerValueOf(written.Header, "Nats-Expected-Last-Subject-Sequence-Subject") != head {
			t.Fatalf("the part request's text carries the wrong head headers: %v", written.Header)
		}
		s.at(written.Time, 3)
		hold.Release()
		testwait.Until(t, "the head delete sent before both writes to land", func() (bool, bool) {
			h := r.writer.Head(c.sid, c.ctx)
			return h.Marker, h.Marker
		})
		for hour := 4; float64(hour) <= s.deleteHours()+2; hour++ {
			s.at(written.Time, float64(hour))
			s.pass(a)
			// The first pass at or past the delete age starts just after its hour: the key is older.
			if float64(hour) < s.deleteHours() {
				collectionPresent(t, r, key)
			}
		}
		s.deleted(key)
		s.headMarked(c.ctx)
	})
}

func TestAKeyWhoseScanMissedItsRetiredHeadKeepsItsNeededText(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) {
		r, s := newScaledCollectionRig(t, scale)
		seam := &guardSeam{}
		var hide atomic.Bool
		a := s.start("a", 0, replicaConfig{hooks: catchup.Hooks{
			GuardReads: seam.api,
			HeadsListing: func(_ context.Context, sid string, list func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
				status, err := list()
				if sid == "" && hide.Load() {
					status.Subjects = nil
				}
				return status, err
			},
		}})
		c := r.contextOf(1, rigSession, 0)
		c.registered(alphaTopic)
		key := collectionTopic(t, c.ctx, alphaTopic)
		written := collectionPresent(t, r, key)
		s.pass(a)
		pass := s.deleteHours() + 3
		s.at(written.Time, pass-1)
		c.retired()
		s.at(written.Time, pass)
		hide.Store(true)
		head, _ := native.ContextHeadKeySubject(c.sid, c.ctx)
		var missed atomic.Bool
		restore := catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			msg, err := leader()
			if err == nil && read.Stream == catchuptest.ContextRecordsStream && read.Seq != 0 && msg.Subject == head {
				missed.Store(true)
				return bus.SubjectMessage{}, noMessage
			}
			return msg, err
		})
		t.Cleanup(restore)
		s.pass(a)
		if !missed.Load() {
			t.Fatal("the scan did not pass over the retirement's head")
		}
		collectionPresent(t, r, key)
		requireGuardReads(t, seam, head)
	})
}

func TestATextStoredAgainByTheCollectorGoesWithin74HoursOfThatStoreOnceItsHeadIsPurged(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) {
		r, s := newScaledCollectionRig(t, scale)
		a := s.start("a", 0, replicaConfig{})
		c := r.contextOf(1, rigSession, 0)
		c.registered(alphaTopic)
		key := collectionTopic(t, c.ctx, alphaTopic)
		first := collectionPresent(t, r, key)
		s.at(first.Time, s.refreshHours()+1)
		s.pass(a)
		again := collectionPresent(t, r, key)
		head, _ := native.ContextHeadKeySubject(c.sid, c.ctx)
		if again.Sequence <= first.Sequence || headerValueOf(again.Header, contextHeadHeader) != head {
			t.Fatalf("the collector's store again carries no head: %+v", again)
		}
		before := r.streamInfo(bus.Stream).State.Msgs
		kv, err := r.js.KeyValue(testnats.Context(t), native.ContextRecordsBucket)
		if err != nil {
			t.Fatal(err)
		}
		headKey, _ := native.ContextHeadKey(c.sid, c.ctx)
		if err := kv.Purge(testnats.Context(t), headKey); err != nil {
			t.Fatal(err)
		}
		r.writer.Landed(c.sid, c.ctx, r.writer.Head(c.sid, c.ctx).Revision)
		if seq, _, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx); err != nil || seq != 0 {
			t.Fatalf("the purge marker became a context record: %d, %v", seq, err)
		}
		if got := r.streamInfo(bus.Stream).State.Msgs; got < before {
			t.Errorf("the purge removed sourced history: before %d, after %d", before, got)
		}
		r.contextOf(1, rigSession, 1).registered(betaTopic)
		for hour := 1; float64(hour) <= s.deleteHours()+2; hour++ {
			s.at(again.Time, float64(hour))
			s.pass(a)
			// The first pass at or past the delete age starts just after its hour: the key is older.
			if float64(hour) < s.deleteHours() {
				collectionPresent(t, r, key)
			}
		}
		s.deleted(key)
	})
}

func requireGuardReads(t *testing.T, seam *guardSeam, head string) {
	t.Helper()
	reads, _ := seam.readsOf("", head)
	for _, read := range reads {
		if strings.Contains(read.api, ".STREAM.INFO.") {
			return
		}
	}
	t.Errorf("no guard read of the head named in the key: %v", reads)
}

// outageContext is a context of TestCollectionKeepsItsBoundsAcrossA150HourOwnerOutage: one that
// stays registered, one retired at retiredAt, or one whose abandoned registration wrote its creation
// record at createdAt and stored its last key under it at written.
type outageContext struct {
	c                             *contextClient
	retiredAt, createdAt, written time.Time
}

func latest(times ...time.Time) time.Time {
	var last time.Time
	for _, at := range times {
		if at.After(last) {
			last = at
		}
	}
	return last
}

// requireBounds fails t unless, at now, k's context holds no key that nothing needs more than the
// delete age and two hours of s's case after the latest of its last write, the newest commit that
// touched it, the context's retirement and the creation record it lay under; no head key of a
// retired or abandoned context more than the delete age and two hours after the latest of that
// context's end and the last write under it; no deletion marker older than the delete age; and no
// needed key other than the head key, of a context still registered, the refresh age and two hours
// old.
func (k *outageContext) requireBounds(t *testing.T, s *scaledCollection, h int, now time.Time, touched map[string]time.Time) {
	t.Helper()
	r := s.r
	refreshBound, deleteAge := s.c.of(s.c.refresh)+2*s.c.hour, s.c.of(s.c.delete)
	deleteBound := deleteAge + 2*s.c.hour
	client := &bus.Client{Conn: r.operator}
	prefix := "$KV." + native.ContextRecordsBucket + "."
	ckey, err := native.ContextCkey(k.c.sid, k.c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	headKey, err := native.ContextHeadKey(k.c.sid, k.c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	registered := k.retiredAt.IsZero() && k.createdAt.IsZero()
	followed, accepted := map[string]bool{}, map[string]bool{}
	if head := r.writer.Head(k.c.sid, k.c.ctx); registered && head.Value != nil {
		for _, digest := range head.Value.Follows {
			followed[digest] = true
		}
		for _, digest := range head.Value.Registration.Accepted {
			accepted[digest] = true
		}
	}
	recent := func(digest string) bool {
		at := touched[digest]
		return !at.IsZero() && now.Sub(at) <= deleteAge
	}
	ended := latest(k.retiredAt, k.createdAt, k.written)
	filters := []string{
		prefix + ckey + ".>",
		prefix + listenerwire.CatchupFollowerIndexKeyToken + ".*." + ckey,
		prefix + listenerwire.CatchupPatternIndexKeyToken + "." + ckey + ".*",
		prefix + headKey,
	}
	for _, filter := range filters {
		status, err := client.StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, filter)
		if err != nil {
			t.Fatal(err)
		}
		for subject := range status.Subjects {
			msg, err := client.LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, subject)
			if errors.Is(err, bus.ErrNoMessage) {
				// A marker whose time to live ran out between the two reads holds nothing.
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			if headerValueOf(msg.Header, "KV-Operation") != "" {
				if now.Sub(msg.Time) > deleteAge {
					t.Fatalf("at the case's hour %d, deletion marker %s is %s old, past the delete age %s", h, subject, now.Sub(msg.Time), deleteAge)
				}
				continue
			}
			key := strings.TrimPrefix(subject, prefix)
			lastNeeded, needed := latest(msg.Time, ended), false
			if key == headKey {
				if registered {
					continue
				}
				// A head key's collection records are no write of it.
				lastNeeded = ended
			} else if _, digest, _, index := listenerwire.ParseCatchupIndexKey(key); index {
				lastNeeded = latest(lastNeeded, touched[digest])
				needed = registered && (followed[digest] || recent(digest))
			} else if digest, text := strings.CutPrefix(key, ckey+"."+native.ContextTopicKeyToken+"."); text {
				lastNeeded = latest(lastNeeded, touched[digest])
				needed = registered && (followed[digest] || accepted[digest] || recent(digest))
			} else {
				needed = registered && strings.HasPrefix(key, ckey+"."+native.ContextAuthorityKeyToken+".")
			}
			if needed && now.Sub(msg.Time) >= refreshBound {
				t.Fatalf("at the case's hour %d, needed key %s was not stored again before the refresh age and two hours, %s: %s", h, subject, refreshBound, now.Sub(msg.Time))
			}
			if !needed && now.Sub(lastNeeded) > deleteBound {
				t.Fatalf("at the case's hour %d, unneeded key %s outlived the delete age and two hours, %s: %s", h, subject, deleteBound, now.Sub(lastNeeded))
			}
		}
	}
}

// headGone fails t unless k's head key holds a deletion marker or nothing.
func (k *outageContext) headGone(t *testing.T, r *rig, what string) {
	t.Helper()
	key, err := native.ContextHeadKey(k.c.sid, k.c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if msg, held := collectionKey(t, r, key); held && headerValueOf(msg.Header, "KV-Operation") == "" {
		t.Errorf("%s kept its head to the outage's end: %+v", what, msg)
	}
}

// Through twice the delete age and an hour of the case's hours with no partition owner (case (10)'s
// second run, 150 hours at R7's ages), catch-up stores follows, unfollows, registrations again and
// abandoned staged parts of a registered context, registrations of new contexts that retire an hour
// later, and abandoned registrations of new contexts whose creation heads no commit follows, each at
// a steady rate, and after the pass of each hour every context keeps its bounds (requireBounds).
// Every other follow is unfollowed an hour later, so its text, touched then, is still needed when
// it is older than the refresh age and two hours; the others are unfollowed at once. The outage
// outlasts the first deletes by more than the delete age, so each bound is reached.
func TestCollectionKeepsItsBoundsAcrossA150HourOwnerOutage(t *testing.T) {
	runScaledCase(t, ownerOutage)
}

func ownerOutage(t *testing.T, scale time.Duration) {
	r, s := newScaledCollectionRig(t, scale)
	// A context's byte-budget key leaves by its own 6-hour time to live, here 1.2 of the case's
	// hours: as at R7's ages, longer than the skip window with S and shorter than the refresh age.
	a := s.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetSpeedUp: int64(6 * time.Hour / s.c.of(72*time.Minute))}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	contexts := []*outageContext{{c: c}}
	var retiring, firstRetired, firstAbandoned *outageContext
	var retiredHour, abandonedHour int
	touched := map[string]time.Time{}
	touch := func(topic string, seq uint64) {
		digest, _ := native.TopicDigest(topic)
		touched[digest] = commitStoredAt(t, r, seq)
	}
	outage := int(2*s.deleteHours()) + 1
	left := ""
	started := time.Now()
	for h := range outage + 1 {
		s.at(started, float64(h))
		if left != "" {
			touch(left, c.unfollowed(left))
			left = ""
		}
		topic := fmt.Sprintf("notifications.test.collect.outage.%d", h)
		touch(topic, c.followed(topic))
		if h%2 == 1 {
			left = topic
		} else {
			touch(topic, c.unfollowed(topic))
			touch(topic, c.registered(topic).Commit.Seq)
		}
		collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]}}})
		switch h % 4 {
		case 0:
			topic := fmt.Sprintf("notifications.test.collect.outage.retiring.%d", h)
			retiring = &outageContext{c: r.contextOf(1, rigSession, 10+h/4)}
			touch(topic, retiring.c.registered(topic).Commit.Seq)
			contexts = append(contexts, retiring)
		case 1:
			retiring.retiredAt = commitStoredAt(t, r, retiring.c.retired())
			if firstRetired == nil {
				firstRetired, retiredHour = retiring, h
			}
		case 2:
			abandoned := &outageContext{c: r.contextOf(1, rigSession, 20+h/4)}
			n := abandoned.c
			abandonedParts, err := listenerwire.EncodeCatchupAuthorityParts(n.sid, n.scope, false, n.projects)
			if err != nil {
				t.Fatal(err)
			}
			collectionPart(n, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{
				{Kind: native.ContextPartTopicText, Bytes: []byte(fmt.Sprintf("notifications.test.collect.outage.abandoned.%d", h))},
				{Kind: native.ContextPartStagedAuthorityPart, Bytes: abandonedParts[0]},
			}})
			abandoned.written = time.Now()
			created := r.writer.Head(n.sid, n.ctx)
			if created.Creation == nil || created.Value != nil {
				t.Fatalf("the abandoned registration of %s left %+v, want its creation record", n.ctx, created)
			}
			headKey, _ := native.ContextHeadKey(n.sid, n.ctx)
			abandoned.createdAt = collectionPresent(t, r, headKey).Time
			contexts = append(contexts, abandoned)
			if firstAbandoned == nil {
				firstAbandoned, abandonedHour = abandoned, h
			}
		}
		now := s.pass(a)
		for _, k := range contexts {
			k.requireBounds(t, s, h, now, touched)
		}
	}
	firstRetired.headGone(t, r, fmt.Sprintf("the context retired at the case's hour %d", retiredHour))
	firstAbandoned.headGone(t, r, fmt.Sprintf("the creation head of the registration abandoned at the case's hour %d", abandonedHour))
}
