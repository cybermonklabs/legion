//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// unlandedLandingWait is the landing_wait of a replica whose test needs a landing wait to run out:
// the answer it checks is the one a wait that ends unlanded gives.
const unlandedLandingWait = 500 * time.Millisecond

// recoveryReplicaConfig starts a replica on the service's default landing_wait, so a test whose
// answer needs a head value to land does not depend on how soon a loaded machine copies the record.
func recoveryReplicaConfig() replicaConfig {
	return replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}}
}

// unlandedReplicaConfig starts a replica whose landing waits end after unlandedLandingWait.
func unlandedReplicaConfig() replicaConfig {
	return replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}, env: []string{catchup.LandingWaitSetting + "=" + unlandedLandingWait.String()}}
}

func pauseHeadSource(t *testing.T, r *rig, epoch uint64) {
	t.Helper()
	paused, err := r.js.PauseConsumer(testnats.Context(t), catchuptest.ContextRecordsStream, catchuptest.HeadSourceConsumer(epoch), time.Now().Add(24*time.Hour))
	if err != nil || !paused.Paused {
		t.Fatalf("pause head source %d: %+v, %v", epoch, paused, err)
	}
	awaitHeadSourcePaused(t, r, epoch, true)
}

// resumeHeadSource resumes the source once every member holds the bucket's stream as its leader does:
// the consumer reads the store of the member that leads it, which would deliver a head that a later
// write has replaced for as long as that member has not applied the write.
func resumeHeadSource(t *testing.T, r *rig, epoch uint64) {
	t.Helper()
	r.membersAlike(catchuptest.ContextRecordsStream)
	resumed, err := r.js.ResumeConsumer(testnats.Context(t), catchuptest.ContextRecordsStream, catchuptest.HeadSourceConsumer(epoch))
	if err != nil || resumed.Paused {
		t.Fatalf("resume head source %d: %+v, %v", epoch, resumed, err)
	}
	awaitHeadSourcePaused(t, r, epoch, false)
}

// awaitHeadSourcePaused waits until the consumer's own leader reports the paused state. The meta
// leader answers a pause or a resume once it proposes the change, before the consumer's leader
// applies it, and a source message written in between waits for the next heartbeat.
func awaitHeadSourcePaused(t *testing.T, r *rig, epoch uint64, want bool) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("head source %d's leader to report paused %v", epoch, want), func() (bool, bool) {
		consumer, err := r.js.PushConsumer(testnats.Context(t), catchuptest.ContextRecordsStream, catchuptest.HeadSourceConsumer(epoch))
		if err != nil {
			t.Fatal(err)
		}
		info, err := consumer.Info(testnats.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		return info.Paused, info.Paused == want
	})
}

func landingSample(t *testing.T, s *catchup.Service, name string) float64 {
	t.Helper()
	out := httptest.NewRecorder()
	s.Handler().ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(out.Body.String()) {
		if raw, ok := strings.CutPrefix(strings.TrimSpace(line), name+" "); ok {
			value, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				t.Fatal(err)
			}
			return value
		}
	}
	return 0
}

// noMessage is the "no message" a test answers a read with in the place of the stream's leader:
// nats-server v2.15.4 answers it for a load error and from a leader that lost its quorum too.
var noMessage = fmt.Errorf("%w: answered by the test as a leader that lost its quorum", bus.ErrNoMessage)

func landingUnavailable(t *testing.T, what string, result asked[changeReply]) {
	t.Helper()
	if result.err != nil {
		t.Fatalf("%s: %v", what, result.err)
	}
	refused := result.answer.Refusal
	if result.answer.Result != nil || refused == nil || refused.Refused != native.ContextRefusalUnavailable || refused.RetryAfterMs != 1000 {
		t.Fatalf("%s = %+v, want unavailable with a 1000 ms retry", what, result.answer)
	}
}

// No head write lands over a value ENVOY_NOTIFICATIONS has not taken (case 11): with the head
// source paused, a follow commits and waits for its record, and an unfollow and a registration of
// another accepted set, its slot record and head in one batch, each wait in step 2 for that head to
// land, writing nothing. Each answers unavailable with its retry once landing_wait has passed, and
// each wait counts under step2. Once the source resumes, each retry commits its change once, in
// order.
func TestLandingWaitKeepsBothChangesUntilTheSourceResumes(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, unlandedReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	pauseHeadSource(t, r, 1)
	waits := landingWaitsOf(t, a, "step2")
	seconds := landingSample(t, a.service, landingSecondsSeries+"_sum")
	observations := counter(t, a.service, landingSecondsSeries+"_count")
	first, second := newChangeID(), newChangeID()
	again := c.registerRequest("notifications.github.acme.landing.issue.2")
	follow := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: first, Topics: []string{"notifications.github.acme.landing.issue.1"}}
	firstAnswer := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, encode(t, follow))
	committed := testwait.Until(t, "the follow's head write while its source is paused", func() (catchuptest.StoredHead, bool) {
		h := r.writer.Head(c.sid, c.ctx)
		return h, h.Value != nil && h.Value.Change.ID == first
	})
	unfollow := listenerwire.CatchupUnfollowRequest{RequestID: newRequestID(), Change: second, Topics: follow.Topics}
	secondAnswer := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbUnfollow, encode(t, unfollow))
	landingUnavailable(t, "the committed follow awaiting its source", testwait.Receive(t, "the follow's unavailable answer", firstAnswer))
	landingUnavailable(t, "the unwritten second change", testwait.Receive(t, "the second change's unavailable answer", secondAnswer))
	registration := testwait.Receive(t, "the registration's unavailable answer", askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, again)))
	if registration.err != nil {
		t.Fatalf("the registration while the head is unlanded: %v", registration.err)
	}
	if refused := registration.answer.Refusal; registration.answer.Result != nil || refused == nil || refused.Refused != native.ContextRefusalUnavailable || refused.RetryAfterMs != 1000 {
		t.Fatalf("the registration while the head is unlanded = %+v, want unavailable with a 1000 ms retry", registration.answer)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != committed.Revision || h.Value.Change.ID != first {
		t.Fatalf("a later change overwrote an unlanded head: %+v, want revision %d", h, committed.Revision)
	}
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil && (record.Value.Change.ID == first || record.Value.Change.ID == second || record.Value.Change.ID == again.Change) {
			t.Fatalf("a paused source landed a pending change: %+v", record)
		}
	}
	if got := landingWaitsOf(t, a, "step2") - waits; got < 3 {
		t.Fatalf("landing waits increased by %d, want the three blocked waits counted", got)
	}
	if got := counter(t, a.service, landingSecondsSeries+"_count") - observations; got < 3 {
		t.Fatalf("landing duration observations increased by %d, want the three waits", got)
	}
	if got := landingSample(t, a.service, landingSecondsSeries+"_sum") - seconds; got < 3*unlandedLandingWait.Seconds() {
		t.Fatalf("landing duration increased by %g seconds, want at least %g", got, 3*unlandedLandingWait.Seconds())
	}
	if got, n := landingSample(t, a.service, landingSecondsSeries+"_sum")-seconds, counter(t, a.service, landingSecondsSeries+"_count")-observations; got > float64(n)*(unlandedLandingWait+time.Second).Seconds() {
		t.Fatalf("landing duration increased by %g seconds over %d waits, want each wait to end once landing_wait %s has passed", got, n, unlandedLandingWait)
	}
	resumeHeadSource(t, r, 1)
	cut := r.writer.Landed(c.sid, c.ctx, committed.Revision)
	result, refusal := c.followAs(first, follow.Topics...)
	if got := stored(t, "the first change's retry", result, refusal); got != cut {
		t.Fatalf("the first retry answered %d, want its original sourced position %d", got, cut)
	}
	result, refusal = c.unfollowAs(second, follow.Topics...)
	secondCut := stored(t, "the second change's retry", result, refusal)
	if secondCut <= cut {
		t.Fatalf("second cut %d is not after first cut %d", secondCut, cut)
	}
	if registered := c.registerWith(retryOf(again)); registered.Result == nil {
		t.Fatalf("the registration's retry once the source resumed was answered %+v, want its commit", registered)
	}
	counts := map[string]int{}
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil {
			counts[record.Value.Change.ID]++
		}
	}
	if counts[first] != 1 || counts[second] != 1 || r.writer.Head(c.sid, c.ctx).Value.Registration.ID != again.Change {
		t.Fatalf("resumed changes = %v, want each once and the registration in force", counts)
	}
}

