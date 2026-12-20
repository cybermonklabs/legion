//go:build natslive

package catchup_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// tailUnavailable fails t unless answer is the tail check's unavailable refusal with the one-second
// retry.
func tailUnavailable(t *testing.T, what string, answer listenerwire.CatchupTailAnswer) {
	t.Helper()
	if refusal := answer.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable ||
		refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s answered %s, want unavailable with retry_after_ms %d", what, raw, listenerwire.CatchupUnavailableRetryAfterMs)
	}
}

// headRevision is the revision of c's head key, read without decoding its value, 0 for none.
func headRevision(t *testing.T, r *rig, c *contextClient) uint64 {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, catchuptest.HeadKey(t, c.sid, c.ctx))
	if errors.Is(err, bus.ErrNoMessage) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the head key of %s: %v", c.ctx, err)
	}
	return msg.Sequence
}

// bindsHead fails t unless challenge binds the head c's key holds now: the context's ckey, the
// bucket's identity, the key's revision and the digest of what it holds as stored.
func bindsHead(t *testing.T, r *rig, c *contextClient, what string, challenge native.ContextChallenge) {
	t.Helper()
	ckey, err := native.ContextCkey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, revision := challenge.Challenge, headRevision(t, r, c)
	if b.Context != ckey || b.Generation != r.writer.ContextRecordsIdentity() || b.Revision != revision || b.State != headState(t, r, c) {
		t.Errorf("%s bound %+v, want context %s, generation %s, revision %d and state %s", what, b, ckey, r.writer.ContextRecordsIdentity(), revision, headState(t, r, c))
	}
}

// receivedTail waits for a tail check sent off the test's goroutine and returns its answer.
func receivedTail(t *testing.T, what string, answer <-chan asked[listenerwire.CatchupTailAnswer]) listenerwire.CatchupTailAnswer {
	t.Helper()
	got := testwait.Receive(t, what, answer)
	if got.err != nil {
		t.Fatalf("%s: %v", what, got.err)
	}
	return got.answer
}

// readerTail sends c's tail check to replica a in the resolution case row, which two of the (24h)
// inputs make on a's pinned connection: the partial head-subject read cuts the connection while
// the scan is withheld, and the restore across the reads lands between the scan and the second
// status read of ENVOY_NOTIFICATIONS.
func readerTail(t *testing.T, r *rig, a *replica, row string, c *contextClient) listenerwire.CatchupTailAnswer {
	t.Helper()
	body := encode(t, listenerwire.CatchupTailRequest{RequestID: newRequestID()})
	switch row {
	case "24h partial head-subject read":
		held := a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj"`)
		defer held.Release()
		answer := askAsync[listenerwire.CatchupTailAnswer](c, listenerwire.CatchupVerbTail, body)
		testwait.Receive(t, "the head-subject scan to be withheld", held.Held())
		a.pinned.Cut()
		return receivedTail(t, "the tail check whose scan was cut", answer)
	case "24h restore across the reads":
		scan := a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj"`)
		defer scan.Release()
		answer := askAsync[listenerwire.CatchupTailAnswer](c, listenerwire.CatchupVerbTail, body)
		testwait.Receive(t, "the scan before the second status read", scan.Held())
		again := a.pinned.Withhold("$JS.API.STREAM.INFO."+bus.Stream, "")
		defer again.Release()
		scan.Release()
		testwait.Receive(t, "the second status read", again.Held())
		r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-across-the-tail-reads", PreviousStreamID: r.writer.NotificationsIdentity(), StreamID: "across-the-tail-reads", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq})
		again.Release()
		return receivedTail(t, "the tail check across the restore", answer)
	}
	return c.tailCheck()
}

// Every reader answers each resolution case as its class says: on each fixture of the resolver's
// rows, a pair gives the tail check's registered result naming that pair; each (24h) input of the
// first list gives unavailable with its retry, and writes no confirmation and no witness record,
// nothing but the landing wait's sync; and each of the four unknown histories gives the unknown
// challenge whose binding names the head as it stands, with no write but that sync.
func TestEveryReaderAnswersEachResolutionCase(t *testing.T) {
	for _, row := range resolutionCases {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			state := row.build(t, r)
			a := r.start("reader", 2, recoveryReplicaConfig())
			c := state.c
			revision, before := headRevision(t, r, c), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			what := "the tail check of " + row.name
			answer := readerTail(t, r, a, row.name, c)
			switch state.want.Outcome {
			case listenerwire.CatchupResolutionPair:
				if got := registeredTail(t, what, answer).Registration; got.Seq != state.want.Pair.Seq || got.Stream != state.want.Pair.Stream {
					t.Errorf("%s answered the registration %+v, want the resolved pair %+v", what, got, *state.want.Pair)
				}
			case listenerwire.CatchupResolutionUnavailable:
				tailUnavailable(t, what, answer)
				committedNothing(t, r, c, what, revision, before)
			default:
				bindsHead(t, r, c, what, tailChallenge(t, what, native.ContextChallengeUnknown, answer))
				committedNothing(t, r, c, what, revision, before)
			}
		})
	}
}

