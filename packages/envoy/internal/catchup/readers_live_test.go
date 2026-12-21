//go:build natslive

package catchup_test

import (
	"encoding/json"
	"errors"
	"reflect"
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

// inRow sends a reader's request to replica a in the resolution case row through start, which sends
// it and returns what waits for its answer, and makes two of the (24h) inputs on a's pinned
// connection while it runs: the partial head-subject read cuts the connection while the scan is
// withheld, and the restore across the reads, recorded under label, lands between the scan and the
// second status read of ENVOY_NOTIFICATIONS. After the cut it waits for the replica's next pinned
// connection, so the next reader's request reaches its own scan.
func inRow[A any](t *testing.T, r *rig, a *replica, row, label string, start func() func() A) A {
	t.Helper()
	switch row {
	case "24h partial head-subject read":
		held := a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj"`)
		defer held.Release()
		answer := start()
		testwait.Receive(t, "the head-subject scan to be withheld", held.Held())
		a.pinned.Cut()
		got := answer()
		held.Release()
		a.pinned.Restore()
		awaitServing(t, r, a)
		return got
	case "24h restore across the reads":
		scan := a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj"`)
		defer scan.Release()
		answer := start()
		testwait.Receive(t, "the scan before the second status read", scan.Held())
		again := a.pinned.Withhold("$JS.API.STREAM.INFO."+bus.Stream, "")
		defer again.Release()
		scan.Release()
		testwait.Receive(t, "the second status read", again.Held())
		r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-across-the-" + label + "-reads", PreviousStreamID: r.writer.NotificationsIdentity(), StreamID: "across-the-" + label + "-reads", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq})
		again.Release()
		return answer()
	}
	return start()()
}

// readerTail sends c's tail check to replica a in the resolution case row (inRow).
func readerTail(t *testing.T, r *rig, a *replica, row string, c *contextClient) listenerwire.CatchupTailAnswer {
	t.Helper()
	requestID := newRequestID()
	body := encode(t, listenerwire.CatchupTailRequest{RequestID: requestID})
	return inRow(t, r, a, row, "tail", func() func() listenerwire.CatchupTailAnswer {
		answer := askAsync[listenerwire.CatchupTailAnswer](c, listenerwire.CatchupVerbTail, body)
		return func() listenerwire.CatchupTailAnswer {
			got := receivedTail(t, "the tail check of "+row, answer)
			if got.RequestID != requestID {
				t.Fatalf("the tail check %s was answered for request %s", requestID, got.RequestID)
			}
			return got
		}
	})
}

// readerCase is a merged or a stored read of a context by its client: start sends it and returns
// what waits for its answer's refusal, nil for a result; label names it in a test-written record.
type readerCase struct {
	name, label string
	start       func() func() *listenerwire.CatchupRefusal
}

// readersOf are n's merged read from read_seq 0 and its stored read of the project-less alphaTopic
// from its start, both under the identities the rig's writer reads now.
func readersOf(t *testing.T, r *rig, n *client) []readerCase {
	t.Helper()
	return []readerCase{
		{name: "merged read", label: "merged", start: func() func() *listenerwire.CatchupRefusal {
			id := newRequestID()
			r.idle(n.ctx)
			n.send(merged(id, r.writer.MailboxIdentity(), 0))
			return func() *listenerwire.CatchupRefusal {
				answer, _ := n.answerOf(id)
				return answer.Refusal
			}
		}},
		{name: "stored read", label: "stored", start: func() func() *listenerwire.CatchupRefusal {
			answer := n.storedReadLater(readAfter(alphaTopic, r.writer.NotificationsIdentity(), 0, 10))
			return func() *listenerwire.CatchupRefusal {
				got := testwait.Receive(t, "the stored read's answer", answer)
				if got.err != nil {
					t.Fatal(got.err)
				}
				return got.answer.Refusal
			}
		}},
	}
}

// unavailableRead is a read's unavailable refusal with the one-second retry.
func unavailableRead() listenerwire.CatchupRefusal {
	return listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: new(uint64(listenerwire.CatchupUnavailableRetryAfterMs))}
}

// readRefused fails t unless got is the refusal want.
func readRefused(t *testing.T, what string, got *listenerwire.CatchupRefusal, want listenerwire.CatchupRefusal) {
	t.Helper()
	if got == nil || !reflect.DeepEqual(*got, want) {
		raw, _ := json.Marshal(got)
		wanted, _ := json.Marshal(want)
		t.Errorf("%s was answered the refusal %s, want %s", what, raw, wanted)
	}
}

// readServed fails t unless a read was answered no refusal.
func readServed(t *testing.T, what string, got *listenerwire.CatchupRefusal) {
	t.Helper()
	if got != nil {
		raw, _ := json.Marshal(got)
		t.Errorf("%s was refused %s, want its result", what, raw)
	}
}