// The landing series as an operator queries them. A test reads them by these names, never through
// the package's constants, so a renamed series fails it.
const (
	landingWaitsSeries   = "envoy_context_landing_waits"
	landingSecondsSeries = "envoy_context_landing_seconds"
)

// landingWaitsOf is replica a's count of landing waits under path.
func landingWaitsOf(t *testing.T, a *replica, path string) int64 {
	t.Helper()
	return counter(t, a.service, landingWaitsSeries+`{path="`+path+`"}`)
}

// Each landing wait counts under the path that waits: with the head source paused and landing_wait
// 250 ms, a follow counts under step2, a tail check over a head value a test identity wrote under
// tail_check, a catchup-retirements request under retirement, and a collection pass that waits for
// its record under collector. Each row raises its own label alone. The retirement row reads the
// counts once its commit's landing wait has had landing_wait and a margin to end.
func TestEachLandingWaitCountsUnderThePathThatWaits(t *testing.T) {
	const landingWait = 250 * time.Millisecond
	paths := []string{"step2", "tail_check", "retirement", "collector"}
	for _, row := range []struct {
		path    string
		prepare func(t *testing.T, r *rig, c *contextClient, clock *collectionClock)
		run     func(t *testing.T, r *rig, a *replica, c *contextClient)
	}{
		{path: "step2", run: func(t *testing.T, r *rig, a *replica, c *contextClient) {
			result, refusal := c.followAs(newChangeID(), betaTopic)
			contextRefusedAs(t, "the follow while the source is paused", native.ContextRefusalUnavailable, result, refusal)
		}},
		{path: "tail_check", run: func(t *testing.T, r *rig, a *replica, c *contextClient) {
			h := r.writer.Head(c.sid, c.ctx)
			v := h.Value
			v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
			r.writer.WriteHead(c.sid, c.ctx, *v, h.Revision)
			tailUnavailable(t, "the tail check over the head value the paused source holds back", c.tailCheck())
		}},
		{path: "retirement", run: func(t *testing.T, r *rig, a *replica, c *contextClient) {
			request := listenerwire.CatchupOwnerRetirementRequest{SessionID: c.sid, ContextID: c.ctx, Term: 1, Revision: r.writer.Head(c.sid, c.ctx).Revision}
			r.writer.OwnerRetirementRequest(0, encode(t, request))
			testwait.Until(t, "the owner's retirement to commit", func() (uint64, bool) {
				h := r.writer.Head(c.sid, c.ctx)
				return h.Revision, h.Value != nil && h.Value.Change.ID == catchup.OwnerRetirementChange(request)
			})
			testwait.Span(t, landingWait+2*time.Second, "the retirement's landing wait counts itself once landing_wait passes with the source paused; "+
				"a wait counted under another label, or under none, raises no count the test could wait for")
		}},
		{path: "collector", prepare: func(t *testing.T, r *rig, c *contextClient, clock *collectionClock) {
			c.retired()
			clock.advance(73 * time.Hour)
		}, run: func(t *testing.T, r *rig, a *replica, c *contextClient) {
			// A pass whose wait for its record passes landing_wait ends with that wait's error; the
			// row reads the wait's count.
			_ = catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}).Pass(testnats.Context(t))
		}},
	} {
		t.Run(row.path, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{ClockSkew: new(time.Duration)}, env: []string{catchup.LandingWaitSetting + "=" + landingWait.String()}})
			c := r.contextOf(1, rigSession, 0)
			c.registered(alphaTopic)
			if row.prepare != nil {
				row.prepare(t, r, c, clock)
			}
			pauseHeadSource(t, r, 1)
			before := map[string]int64{}
			for _, path := range paths {
				before[path] = landingWaitsOf(t, a, path)
			}
			row.run(t, r, a, c)
			for _, path := range paths {
				got := landingWaitsOf(t, a, path) - before[path]
				if path == row.path && got < 1 || path != row.path && got != 0 {
					t.Errorf("the %s row counted %d landing waits under %s, want its waits under %s alone", row.path, got, path, row.path)
				}
			}
		})
	}
}

// An acknowledged registration's landing waits count under step2, never under collector (R6:
// "labelled by the path that waits"): counted from before a new context's first registration,
// within the hour after the replica's start in which it runs no collection pass, the acknowledged
// attempt's wait for the sync it writes, since its context has no head value to land, and its
// commit's wait raise step2 alone.
func TestAnAcknowledgedRegistrationCountsItsLandingWaitsUnderStep2(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	paths := []string{"step2", "tail_check", "retirement", "collector"}
	before := map[string]int64{}
	for _, path := range paths {
		before[path] = landingWaitsOf(t, a, path)
	}
	r.contextOf(1, rigSession, 0).registered(alphaTopic)
	for _, path := range paths {
		got := landingWaitsOf(t, a, path) - before[path]
		if path == "step2" && got < 1 || path != "step2" && got != 0 {
			t.Errorf("the acknowledged registration counted %d landing waits under %s, want its waits under step2 alone", got, path)
		}
	}
}

