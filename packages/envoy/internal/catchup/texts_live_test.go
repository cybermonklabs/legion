//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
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

// R2's admission of a context's texts requests on one replica: a bucket of textsBurst requests that
// refills one every textsRefill.
const (
	textsBurst  = 4
	textsRefill = 10 * time.Second
)

// A retired head whose ended registration activated a transfer T, with a follow it kept beside T's
// topics, answers a request of T's digests and the kept follow's with every text. Once collection
// has deleted one of T's texts and the follow's while the head still stands, the same request
// answers the remaining text and lists both deleted digests in missing, in request order, and so
// does a request of the accepted digests the head's flagged retired challenge names: one text that
// is gone refuses none of the others.
func TestTextsReadServesARetiredActivatingHeadInAMixedRequest(t *testing.T) {
	s := activateDistinctSet(t)
	c, r := s.c, s.g.r
	c.followed(betaTopic)
	c.retired()
	requested := []string{betaTopic, gammaTopic, alphaTopic}
	digests := topicDigests(t, requested)
	whole := textsOf(t, c, digests...)
	if whole.Result == nil || !slices.Equal(whole.Result.Texts, requested) {
		t.Fatalf("the retired activating head answered %+v, want its texts %v", whole, requested)
	}
	for _, subject := range topicSubjects(t, c, []string{betaTopic, gammaTopic}) {
		forgetContextKey(t, r, subject)
	}
	mixed := textsOf(t, c, digests...)
	if mixed.Result == nil || !slices.Equal(mixed.Result.Texts, []string{alphaTopic}) || !slices.Equal(mixed.Result.Missing, digests[:2]) {
		t.Errorf("the retired activating head after collection answered %+v, want alpha's text and the digests of beta and gamma in missing", mixed)
	}
	challenge := flaggedChallenge(t, c, native.ContextChallengeRetired)
	if !slices.Equal(challenge.Accepted, s.result.Accepted) {
		t.Fatalf("the flagged retired challenge accepted %v, want the activation's %v", challenge.Accepted, s.result.Accepted)
	}
	var texts, missing []string
	for _, digest := range challenge.Accepted {
		if digest == digests[1] {
			missing = append(missing, digest)
		} else {
			texts = append(texts, alphaTopic)
		}
	}
	accepted := textsOf(t, c, challenge.Accepted...)
	if accepted.Result == nil || !slices.Equal(accepted.Result.Texts, texts) || !slices.Equal(accepted.Result.Missing, missing) {
		t.Errorf("the challenge's accepted set after collection answered %+v, want texts %v and %v in missing", accepted, texts, missing)
	}
}

// R1 activates a transfer T, and R2, within 72 hours, replaces it with a disjoint set, beta alone: a
// retry of R1 found under its change id still answers T's digests as accepted, and a texts read of
// alpha, which only T holds, returns its text, covered by the commit of the last 72 hours that named
// R1 and by neither the registration in force nor the current follows.
func TestTextsReadServesTheActivatedSetAfterADisjointReplacement(t *testing.T) {
	s := activateDistinctSet(t)
	want := topicDigests(t, transferFollowed)
	slices.Sort(want)
	admitted(t, "the replacement registration of beta alone", s.c.registerWith(s.c.registerRequest(betaTopic)))
	retry := s.request
	retry.RequestID = newRequestID()
	found := admitted(t, "the retry of the activating registration", s.c.registerWith(retry))
	if !slices.Equal(found.Accepted, want) {
		t.Errorf("the retry of the activating registration answered accepted %v, want T's %v", found.Accepted, want)
	}
	if answer := textsOf(t, s.c, topicDigests(t, []string{alphaTopic})...); answer.Result == nil || !slices.Equal(answer.Result.Texts, []string{alphaTopic}) {
		t.Errorf("the texts read of alpha, which only T holds, answered %+v, want its text", answer)
	}
}

