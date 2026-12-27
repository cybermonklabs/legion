//go:build natslive

package catchup_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// transferredSet is a context whose registration activated the transfer of key, on a gate replica
// whose clock is clock.
type transferredSet struct {
	g       *gate
	key     native.Transfer
	c       *contextClient
	clock   *collectionClock
	request listenerwire.CatchupRegisterRequest
	result  listenerwire.CatchupRegisterResult
}

// activateDistinctSet starts a gate replica as startGate does, on a clock the test may advance, and
// activates a transfer whose followed subjects are transferFollowed by a registration of betaTopic.
func activateDistinctSet(t *testing.T) transferredSet {
	t.Helper()
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	histories, logs := catchuptest.NewHistories(), &logLines{}
	a := r.start("a", 0, replicaConfig{histories: histories, logger: slog.New(slog.NewJSONHandler(logs, nil)), now: clock.now})
	g := &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: native.TransferOpen}
	transferID := id.New()
	histories.Set(rigSession, moved(t, transferID))
	key := g.put(g.key(native.TransferOpen, transferID, ""))
	c := r.contextOf(1, rigSession, 0)
	answer, request := c.admit(c.registerRequest(betaTopic))
	return transferredSet{g: g, key: key, c: c, clock: clock, request: request, result: g.activation(c, answer, key)}
}

func TestAnActivationAnswersItsDescriptorAcceptedSet(t *testing.T) {
	s := activateDistinctSet(t)
	want := topicDigests(t, transferFollowed)
	slices.Sort(want)
	if s.result.Transfer == nil || s.result.Place == nil || !slices.Equal(s.result.Accepted, want) {
		t.Fatalf("the activation answered %s, want its transfer, its place and its descriptor's accepted %v", jsonText(t, s.result), want)
	}
	place := *s.result.Place
	recovery := func(what string) {
		t.Helper()
		bucketBefore := s.g.r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		before := s.g.r.writer.Head(s.c.sid, s.c.ctx).Revision
		recovered := admitted(t, what, s.c.registerWith(s.c.registerRequest(transferFollowed...)))
		if !sameCommit(recovered.Commit, s.result.Commit) || !reflect.DeepEqual(recovered.Transfer, s.result.Transfer) || !at(recovered.Place, place) || !slices.Equal(recovered.Accepted, want) {
			t.Errorf("%s answered %s, want the activation's transfer, its place %d and accepted %v", what, jsonText(t, recovered), place, want)
		}
		committedNothing(t, s.g.r, s.c, what, before, bucketBefore)
	}
	recovery("the recovery registration of the transferred set before any follow")
	s.c.followed(betaTopic)
	retry := s.request
	retry.RequestID = newRequestID()
	found := admitted(t, "the activation's retry after a follow", s.c.registerWith(retry))
	if !sameCommit(found.Commit, s.result.Commit) || !reflect.DeepEqual(found.Transfer, s.result.Transfer) || !at(found.Place, place) || !slices.Equal(found.Accepted, want) {
		t.Errorf("the found registration answered %s, want its original transfer, its place %d and accepted %v", jsonText(t, found), place, want)
	}
	s.c.unfollowed(betaTopic)
	recovery("the recovery registration of the transferred set once it is followed again")
	ordinary := admitted(t, "the ordinary replacement", s.c.registerWith(s.c.registerRequest(betaTopic)))
	if ordinary.Transfer != nil || ordinary.Place != nil || ordinary.Accepted != nil {
		t.Errorf("the ordinary registration answered %s, want no transfer, no place and no accepted", jsonText(t, ordinary))
	}
}