func unconfirmedRegistration(t *testing.T, r *rig, c *contextClient) (listenerwire.CatchupRegisterRequest, uint64, uint64) {
	t.Helper()
	request := c.registerRequest()
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	creation := r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, 0)
	r.writer.Landed(c.sid, c.ctx, creation)
	for i, part := range parts {
		key, err := native.ContextAuthorityKey(c.sid, c.ctx, uint64(i))
		if err != nil {
			t.Fatal(err)
		}
		r.writer.WriteKey(key, part, 0)
	}
	identity := listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}
	value := listenerwire.CatchupContextHead{
		Status: listenerwire.CatchupStatusRegistered, StatusBefore: listenerwire.CatchupStatusUnknown,
		Registration: listenerwire.CatchupHeadRegistration{ID: request.Change, Identity: identity, Accepted: []string{}, Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: r.writer.MailboxIdentity(), ContextWatermark: native.ContextWatermark{Seq: r.writer.MailboxTail(), At: time.Now()}}},
		Follows:      []string{}, Change: listenerwire.CatchupHeadChange{ID: request.Change, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: []listenerwire.CatchupHeadTouch{}}, Parts: uint64(len(parts)),
	}
	revision := r.writer.WriteHead(c.sid, c.ctx, value, creation)
	return request, revision, r.writer.Landed(c.sid, c.ctx, revision)
}

// committedBeforeReplicaLoss commits a new context's acknowledged registration on a replica that
// is lost before its confirmation reaches NATS, so the library gets no answer: the registration's
// commit stays unconfirmed. It returns the acknowledged registration, which the library retries
// under its change id, the commit's revision and the position its record landed at.
func committedBeforeReplicaLoss(t *testing.T, r *rig, c *contextClient) (listenerwire.CatchupRegisterRequest, uint64, uint64) {
	t.Helper()
	a := r.start("lost-replica", 0, recoveryReplicaConfig())
	held := a.pinned.Withhold(catchuptest.HeadKey(t, c.sid, c.ctx), `"stream":"`+r.writer.RegistrationStream()+`"`)
	defer held.Release()
	first := c.registerRequest()
	request := acknowledging(first, challenged(t, "the registration of a new context", c.registerWith(first)).Challenge)
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	body, subject := encode(t, request), c.subject(listenerwire.CatchupVerbRegister)
	done := make(chan error, 1)
	go func() {
		_, err := c.conn.RequestWithContext(ctx, subject, body)
		done <- err
	}()
	awaitHeld(t, "the first replica's confirmation before its publish reaches NATS", held, done)
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil || h.Value.Registration.ContextRetirementPair != nil || h.Value.Change.ID != request.Change {
		t.Fatalf("the first replica did not leave its committed, unconfirmed registration: %+v", h)
	}
	cut := r.writer.Landed(c.sid, c.ctx, h.Revision)
	a.proxy.Cut()
	a.pinned.Cut()
	cancel()
	testwait.Receive(t, "the library to lose the first replica's answer", done)
	return request, h.Revision, cut
}

// expireUnconfirmed lets the record of an unconfirmed registration at cut expire from
// ENVOY_NOTIFICATIONS, then stores two notifications, so the stream's first retained sequence, which
// it returns, lies below its tail.
func expireUnconfirmed(t *testing.T, r *rig, cut uint64) uint64 {
	t.Helper()
	config := r.streamInfo(bus.Stream).Config
	// The server refuses an age below the stream's duplicates window, so the window shrinks with it.
	duplicates := config.Duplicates
	config.MaxAge, config.Duplicates = 150*time.Millisecond, 100*time.Millisecond
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the unconfirmed registration's sourced record to expire", func() (error, bool) {
		_, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, cut)
		return err, errors.Is(err, bus.ErrNoMessage)
	})
	config.MaxAge, config.Duplicates = 0, duplicates
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	first := r.writer.Notification("notifications.github.acme.landing.issue.2", []byte("keeps the first retained sequence distinct from the tail"))
	r.writer.Notification("notifications.github.acme.landing.issue.3", []byte("tail"))
	return first
}

// An expired unconfirmed registration resolves unknown (case 12, first run): a registration
// commits, its replica is lost before its confirmation, and its record expires. The library's
// retry, on another replica, meets a bucket's source that holds no record and answers unavailable,
// its landing wait storing h.sync. The next retry finds that sync above the registration's own
// revision, so the registration resolves unknown by the fifth row's fourth way: the retry gets the
// unknown challenge once its read fence over the head is acknowledged. Neither writes a
// confirmation or a witness, or anything but the landing wait's sync and that one fence.
func TestAnExpiredUnconfirmedRegistrationUsesTheProvedFirstSequence(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	request, revision, cut := committedBeforeReplicaLoss(t, r, c)
	expireUnconfirmed(t, r, cut)
	a := r.start("retry", 2, recoveryReplicaConfig())
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	counted := fenceCounts(t, a.service, "unknown")
	const what = "the expired registration's retry"
	empty := c.registerWith(retryOf(request))
	if empty.Refusal == nil || empty.Refusal.Refused != native.ContextRefusalUnavailable {
		raw, _ := json.Marshal(empty)
		t.Fatalf("%s over a source that holds no record was answered %s, want unavailable", what, raw)
	}
	if syncPut(t, r) <= before {
		t.Fatalf("%s over a source that holds no record stored no h.sync", what)
	}
	challenge := challenged(t, what+" after the sync", c.registerWith(retryOf(request)))
	if challenge.Challenge.Reason != native.ContextChallengeUnknown {
		t.Fatalf("%s after the sync was challenged %+v, want unknown", what, challenge.Challenge)
	}
	onlyReadFences(t, r, a, c, what, revision, before, counted, 1)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ContextRetirementPair != nil || h.Value.Registration.Witness != nil {
		t.Fatalf("%s left the head %+v, want the registration unconfirmed and with no witness", what, h)
	}
}