// No reader confirms or writes a witness on a retired or lost head ((24d) and (24j)): on (24d)'s
// state with a retirement written over the re-landed head, on that state with the loss mark, and on
// a restore of the bucket that writes the loss mark on a registration no reader confirmed
// (restoredHeadHistory), the tail check answers a challenge that binds the head, retired naming the
// retirement record's seq and stream or unknown, and writes nothing but the landing wait's sync.
func TestNoReaderConfirmsOrWritesAWitnessOnARetiredOrLostHead(t *testing.T) {
	over24d := func(t *testing.T, state func(v *listenerwire.CatchupContextHead)) (*rig, *contextClient, uint64) {
		r := newRig(t, rigConfig{})
		c := testWrittenResolution(t, r, "24d").c
		h := r.writer.Head(c.sid, c.ctx)
		v := *h.Value
		state(&v)
		return r, c, r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, h.Revision))
	}
	for _, row := range []struct {
		name    string
		retired bool
		build   func(t *testing.T) (*rig, *contextClient, uint64)
	}{
		{name: "(24d) retired", retired: true, build: func(t *testing.T) (*rig, *contextClient, uint64) {
			return over24d(t, func(v *listenerwire.CatchupContextHead) {
				v.Status, v.StatusBefore = listenerwire.CatchupStatusRetired, listenerwire.CatchupStatusRegistered
				v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: v.Registration.Identity.Origin}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
			})
		}},
		{name: "(24d) lost", build: func(t *testing.T) (*rig, *contextClient, uint64) {
			return over24d(t, func(v *listenerwire.CatchupContextHead) { v.Lost = listenerwire.CatchupLostKept })
		}},
		{name: "(24j) a restore of the bucket with its loss mark", build: func(t *testing.T) (*rig, *contextClient, uint64) {
			r, c := restoredHeadHistory(t, true)
			return r, c, 0
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, c, landed := row.build(t)
			r.start("reader", 2, recoveryReplicaConfig())
			revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			what := "the tail check of the " + row.name + " head"
			reason := native.ContextChallengeUnknown
			if row.retired {
				reason = native.ContextChallengeRetired
			}
			challenge := tailChallenge(t, what, reason, c.tailCheck())
			bindsHead(t, r, c, what, challenge)
			if want := (native.ContextRetirementPair{Seq: landed, Stream: r.writer.RegistrationStream()}); row.retired && (challenge.Challenge.Retirement == nil || *challenge.Challenge.Retirement != want) {
				t.Errorf("%s names the retirement %+v, want its record's pair %+v", what, challenge.Challenge.Retirement, want)
			}
			committedNothing(t, r, c, what, revision, before)
		})
	}
}

// A tail check answers unknown and collects nothing after each retirement of (25g): a retirement,
// whose own record the stream still holds, over a registration that resolves unknown, a retirement
// whose own record has left ENVOY_NOTIFICATIONS, and a retired head a collection has deleted. At a
// replica clock past the deletion age, so every key the context holds is old enough for a
// collection, each tail check answers the unknown challenge that binds the head, and leaves the head
// key and the topic's text as they were, with no write but the landing wait's sync.
func TestATailCheckAnswersUnknownAndCollectsNothingAfterEachRetirementOf25g(t *testing.T) {
	for _, row := range []struct {
		name  string
		build func(t *testing.T, r *rig, c *contextClient)
	}{
		{"a retirement over a registration that resolves unknown", func(t *testing.T, r *rig, c *contextClient) {
			unresolvedRegistration(t, r, c, false)
			h := r.writer.Head(c.sid, c.ctx)
			v := *h.Value
			v.Status, v.StatusBefore = listenerwire.CatchupStatusRetired, listenerwire.CatchupStatusRegistered
			v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
			r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, h.Revision))
		}},
		{"a retirement whose own record has left ENVOY_NOTIFICATIONS", func(t *testing.T, r *rig, c *contextClient) {
			c.registered(alphaTopic)
			c.retired()
			(resolutionState{c: c, expireThrough: r.streamInfo(bus.Stream).State.LastSeq}).expireRecords(t, r)
		}},
		{"a retired head a collection has deleted", func(t *testing.T, r *rig, c *contextClient) {
			c.registered(alphaTopic)
			c.retired()
			forgetContextKey(t, r, catchuptest.HeadKey(t, c.sid, c.ctx))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			row.build(t, r, c)
			clock.advance(73 * time.Hour)
			text := collectionTopic(t, c.ctx, alphaTopic)
			textBefore, textHeld := collectionKey(t, r, text)
			revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			what := "the tail check after " + row.name
			bindsHead(t, r, c, what, tailChallenge(t, what, native.ContextChallengeUnknown, c.tailCheck()))
			committedNothing(t, r, c, what, revision, before)
			if textAfter, held := collectionKey(t, r, text); held != textHeld || textAfter.Sequence != textBefore.Sequence {
				t.Errorf("%s changed the text key %s from %d to %d", what, text, textBefore.Sequence, textAfter.Sequence)
			}
		})
	}
}