// A replica serves one texts request of a context at a time: a second that arrives while the first
// is held at its text read answers unavailable with the 1-second retry and no reason, which
// envoy_catchup_unavailable_answers_total does not count, and the first then answers its text.
func TestTextsServesOneRequestOfAContextAtATime(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	digests := topicDigests(t, []string{alphaTopic})
	subject := topicSubjects(t, c, []string{alphaTopic})[0]
	entered, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	var held atomic.Bool
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && read.Subject == subject && held.CompareAndSwap(false, true) {
			close(entered)
			<-released
		}
		return leader()
	})
	request := listenerwire.CatchupTextsRequest{RequestID: newRequestID(), Digests: digests}
	first := collectionAsync(c, listenerwire.CatchupVerbTexts, encode(t, request))
	select {
	case <-entered:
	case <-testnats.Context(t).Done():
		t.Fatal("the first texts request never read its text")
	}
	second := textsOnce(t, c, digests...)
	if second.Refusal == nil || second.Refusal.Code != listenerwire.CatchupRefusalUnavailable || second.Refusal.Reason != "" ||
		second.Refusal.RetryAfterMs == nil || *second.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		t.Errorf("the texts request sent while the first was served answered %+v, want unavailable with the %d ms retry and no reason", second, listenerwire.CatchupUnavailableRetryAfterMs)
	}
	release()
	answer, err := listenerwire.DecodeCatchupTextsAnswer(collectionReply(t, first), request)
	if err != nil || answer.Result == nil || !slices.Equal(answer.Result.Texts, []string{alphaTopic}) {
		t.Fatalf("the first texts request answered %+v, %v; want alpha's text", answer, err)
	}
	for _, reason := range []string{"context_held", "context_rate", "texts_rate"} {
		if n := counter(t, a.service, fmt.Sprintf(`envoy_catchup_unavailable_answers_total{reason=%q}`, reason)); n != 0 {
			t.Errorf("%s = %d, want none", reason, n)
		}
	}
}

// A replica holds a texts request's admission of its context until its answer is published (R2:
// "A replica serves at most one texts request of a context at a time"): while the test holds the
// first request's answer after it is built and before it is published, a second request of the
// context answers unavailable, and the first then answers alpha's text.
func TestTextsHoldsItsContextUntilItsAnswerIsPublished(t *testing.T) {
	r := newRig(t, rigConfig{})
	reached := make(chan struct{}, 1)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	var holding atomic.Bool
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{TextsPublishing: func(ctx context.Context) {
		if !holding.CompareAndSwap(false, true) {
			return
		}
		reached <- struct{}{}
		select {
		case <-released:
		case <-ctx.Done():
		}
	}}})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	digests := topicDigests(t, []string{alphaTopic})
	request := listenerwire.CatchupTextsRequest{RequestID: newRequestID(), Digests: digests}
	first := collectionAsync(c, listenerwire.CatchupVerbTexts, encode(t, request))
	testwait.Receive(t, "the first texts answer, built and not yet published", reached)
	if second := textsOnce(t, c, digests...); second.Refusal == nil || second.Refusal.Code != listenerwire.CatchupRefusalUnavailable {
		t.Errorf("the texts request sent while the first answer waited to be published answered %+v, want unavailable", second)
	}
	release()
	answer, err := listenerwire.DecodeCatchupTextsAnswer(collectionReply(t, first), request)
	if err != nil || answer.Result == nil || !slices.Equal(answer.Result.Texts, []string{alphaTopic}) {
		t.Fatalf("the first texts request answered %+v, %v; want alpha's text", answer, err)
	}
}