// The partition owner's confirmation decides an expired unconfirmed registration, and no catch-up
// replica confirms one (case 12, second and third runs). In the second run the owner's test-written
// confirmation, with the record's own position, lands before any catch-up replica returns: the
// retry answers that pair and writes nothing but the landing wait's sync. In the third run, as the
// first, a retry on one replica and a tail check of the context run at once, the retry's read of
// ENVOY_NOTIFICATIONS's state held while a test identity deletes the stream's first message, so the
// first sequence moves between their reads of it. Each answers the unknown challenge once its read
// fence over the head is acknowledged, sent again where it met a source that held no record and
// answered unavailable, and neither writes a confirmation.
func TestAnOwnerConfirmationWinsAConcurrentCatchupConfirmation(t *testing.T) {
	const ownerSession, replicasSession = "ses_owner_confirmation", "ses_two_replicas"
	shared := newRig(t, rigConfig{sessions: []string{ownerSession, replicasSession}})
	t.Run("the partition owner's confirmation", func(t *testing.T) {
		r := shared.on(t)
		c := r.contextOf(1, ownerSession, 0)
		request, revision, cut := committedBeforeReplicaLoss(t, r, c)
		expireUnconfirmed(t, r, cut)
		value := *r.writer.Head(c.sid, c.ctx).Value
		r.writer.Confirm(c.sid, c.ctx, value, revision, cut)
		owner := r.writer.Head(c.sid, c.ctx)
		r.start("a", 0, recoveryReplicaConfig())
		before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		const what = "the retry after the owner's confirmation"
		answersPair(t, what, admitted(t, what, c.registerWith(retryOf(request))), request.Change, native.ContextRetirementPair{Seq: cut, Stream: r.writer.RegistrationStream()})
		committedNothing(t, r, c, what, owner.Revision, before)
	})
	t.Run("two catch-up replicas", func(t *testing.T) {
		r := shared.on(t)
		c := r.contextOf(1, replicasSession, 0)
		request, revision, cut := committedBeforeReplicaLoss(t, r, c)
		first := expireUnconfirmed(t, r, cut)
		a := r.start("a", 0, recoveryReplicaConfig())
		before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		counted := []map[string]int64{fenceCounts(t, a.service, "unknown")}
		held := a.pinned.Withhold("$JS.API.STREAM.INFO."+bus.Stream, "")
		defer held.Release()
		retry := askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, retryOf(request)))
		testwait.Receive(t, "the retry's read of the stream's first sequence", held.Held())
		b := r.start("b", 1, recoveryReplicaConfig())
		counted = append(counted, fenceCounts(t, b.service, "unknown"))
		tail := askAsync[listenerwire.CatchupTailAnswer](c, listenerwire.CatchupVerbTail, encode(t, listenerwire.CatchupTailRequest{RequestID: newRequestID()}))
		stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.DeleteMsg(testnats.Context(t), first); err != nil {
			t.Fatal(err)
		}
		held.Release()
		got := testwait.Receive(t, "the retry's answer", retry)
		if got.err != nil {
			t.Fatalf("the retry: %v", got.err)
		}
		registered := got.answer
		if registered.Refusal != nil && registered.Refusal.Refused == native.ContextRefusalUnavailable {
			registered = c.registerWith(retryOf(request))
		}
		checked := testwait.Receive(t, "the tail check's answer", tail)
		if checked.err != nil {
			t.Fatalf("the tail check: %v", checked.err)
		}
		answer := checked.answer
		if answer.Refusal != nil && answer.Refusal.Code == listenerwire.CatchupRefusalUnavailable {
			answer = c.tailCheck()
		}
		if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ContextRetirementPair != nil || h.Value.Registration.Witness != nil {
			t.Errorf("the retry and the tail check left the head %+v, want the registration unconfirmed and with no witness", h)
		}
		if challenge := challenged(t, "the retry", registered); challenge.Challenge.Reason != native.ContextChallengeUnknown {
			t.Errorf("the retry was challenged %+v, want unknown", challenge.Challenge)
		}
		tailChallenge(t, "the tail check", native.ContextChallengeUnknown, answer)
		if got := headRevision(t, r, c); got != revision {
			t.Errorf("the retry and the tail check moved the head from %d to %d", revision, got)
		}
		onlyLandingSyncs(t, r, "the retry and the tail check", before, fenceSubject(t, c.sid))
		var acknowledged int64
		for i, x := range []*replica{a, b} {
			after := fenceCounts(t, x.service, "unknown")
			acknowledged += after["acknowledged"] - counted[i]["acknowledged"]
			if after["refused"] != counted[i]["refused"] || after["unanswered"] != counted[i]["unanswered"] {
				t.Errorf("replica %s counted read fences %v after the retry and the tail check, from %v: want only acknowledged ones", x.name, after, counted[i])
			}
		}
		if acknowledged != 2 {
			t.Errorf("the retry and the tail check acknowledged %d read fences, want one for each unknown answer, 2", acknowledged)
		}
	})
}

// A landing wait passes over a message no source stored, and the server refuses a forged source
// header (case 13): while the paused source holds a head's write back, a test identity's publishes on
// the head and sync subjects with a forged Nats-Stream-Source are refused, the same bodies stored
// with no header leave the landing wait to pass landing_wait, and once the source resumes the
// genuine record lands the head.
func TestLandingIgnoresUnheaderedMessagesAndTheServerRefusesForgedSources(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, unlandedReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	_, revision, _ := unconfirmedRegistration(t, r, c)
	head := r.writer.Head(c.sid, c.ctx)
	legitimate := r.writer.Records(c.sid, c.ctx)
	header := natsgo.Header(legitimate[len(legitimate)-1].Header).Get("Nats-Stream-Source")
	pauseHeadSource(t, r, 1)
	value := *head.Value
	value.Lost = listenerwire.CatchupContextLossMark("kept")
	pending := r.writer.WriteHead(c.sid, c.ctx, value, revision)
	// Neither unheadered message holds a head value: a reader that took the one on the head subject for
	// a record would fail on its body, where one that passes it over waits out landing_wait.
	body := encode(t, listenerwire.CatchupContextSync{Nonce: newChangeID()})
	for _, subject := range []string{c.contextSubject(), native.ContextSyncSubject} {
		if _, err := r.js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: subject, Header: natsgo.Header{"Nats-Stream-Source": {header}}, Data: body}); err == nil {
			t.Fatalf("the server accepted a forged source header on %s", subject)
		}
		r.writer.Notification(subject, body)
	}
	seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if !catchup.CollectionLandingWaitForTest(err) || stale || seq != 0 {
		t.Fatalf("the landing wait over unheadered messages ended at seq %d stale %v error %v, want it to pass landing_wait with the head unlanded", seq, stale, err)
	}
	if r.writer.Head(c.sid, c.ctx).Revision != pending {
		t.Fatal("a landing decision rewrote the pending head")
	}
	resumeHeadSource(t, r, 1)
	want := r.writer.Landed(c.sid, c.ctx, pending)
	seq, stale, err = catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err != nil || stale || seq != want {
		t.Fatalf("the genuine source did not prove landing: seq %d stale %v error %v, want %d", seq, stale, err, want)
	}
}