func TestTransferAnswersSortDescriptorDigestsWithoutChangingTheHead(t *testing.T) {
	s := activateDistinctSet(t)
	head := s.g.r.writer.Head(s.c.sid, s.c.ctx)
	value := *head.Value
	contextstate.NameRevisions(&value, head.Revision)
	value.Registration.Accepted = slices.Clone(value.Registration.Accepted)
	slices.Reverse(value.Registration.Accepted)
	revision := s.g.r.writer.WriteHead(s.c.sid, s.c.ctx, value, head.Revision)
	s.g.r.writer.Landed(s.c.sid, s.c.ctx, revision)
	want := topicDigests(t, transferFollowed)
	slices.Sort(want)
	retry := s.request
	retry.RequestID = newRequestID()
	found := admitted(t, "the retry over an unordered descriptor", s.c.registerWith(retry))
	if !slices.Equal(found.Accepted, want) {
		t.Errorf("the retry accepted %v, want sorted descriptor digests %v", found.Accepted, want)
	}
	tail := registeredTail(t, "the flagged tail over an unordered descriptor", requestTail(t, s.c, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)}))
	if !slices.Equal(tail.Registration.Accepted, want) {
		t.Errorf("the flagged tail accepted %v, want sorted descriptor digests %v", tail.Registration.Accepted, want)
	}
	after := s.g.r.writer.Head(s.c.sid, s.c.ctx)
	if after.Revision != revision || !slices.Equal(after.Value.Registration.Accepted, value.Registration.Accepted) {
		t.Errorf("the answers changed the unordered descriptor at %d to %+v", revision, after)
	}
	s.c.retired()
	challenge := flaggedChallenge(t, s.c, native.ContextChallengeRetired)
	if !slices.Equal(challenge.Accepted, want) {
		t.Errorf("the retired challenge accepted %v, want sorted descriptor digests %v", challenge.Accepted, want)
	}
}

func TestATailCheckReturnsTheRegistrationSetOnlyWhenRequested(t *testing.T) {
	s := activateDistinctSet(t)
	want := topicDigests(t, transferFollowed)
	slices.Sort(want)
	slots, _ := slotRecord(t, s.g.r, s.c.sid)
	if slots.Latch == nil {
		t.Fatal("the activation left no latch in the session's slot record")
	}
	latch := *slots.Latch
	for _, flag := range []*bool{nil, new(false), new(true)} {
		request := listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: flag}
		before := s.g.r.writer.Head(s.c.sid, s.c.ctx).Revision
		message, err := s.c.conn.RequestWithContext(testnats.Context(t), s.c.subject(listenerwire.CatchupVerbTail), encode(t, request))
		if err != nil {
			t.Fatal(err)
		}
		reply, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](message.Data)
		if err != nil {
			t.Fatalf("the tail answer %s does not decode: %v", message.Data, err)
		}
		answer := registeredTail(t, "the tail check", reply)
		if flag != nil && *flag {
			if answer.Registration.RegistrationSet == nil || !*answer.Registration.RegistrationSet {
				t.Errorf("the flagged tail check did not echo registration_set:true: %+v", answer.Registration)
			}
			head := s.g.r.writer.Head(s.c.sid, s.c.ctx)
			if answer.Registration.NewestChange != head.Value.Change.ID || !slices.Equal(answer.Registration.Follows, slices.Sorted(slices.Values(head.Value.Follows))) {
				t.Errorf("the flagged tail check answered newest %q and follows %v, want %s and %v", answer.Registration.NewestChange, answer.Registration.Follows, head.Value.Change.ID, head.Value.Follows)
			}
			if answer.Registration.SessionTransfer != latch.Transfer || !at(answer.Registration.SessionPlace, latch.Place) {
				t.Errorf("the flagged tail check answered session_transfer %q at session_place %s, want the latch %+v", answer.Registration.SessionTransfer, jsonText(t, answer.Registration.SessionPlace), latch)
			}
			if !reflect.DeepEqual(answer.Registration.Transfer, s.result.Transfer) || !at(answer.Registration.Place, latch.Place) || !slices.Equal(answer.Registration.Accepted, want) {
				t.Errorf("the flagged tail check answered %s, want the activation's transfer at place %d and its set %v", jsonText(t, answer.Registration), latch.Place, want)
			}
		} else {
			if answer.Registration.RegistrationSet != nil || answer.Registration.NewestChange != "" || answer.Registration.Follows != nil || answer.Registration.Transfer != nil || answer.Registration.Place != nil || answer.Registration.Accepted != nil || answer.Registration.SessionTransfer != "" || answer.Registration.SessionPlace != nil {
				t.Errorf("the unflagged tail check answered a field of the registration set: %s", jsonText(t, answer.Registration))
			}
			// The registration member is the result's last, so it runs from its key to the two braces
			// that close the result and the answer.
			if member := len(message.Data) - len(`}}`) - bytes.Index(message.Data, []byte(`,"registration":`)); member > listenerwire.CatchupTailRegistrationMaxBytes {
				t.Errorf("the unflagged tail check's registration member takes %d bytes, past CatchupTailRegistrationMaxBytes = %d", member, listenerwire.CatchupTailRegistrationMaxBytes)
			}
		}
		if after := s.g.r.writer.Head(s.c.sid, s.c.ctx).Revision; after != before {
			t.Errorf("the tail check moved the head from %d to %d", before, after)
		}
	}
	admitted(t, "the ordinary replacement", s.c.registerWith(s.c.registerRequest(betaTopic)))
	ordinary := registeredTail(t, "the flagged ordinary tail check", requestTail(t, s.c, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)}))
	current := s.g.r.writer.Head(s.c.sid, s.c.ctx).Value
	if ordinary.Registration.RegistrationSet == nil || !*ordinary.Registration.RegistrationSet || ordinary.Registration.Transfer != nil || ordinary.Registration.Place != nil || ordinary.Registration.Accepted != nil || ordinary.Registration.SessionTransfer != latch.Transfer || !at(ordinary.Registration.SessionPlace, latch.Place) || !slices.Equal(ordinary.Registration.Follows, slices.Sorted(slices.Values(current.Follows))) {
		t.Errorf("the ordinary tail check answered %s, want the latch %+v and none of transfer, place and accepted", jsonText(t, ordinary.Registration), latch)
	}
	putContextHold(t, s.g.r, s.c, listenerwire.CatchupContextHold{Replica: "1111111111111111", Attempt: "2222222222222222"}, 0)
	revision := s.g.r.writer.Head(s.c.sid, s.c.ctx).Revision
	held := requestTail(t, s.c, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)})
	if held.Refusal == nil || held.Refusal.Code != listenerwire.CatchupRefusalUnavailable || held.Result != nil || held.Challenge != nil {
		raw, _ := json.Marshal(held)
		t.Errorf("the flagged tail check under a standing hold answered %s, want unavailable with neither result nor challenge", raw)
	}
	if after := s.g.r.writer.Head(s.c.sid, s.c.ctx).Revision; after != revision {
		t.Errorf("the held tail check moved the head from %d to %d", revision, after)
	}
}

