//go:build natslive

package catchup_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// headState is the SHA-256 of what c's head key holds as stored, or of the empty string where it
// holds no value: a delete marker or no message.
func headState(t *testing.T, r *rig, c *contextClient) string {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, catchuptest.HeadKey(t, c.sid, c.ctx))
	var data []byte
	switch {
	case errors.Is(err, bus.ErrNoMessage):
	case err != nil:
		t.Fatalf("read the head key of %s: %v", c.ctx, err)
	case len(msg.Header["KV-Operation"]) == 0:
		data = msg.Data
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// bucketWrites is what the bucket's stream still holds of the writes it stored after before, in
// order. The bucket keeps the last write of each key, so one that a later write of its key replaced
// is not among them.
func bucketWrites(t *testing.T, r *rig, before uint64) []bus.SubjectMessage {
	t.Helper()
	var writes []bus.SubjectMessage
	for n, last := before+1, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; n <= last; n++ {
		msg, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), catchuptest.ContextRecordsStream, n)
		if errors.Is(err, bus.ErrNoMessage) {
			continue
		}
		if err != nil {
			t.Fatalf("read the bucket's message %d: %v", n, err)
		}
		writes = append(writes, msg)
	}
	return writes
}

// onlyLandingSyncs fails t unless every message the bucket's stream stored after before is a sync
// record, the one write a challenge or a refused change makes.
func onlyLandingSyncs(t *testing.T, r *rig, what string, before uint64, allowed ...string) {
	t.Helper()
	for _, msg := range bucketWrites(t, r, before) {
		if msg.Subject != native.ContextSyncKeySubject && !slices.Contains(allowed, msg.Subject) {
			t.Errorf("%s wrote %s at %d, want nothing but the landing wait's sync", what, msg.Subject, msg.Sequence)
		}
	}
}

// bindingWant is what a challenge's binding must hold beside its context and its time.
type bindingWant struct {
	reason     string
	retirement *native.ContextRetirementPair
}

// boundBy fails t unless challenge, the answer to change, binds the state c's head key holds now:
// its ckey, the bucket's identity, the head key's revision, the digest of its value, the history of
// ENVOY_NOTIFICATIONS with no recorded restore, want's reason and retirement, a time between from
// and to, and that it encodes within native's maxima.
func boundBy(t *testing.T, r *rig, c *contextClient, change string, challenge native.ContextChallenge, want bindingWant, from, to time.Time) {
	t.Helper()
	ckey, err := native.ContextCkey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	history, err := native.ContextHistory(r.writer.NotificationsIdentity(), nil)
	if err != nil {
		t.Fatal(err)
	}
	b := challenge.Challenge
	if challenge.Change != change {
		t.Errorf("the challenge names the change %s, want %s", challenge.Change, change)
	}
	if b.Context != ckey || b.Generation != r.writer.ContextRecordsIdentity() || b.Revision != r.writer.Head(c.sid, c.ctx).Revision ||
		b.State != headState(t, r, c) || b.History != history || b.Reason != want.reason {
		t.Errorf("the binding is %+v, want context %s, generation %s, revision %d, state %s, history %s and reason %s",
			b, ckey, r.writer.ContextRecordsIdentity(), r.writer.Head(c.sid, c.ctx).Revision, headState(t, r, c), history, want.reason)
	}
	if (b.Retirement == nil) != (want.retirement == nil) || b.Retirement != nil && *b.Retirement != *want.retirement {
		t.Errorf("the binding names the retirement %+v, want %+v", b.Retirement, want.retirement)
	}
	if b.At.Before(from) || b.At.After(to) {
		t.Errorf("the binding's at is %s, want the service's clock at the read, between %s and %s", b.At, from, to)
	}
	encoded, err := native.EncodeContextChallenge(challenge)
	if err != nil || len(encoded) > native.ContextChallengeMaxBytes {
		t.Errorf("the challenge encodes to %d bytes (%v), want at most %d", len(encoded), err, native.ContextChallengeMaxBytes)
	}
	if binding, err := native.EncodeContextBinding(b); err != nil || len(binding) > native.ContextBindingMaxBytes {
		t.Errorf("the binding encodes to %d bytes (%v), want at most %d", len(binding), err, native.ContextBindingMaxBytes)
	}
}