// A message on a context's head subject without the source header is no record of the change it
// names (case 13): a test identity stores there, unheadered, a head value whose newest change is a
// follow F, and the follow sent as F then commits a record of its own, which the source stored.
func TestAnUnheaderedMessageThatNamesAChangeIsNoRecordOfIt(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	digest, err := native.TopicDigest(betaTopic)
	if err != nil {
		t.Fatal(err)
	}
	follow := newChangeID()
	forged := *r.writer.Head(c.sid, c.ctx).Value
	forged.StatusBefore, forged.Follows = listenerwire.CatchupStatusRegistered, slices.Sorted(slices.Values(append(slices.Clone(forged.Follows), digest)))
	forged.Change = listenerwire.CatchupHeadChange{ID: follow, Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{{ContextManifestTopic: native.ContextManifestTopic{Digest: digest, Follows: true}}}}
	unheadered := r.writer.Notification(c.contextSubject(), encode(t, forged))
	result, refusal := c.followAs(follow, betaTopic)
	if seq := stored(t, "the follow the unheadered message names", result, refusal); seq == unheadered {
		t.Errorf("the follow the unheadered message names answered that message's sequence %d, want a record of its own", seq)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Change.ID != follow || !slices.Contains(h.Value.Follows, digest) {
		t.Errorf("the follow the unheadered message names left the head %+v, want its own commit following %s", h, betaTopic)
	}
}

func TestLandingDoesNotTakeDeleteOrPurgeMarkersForRecords(t *testing.T) {
	for _, operation := range []string{"DEL", "PURGE"} {
		t.Run(operation, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, recoveryReplicaConfig())
			cid := contextIDOf(t, rigSession, 0)
			revision := r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, 0)
			creation := r.writer.Landed(rigSession, cid, revision)
			header := map[string][]string{"KV-Operation": {operation}, "Nats-TTL": {"72h"}}
			if operation == "PURGE" {
				header["Nats-Rollup"] = []string{"sub"}
			}
			marker, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, bus.SubjectWrite{Subject: catchuptest.HeadKey(t, rigSession, cid), Header: header}, "", revision)
			if err != nil {
				t.Fatal(err)
			}
			r.writer.Landed(rigSession, cid, marker)
			seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, rigSession, cid)
			if err != nil || stale || seq != 0 {
				t.Fatalf("%s marker became a head record: seq %d stale %v error %v", operation, seq, stale, err)
			}
			if _, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, creation); err != nil {
				t.Fatalf("%s marker removed an earlier notification: %v", operation, err)
			}
			other := contextIDOf(t, rigSession, 1)
			next := r.writer.WriteHead(rigSession, other, listenerwire.CatchupContextCreation{Create: true}, 0)
			want := r.writer.Landed(rigSession, other, next)
			seq, stale, err = catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, rigSession, other)
			if err != nil || stale || seq != want {
				t.Fatalf("a later context could not land behind %s: %d, %v, %v", operation, seq, stale, err)
			}
		})
	}
}

// A restore of ENVOY_NOTIFICATIONS alone starts the next epoch and writes no bucket recovery
// record: only ENVOY_NOTIFICATIONS's source names the new epoch's consumer, and a head written
// after the restore lands through it.
func TestAHeadLandsThroughTheEpochANotificationsRestoreStarts(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	before := contextIDOf(t, rigSession, 0)
	revision := r.writer.WriteHead(rigSession, before, listenerwire.CatchupContextCreation{Create: true}, 0)
	r.writer.Landed(rigSession, before, revision)
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "test-written-notifications-recovery", PreviousStreamID: r.writer.NotificationsIdentity(),
		StreamID: "notifications-after-restore", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq,
	})
	catchuptest.AttachHeadSource(t, r.cluster, 2, revision+1)
	after := contextIDOf(t, rigSession, 1)
	next := r.writer.WriteHead(rigSession, after, listenerwire.CatchupContextCreation{Create: true}, 0)
	want := r.writer.Landed(rigSession, after, next)
	seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, rigSession, after)
	if err != nil || stale || seq != want {
		t.Fatalf("a head written in the epoch a notifications restore started did not land: seq %d stale %v error %v, want seq %d", seq, stale, err, want)
	}
}

// A stream restored twice holds both records in its configuration metadata (case 21): two
// test-written restores of ENVOY_NOTIFICATIONS, the second from the identity the first gave, leave
// both recovery records in the stream's metadata, and the chain read from one status answer of the
// stream links its identity now through both records to the first identity, and maps a sequence of
// the first identity at the first restore's restored_through across both restores.
func TestAStreamRestoredTwiceHoldsBothRecordsInItsConfigurationMetadata(t *testing.T) {
	r := newRig(t, rigConfig{})
	original := r.writer.NotificationsIdentity()
	kept := r.writer.Notification(alphaTopic, []byte(`{"source":"kept"}`))
	through := r.writer.Notification(alphaTopic, []byte(`{"source":"restored"}`))
	first := listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-first-restore", PreviousStreamID: original, StreamID: "notifications-after-the-first-restore", RestoredThrough: through}
	r.writer.RestoreNotifications(first)
	second := listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-second-restore", PreviousStreamID: first.StreamID, StreamID: "notifications-after-the-second-restore", RestoredThrough: kept}
	r.writer.RestoreNotifications(second)
	status, err := (&bus.Client{Conn: r.operator}).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatal(err)
	}
	chain, err := listenerwire.DecodeRecoveryChain(bus.Stream, status.ID, status.Metadata)
	if err != nil {
		t.Fatalf("decode the recovery records of %s restored twice: %v", bus.Stream, err)
	}
	want := []listenerwire.RecoveryLink{
		{RecoveryID: first.RecoveryID, From: original, To: first.StreamID, RestoredThrough: through},
		{RecoveryID: second.RecoveryID, From: first.StreamID, To: second.StreamID, RestoredThrough: kept},
	}
	if links := chain.Links(); !slices.Equal(links, want) {
		t.Errorf("%s restored twice holds the records %+v, want both %+v", bus.Stream, links, want)
	}
	path, ok := chain.Path(original)
	ids := make([]string, len(path))
	for i, link := range path {
		ids[i] = link.RecoveryID
	}
	if !ok || chain.Identity != second.StreamID || !slices.Equal(ids, []string{second.RecoveryID, first.RecoveryID}) {
		t.Errorf("the chain at %s walks back to %s through %v (%t), want the second restore and then the first", chain.Identity, original, ids, ok)
	}
	if mapped, ok := chain.Map(original, through); !ok || mapped != kept {
		t.Errorf("the first identity's sequence %d maps to %d (%t), want %d, the second restore's restored_through", through, mapped, ok, kept)
	}
}

func writeBucketRecovery(t *testing.T, r *rig, previous string, boundary, epoch uint64) {
	t.Helper()
	writeBucketRecoveryRecord(t, r, previous, boundary, epoch, true)
}