func requestTail(t *testing.T, c *contextClient, request listenerwire.CatchupTailRequest) listenerwire.CatchupTailAnswer {
	t.Helper()
	return requestAsyncAnswer[listenerwire.CatchupTailAnswer](t, c, listenerwire.CatchupVerbTail, encode(t, request))
}

func requestAsyncAnswer[A listenerwire.CatchupWireType](t *testing.T, c *contextClient, verb listenerwire.CatchupVerb, body []byte) A {
	t.Helper()
	message, err := c.conn.RequestWithContext(testnats.Context(t), c.subject(verb), body)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := listenerwire.DecodeCatchup[A](message.Data)
	if err != nil {
		t.Fatalf("the %s answer %s does not decode: %v", verb, message.Data, err)
	}
	return answer
}

// awaitTextsIdle waits until no replica of the rig holds a texts request of c: a replica releases a
// request only after it published the answer, so the next one can arrive while it still holds it.
func (c *contextClient) awaitTextsIdle() {
	c.t.Helper()
	testwait.Until(c.t, "the context's earlier texts request to release its admission", func() (string, bool) {
		c.r.replicas.mu.Lock()
		defer c.r.replicas.mu.Unlock()
		for _, p := range c.r.replicas.all {
			if catchup.TextsInFlightForTest(p.service, c.sid, c.ctx) {
				return p.name, false
			}
		}
		return "", true
	})
}

// textsOf is textsOnce once no earlier texts request of c is in flight (awaitTextsIdle).
func textsOf(t *testing.T, c *contextClient, digests ...string) listenerwire.CatchupTextsAnswer {
	t.Helper()
	c.awaitTextsIdle()
	return textsOnce(t, c, digests...)
}