// A context's texts requests on one replica come from a bucket of four that refills one request
// every 10 seconds on the service's clock: four requests in a row are admitted, and a fifth 4
// seconds later answers unavailable with the time until the next refill as its retry interval,
// counted under texts_rate and not under the byte budget's context_rate. 10 seconds later on the
// service's clock one more is admitted and the one after it refused, and 40 seconds after that last
// admission the replica holds no entry for the context.
func TestTextsAdmitsFourPagesAndRefillsOneEveryTenSeconds(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	digests := topicDigests(t, []string{alphaTopic})
	served := func(what string) {
		t.Helper()
		if answer := textsOf(t, c, digests...); answer.Result == nil || !slices.Equal(answer.Result.Texts, []string{alphaTopic}) {
			t.Fatalf("%s answered %+v, want alpha's text", what, answer)
		}
	}
	rated := func(what string) time.Duration {
		t.Helper()
		answer := textsOf(t, c, digests...)
		if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil {
			t.Fatalf("%s answered %+v, want unavailable with the time until the next refill", what, answer)
		}
		return time.Duration(*answer.Refusal.RetryAfterMs) * time.Millisecond
	}
	before := clock.now()
	for n := range textsBurst {
		served(fmt.Sprintf("request %d of the burst", n+1))
	}
	const waited = 4 * time.Second
	clock.advance(waited)
	retry := rated("the fifth request")
	// The refill is counted from the first request's admission, at or after before, and the fifth's
	// admission came at least waited after it and by elapsed after before; the retry interval is that
	// time rounded up to a millisecond.
	elapsed := clock.now().Sub(before)
	if retry < textsRefill-elapsed || retry > textsRefill-waited+time.Millisecond {
		t.Errorf("the fifth request's retry interval is %v, want the time until the refill, from %v to %v", retry, textsRefill-elapsed, textsRefill-waited)
	}
	if n := counter(t, a.service, `envoy_catchup_unavailable_answers_total{reason="texts_rate"}`); n != 1 {
		t.Errorf("texts_rate = %d after the fifth request, want one", n)
	}
	clock.advance(textsRefill)
	served("the request after one refill")
	rated("the request after the refilled one")
	if n := counter(t, a.service, `envoy_catchup_unavailable_answers_total{reason="texts_rate"}`); n != 2 {
		t.Errorf("texts_rate = %d, want two", n)
	}
	if n := counter(t, a.service, `envoy_catchup_unavailable_answers_total{reason="context_rate"}`); n != 0 {
		t.Errorf("context_rate = %d, want none", n)
	}
	if n := catchup.TextsContextsHeld(a.service); n != 1 {
		t.Errorf("the replica holds %d texts entries while the context's bucket is empty, want one", n)
	}
	clock.advance(textsBurst * textsRefill)
	if n := catchup.TextsContextsHeld(a.service); n != 0 {
		t.Errorf("the replica holds %d texts entries 40 seconds after the context's last request, want none", n)
	}
}

// An unavailable classification still refuses a texts read, unavailable, and logs its cause: here the
// read of the context's head fails. A lost head and a context with no head are refused bad_request.
func TestTextsRefusesAnUnavailableClassificationAndALostOrAbsentHead(t *testing.T) {
	r := newRig(t, rigConfig{})
	logs := &logLines{}
	a := r.start("a", 0, replicaConfig{logger: slog.New(slog.NewJSONHandler(logs, nil))})
	digests := topicDigests(t, []string{alphaTopic})
	failing := r.contextOf(1, rigSession, 0)
	failing.registered(alphaTopic)
	lost := r.contextOf(1, rigSession, 1)
	lost.registered(alphaTopic)
	markedLost(t, r, lost, listenerwire.CatchupLostKept)
	absent := r.contextOf(1, rigSession, 2)
	headKey := catchuptest.HeadKey(t, failing.sid, failing.ctx)
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && read.Subject == headKey {
			return bus.SubjectMessage{}, errors.New("the head read failed")
		}
		return leader()
	})
	if answer := textsOf(t, failing, digests...); answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil {
		t.Errorf("the context whose head read fails answered %+v, want unavailable with a retry interval", answer)
	}
	if lines := logs.naming("WARN", failing.sid); len(lines) != 1 || lines[0]["context"] != failing.ctx || !strings.Contains(fmt.Sprint(lines[0]["error"]), "the head read failed") {
		t.Errorf("the refused texts read logged %v, want one warning that names its context and the failed read", lines)
	}
	for _, row := range []struct {
		name string
		c    *contextClient
	}{{"the lost head", lost}, {"the context with no head", absent}} {
		if answer := textsOf(t, row.c, digests...); answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalBadRequest {
			t.Errorf("%s answered %+v, want bad_request", row.name, answer)
		}
	}
}