// unresolvedRegistration writes, test-written, a registration of c confirmed under an identity of
// ENVOY_NOTIFICATIONS that the recorded restores do not reach, with no witness, and lets every record
// of its head subject expire, so the resolver gives unknown.
func unresolvedRegistration(t *testing.T, r *rig, c *contextClient) {
	t.Helper()
	_, revision, seq := unconfirmedRegistration(t, r, c)
	v := *r.writer.Head(c.sid, c.ctx).Value
	v.Registration.Identity.Revision, v.Change.Identity.Revision = new(revision), new(revision)
	v.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: seq, Stream: resolutionStream(t, "archive")}
	revision = r.writer.WriteHead(c.sid, c.ctx, v, revision)
	(resolutionState{c: c, expireThrough: r.writer.Landed(c.sid, c.ctx, revision)}).expireRecords(t, r)
}

// retiredOverUnresolved writes, test-written, a retirement over unresolvedRegistration's state once
// its records have expired, so the stream holds the retirement's own record.
func retiredOverUnresolved(t *testing.T, r *rig, c *contextClient) {
	t.Helper()
	unresolvedRegistration(t, r, c)
	h := r.writer.Head(c.sid, c.ctx)
	v := *h.Value
	v.Status, v.StatusBefore = listenerwire.CatchupStatusRetired, listenerwire.CatchupStatusRegistered
	v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, h.Revision))
}