// textsOnce sends c's texts request of digests and answers its answer, which must decode against that
// request (listenerwire.DecodeCatchupTextsAnswer).
func textsOnce(t *testing.T, c *contextClient, digests ...string) listenerwire.CatchupTextsAnswer {
	t.Helper()
	request := listenerwire.CatchupTextsRequest{RequestID: newRequestID(), Digests: digests}
	return textsAnswer(t, c, request, encode(t, request))
}

// textsBody sends c's texts request of digests as encoding/json writes it, which the request's
// encoder may refuse, and answers its answer, which must decode against that request.
func textsBody(t *testing.T, c *contextClient, digests []string) listenerwire.CatchupTextsAnswer {
	t.Helper()
	request := listenerwire.CatchupTextsRequest{RequestID: newRequestID(), Digests: digests}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	c.awaitTextsIdle()
	return textsAnswer(t, c, request, body)
}

func textsAnswer(t *testing.T, c *contextClient, request listenerwire.CatchupTextsRequest, body []byte) listenerwire.CatchupTextsAnswer {
	t.Helper()
	message, err := c.conn.RequestWithContext(testnats.Context(t), c.subject(listenerwire.CatchupVerbTexts), body)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := listenerwire.DecodeCatchupTextsAnswer(message.Data, request)
	if err != nil {
		t.Fatalf("the texts answer %s does not answer its request: %v", message.Data, err)
	}
	return answer
}

// The texts read of an activated context answers the transfer's texts, a followed text and the text
// of a registration a commit of the last 72 hours named, each in request order, and refuses
// bad_request another context's text. Once alpha's text is gone, a request of alpha beside gamma
// answers gamma's text and alpha in missing, and once gamma's is gone too, missing alone. A context
// that registered 65 topics gets 64 of their texts in the request's order, which is not the digests'
// order, and one alone, and is refused bad_request a request of 0 digests, of 65 and of a digest
// twice, each of which the request's decoder refuses.
func TestTextsReadReturnsOnlyTheContextsCoveredTextsInRequestOrder(t *testing.T) {
	s := activateDistinctSet(t)
	c, r := s.c, s.g.r
	requested := []string{gammaTopic, alphaTopic}
	answer := textsOf(t, c, topicDigests(t, requested)...)
	if answer.Result == nil || !slices.Equal(answer.Result.Texts, requested) {
		t.Fatalf("the transfer-only texts answered %+v, want %v in request order", answer, requested)
	}
	c.followed(betaTopic)
	followed := textsOf(t, c, topicDigests(t, []string{betaTopic})...)
	if followed.Result == nil || !slices.Equal(followed.Result.Texts, []string{betaTopic}) {
		t.Errorf("the followed text answered %+v, want beta", followed)
	}
	c.unfollowed(betaTopic)
	admitted(t, "the replacement registration of beta", c.registerWith(c.registerRequest(betaTopic)))
	admitted(t, "the replacement registration of gamma", c.registerWith(c.registerRequest(gammaTopic)))
	landedHead(t, r, c)
	recent := textsOf(t, c, topicDigests(t, []string{betaTopic})...)
	if recent.Result == nil || !slices.Equal(recent.Result.Texts, []string{betaTopic}) {
		t.Errorf("the recently touched registration's text answered %+v, want beta", recent)
	}
	other := r.contextOf(1, rigSession, 1)
	const foreign = "notifications.test.transfer.other"
	other.registered(foreign)
	outside := textsOf(t, c, topicDigests(t, []string{foreign})...)
	if outside.Refusal == nil || outside.Refusal.Code != listenerwire.CatchupRefusalBadRequest {
		t.Errorf("another context's text answered %+v, want bad_request", outside)
	}
	gone := topicDigests(t, []string{alphaTopic, gammaTopic})
	forgetContextKey(t, r, topicSubjects(t, c, []string{alphaTopic})[0])
	s.clock.advance(2 * textsRefill)
	mixed := textsOf(t, c, gone...)
	if mixed.Result == nil || !slices.Equal(mixed.Result.Texts, []string{gammaTopic}) || !slices.Equal(mixed.Result.Missing, gone[:1]) {
		t.Errorf("alpha, whose text is gone, beside gamma answered %+v, want gamma's text and alpha in missing", mixed)
	}
	forgetContextKey(t, r, topicSubjects(t, c, []string{gammaTopic})[0])
	all := textsOf(t, c, gone...)
	if all.Result == nil || all.Result.Texts != nil || !slices.Equal(all.Result.Missing, gone) {
		t.Errorf("alpha and gamma, both gone, answered %+v, want a result of missing alone naming both", all)
	}

	wide := r.contextOf(1, rigSession, 2)
	topics := make([]string, listenerwire.CatchupTextsDigestsMax+1)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.test.texts.wide.%02d", i)
	}
	wide.registered(topics...)
	digests := topicDigests(t, topics)
	topicOf := map[string]string{}
	for i, digest := range digests {
		topicOf[digest] = topics[i]
	}
	descending := slices.Clone(digests[:listenerwire.CatchupTextsDigestsMax])
	slices.Sort(descending)
	slices.Reverse(descending)
	var texts []string
	for _, digest := range descending {
		texts = append(texts, topicOf[digest])
	}
	if most := textsOf(t, wide, descending...); most.Result == nil || !slices.Equal(most.Result.Texts, texts) {
		t.Errorf("64 digests in descending order answered %+v, want their texts in that order", most)
	}
	if one := textsOf(t, wide, descending[0]); one.Result == nil || !slices.Equal(one.Result.Texts, texts[:1]) {
		t.Errorf("one digest answered %+v, want its text", one)
	}
	for name, refused := range map[string][]string{"0 digests": {}, "65 digests": digests, "a digest twice": {descending[0], descending[0]}} {
		if answer := textsBody(t, wide, refused); answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalBadRequest {
			t.Errorf("a request of %s answered %+v, want bad_request", name, answer)
		}
	}
}