// syncPut is the bucket's sequence of the newest put of h.sync, 0 for none.
func syncPut(t *testing.T, r *rig) uint64 {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, native.ContextSyncKeySubject)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the newest put of %s: %v", native.ContextSyncKeySubject, err)
	}
	return msg.Sequence
}

// landSync puts h.sync as a test identity and waits until ENVOY_NOTIFICATIONS stores its record,
// so a reader that proves a head's landing by reads alone finds every earlier bucket write landed.
func landSync(t *testing.T, r *rig) {
	t.Helper()
	before := r.streamInfo(bus.Stream).State.LastSeq
	r.writer.WriteKey(native.ContextSyncKey, encode(t, listenerwire.CatchupContextSync{Nonce: newChangeID()}), syncPut(t, r))
	testwait.Until(t, "the test-written sync's record to land", func() (uint64, bool) {
		msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), bus.Stream, native.ContextSyncSubject)
		return msg.Sequence, err == nil && msg.Sequence > before
	})
}

// Every reader answers each resolution case as its class says: on each fixture of the resolver's
// rows, a pair gives the tail check its registered result naming that pair, and then the merged read
// and the stored read their result; each (24h) input of the first list gives each reader
// unavailable with its retry, and writes no confirmation and no witness record, nothing but the
// tail check's landing wait's sync; and each of the four unknown histories gives the tail check the
// unknown challenge whose binding names the head as it stands and refuses both reads unknown, with
// no write but that sync. The reads come after the tail check, whose sync proves the landing of a
// head whose records have all expired, since a read proves it by reads alone.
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
			n := r.client(1, c.ctx)
			for _, read := range readersOf(t, r, n) {
				what := "the " + read.name + " of " + row.name
				refusal := inRow(t, r, a, row.name, read.label, read.start)
				switch state.want.Outcome {
				case listenerwire.CatchupResolutionPair:
					readServed(t, what, refusal)
				case listenerwire.CatchupResolutionUnavailable:
					readRefused(t, what, refusal, unavailableRead())
					committedNothing(t, r, c, what, revision, before)
				default:
					readRefused(t, what, refusal, listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnknown})
					committedNothing(t, r, c, what, revision, before)
				}
			}
		})
	}
}

// No reader confirms or writes a witness on a retired or lost head ((24d) and (24j)): on (24d)'s
// state with a retirement written over the re-landed head, on that state with the loss mark, and on
// a restore of the bucket that writes the loss mark on a registration no reader confirmed
// (restoredHeadHistory), the tail check answers a challenge that binds the head, retired naming the
// retirement record's seq and stream or unknown, and the merged read and the stored read are
// refused, retired naming that seq or unknown; none writes anything but the landing wait's sync.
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
			refusal := listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnknown}
			if row.retired {
				refusal = listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalRetired, RetirementSeq: &landed}
			}
			for _, read := range readersOf(t, r, r.client(1, c.ctx)) {
				what := "the " + read.name + " of the " + row.name + " head"
				readRefused(t, what, read.start()(), refusal)
				committedNothing(t, r, c, what, revision, before)
			}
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

// A merged read and a stored read of a head whose newest value has not landed answer unavailable,
// with no landing wait: with the head source paused, a test identity writes a follow over N's head,
// and each read answers unavailable with the one-second retry, with no landing wait counted under
// any path and no put of h.sync. Once the source resumes and the value lands, both reads are served.
func TestAMergedOrStoredReadOfAnUnlandedHeadAnswersUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{env: []string{catchup.LandingWaitSetting + "=250ms", catchup.ClockSkewSetting + "=0s"}})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	pauseHeadSource(t, r, 1)
	h := r.writer.Head(c.sid, c.ctx)
	v := *h.Value
	v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
	revision := r.writer.WriteHead(c.sid, c.ctx, v, h.Revision)
	paths := []string{"step2", "tail_check", "retirement", "collector"}
	waits := map[string]int64{}
	for _, path := range paths {
		waits[path] = landingWaitsOf(t, a, path)
	}
	synced := syncPut(t, r)
	reads := readersOf(t, r, r.client(1, c.ctx))
	for _, read := range reads {
		readRefused(t, "the "+read.name+" of the unlanded head", read.start()(), unavailableRead())
	}
	for _, path := range paths {
		if got := landingWaitsOf(t, a, path) - waits[path]; got != 0 {
			t.Errorf("the reads of the unlanded head counted %d landing waits under %s, want none", got, path)
		}
	}
	if got := syncPut(t, r); got != synced {
		t.Errorf("the reads of the unlanded head put h.sync at %d, want its newest put still %d", got, synced)
	}
	resumeHeadSource(t, r, 1)
	r.writer.Landed(c.sid, c.ctx, revision)
	for _, read := range reads {
		readServed(t, "the "+read.name+" once the head landed", read.start()())
	}
}