// writeBucketRecoveryRecord is writeBucketRecovery with the record's sync_completed set to synced.
func writeBucketRecoveryRecord(t *testing.T, r *rig, previous string, boundary, epoch uint64, synced bool) {
	t.Helper()
	writeBucketRecords(t, r, listenerwire.CatchupBucketRecoveryRecord{
		RecoveryID: "test-written-bucket-recovery", PreviousStreamID: previous, StreamID: fmt.Sprintf("test-written-bucket-epoch-%d", epoch), RestoredThrough: boundary, Epoch: epoch, SyncCompleted: synced,
		ReplacedStreamID: r.writer.ContextRecordsIdentity(), StartedAt: time.Now().UTC(),
	})
}

func writeBucketRecords(t *testing.T, r *rig, records ...listenerwire.CatchupBucketRecoveryRecord) {
	t.Helper()
	config := r.streamInfo(catchuptest.ContextRecordsStream).Config
	if config.Metadata == nil {
		config.Metadata = map[string]string{}
	}
	for _, record := range records {
		config.Metadata[bus.StreamIDMetadataKey] = record.StreamID
		config.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+record.StreamID] = string(encode(t, record))
	}
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
}

// restoredHeadHistory is (24j)'s state: a registration that no reader has confirmed, held by the
// bucket's snapshot; five later writes of its head and eight of h.sync that the snapshot does not
// hold, each stored by the first epoch's source; a restore of the bucket from that snapshot, with
// the loss mark on the head where lossMark; and the second epoch's source, paused, from the write
// after the restore's last. So the earlier epoch's newest records of the head and sync subjects name
// revisions above those the restored bucket's next writes take.
func restoredHeadHistory(t *testing.T, lossMark bool) (*rig, *contextClient) {
	t.Helper()
	r := newRig(t, rigConfig{})
	return r, restoreHeadHistory(t, r, lossMark)
}

// restoreHeadHistory makes restoredHeadHistory's state on r and returns its context.
func restoreHeadHistory(t *testing.T, r *rig, lossMark bool) *contextClient {
	t.Helper()
	c := r.contextOf(1, rigSession, 0)
	unconfirmedRegistration(t, r, c)
	snapshotHead := r.writer.Head(c.sid, c.ctx)
	config := r.streamInfo(catchuptest.ContextRecordsStream).Config
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: "snapshot-bucket-identity"}
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	boundary := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	snapshot, err := testnats.SnapshotStream(testnats.Context(t), r.operator, catchuptest.ContextRecordsStream)
	if err != nil {
		t.Fatal(err)
	}
	lost := *snapshotHead.Value
	lost.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
	lostRevision := snapshotHead.Revision
	for range 5 {
		lostRevision = r.writer.WriteHead(c.sid, c.ctx, lost, lostRevision)
		r.writer.Landed(c.sid, c.ctx, lostRevision)
	}
	earlierSyncs(t, r)
	config = r.streamInfo(bus.Stream).Config
	config.Sources = nil
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	restoreStreamFrom(t, r, catchuptest.ContextRecordsStream, snapshot)
	if lossMark {
		restored := *snapshotHead.Value
		restored.Lost = listenerwire.CatchupLostKept
		r.writer.WriteHead(c.sid, c.ctx, restored, snapshotHead.Revision)
	}
	writeBucketRecovery(t, r, "snapshot-bucket-identity", boundary, 2)
	catchuptest.AttachHeadSource(t, r.cluster, 2, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq+1)
	pauseHeadSource(t, r, 2)
	return c
}

// earlierSyncs puts h.sync eight times, as landing waits do, and waits until the source has stored
// the last.
func earlierSyncs(t *testing.T, r *rig) {
	t.Helper()
	revision := syncPut(t, r)
	for range 8 {
		revision = r.writer.WriteKey(native.ContextSyncKey, encode(t, listenerwire.CatchupContextSync{Nonce: newChangeID()}), revision)
	}
	awaitSourcedSync(t, r)
}

func awaitSourcedSync(t *testing.T, r *rig) {
	t.Helper()
	testwait.Until(t, "the source to store the newest sync record", func() (uint64, bool) {
		sourced := sourcedSync(t, r)
		return sourced, sourced == syncPut(t, r)
	})
}

// sourcedSync is the revision the newest record of the sync subject names, 0 where the subject holds
// none.
func sourcedSync(t *testing.T, r *rig) uint64 {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), bus.Stream, native.ContextSyncSubject)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(natsgo.Header(msg.Header).Get("Nats-Stream-Source"))
	if len(fields) < 2 {
		t.Fatalf("the newest record of %s at %d names no source", native.ContextSyncSubject, msg.Sequence)
	}
	revision, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

// A restored head at or below the bucket's restored_through lands with no sync, though the earlier
// epoch's newest record of its subject names a higher revision. The restore's loss mark lies above
// restored_through, so it lands only by a current-epoch record: while the new epoch's source is
// paused its landing wait ends at landing_wait, having written nothing but its sync, and no
// confirmation is written on the lost head; once the source resumes, that sync's record lands it.
func TestRestoredHeadsUseTheBucketBoundaryAndPreRestoreHistoryWithoutSync(t *testing.T) {
	for _, lossMark := range []bool{false, true} {
		t.Run(fmt.Sprintf("loss-mark-%t", lossMark), func(t *testing.T) {
			r, c := restoredHeadHistory(t, lossMark)
			config := recoveryReplicaConfig()
			if lossMark {
				config = unlandedReplicaConfig()
			}
			a := r.start("restored", 2, config)
			before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
			if !lossMark {
				if err != nil || stale || seq != 0 {
					t.Fatalf("restored snapshot value was not proved landed: seq %d stale %v error %v", seq, stale, err)
				}
				if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
					t.Fatalf("restored value needed a sync: bucket sequence %d -> %d", before, after)
				}
				return
			}
			if !catchup.CollectionLandingWaitForTest(err) || stale || seq != 0 {
				t.Fatalf("the restore's loss mark, with the new epoch's source paused, landed at %d (stale %v, %v); want landing_wait: an earlier epoch's record lands no value above restored_through", seq, stale, err)
			}
			onlyLandingSyncs(t, r, "the loss mark's landing wait", before)
			if confirmed, err := catchup.ConfirmHeadForTest(testnats.Context(t), a.service, c.sid, c.ctx); err == nil {
				t.Fatalf("a confirmation asked of the restored lost head wrote %+v", confirmed)
			}
			if h := r.writer.Head(c.sid, c.ctx); h.Value.Lost != listenerwire.CatchupLostKept || h.Value.Registration.ContextRetirementPair != nil {
				t.Fatalf("a confirmation asked of the restored lost head left %+v, want the lost head unconfirmed", h)
			}
			onlyLandingSyncs(t, r, "the confirmation asked of the restored lost head", before)
			resumeHeadSource(t, r, 2)
			if seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx); err != nil || stale || seq != 0 {
				t.Fatalf("the restore's loss mark, once the new epoch's source resumed, landed at %d (stale %v, %v); want landed by the sync's record, at no position", seq, stale, err)
			}
		})
	}
}