// A challenge commits nothing and writes no creation record, no confirmation and no witness record:
// a registration sent without acknowledges against each state that is no registration in force is
// answered native.ContextChallenge, listenerwire/native's challenge answer, which decodes through
// native.DecodeContextChallenge within its maxima and binds the state as read, and the bucket's
// last sequence moves by the landing wait's sync and, for an unknown challenge, one read fence over
// the head it answered from (R7).
// Its rows: no head key, a creation record, a lost head, a retirement, which answers retired with
// the retirement record's pair, a registration that resolves unknown, and (25g)'s three states, a
// retirement, whose own record the stream still holds, over a registration that resolves unknown, a
// retirement whose own record has left ENVOY_NOTIFICATIONS and a collection of a retired head. In
// each (25g) state a tail check comes first and the registration after it, each answering the
// unknown challenge and collecting nothing; where the retirement's own record has left, every record
// of the bucket's source has, so the first tail check answers unavailable and puts its replica's
// sync, and its retry once that sync's record lands answers the challenge. The (25g) rows read at a
// replica clock past the deletion age, so every key the context holds is old enough for a
// collection to delete, and a step 2 that collected would write.
func TestAChallengeCarriesItsBindingAndWritesNothingButTheLandingSync(t *testing.T) {
	unknown := bindingWant{reason: native.ContextChallengeUnknown}
	rows := []struct {
		name  string
		build func(t *testing.T, r *rig, c *contextClient) bindingWant
	}{
		{"no head key", func(t *testing.T, r *rig, c *contextClient) bindingWant { return unknown }},
		{"a creation record", func(t *testing.T, r *rig, c *contextClient) bindingWant {
			r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, 0))
			return unknown
		}},
		{"a lost head", func(t *testing.T, r *rig, c *contextClient) bindingWant {
			c.registered(alphaTopic)
			h := r.writer.Head(c.sid, c.ctx)
			lost := *h.Value
			lost.Lost = listenerwire.CatchupLostKept
			r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, lost, h.Revision))
			return unknown
		}},
		{"a retirement", func(t *testing.T, r *rig, c *contextClient) bindingWant {
			c.registered(alphaTopic)
			seq := c.retired()
			return bindingWant{reason: native.ContextChallengeRetired, retirement: &native.ContextRetirementPair{Seq: seq, Stream: r.writer.RegistrationStream()}}
		}},
		{"a registration that resolves unknown", func(t *testing.T, r *rig, c *contextClient) bindingWant {
			unresolvedRegistration(t, r, c)
			return unknown
		}},
		{"(25g) a retirement over a registration that resolves unknown", func(t *testing.T, r *rig, c *contextClient) bindingWant {
			retiredOverUnresolved(t, r, c)
			return unknown
		}},
		{"(25g) a retirement whose own record has left ENVOY_NOTIFICATIONS", func(t *testing.T, r *rig, c *contextClient) bindingWant {
			c.registered(alphaTopic)
			c.retired()
			(resolutionState{c: c, expireThrough: r.streamInfo(bus.Stream).State.LastSeq}).expireRecords(t, r)
			return unknown
		}},
		{"(25g) a collection of a retired head", func(t *testing.T, r *rig, c *contextClient) bindingWant {
			c.registered(alphaTopic)
			c.retired()
			forgetContextKey(t, r, catchuptest.HeadKey(t, c.sid, c.ctx))
			return unknown
		}},
	}
	var sessions []string
	for i := range rows {
		sessions = append(sessions, fmt.Sprintf("ses_challenge_%02d", i))
	}
	shared := newRig(t, rigConfig{sessions: sessions})
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := shared.on(t)
			clock := &collectionClock{}
			r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, sessions[i], 0)
			want := row.build(t, r, c)
			if strings.HasPrefix(row.name, "(25g)") {
				clock.advance(73 * time.Hour)
				what := "the tail check of " + row.name
				before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
				fences := publishesOn(t, r, fenceSubject(t, c.sid))
				answer := c.tailCheck()
				if row.name == "(25g) a retirement whose own record has left ENVOY_NOTIFICATIONS" {
					tailUnavailable(t, what+" before its replica's sync lands", answer)
					awaitSyncLanded(t, r)
					answer = c.tailCheck()
				}
				// The registration that follows runs whatever the tail check answers, so each failure
				// shows.
				if answer.Challenge == nil || answer.Challenge.Challenge.Reason != native.ContextChallengeUnknown {
					raw, _ := json.Marshal(answer)
					t.Errorf("%s answered %s, want an unknown challenge", what, raw)
				} else {
					bindsHead(t, r, c, what, answer.Challenge.ContextChallenge)
				}
				onlyLandingSyncs(t, r, what, before, fenceSubject(t, c.sid))
				if got := fences(); got != 1 {
					t.Errorf("%s wrote %d read fences, want 1", what, got)
				}
			}
			head := r.writer.Head(c.sid, c.ctx)
			text, err := native.ContextTopicKey(c.sid, c.ctx, topicDigests(t, []string{alphaTopic})[0])
			if err != nil {
				t.Fatal(err)
			}
			textBefore, textHeld := collectionKey(t, r, text)
			before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			fences := publishesOn(t, r, fenceSubject(t, c.sid))
			request := c.registerRequest(alphaTopic)
			from := clock.now()
			answer := c.registerWith(request)
			to := clock.now()
			challenge := challenged(t, "the registration of "+row.name, answer)
			boundBy(t, r, c, request.Change, challenge, want, from, to)
			if !challenge.GenerationSeen.IsZero() {
				t.Errorf("the challenge carries generation_seen %s, want none while the generation key does not exist", challenge.GenerationSeen)
			}
			onlyLandingSyncs(t, r, "the challenged registration", before, fenceSubject(t, c.sid))
			wantFences := 0
			if want.reason == native.ContextChallengeUnknown {
				wantFences = 1
			}
			if got := fences(); got != wantFences {
				t.Errorf("the challenged registration of %s wrote %d read fences, want %d", row.name, got, wantFences)
			}
			if after := r.writer.Head(c.sid, c.ctx); after.Revision != head.Revision {
				t.Errorf("the challenge moved the head from %d to %d", head.Revision, after.Revision)
			}
			if textAfter, held := collectionKey(t, r, text); held != textHeld || textAfter.Sequence != textBefore.Sequence {
				t.Errorf("the challenge changed the text key %s from %d to %d", text, textBefore.Sequence, textAfter.Sequence)
			}
		})
	}
}