// texts refuses a head whose registration resolves unknown, the classification's fourth row,
// though a commit of the last 72 hours names a registration that accepts the requested digest (R2:
// "texts serves registered contexts and nonlost retired heads whose registration resolves"): over a
// test-written registration of alpha that holds neither a witness nor a birth pair and whose own
// record has left, a follow written after that repeats the registration, so the head subject holds
// a record of the last 72 hours naming it, and alpha's text is held. The context classifies unknown
// by the fourth row, and a texts read of alpha is refused bad_request.
func TestTextsRefusesAnUnresolvedRegistrationThatARecentCommitNames(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := testWrittenResolution(t, r, "12 fourth way", alphaTopic).c
	h := r.writer.Head(c.sid, c.ctx)
	follow := *h.Value
	follow.Registration.Identity.Revision = new(h.Revision)
	follow.StatusBefore = listenerwire.CatchupStatusRegistered
	follow.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: h.Value.Change.Identity.Origin}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
	r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, follow, h.Revision))
	a := r.start("texts", 2, recoveryReplicaConfig())
	class, err := catchup.ClassifyForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err != nil || class.Kind != catchup.ClassUnknown || class.Row != 4 {
		t.Fatalf("the context whose registration's own record left classifies %+v, %v; want unknown by the fourth row", class, err)
	}
	t.Logf("the context classifies kind %d (catchup.ClassUnknown is %d) by row %d, its resolution %s by row %d", class.Kind, catchup.ClassUnknown, class.Row, class.Resolution.Outcome, class.Resolution.Row)
	collectionPresent(t, r, collectionTopic(t, c.ctx, alphaTopic))
	if answer := textsOf(t, c, topicDigests(t, []string{alphaTopic})...); answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalBadRequest {
		t.Errorf("the texts read of alpha over the unresolved registration answered %+v, want bad_request", answer)
	}
}

// A topic text whose stored bytes are another topic is no text of its digest: a request of it
// beside a stored text answers that text and lists the digest in missing, and the replica logs an
// error naming the digest.
func TestTextsReadListsAStoredTextOfAnotherTopicInMissing(t *testing.T) {
	s := activateDistinctSet(t)
	digests := topicDigests(t, []string{gammaTopic, alphaTopic})
	subject := topicSubjects(t, s.c, []string{gammaTopic})[0]
	msg, err := catchup.LastBySubject(testnats.Context(t), s.g.r.js, catchuptest.ContextRecordsStream, subject)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&bus.Client{Conn: s.g.r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, bus.SubjectWrite{Subject: subject, Data: []byte(alphaTopic)}, "", msg.Sequence); err != nil {
		t.Fatal(err)
	}
	answer := textsOf(t, s.c, digests...)
	if answer.Result == nil || !slices.Equal(answer.Result.Texts, []string{alphaTopic}) || !slices.Equal(answer.Result.Missing, digests[:1]) {
		t.Errorf("gamma's key holding alpha's text answered %+v, want alpha's text and gamma's digest in missing", answer)
	}
	if !loggedError(s.g.logs, "digest", digests[0]) {
		t.Errorf("the replica logged no error naming gamma's digest %s", digests[0])
	}
}

// loggedError reports whether l holds an error line whose field key is value.
func loggedError(l *logLines, key, value string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for line := range strings.Lines(l.buf.String()) {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) == nil && fields["level"] == "ERROR" && fields[key] == value {
			return true
		}
	}
	return false
}