func TestPreRestoreHistoryCannotLandANewRegistrationOrCollection(t *testing.T) {
	for _, collection := range []bool{false, true} {
		t.Run(fmt.Sprintf("collection-%t", collection), func(t *testing.T) {
			r, c := restoredHeadHistory(t, true)
			config := unlandedReplicaConfig()
			var pauseCommit atomic.Bool
			config.hooks.RecordWriting = func(_ context.Context, subject string) {
				if subject == c.contextSubject() && pauseCommit.CompareAndSwap(true, false) {
					pauseHeadSource(t, r, 2)
				}
			}
			a := r.start("a", 2, config)
			h := r.writer.Head(c.sid, c.ctx)
			if collection {
				value := *h.Value
				value.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
				r.writer.WriteHead(c.sid, c.ctx, value, h.Revision)
				seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
				if err == nil || stale || seq != 0 {
					t.Fatalf("old history falsely landed a new lost-head collection: seq %d stale %v error %v", seq, stale, err)
				}
			} else {
				resumeHeadSource(t, r, 2)
				request := c.registerRequest()
				request = acknowledging(request, challenged(t, "the registration over the restored loss mark", c.registerWith(request)).Challenge)
				awaitSourcedSync(t, r)
				pauseCommit.Store(true)
				reply := c.registerWith(request)
				if reply.Result != nil || reply.Refusal == nil || reply.Refusal.Refused != native.ContextRefusalUnavailable || reply.Refusal.RetryAfterMs != 1000 {
					t.Fatalf("old history falsely landed a new registration: %+v", reply)
				}
				current := r.writer.Head(c.sid, c.ctx)
				if current.Value.Change.ID != request.Change || current.Value.Lost != "" || current.Value.Registration.ContextRetirementPair != nil {
					t.Fatalf("the new registration was not left committed and unconfirmed: %+v", current)
				}
			}
			pending := r.writer.Head(c.sid, c.ctx)
			previousTail := r.streamInfo(bus.Stream).State.LastSeq
			resumeHeadSource(t, r, 2)
			want := testwait.Until(t, "the new epoch to source the pending write", func() (uint64, bool) {
				for _, record := range r.writer.Records(c.sid, c.ctx) {
					if record.Seq > previousTail && record.Revision == pending.Revision {
						return record.Seq, true
					}
				}
				return 0, false
			})
			seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
			if err != nil || stale || seq != want {
				t.Fatalf("new epoch did not land its pending write: seq %d stale %v error %v, want %d", seq, stale, err, want)
			}
		})
	}
}

func TestALateEarlierConsumerHashRemainsPreRestoreHistory(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	_, _, _ = unconfirmedRegistration(t, r, c)
	before := r.writer.Head(c.sid, c.ctx)
	oldSource := r.streamInfo(bus.Stream).Config.Sources[0]
	pauseHeadSource(t, r, 1)
	value := *before.Value
	value.Lost = listenerwire.CatchupContextLossMark("kept")
	revision := r.writer.WriteHead(c.sid, c.ctx, value, before.Revision)
	writeBucketRecovery(t, r, "earlier-bucket-identity", before.Revision, 2)
	config := r.streamInfo(bus.Stream).Config
	config.Sources = nil
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	catchuptest.AttachHeadSource(t, r.cluster, 2, revision+1)
	pauseHeadSource(t, r, 2)
	// Reattach the paused old consumer only to deliver its already pending history after epoch 2.
	config = r.streamInfo(bus.Stream).Config
	config.Sources = append(config.Sources, oldSource)
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	resumeHeadSource(t, r, 1)
	late := r.writer.Landed(c.sid, c.ctx, revision)
	records := r.writer.Records(c.sid, c.ctx)
	if late <= records[1].Seq || natsgo.Header(records[len(records)-1].Header).Get("Nats-Stream-Source") == "" {
		t.Fatal("the earlier consumer did not deliver a real sourced message after epoch 2 attached")
	}
	// Once it has delivered that history, the old consumer must not source later syncs as well:
	// two live sources would race to put the newest sync record.
	pauseHeadSource(t, r, 1)
	a := r.start("a", 2, unlandedReplicaConfig())
	seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err == nil || stale || seq != 0 {
		t.Fatalf("late old-epoch message became a current record: seq %d stale %v error %v", seq, stale, err)
	}
	resumeHeadSource(t, r, 2)
	seq, stale, err = catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err != nil || stale || seq != 0 {
		t.Fatalf("current-epoch sync did not classify the late message as pre-restore history: seq %d stale %v error %v", seq, stale, err)
	}
}

func TestLandingRequiresReadableValidBucketRecoveryMetadata(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	_, _, _ = unconfirmedRegistration(t, r, c)
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	held := a.proxy.Withhold("$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream, "")
	defer held.Release()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	done := make(chan error, 1)
	go func() {
		_, _, err := catchup.AwaitHeadLandingForTest(ctx, a.service, c.sid, c.ctx)
		done <- err
	}()
	awaitHeld(t, "the bucket recovery metadata read", held, done)
	cancel()
	if err := testwait.Receive(t, "the failed metadata read's landing error", done); err == nil {
		t.Fatal("an unread recovery state authorized landing")
	}
	held.Release()
	config := r.streamInfo(catchuptest.ContextRecordsStream).Config
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: "invalid-recovery", listenerwire.CatchupRecoveryMetadataPrefix + "invalid-recovery": `{"recovery_id":"missing-bucket-facts","previous_stream_id":"previous","stream_id":"invalid-recovery","restored_through":9007199254740991}`}
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	if _, _, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx); err == nil {
		t.Fatal("invalid bucket recovery metadata authorized landing")
	}
	if got := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; got != before {
		t.Fatalf("a failed metadata read guessed a sync or a landing write: %d -> %d", before, got)
	}
}

// followRefusedOverTheLostHead fails t unless a follow of c, whose head the bucket holds as lost, is
// refused unknown and writes nothing but the read fence over the lost head that its unknown answer
// waits for: no confirmation, no witness record and no sync.
func followRefusedOverTheLostHead(t *testing.T, r *rig, c *contextClient, lost catchuptest.StoredHead) {
	t.Helper()
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	fences := publishesOn(t, r, fenceSubject(t, c.sid))
	result, refusal := c.followAs(newChangeID(), alphaTopic)
	contextRefusedAs(t, "the follow over the lost head", native.ContextRefusalUnknown, result, refusal)
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != lost.Revision || h.Value == nil || h.Value.Lost == "" || h.Value.Registration.ContextRetirementPair != nil || h.Value.Registration.Witness != nil {
		t.Errorf("the follow over the lost head at %d left the head %+v, want it lost, unconfirmed and with no witness", lost.Revision, h)
	}
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before+1 {
		t.Errorf("the follow over the lost head moved the bucket's last sequence from %d to %d, want its one read fence", before, after)
	}
	onlyLandingSyncs(t, r, "the follow over the lost head", before, fenceSubject(t, c.sid))
	if got := fences(); got != 1 {
		t.Errorf("the follow over the lost head wrote %d read fences, want 1", got)
	}
}