// A tail check over an unconfirmed head whose registration resolves unknown writes no confirmation
// ((25m)'s tail half): the head names no position, a witness under an identity no recorded restore
// reaches, and every record of its subject has expired. The tail check classifies before any write,
// answers the unknown challenge that binds the head, and writes nothing but the landing wait's
// sync, so the registration stays unconfirmed.
func TestATailCheckOverAnUnconfirmedUnknownHeadWritesNoConfirmation(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	_, revision, seq := unconfirmedRegistration(t, r, c)
	v := *r.writer.Head(c.sid, c.ctx).Value
	v.Registration.Identity.Revision, v.Change.Identity.Revision = new(revision), new(revision)
	v.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: v.Registration.Identity, Seq: seq, Stream: resolutionStream(t, "archive")}
	revision = r.writer.WriteHead(c.sid, c.ctx, v, revision)
	(resolutionState{c: c, expireThrough: r.writer.Landed(c.sid, c.ctx, revision)}).expireRecords(t, r)
	r.start("a", 0, replicaConfig{})
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	const what = "the tail check of the unconfirmed head that resolves unknown"
	bindsHead(t, r, c, what, tailChallenge(t, what, native.ContextChallengeUnknown, c.tailCheck()))
	committedNothing(t, r, c, what, revision, before)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.Seq != nil {
		t.Errorf("%s left the head %+v, want its registration unconfirmed", what, h)
	}
}

// A tail check over a retirement of an expired unconfirmed registration answers unknown (case 12,
// fourth run): a registration commits and is never confirmed, since its replica is lost first, and
// its record expires; a test identity then writes a retirement directly over its head key, which no
// path of the service makes, carrying the registration as a retirement carries it, its accepted
// identity's revision written as the revision it names, and the retirement's record expires too.
// Its registration then resolves only by the expiry fallback, so the tail check answers the unknown
// challenge with no write but the landing wait's sync and no confirmation. The registration sent
// again without acknowledges commits nothing, and only the registration sent with acknowledges
// equal to the tail check's binding in every field but at commits.
func TestATailCheckOverARetirementOfAnExpiredUnconfirmedRegistrationAnswersUnknown(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	request, revision, cut := committedBeforeReplicaLoss(t, r, c)
	expireUnconfirmed(t, r, cut)
	v := *r.writer.Head(c.sid, c.ctx).Value
	v.Status, v.StatusBefore = listenerwire.CatchupStatusRetired, listenerwire.CatchupStatusRegistered
	v.Registration.Identity.Revision = new(revision)
	v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	retired := r.writer.WriteHead(c.sid, c.ctx, v, revision)
	// A retained retirement record carries the registration's identity, so the resolver would answer row 7, not the expiry fallback.
	(resolutionState{c: c, expireThrough: r.writer.Landed(c.sid, c.ctx, retired)}).expireRecords(t, r)
	r.start("a", 2, recoveryReplicaConfig())
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	const what = "the tail check of the retirement over the expired unconfirmed registration"
	from := time.Now()
	answer := c.tailCheck()
	challenge := tailChallenge(t, what, native.ContextChallengeUnknown, answer)
	boundBy(t, r, c, answer.RequestID, challenge, bindingWant{reason: native.ContextChallengeUnknown}, from, time.Now())
	committedNothing(t, r, c, what, retired, before)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.Seq != nil {
		t.Errorf("%s left the head %+v, want the registration unconfirmed", what, h)
	}
	again := retryOf(request)
	again.Acknowledges = nil
	challengeOf(t, r, c, "the registration sent again without acknowledges", again)
	acknowledged := acknowledging(request, challenge.Challenge)
	replacedBy(t, r, c, "the registration acknowledging the tail check's binding", acknowledged, admitted(t, "the acknowledged registration", c.registerWith(acknowledged)))
}