// Every challenge carries the generation key's stored time as generation_seen, the server's
// timestamp of its message, or none while the key of the generation the classification read does
// not exist: no key gives none; a test-written g.<generation> gives its stored time, though the
// replica's clock is an hour ahead; and after a restore of the bucket, which starts a new
// generation, the earlier generation's key gives none.
func TestAChallengeCarriesTheGenerationKeysStoredTimeAsGenerationSeen(t *testing.T) {
	generationKey := func(t *testing.T, generation string) string {
		t.Helper()
		key, err := listenerwire.CatchupGenerationKey(generation)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	for _, row := range []struct {
		name  string
		ahead time.Duration
		build func(t *testing.T, r *rig) time.Time
	}{
		{"no generation key", 0, func(t *testing.T, r *rig) time.Time { return time.Time{} }},
		{"a test-written generation key, with the replica's clock an hour ahead", time.Hour, func(t *testing.T, r *rig) time.Time {
			key := generationKey(t, r.writer.ContextRecordsIdentity())
			r.writer.WriteKey(key, []byte{}, 0)
			msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+key)
			if err != nil {
				t.Fatal(err)
			}
			return msg.Time
		}},
		{"only the earlier generation's key after a bucket restore", 0, func(t *testing.T, r *rig) time.Time {
			earlier := r.writer.ContextRecordsIdentity()
			r.writer.WriteKey(generationKey(t, earlier), []byte{}, 0)
			writeBucketRecovery(t, r, earlier, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq, 2)
			if r.writer.ContextRecordsIdentity() == earlier {
				t.Fatal("the bucket's restore kept its generation")
			}
			return time.Time{}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			want := row.build(t, r)
			r.start("a", 0, replicaConfig{now: func() time.Time { return time.Now().Add(row.ahead) }})
			c := r.contextOf(1, rigSession, 0)
			before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			fences := publishesOn(t, r, fenceSubject(t, c.sid))
			request := c.registerRequest(alphaTopic)
			from := time.Now()
			challenge := challenged(t, "the registration of a new context", c.registerWith(request))
			to := time.Now()
			boundBy(t, r, c, request.Change, challenge, bindingWant{reason: native.ContextChallengeUnknown}, from.Add(row.ahead), to.Add(row.ahead))
			if !challenge.GenerationSeen.Equal(want) {
				t.Errorf("the challenge carries generation_seen %s, want %s", challenge.GenerationSeen, want)
			}
			onlyLandingSyncs(t, r, "the challenged registration", before, fenceSubject(t, c.sid))
			if got := fences(); got != 1 {
				t.Errorf("the challenged registration wrote %d read fences, want the one its unknown answer waits for", got)
			}
		})
	}
}

// A failed read of the generation key answers unavailable (case 25i): the pinned proxy withholds the
// challenge's read of g.<generation> until that read fails, and the registration is answered
// unavailable with its retry, no challenge, and writes nothing.
func TestAFailedReadOfTheGenerationKeyAnswersUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	held := a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+catchuptest.ContextRecordsStream, `"$KV.`+native.ContextRecordsBucket+`.g.`)
	defer held.Release()
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	answer := c.registerWith(c.registerRequest(alphaTopic))
	select {
	case <-held.Held():
	default:
		t.Fatal("the registration answered before it read the generation key")
	}
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable || answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		t.Fatalf("a registration whose read of the generation key failed was answered %+v, want unavailable with its retry", answer)
	}
	onlyLandingSyncs(t, r, "the registration whose generation key read failed", before)
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != 0 {
		t.Errorf("the refused registration wrote the head %+v", h)
	}
}