// A step 2 neither confirms nor lands on an earlier epoch's record (case 24j): a restore of the
// bucket writes a loss mark on the head of a registration no reader has confirmed, the new epoch's
// source is paused, and the earlier epoch's newest records of the head and sync subjects name higher
// revisions than the restored bucket's next writes (restoredHeadHistory). A follow's step 2 writes
// no confirmation and no witness record on the lost head, nor anything but the read fence its
// unknown answer waits for, before and after the source resumes. In the second run
// ENVOY_NOTIFICATIONS is restored after the bucket and begins a
// later epoch: a value that the bucket restore's own epoch sourced still lands at its record, with
// no sync. In the third run the restore writes no loss mark and a test identity confirms the
// registration after it: a tail check meets a wildcard with no current-epoch record, puts its
// replica's sync and answers unavailable at once, and its retry answers unavailable while the
// source stays paused; a follow's step 2 waiting for that confirmation's landing syncs, its sync
// wait does not end on the earlier epoch's sync record, and it answers unavailable once landing_wait
// passes, having written nothing but its step 1's text and index key, their charge of the byte
// budget and the landing wait's sync; once the source resumes, the follow commits.
func TestAStep2NeitherConfirmsNorLandsOnAnEarlierEpochsRecord(t *testing.T) {
	t.Run("the restore's loss mark", func(t *testing.T) {
		r, c := restoredHeadHistory(t, true)
		r.start("a", 2, recoveryReplicaConfig())
		lost := r.writer.Head(c.sid, c.ctx)
		followRefusedOverTheLostHead(t, r, c, lost)
		resumeHeadSource(t, r, 2)
		followRefusedOverTheLostHead(t, r, c, lost)
	})
	t.Run("a later epoch of ENVOY_NOTIFICATIONS", func(t *testing.T) {
		r, c := restoredHeadHistory(t, true)
		tail := r.streamInfo(bus.Stream).State.LastSeq
		resumeHeadSource(t, r, 2)
		h := r.writer.Head(c.sid, c.ctx)
		value := *h.Value
		value.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
		collected := r.writer.WriteHead(c.sid, c.ctx, value, h.Revision)
		want := testwait.Until(t, "the bucket restore's epoch to source the collection record", func() (uint64, bool) {
			for _, record := range recordsAfter(r, c, tail) {
				if record.Revision == collected {
					return record.Seq, true
				}
			}
			return 0, false
		})
		r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
			RecoveryID: "test-written-later-epoch", PreviousStreamID: r.writer.NotificationsIdentity(),
			StreamID: "notifications-after-the-bucket", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq,
		})
		catchuptest.AttachHeadSource(t, r.cluster, 3, collected+1)
		a := r.start("a", 2, recoveryReplicaConfig())
		before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
		if err != nil || stale || seq != want {
			t.Fatalf("the value the bucket restore's epoch sourced, read once a later epoch began, landed at %d (stale %v, %v), want its record at %d", seq, stale, err, want)
		}
		if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
			t.Fatalf("the value's landing needed a sync: the bucket moved from %d to %d", before, after)
		}
		followRefusedOverTheLostHead(t, r, c, r.writer.Head(c.sid, c.ctx))
	})
	t.Run("the earlier epoch's sync record", func(t *testing.T) {
		r, c := restoredHeadHistory(t, false)
		h := r.writer.Head(c.sid, c.ctx)
		var cut uint64
		for _, record := range r.writer.Records(c.sid, c.ctx) {
			if record.Revision == h.Revision && cut == 0 {
				cut = record.Seq
			}
		}
		confirmation := *h.Value
		stream := r.writer.RegistrationStream()
		confirmation.Registration.Identity.Revision, confirmation.Change.Identity.Revision = new(h.Revision), new(h.Revision)
		confirmation.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: cut, Stream: stream}
		confirmation.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: confirmation.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: cut, Stream: stream}}
		confirmed := r.writer.WriteHead(c.sid, c.ctx, confirmation, h.Revision)
		r.start("a", 2, unlandedReplicaConfig())
		before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		sent := time.Now()
		tailUnavailable(t, "the tail check over the earlier epoch's records", c.tailCheck())
		if waited := time.Since(sent); waited >= unlandedLandingWait {
			t.Errorf("the tail check over the earlier epoch's records answered unavailable after %s, want at once, before landing_wait %s", waited, unlandedLandingWait)
		}
		if now := r.writer.Head(c.sid, c.ctx); now.Revision != confirmed {
			t.Errorf("the tail check moved the head from the confirmation at %d to %+v", confirmed, now)
		}
		if sync, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, native.ContextSyncKeySubject); err != nil || sync.Sequence <= before {
			t.Errorf("the tail check put no sync after the bucket's %d: %+v, %v", before, sync, err)
		}
		onlyLandingSyncs(t, r, "the tail check over the earlier epoch's records", before)
		tailUnavailable(t, "the tail check's retry while the source stays paused", c.tailCheck())
		before = r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		change := newChangeID()
		result, refusal := c.followAs(change, alphaTopic)
		if refused := contextRefusedAs(t, "the follow whose landing wait syncs", native.ContextRefusalUnavailable, result, refusal); refused.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
			t.Errorf("the follow whose landing wait syncs answered %+v, want its one-second retry", refused)
		}
		if now := r.writer.Head(c.sid, c.ctx); now.Revision != confirmed {
			t.Errorf("the follow whose landing wait passed landing_wait moved the head from the confirmation at %d to %+v", confirmed, now)
		}
		follower, _ := indexKeysOf(t, c, alphaTopic, false)
		onlyLandingSyncs(t, r, "the follow whose landing wait syncs", before, "$KV."+native.ContextRecordsBucket+"."+collectionTopic(t, c.ctx, alphaTopic), "$KV."+native.ContextRecordsBucket+"."+follower, "$KV."+native.ContextRecordsBucket+"."+budgetKey(t, c))
		if earlier, last := sourcedSync(t, r), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; earlier <= last {
			t.Fatalf("the newest sync record names %d, not above the bucket's last write %d: no earlier epoch's sync record could have ended the wait", earlier, last)
		}
		resumeHeadSource(t, r, 2)
		result, refusal = c.followAs(change, alphaTopic)
		stored(t, "the follow once the source resumed", result, refusal)
	})
}