func TestTextsReadRefusesAStandingHoldBeforeReadingAnyText(t *testing.T) {
	s := activateDistinctSet(t)
	subject, err := native.ContextHoldKeySubject(s.c.sid, s.c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw := encode(t, listenerwire.CatchupContextHold{Replica: "1111111111111111", Attempt: "2222222222222222"})
	_, err = (&bus.Client{Conn: s.g.r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, bus.SubjectWrite{Subject: subject, Data: raw, Header: map[string][]string{"Nats-TTL": {"30s"}}}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	subjects := topicSubjects(t, s.c, transferFollowed)
	var reads atomic.Uint64
	answerPinnedReads(t, s.g.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && slices.Contains(subjects, read.Subject) {
			reads.Add(1)
		}
		return leader()
	})
	answer := textsOf(t, s.c, topicDigests(t, transferFollowed)...)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil || *answer.Refusal.RetryAfterMs != uint64(10*time.Second/time.Millisecond) {
		t.Errorf("the held texts read answered %+v, want unavailable with a 10-second retry", answer)
	}
	if reads.Load() != 0 {
		t.Errorf("the held texts read read %d topic keys, want none", reads.Load())
	}
	if n := counter(t, s.g.a.service, `envoy_catchup_unavailable_answers_total{reason="context_held"}`); n != 1 {
		t.Errorf("context_held = %d, want one", n)
	}
}

func TestTextsReadAnswersUnavailableWhenATextReadFails(t *testing.T) {
	s := activateDistinctSet(t)
	digest := topicDigests(t, []string{alphaTopic})[0]
	subject, err := native.ContextTopicKeySubject(s.c.sid, s.c.ctx, digest)
	if err != nil {
		t.Fatal(err)
	}
	var reads atomic.Uint64
	answerPinnedReads(t, s.g.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && read.Subject == subject {
			reads.Add(1)
			return bus.SubjectMessage{}, errors.New("the text read failed")
		}
		return leader()
	})
	answer := textsOf(t, s.c, digest)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil {
		t.Errorf("the failed text read answered %+v, want unavailable with its retry", answer)
	}
	if reads.Load() == 0 {
		t.Fatal("the texts read never read the failed key")
	}
}

func TestTextsReadRefusesTextsOutsideIts72HourCoverage(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.registered(betaTopic)
	clock.advance(73 * time.Hour)
	answer := textsOf(t, c, topicDigests(t, []string{alphaTopic})...)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalBadRequest {
		t.Errorf("the old registration's text answered %+v, want bad_request", answer)
	}
	current := textsOf(t, c, topicDigests(t, []string{betaTopic})...)
	if current.Result == nil || !slices.Equal(current.Result.Texts, []string{betaTopic}) {
		t.Errorf("the current registration's text answered %+v, want beta", current)
	}
}

func TestTextsReadServesARetiredHeadsEndedRegistrationAndKeptFollows(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.followed(betaTopic)
	c.retired()
	clock.advance(73 * time.Hour)
	requested := []string{betaTopic, alphaTopic}
	answer := textsOf(t, c, topicDigests(t, requested)...)
	if answer.Result == nil || !slices.Equal(answer.Result.Texts, requested) {
		t.Fatalf("the retired context answered %+v, want its kept texts %v", answer, requested)
	}
	forgetContextKey(t, r, topicSubjects(t, c, []string{betaTopic})[0])
	mixed := textsOf(t, c, topicDigests(t, requested)...)
	if mixed.Result == nil || !slices.Equal(mixed.Result.Texts, []string{alphaTopic}) || !slices.Equal(mixed.Result.Missing, topicDigests(t, []string{betaTopic})) {
		t.Errorf("the retired context with a collected covered text answered %+v, want alpha's text and beta's digest in missing", mixed)
	}
}

func TestTextsReadServesARetiredHeadAfterItsRetirementRecordAgedOut(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.followed(betaTopic)
	c.retired()
	(resolutionState{c: c, expireThrough: r.streamInfo(bus.Stream).State.LastSeq}).expireRecords(t, r)
	// With every record of the bucket's source gone, the first tail check meets a wildcard with no
	// current-epoch record: it answers unavailable at once and puts its replica's sync (R7).
	tailUnavailable(t, "the first tail check of the retired head without its retirement record", c.tailCheck())
	awaitSyncLanded(t, r)
	tailChallenge(t, "the retry once its sync landed", native.ContextChallengeUnknown, c.tailCheck())
	requested := []string{betaTopic, alphaTopic}
	answer := textsOf(t, c, topicDigests(t, requested)...)
	if answer.Result == nil || !slices.Equal(answer.Result.Texts, requested) {
		t.Fatalf("the retired head without its retirement record answered %+v, want %v", answer, requested)
	}
	requireFenceOver(t, r, c, r.writer.Head(c.sid, c.ctx).Revision)
	forgetContextKey(t, r, topicSubjects(t, c, []string{betaTopic})[0])
	mixed := textsOf(t, c, topicDigests(t, requested)...)
	if mixed.Result == nil || !slices.Equal(mixed.Result.Texts, []string{alphaTopic}) || !slices.Equal(mixed.Result.Missing, topicDigests(t, []string{betaTopic})) {
		t.Errorf("the retired row-6 head with a collected covered text answered %+v, want alpha's text and beta's digest in missing", mixed)
	}
}

func TestTextsReadCountsARetirementNamingARegistrationWithin72Hours(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.retired()
	c.registered(betaTopic)
	clock.advance(73 * time.Hour)
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if err != nil {
			return msg, err
		}
		switch {
		case read.Stream == catchuptest.ContextRecordsStream && read.Subject == catchuptest.HeadKey(t, c.sid, c.ctx):
			msg.Time = msg.Time.Add(2 * time.Hour)
		case read.Stream == bus.Stream && msg.Subject == c.contextSubject():
			head, decodeErr := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
			if decodeErr == nil && head.Change.Kind == listenerwire.CatchupChangeRetirement {
				msg.Time = msg.Time.Add(2 * time.Hour)
			}
		}
		return msg, nil
	})
	answer := textsOf(t, c, topicDigests(t, []string{alphaTopic})...)
	if answer.Result == nil || !slices.Equal(answer.Result.Texts, []string{alphaTopic}) {
		t.Errorf("the registration named by a recent retirement answered %+v, want alpha", answer)
	}
}

func topicSubjects(t *testing.T, c *contextClient, topics []string) []string {
	t.Helper()
	subjects := make([]string, len(topics))
	for i, digest := range topicDigests(t, topics) {
		var err error
		subjects[i], err = native.ContextTopicKeySubject(c.sid, c.ctx, digest)
		if err != nil {
			t.Fatal(err)
		}
	}
	return subjects
}
