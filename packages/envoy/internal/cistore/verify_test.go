package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	verifyHead      = contracts.CIHead{Owner: recordRunsOwner, Repo: recordRunsRepo, Number: recordRunsNumber, SHA: recordRunsSHA}
	verifyRecordKey = Key(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
)

func verifyFake() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC))
}

func openVerifyingStore(t *testing.T, conn *natsgo.Conn, fake *clocktest.Fake) *Store {
	t.Helper()
	return openVerifyingStoreWithTTL(t, conn, fake, time.Hour)
}

func openVerifyingStoreWithTTL(t *testing.T, conn *natsgo.Conn, fake *clocktest.Fake, ttl time.Duration) *Store {
	t.Helper()
	return openStore(t, conn, WithTTL(ttl), WithVerify(true), WithClock(stampsOn(t, fake)))
}

func newVerifyWatch(t *testing.T) *VerifyWatch {
	t.Helper()
	requests := NewVerifyWatch(logging.New("writer"))
	ended := testwait.Context(t)
	t.Cleanup(func() { requests.End(ended) })
	return requests
}

func writeVerifyRequest(t *testing.T, s *Store, sha string) State {
	t.Helper()
	st := State{Owner: "verify", Repo: "requests", Number: "1", SHA: sha}
	if _, err := s.requestVerify(t.Context(), st.head(), 1, id.New()); err != nil {
		t.Fatalf("write a verify request: %v", err)
	}
	return st
}

func dispatchWriter(t *testing.T, conn *natsgo.Conn, opts ...WriterOption) *Writer {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	writer, err := OpenWriter(conn, js, logging.New("writer"), newVerifyWatch(t), append([]WriterOption{WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clock.Real()))}, opts...)...)
	if err != nil {
		t.Fatalf("open a writer: %v", err)
	}
	return writer
}

func readyHead(t *testing.T, s *Store, caches ...*Store) {
	t.Helper()
	if _, err := s.Record(context.Background(), recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")); err != nil {
		t.Fatalf("record: %v", err)
	}
	for _, cache := range append([]*Store{s}, caches...) {
		waitCacheChecks(t, cache, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 1)
	}
}

func waiting(z *summarizer) (verifyWait, bool) {
	return z.waitOf(verifyRecordKey)
}

func TestTurningVerifyOffDoesNotPublishARetiredHead(t *testing.T) {
	t.Parallel()
	h := retiringHead(t, time.Hour, 0)
	_, at := h.retire(t)
	h.deleteRequest(t)

	s := openStore(t, h.conn, WithTTL(time.Hour), WithVerify(false), WithClock(stampsOn(t, h.fake)))
	waitHeadCached(t, func(st State) bool { return st.Claim == nil && st.VerifyStopped != "" }, s)
	z, pub := testSummarizer(s, 0), &recPub{}
	const currentSHA = "1234567890abcdef1234567890abcdef12345678"
	first := recordRunsCheck("ci-ok", 2, "completed", "success", at.Format(time.RFC3339))
	first.SHA = currentSHA
	if _, err := s.Record(t.Context(), first); err != nil {
		t.Fatalf("record the pull request's current head: %v", err)
	}
	waitCacheChecks(t, s, recordRunsOwner, recordRunsRepo, recordRunsNumber, currentSHA, 1)
	z.pass(t.Context(), pub, h.logger, h.fake.Now().UnixMilli())
	if pub.count() != 1 {
		t.Fatalf("turning verify off published %d settlements before the retirement could retry; want one", pub.count())
	}

	h.fake.Set(at.Add(30 * time.Minute))
	later := recordRunsCheck("lint", 3, "completed", "success", h.fake.Now().Format(time.RFC3339))
	later.SHA = currentSHA
	if _, err := s.Record(t.Context(), later); err != nil {
		t.Fatalf("record another check run on the current head: %v", err)
	}
	waitCacheChecks(t, s, recordRunsOwner, recordRunsRepo, recordRunsNumber, currentSHA, 2)
	z.pass(t.Context(), pub, h.logger, h.fake.Now().UnixMilli())

	var currentSettlements int
	for _, envelope := range pub.all() {
		var sum Summary
		if err := json.Unmarshal([]byte(envelope.Payload), &sum); err != nil {
			t.Fatalf("decode the settlement: %v", err)
		}
		if sum.SHA != currentSHA {
			t.Errorf("verify off published a settlement for retired SHA %s after 30 minutes", sum.SHA)
		} else {
			currentSettlements++
		}
	}
	if currentSettlements != 2 {
		t.Fatalf("verify off published %d current-head settlements; want one before and one after the new check run", currentSettlements)
	}
}
func asked(t *testing.T, z *summarizer) uint64 {
	t.Helper()
	wait, ok := waiting(z)
	if !ok || wait.requested == 0 {
		t.Fatalf("the summary loop holds no written verify request of the head: %+v (held %v)", wait, ok)
	}
	return wait.requested
}

func storedRequest(t *testing.T, s *Store) uint64 {
	t.Helper()
	revision, held := heldRequest(t, s)
	if !held {
		t.Fatal("the bucket holds no verify request of the head")
	}
	return revision
}

func answer(t *testing.T, writer *Writer, revision uint64, caches ...*Store) {
	t.Helper()
	if _, err := writer.MarkVerified(context.Background(), verifyHead, revision, streamOf(t, writer)); err != nil {
		t.Fatalf("mark verified at %d: %v", revision, err)
	}
	waitHeadCached(t, func(st State) bool { return st.VerifiedRev >= revision }, caches...)
}

func streamOf(t *testing.T, writer *Writer) int64 {
	t.Helper()
	stream, err := streamIdentity(testnats.Context(t), writer.store.kv())
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	return stream
}

func waitHeadCached(t *testing.T, done func(State) bool, caches ...*Store) {
	t.Helper()
	for _, cache := range caches {
		testwait.Until(t, "the store's cache to hold the record of the head wanted", func() (State, bool) {
			st, ok := cache.cachedState(verifyRecordKey)
			return st, ok && done(st)
		})
	}
}

func TestAVerifyReadThatBeganBeforeTheRequestAuthorizesNothing(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	readyHead(t, s)
	z, pub := testSummarizer(s, 0), &recPub{}
	now := fake.Now().UnixMilli()

	z.pass(t.Context(), pub, logging.New("test"), now)
	requested := asked(t, z)
	if pub.count() != 0 {
		t.Fatalf("published %d settlements before any answer", pub.count())
	}

	answer(t, writer, requested-1, s)
	z.pass(t.Context(), pub, logging.New("test"), now)
	if pub.count() != 0 {
		t.Fatalf("an answer read at revision %d, before the request at %d, published %d settlements", requested-1, requested, pub.count())
	}

	answer(t, writer, requested, s)
	z.pass(t.Context(), pub, logging.New("test"), now)
	if pub.count() != 1 {
		t.Fatalf("an answer at the request's revision published %d settlements, want 1", pub.count())
	}
}

func TestARetriedAnswerKeepsTheRevisionItReadFirst(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	writerClock, steps, start := onBackoffFake(writer.store)
	readyHead(t, s)
	z, pub := testSummarizer(s, 0), &recPub{}
	z.pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
	read := asked(t, z)

	var once sync.Once
	attempts := 0
	var dropped bool
	var rewritten error
	writer.store.casHook = func(string) {
		attempts++
		once.Do(func() {
			fake.Advance(verifyTimeout)
			z.pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
			wait, held := waiting(z)
			if !held {
				dropped = true
				return
			}
			_, rewritten = s.requestVerify(t.Context(), verifyHead, wait.generation, wait.claimID)
		})
	}
	stream := streamOf(t, writer)
	var marked error
	drive(t, writerClock, steps, start, func() {
		_, marked = writer.MarkVerified(context.Background(), verifyHead, read, stream)
	})
	if dropped {
		t.Fatal("the claim refresh dropped the verify wait")
	}
	if rewritten != nil {
		t.Fatalf("rewrite the request under the same claim: %v", rewritten)
	}
	if marked != nil {
		t.Fatalf("mark verified: %v", marked)
	}
	writer.store.casHook = nil
	if attempts < 2 {
		t.Fatalf("the answer was written in %d attempts; the test needs its first to lose", attempts)
	}
	if again, stored := asked(t, z), storedRequest(t, s); again != read || stored <= read {
		t.Fatalf("after the interleaved rewrite the listener waits at %d and the bucket's request is at %d, want the original wait at %d and a newer stored request", again, stored, read)
	}
	st, _ := recordRunsStored(t, s)
	if st.VerifiedRev != read {
		t.Fatalf("the retried answer wrote VerifiedRev %d, want the revision read, %d", st.VerifiedRev, read)
	}

	later := fake.Now().UnixMilli()
	waitHeadCached(t, func(st State) bool { return st.VerifiedRev == read && st.Claim != nil }, s)
	z.pass(t.Context(), pub, logging.New("test"), later)
	if pub.count() != 1 {
		t.Fatalf("the retried answer, at the claim's request %d, published %d settlements after the request's timeout, want 1", read, pub.count())
	}
}

func TestALateAnswerToTheClaimsFirstRequestSettlesAHeadWhoseNewestRunIsTheMergeWindow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		mergeWindow string
		inProgress  bool
		want        int
		failed      []string
	}{
		{"merge-window succeeded", "success", false, 1, nil},
		{"merge-window failed", "failure", false, 1, []string{"merge-window"}},
		{"a run still in progress", "success", true, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
			writer := dispatchWriter(t, conn)
			mergeWindow := recordRunsCheck("merge-window", 2, "completed", tc.mergeWindow, "2026-11-22T00:06:00Z")
			mergeWindow.AppID = "5341305"
			for _, run := range []contracts.CIObservation{
				recordRunsCheck("changes", 1, "completed", "success", "2026-11-22T00:05:00Z"),
				mergeWindow,
			} {
				if _, err := s.Record(context.Background(), run); err != nil {
					t.Fatalf("record %s: %v", run.CheckName, err)
				}
			}
			waitCacheChecks(t, s, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 2)
			z, pub := testSummarizer(s, 0), &recPub{}

			z.pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
			first := asked(t, z)
			if pub.count() != 0 {
				t.Fatalf("published %d settlements before any answer", pub.count())
			}

			for timeouts := 1; timeouts <= 3; timeouts++ {
				fake.Advance(verifyTimeout)
				z.pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
				if again, stored := asked(t, z), storedRequest(t, s); again != first || stored != first {
					t.Errorf("%v after the claim's request, the loop's request is at %d and the bucket's at %d, want the one request at %d",
						time.Duration(timeouts)*verifyTimeout, again, stored, first)
				}
				if pub.count() != 0 {
					t.Fatalf("published %d settlements at verifyTimeout %d, before any answer", pub.count(), timeouts)
				}
			}

			if tc.inProgress {
				if _, err := s.Record(context.Background(), recordRunsCheck("lint", 3, "in_progress", "", "2026-11-22T00:07:00Z")); err != nil {
					t.Fatalf("record lint: %v", err)
				}
				waitCacheChecks(t, s, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 3)
			}
			answer(t, writer, first, s)
			z.pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
			if pub.count() != tc.want {
				t.Fatalf("%s: Dispatch's answer to the claim's one request, at %d, landing three verifyTimeouts after it, published %d settlements, want %d",
					tc.name, first, pub.count(), tc.want)
			}
			if tc.inProgress {
				_, revision := recordRunsStored(t, s)
				testwait.Until(t, "the store's cache to hold the record of the head as the bucket does", func() (cachedRecord, bool) {
					row, ok := s.cached(verifyRecordKey)
					return row, ok && row.Revision >= revision
				})
				z.pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
				if wait, held := waiting(z); held {
					if wait.requested != 0 {
						answer(t, writer, wait.requested, s)
					}
					z.pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
					t.Fatalf("%s: the loop claimed a head with a run in progress and holds a verify wait of claim generation %d at request %d; answered as Dispatch would, it published %d settlements, want no claim and no settlement",
						tc.name, wait.generation, wait.requested, pub.count())
				}
			}
			if tc.want == 0 {
				return
			}

			var sum Summary
			if err := json.Unmarshal([]byte(pub.last().Payload), &sum); err != nil {
				t.Fatalf("decode the settlement: %v", err)
			}
			wantRuns := []CheckRunRef{{Name: "changes", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: 2, Conclusion: tc.mergeWindow, AppID: 5341305}}
			if !slices.Equal(sum.CheckRuns, wantRuns) {
				t.Fatalf("the settlement names the check runs %+v, want %+v", sum.CheckRuns, wantRuns)
			}
			if sum.Failed.Count != len(tc.failed) || !slices.Equal(sum.Failed.Checks, tc.failed) {
				t.Fatalf("the settlement's failed group is %+v, want %v", sum.Failed, tc.failed)
			}
		})
	}
}

func TestDoneVerifyingLeavesANewerRequest(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openVerifyingStore(t, conn, verifyFake())
	writer := dispatchWriter(t, conn)
	readyHead(t, s)
	st, _ := recordRunsStored(t, s)
	claimID := id.New()
	answered, err := s.requestVerify(context.Background(), st.head(), st.Generation, claimID)
	if err != nil {
		t.Fatalf("write the request: %v", err)
	}
	answeredRequest := listedRequest(t, writer, answered)
	newer, err := s.requestVerify(context.Background(), st.head(), st.Generation, claimID)
	if err != nil {
		t.Fatalf("write the newer request: %v", err)
	}
	newerRequest := listedRequest(t, writer, newer)

	if err := writer.DoneVerifying(context.Background(), answeredRequest); err != nil {
		t.Fatalf("done verifying the answered request: %v", err)
	}
	requests, err := writer.VerifyRequests(context.Background())
	if err != nil {
		t.Fatalf("list the requests: %v", err)
	}
	if len(requests) != 1 || requests[0].Revision != newer || requests[0].Head != verifyHead {
		t.Fatalf("the requests after the answered one's delete are %+v, want the newer one at %d", requests, newer)
	}

	if err := writer.DoneVerifying(context.Background(), newerRequest); err != nil {
		t.Fatalf("done verifying the newer request: %v", err)
	}
	if requests, err = writer.VerifyRequests(context.Background()); err != nil || len(requests) != 0 {
		t.Fatalf("the requests after both were answered are %+v (%v), want none", requests, err)
	}
}

func TestAnAnswerForAReclaimedClaimPublishesNothing(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	a, b := openVerifyingStore(t, conn, fake), openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	readyHead(t, a, b)
	za, pubA := testSummarizer(a, 0), &recPub{}
	zb, pubB := testSummarizer(b, 0), &recPub{}
	now := fake.Now()
	za.pass(t.Context(), pubA, logging.New("a"), now.UnixMilli())
	old := asked(t, za)
	claimed, _ := recordRunsStored(t, a)

	if reclaimed, err := b.ReclaimSettlement(verifyRecordKey, claimed.Claim.Generation, now.Add(time.Hour).UnixMilli()); err != nil || !reclaimed {
		t.Fatalf("reclaim the claim = %v, %v; want reclaimed", reclaimed, err)
	}
	waitHeadCached(t, func(st State) bool { return st.Claim == nil }, b)
	zb.pass(t.Context(), pubB, logging.New("b"), now.UnixMilli())
	renewed := asked(t, zb)
	if renewed <= old {
		t.Fatalf("the record's next claim asked at %d, not past the old request at %d", renewed, old)
	}
	if st, _ := recordRunsStored(t, b); st.Claim == nil || st.Claim.Generation == claimed.Claim.Generation || st.Claim.Hash != claimed.Claim.Hash {
		t.Fatalf("the record holds claim %+v, want B's claim of snapshot %s past generation %d", st.Claim, claimed.Claim.Hash, claimed.Claim.Generation)
	}

	answer(t, writer, old, a, b)
	za.pass(t.Context(), pubA, logging.New("a"), now.UnixMilli())
	zb.pass(t.Context(), pubB, logging.New("b"), now.UnixMilli())
	if pubA.count() != 0 || pubB.count() != 0 {
		t.Fatalf("the answer for the reclaimed claim's request %d published %d settlements from A and %d from B", old, pubA.count(), pubB.count())
	}

	fake.Advance(verifyTimeout)
	za.pass(t.Context(), pubA, logging.New("a"), fake.Now().UnixMilli())
	zb.pass(t.Context(), pubB, logging.New("b"), fake.Now().UnixMilli())
	if pubA.count() != 0 || pubB.count() != 0 {
		t.Fatalf("the answer for the reclaimed claim's request %d published %d settlements from A and %d from B at the timeout of B's request %d", old, pubA.count(), pubB.count(), renewed)
	}
	if again, stored := asked(t, zb), storedRequest(t, b); again != renewed || stored != renewed {
		t.Fatalf("at its timeout B's request is at %d and the bucket's at %d, want the claim's one request at %d", again, stored, renewed)
	}

	answer(t, writer, renewed, a, b)
	za.pass(t.Context(), pubA, logging.New("a"), fake.Now().UnixMilli())
	zb.pass(t.Context(), pubB, logging.New("b"), fake.Now().UnixMilli())
	if pubA.count() != 0 || pubB.count() != 1 {
		t.Fatalf("an answer to the new claim's request, at %d, published %d settlements from A and %d from B after its timeout, want B's alone, once", renewed, pubA.count(), pubB.count())
	}
}

// If this test fails because it is brittle, delete it.
func TestAGivenUpEpisodeIsNotAnnouncedAndANewObservationAsksAgainAtOnce(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	readyHead(t, s)
	z, pub := testSummarizer(s, 0), &recPub{}
	logs := &logtest.Buffer{}
	logger := logging.NewWithWriter("test", logs)

	start := fake.Now()
	z.pass(t.Context(), pub, logger, start.UnixMilli())
	requested := asked(t, z)
	for i := 1; i <= 3; i++ {
		if i == 3 {
			if err := writer.DoneVerifying(context.Background(), listedRequest(t, writer, requested)); err != nil {
				t.Fatalf("delete the request unanswered: %v", err)
			}
		}
		fake.Set(start.Add(time.Duration(i) * verifyTimeout))
		z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
		if pub.count() != 0 {
			t.Fatalf("published %d settlements at verifyTimeout %d with no answer", pub.count(), i)
		}
	}
	const unanswered = "checks verify request unanswered; the head is not announced until Dispatch answers"
	lines := logtest.JSONLines(t, logs.String())
	warns, errorsLogged := 0, 0
	for _, line := range lines {
		switch line["msg"] {
		case unanswered:
			warns++
			if line["level"] != "WARN" {
				t.Fatalf("the unanswered request logged at %v, want WARN: %+v", line["level"], line)
			}
		case verifyGaveUp:
			errorsLogged++
		}
	}
	giveUp, found := logtest.LineWhere(lines, func(line map[string]any) bool { return line["msg"] == verifyGaveUp })
	if warns != 2 || errorsLogged != 1 || !found || giveUp["level"] != "ERROR" || giveUp["reason"] != "Dispatch deleted the verify request unanswered" {
		t.Fatalf("the episode logged %d WARN lines and %d give-ups, want 2, one at each timeout before Dispatch deleted the request, and 1 ERROR naming that delete:\n%s", warns, errorsLogged, logs.String())
	}
	if _, ok := waiting(z); ok {
		t.Fatal("the summary loop still waits on an episode it gave up")
	}
	then := fake.Now().UnixMilli()
	if st, _ := recordRunsStored(t, s); st.Claim != nil || st.VerifyStopped != st.Hash() || st.VerifyStops != 1 || st.VerifyRetryAt <= then {
		t.Fatalf("the record after the give-up is %+v, want no claim and the episode marked stopped, once, with its backoff ahead", st)
	}

	answer(t, writer, requested, s)
	z.pass(t.Context(), pub, logger, then)
	if pub.count() != 0 {
		t.Fatalf("an answer to the given-up episode's request published %d settlements", pub.count())
	}
	if wait, ok := waiting(z); ok {
		t.Fatalf("the summary loop claimed the given-up episode again and waits on request %d", wait.requested)
	}
	if st, _ := recordRunsStored(t, s); st.Claim != nil {
		t.Fatalf("the given-up episode was claimed again: %+v", st.Claim)
	}

	if _, err := s.Record(context.Background(), recordRunsCheck("lint", 2, "completed", "success", "2026-11-22T00:06:00Z")); err != nil {
		t.Fatalf("record: %v", err)
	}
	waitCacheChecks(t, s, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 2)
	observed := fake.Now().UnixMilli()
	z.pass(t.Context(), pub, logger, observed)
	renewed := asked(t, z)
	if renewed <= requested {
		t.Fatalf("the new episode asked at %d, not past the given-up one's request at %d", renewed, requested)
	}
	answer(t, writer, renewed, s)
	z.pass(t.Context(), pub, logger, observed)
	if pub.count() != 1 {
		t.Fatalf("the new episode's answer published %d settlements, want 1", pub.count())
	}
}

// If this test fails because it is brittle, delete it.
func TestAFailedAuthorizationReadKeepsTheWaitDueWithinASecond(t *testing.T) {
	t.Parallel()
	fake := verifyFake()
	s, storeConn, z, pub, _ := answeredVerifyWait(t, fake)
	storeConn.Close()
	now := fake.Now().UnixMilli()
	z.pass(t.Context(), pub, logging.New("test"), now)
	if pub.count() != 0 {
		t.Fatalf("published %d settlements on a read that failed", pub.count())
	}
	wait, ok := waiting(z)
	if !ok {
		t.Fatal("the summary loop dropped its wait on a read that failed")
	}
	if want := now + authorizationRetry.Milliseconds(); wait.retryAt != want || wait.dueAt() != want {
		t.Fatalf("the wait is due at %d (retry %d), want %d, a second after the failed read", wait.dueAt(), wait.retryAt, want)
	}
	if st, cached := s.cached(verifyRecordKey); !cached || st.Claim == nil {
		t.Fatalf("the claim is gone after a read that failed: %+v", st)
	}
}

type settlementCopyPublisher func(contracts.Envelope, func(string, bool, bool)) error

func (publish settlementCopyPublisher) Publish(env contracts.Envelope) error {
	return publish(env, func(string, bool, bool) {})
}

func (publish settlementCopyPublisher) PublishEachWithin(_ context.Context, env contracts.Envelope, ack func(string, bool, bool)) error {
	return publish(env, ack)
}

func TestSettlementAckTimeoutDistinguishesCurrentAndFormerTopicRefusals(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name      string
		confirmed bool
		emitted   uint64
	}{
		{name: "current topic refused"},
		{name: "former topic refused", confirmed: true, emitted: 1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			fake := verifyFake()
			s, _, z, _, _ := answeredVerifyWait(t, fake)
			logger := logging.New("test")
			sends := 0
			pub := settlementCopyPublisher(func(env contracts.Envelope, ack func(string, bool, bool)) error {
				sends++
				if sends == 1 {
					return bus.ErrUnacknowledged
				}
				if scenario.confirmed {
					ack(env.Topic, true, false)
				}
				return bus.ErrRefused
			})
			z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
			fake.Advance(authorizationRetry)
			z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
			st, _ := recordRunsStored(t, s)
			if sends != 2 || st.SettledEmitted != scenario.confirmed || st.Overflowed == scenario.confirmed || st.EmittedCount != scenario.emitted {
				t.Fatalf("after %d sends the head is settled=%t overflowed=%t with %d emissions, want two sends, settled=%t overflowed=%t and %d emissions",
					sends, st.SettledEmitted, st.Overflowed, st.EmittedCount, scenario.confirmed, !scenario.confirmed, scenario.emitted)
			}
		})
	}
}

func TestSettlementAckTimeoutRefusalCannotMarkANewerGenerationOverflowed(t *testing.T) {
	t.Parallel()
	fake := verifyFake()
	s, _, z, _, _ := answeredVerifyWait(t, fake)
	logger := logging.New("test")
	start, _ := recordRunsStored(t, s)
	sends := 0
	pub := settlementCopyPublisher(func(contracts.Envelope, func(string, bool, bool)) error {
		sends++
		if sends == 1 {
			return bus.ErrUnacknowledged
		}
		change := recordRunsCheck("ci-ok", 2, "completed", "failure", "2026-11-22T00:07:00Z")
		if _, err := s.Record(t.Context(), change); err != nil {
			t.Fatalf("record a new run during the retry: %v", err)
		}
		return bus.ErrRefused
	})
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	fake.Advance(authorizationRetry)
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	st, _ := recordRunsStored(t, s)
	if sends != 2 || st.Generation <= start.Generation || st.Overflowed {
		t.Fatalf("after %d sends the generation moved from %d to %d, overflowed=%t, want newer evidence without an overflow mark",
			sends, start.Generation, st.Generation, st.Overflowed)
	}
}

func TestSettlementAckTimeoutStopsRenewingAnOverflowedClaim(t *testing.T) {
	t.Parallel()
	fake := verifyFake()
	s, _, z, _, _ := answeredVerifyWait(t, fake)
	logger := logging.New("test")
	sends := 0
	pub := settlementCopyPublisher(func(contracts.Envelope, func(string, bool, bool)) error {
		sends++
		return bus.ErrUnacknowledged
	})
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	start, _ := recordRunsStored(t, s)
	if sends != 1 || start.Claim == nil || start.Overflowed {
		t.Fatalf("initial timeout left sends=%d claim=%+v overflowed=%t", sends, start.Claim, start.Overflowed)
	}
	if err := s.markOverflowed(verifyRecordKey, start.Claim); err != nil {
		t.Fatalf("overflow the verified head: %v", err)
	}
	waitHeadCached(t, func(st State) bool { return st.Overflowed }, s)
	fake.Advance(claimWindow(start.Claim, z.debounce) + time.Millisecond)
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	st, released := recordRunsStored(t, s)
	if st.Claim != nil || sends != 1 {
		t.Fatalf("overflowed record retained a retry claim %+v after %d sends, want no claim and one send", st.Claim, sends)
	}
	waitHeadCached(t, func(st State) bool { return st.Claim == nil }, s)
	fake.Advance(claimWindow(start.Claim, z.debounce))
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	if _, revision := recordRunsStored(t, s); revision != released {
		t.Fatalf("overflowed record was written again at revision %d after releasing its claim at %d", revision, released)
	}
}

func TestSettlementAckTimeoutStopsAfterTheObservationExpires(t *testing.T) {
	t.Parallel()
	fake := verifyFake()
	s, _, z, _, _ := answeredVerifyWait(t, fake)
	logger := logging.New("test")
	sends := 0
	pub := settlementCopyPublisher(func(contracts.Envelope, func(string, bool, bool)) error {
		sends++
		return bus.ErrUnacknowledged
	})
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	start, _ := recordRunsStored(t, s)
	if sends != 1 || start.Claim == nil {
		t.Fatalf("initial timeout left sends=%d claim=%+v", sends, start.Claim)
	}
	fake.Set(time.UnixMilli(start.LastEventAt).Add(s.ttl + time.Millisecond))
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	st, revision := recordRunsStored(t, s)
	if sends != 1 || st.Claim != nil || st.VerifyStopped != start.Claim.Hash {
		t.Fatalf("expired record was still eligible for retry after %d sends: claim %+v, stop %q", sends, st.Claim, st.VerifyStopped)
	}
	waitHeadCached(t, func(st State) bool { return st.Claim == nil }, s)
	fake.Advance(claimWindow(start.Claim, z.debounce))
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	if _, after := recordRunsStored(t, s); after != revision {
		t.Fatalf("expired record was written again at revision %d after stopping at %d", after, revision)
	}
}

func TestSettlementAckTimeoutAsksAgainAfterTheVerificationStreamChanges(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	readyHead(t, s)
	z := testSummarizer(s, 0)
	logs := &logtest.Buffer{}
	logger := logging.NewWithWriter("test", logs)
	sends := 0
	pub := settlementCopyPublisher(func(contracts.Envelope, func(string, bool, bool)) error {
		sends++
		return bus.ErrUnacknowledged
	})

	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	requested := asked(t, z)
	request := listedRequest(t, writer, requested)
	answer(t, writer, requested, s)
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	if sends != 1 {
		t.Fatalf("published %d times before the restore, want one timed-out send", sends)
	}
	if err := writer.DoneVerifying(t.Context(), request); err != nil {
		t.Fatalf("delete the answered request: %v", err)
	}
	// A restored bucket can carry the old stream's stamp in the saved record.
	oldStream := request.Stream - 1
	if _, err := s.update(t.Context(), recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, "", func(st *State) bool {
		st.VerifiedStream = oldStream
		return true
	}); err != nil {
		t.Fatalf("write the restore's old verification stamp: %v", err)
	}
	waitHeadCached(t, func(st State) bool { return st.VerifiedStream == oldStream }, s)

	fake.Advance(verifyTimeout)
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	st, _ := recordRunsStored(t, s)
	if st.Claim != nil || sends != 1 {
		t.Fatalf("after the stream changed, the listener retained claim=%t with %d sends, want no claim and one send", st.Claim != nil, sends)
	}
	giveUp, found := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool {
		return line["msg"] == verifyGaveUp
	})
	if !found || giveUp["level"] != "ERROR" {
		t.Fatalf("the refused retry did not log an error when it gave up:\n%s", logs.String())
	}

	waitHeadCached(t, func(st State) bool { return st.Claim == nil && st.VerifyStopped != "" }, s)
	fake.Advance(verifyBackoff)
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	if fresh, stored := asked(t, z), storedRequest(t, s); fresh <= requested || stored != fresh {
		t.Fatalf("after backoff the listener asked at %d and stored %d, want a new request after %d", fresh, stored, requested)
	}
}

func TestSettlementAckTimeoutDiscardsAnUnreadableOrMismatchedPublication(t *testing.T) {
	t.Parallel()
	for _, damaged := range []string{"unreadable publication", "different event ID"} {
		for _, holder := range []string{"original listener", "replacement listener"} {
			t.Run(damaged+"/"+holder, func(t *testing.T) {
				t.Parallel()
				fake := verifyFake()
				s, conn, z, _, _ := answeredVerifyWait(t, fake)
				logger := logging.New("test")
				sends := 0
				pub := settlementCopyPublisher(func(contracts.Envelope, func(string, bool, bool)) error {
					sends++
					return bus.ErrUnacknowledged
				})
				z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
				st, _ := recordRunsStored(t, s)
				if sends != 1 || st.Claim == nil {
					t.Fatalf("initial timeout left sends=%d claim=%+v", sends, st.Claim)
				}
				key := settlementPublicationPrefix + st.Claim.ID
				entry, err := s.kv().GetFromLeader(t.Context(), key)
				if err != nil {
					t.Fatalf("read the stored publication: %v", err)
				}
				value := []byte("{")
				if damaged == "different event ID" {
					var stored settlementPublication
					if err := json.Unmarshal(entry.Value(), &stored); err != nil {
						t.Fatalf("decode the stored publication: %v", err)
					}
					stored.Envelope.EventID = id.New()
					value, err = json.Marshal(stored)
					if err != nil {
						t.Fatalf("encode the mismatched publication: %v", err)
					}
				}
				if _, err := s.kv().UpdateWithin(t.Context(), key, value, entry.Revision()); err != nil {
					t.Fatalf("write the damaged publication: %v", err)
				}
				retried := 0
				retry := settlementCopyPublisher(func(contracts.Envelope, func(string, bool, bool)) error {
					retried++
					return nil
				})
				if holder == "replacement listener" {
					url := conn.ConnectedUrl()
					conn.Close()
					replacement := bustest.Connect(t, url)
					t.Cleanup(replacement.Close)
					s = openVerifyingStore(t, replacement, fake)
					waitHeadCached(t, func(cached State) bool {
						return cached.Claim != nil && cached.Claim.ID == st.Claim.ID
					}, s)
					z = testSummarizer(s, 0)
					fake.Advance(claimWindow(st.Claim, z.debounce) + time.Millisecond)
					z.pass(t.Context(), retry, logger, fake.Now().UnixMilli())
				}
				fake.Advance(authorizationRetry)
				z.pass(t.Context(), retry, logger, fake.Now().UnixMilli())
				result, _ := recordRunsStored(t, s)
				retained := result.Claim != nil && result.Claim.ID == st.Claim.ID
				if retained || result.Generation <= st.Generation || retried != 0 || result.SettledEmitted {
					t.Fatalf("damaged publication made %d retry sends, retained old claim=%t, generation %d (was %d), settled=%t; want no retry send or settlement and a new generation",
						retried, retained, result.Generation, st.Generation, result.SettledEmitted)
				}
			})
		}
	}
}

func TestSettlementAckTimeoutRejectsAPublicationForAnotherDestinationOrHead(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name          string
		change        func(*contracts.Envelope, *Summary)
		payloadSuffix string
	}{
		{name: "different topic", change: func(env *contracts.Envelope, _ *Summary) {
			env.Topic = contracts.GithubSubject(verifyHead.Owner, verifyHead.Repo, "pr.43.checks")
		}},
		{name: "different dedupe key", change: func(env *contracts.Envelope, _ *Summary) {
			env.DedupeKey += ".another"
		}},
		{name: "different commit", change: func(_ *contracts.Envelope, summary *Summary) {
			summary.SHA = strings.Repeat("a", 40)
		}},
		{name: "different pull request", change: func(_ *contracts.Envelope, summary *Summary) {
			summary.Number = "43"
		}},
		{name: "different repository", change: func(_ *contracts.Envelope, summary *Summary) {
			summary.Repo = "example-org/another-repo"
		}},
		{name: "different repository ID", change: func(_ *contracts.Envelope, summary *Summary) {
			summary.RepositoryID = "12345"
		}},
		{name: "different repository node ID", change: func(_ *contracts.Envelope, summary *Summary) {
			summary.RepositoryNodeID = "R_12345"
		}},
		{name: "ambiguous commit field", payloadSuffix: `,"SHA":"` + verifyHead.SHA + `"}`, change: func(_ *contracts.Envelope, summary *Summary) {
			summary.SHA = strings.Repeat("a", 40)
		}},
		{name: "original envelope"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			fake := verifyFake()
			s, _, z, _, _ := answeredVerifyWait(t, fake)
			logger := logging.New("test")
			sends := 0
			pub := settlementCopyPublisher(func(contracts.Envelope, func(string, bool, bool)) error {
				sends++
				if sends == 1 {
					return bus.ErrUnacknowledged
				}
				return nil
			})
			z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
			st, _ := recordRunsStored(t, s)
			if sends != 1 || st.Claim == nil {
				t.Fatalf("initial timeout left sends=%d claim=%+v", sends, st.Claim)
			}
			if scenario.change != nil {
				key := settlementPublicationPrefix + st.Claim.ID
				entry, err := s.kv().GetFromLeader(t.Context(), key)
				if err != nil {
					t.Fatalf("read the stored publication: %v", err)
				}
				var stored settlementPublication
				if err := json.Unmarshal(entry.Value(), &stored); err != nil {
					t.Fatalf("decode the stored publication: %v", err)
				}
				var summary Summary
				if err := json.Unmarshal([]byte(stored.Envelope.Payload), &summary); err != nil {
					t.Fatalf("decode the stored checks summary: %v", err)
				}
				scenario.change(&stored.Envelope, &summary)
				payload, err := json.Marshal(summary)
				if err != nil {
					t.Fatalf("encode the changed checks summary: %v", err)
				}
				if scenario.payloadSuffix != "" {
					payload = append(payload[:len(payload)-1], scenario.payloadSuffix...)
				}
				stored.Envelope.Payload = string(payload)
				value, err := json.Marshal(stored)
				if err != nil {
					t.Fatalf("encode the changed publication: %v", err)
				}
				if _, err := s.kv().UpdateWithin(t.Context(), key, value, entry.Revision()); err != nil {
					t.Fatalf("write the changed publication: %v", err)
				}
			}
			fake.Advance(authorizationRetry)
			z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
			result, _ := recordRunsStored(t, s)
			valid := scenario.change == nil
			wantSends := 1
			if valid {
				wantSends++
			}
			if sends != wantSends || result.SettledEmitted != valid {
				t.Fatalf("publication made %d sends and marked settled=%t, want %d sends and settled=%t", sends, result.SettledEmitted, wantSends, valid)
			}
		})
	}
}

func answeredVerifyWait(t *testing.T, fake *clocktest.Fake) (*Store, *natsgo.Conn, *summarizer, *recPub, *Store) {
	t.Helper()
	url := testnats.URL(t)
	writerConn := testnats.Connect(t, url)
	t.Cleanup(writerConn.Close)
	storeConn := bustest.Connect(t, url)
	t.Cleanup(storeConn.Close)
	s := openVerifyingStore(t, storeConn, fake)
	writer := dispatchWriter(t, writerConn)
	readyHead(t, s)
	z, pub := testSummarizer(s, 0), &recPub{}
	z.pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
	answer(t, writer, asked(t, z), s)
	return s, storeConn, z, pub, writer.store
}

func TestAStampReadInABucketSinceCreatedAgainAuthorizesNothing(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	ctx := context.Background()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	for i := range 40 {
		other := recordRunsCheck("lint", uint64(i+1), "queued", "", "2026-11-22T00:05:00Z")
		other.SHA = "1111111111111111111111111111111111111111"
		if _, err := s.Record(ctx, other); err != nil {
			t.Fatalf("record another head: %v", err)
		}
	}
	readyHead(t, s)
	z, pub := testSummarizer(s, 0), &recPub{}
	logger := logging.New("test")
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	requests, err := writer.VerifyRequests(ctx)
	if err != nil || len(requests) != 1 {
		t.Fatalf("the old bucket's requests are %+v (%v), want the head's one", requests, err)
	}
	stale := requests[0]

	if err := s.watcher.KV().Streams().DeleteKeyValue(testnats.Context(t), bus.CIStateBucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour})
	if err := s.Rewatch(ctx, conn); err != nil {
		t.Fatalf("rewatch: %v", err)
	}
	readyHead(t, s)
	waitHeadCached(t, func(st State) bool { return st.Claim == nil }, s)
	now := fake.Now()
	z.pass(t.Context(), pub, logger, now.UnixMilli())
	fresh := asked(t, z)
	if stale.Revision <= fresh {
		t.Fatalf("the old bucket's request is at %d, not past the new bucket's at %d: the test needs it past", stale.Revision, fresh)
	}
	current := streamOf(t, writer)
	if current == stale.Stream {
		t.Fatalf("the recreated bucket kept the old stream's identity %d", current)
	}

	if _, err := writer.MarkVerified(ctx, verifyHead, stale.Revision, stale.Stream); err == nil {
		t.Fatalf("an answer read at %d in the old bucket was written into the new one", stale.Revision)
	}
	if st, _ := recordRunsStored(t, s); st.VerifiedRev != 0 {
		t.Fatalf("the new bucket's record holds VerifiedRev %d after a refused answer", st.VerifiedRev)
	}

	for _, stamp := range []struct {
		name     string
		revision uint64
		stream   int64
	}{
		{name: "the old bucket's revision under the new bucket's identity", revision: stale.Revision, stream: current},
		{name: "the new request's revision under the old bucket's identity", revision: fresh, stream: stale.Stream},
	} {
		if _, err := s.update(ctx, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, "", func(st *State) bool {
			st.VerifiedRev, st.VerifiedStream = stamp.revision, stamp.stream
			return true
		}); err != nil {
			t.Fatalf("%s: land the stamp: %v", stamp.name, err)
		}
		waitHeadCached(t, func(st State) bool { return st.VerifiedRev == stamp.revision && st.VerifiedStream == stamp.stream }, s)
		stamped, _ := recordRunsStored(t, s)
		if _, held, err := s.ClaimStillHeld(verifyRecordKey, stamped.Generation, stamped.Hash(), stamped.Claim.ID, stamped.Claim.ClaimedAt, fresh, now.UnixMilli(), 0); err != nil || held {
			t.Fatalf("%s: the authorization point accepted request %d on stamp %d of stream %d: %v, %v", stamp.name, fresh, stamp.revision, stamp.stream, held, err)
		}
	}
	fake.Advance(verifyTimeout)
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	if pub.count() != 0 {
		t.Fatalf("a stamp of the old bucket published %d settlements for request %d", pub.count(), fresh)
	}
	if again, stored := asked(t, z), storedRequest(t, s); again != fresh || stored != fresh {
		t.Fatalf("at its timeout the listener's request is at %d and the bucket's at %d, want its one request at %d", again, stored, fresh)
	}

	answer(t, writer, fresh, s)
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	if pub.count() != 1 {
		t.Fatalf("an answer read in the new bucket published %d settlements, want 1", pub.count())
	}
}

func TestRecordRunsAppliesEveryRuleAgainAfterLosingItsCompareAndSwap(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	ctx := context.Background()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	writerClock, steps, start := onBackoffFake(writer.store)
	if _, err := s.Record(ctx, recordRunsCheck("ci-ok", 5, "completed", "failure", "2026-11-22T00:05:00Z")); err != nil {
		t.Fatalf("record: %v", err)
	}
	attempts := 0
	writer.store.casHook = func(string) {
		attempts++
		if attempts == 1 {
			if _, err := s.Record(ctx, recordRunsCheck("ci-ok", 9, "completed", "success", "2026-11-22T00:09:00Z")); err != nil {
				t.Errorf("the write that lands between the batch's read and its write: %v", err)
			}
		}
	}
	var err error
	drive(t, writerClock, steps, start, func() {
		_, err = writer.RecordRuns(ctx, []contracts.CIObservation{
			recordRunsCheck("ci-ok", 7, "queued", "", "2026-11-22T00:07:00Z"),
			recordRunsCheck("lint", 11, "completed", "success", "2026-11-22T00:07:30Z"),
		})
	})
	writer.store.casHook = nil
	if err != nil || attempts < 2 {
		t.Fatalf("RecordRuns = %v in %d attempts; want it written after losing its first compare-and-swap", err, attempts)
	}
	st, _ := recordRunsStored(t, s)
	if got := st.Checks["ci-ok"]; got.CheckRunID != 9 || got.Status != "completed" {
		t.Fatalf("ci-ok is %+v, want run 9 completed: the retried batch's older run replaced the newer one", got)
	}
	if got := st.Checks["lint"]; got.CheckRunID != 11 {
		t.Fatalf("lint is %+v, want run 11: the retried batch lost a run", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnExpiredClaimIsNotPublishedOnTheAnswerToItsOldRequest(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	readyHead(t, s)
	z, pub := testSummarizer(s, 0), &recPub{}
	logs := &logtest.Buffer{}
	logger := logging.NewWithWriter("test", logs)
	now := fake.Now()
	z.pass(t.Context(), pub, logger, now.UnixMilli())
	old := asked(t, z)
	answer(t, writer, old, s)
	claimed, _ := recordRunsStored(t, s)
	resumed := time.UnixMilli(claimed.Claim.ClaimedAt).Add(verifyClaimWindow + time.Minute)

	if _, held, err := s.ClaimStillHeld(verifyRecordKey, claimed.Generation, claimed.Hash(), claimed.Claim.ID, claimed.Claim.ClaimedAt, old, now.UnixMilli(), 0); err != nil || !held {
		t.Fatalf("the authorization point refused a live claim with its answer: %v, %v", held, err)
	}
	if _, held, err := s.ClaimStillHeld(verifyRecordKey, claimed.Generation, claimed.Hash(), claimed.Claim.ID, claimed.Claim.ClaimedAt, old, resumed.UnixMilli(), 0); err != nil || held {
		t.Fatalf("the authorization point accepted a claim past its window: %v, %v", held, err)
	}

	fake.Set(resumed)
	wait, _ := waiting(z)
	if z.authorize(t.Context(), pub, logger, verifyRecordKey, recordRunsSHA, wait, resumed.UnixMilli()) || pub.count() != 0 {
		t.Fatalf("the expired claim's own authorization published %d settlements on its request %d", pub.count(), old)
	}

	z.pass(t.Context(), pub, logger, resumed.UnixMilli())
	if pub.count() != 1 {
		t.Fatalf("the claim taken again published %d settlements on the answer to its one request %d, want 1", pub.count(), old)
	}
	var sum Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &sum); err != nil {
		t.Fatalf("decode the settlement: %v", err)
	}
	published, found := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool {
		return line["msg"] == "checks settlement published"
	})
	if sum.Generation != claimed.Generation || !found || published["verify_request"] != float64(old) {
		t.Fatalf("the settlement is of generation %d and its line %+v (found %v); want the claim's generation %d and its one request %d:\n%s",
			sum.Generation, published, found, claimed.Generation, old, logs.String())
	}
}

const (
	verifyGaveUp            = "checks verify gave up; the head is not announced until Dispatch answers a later episode"
	verifyDeletedUnanswered = `"reason":"Dispatch deleted the verify request unanswered"`
	verifyStillUnanswered   = "checks verify still unanswered; the listener keeps the head's claim until Dispatch answers"
)

type verifyRun struct {
	t             *testing.T
	z             *summarizer
	pub           *recPub
	logs          *logtest.Buffer
	logger        *logging.Logger
	fake          *clocktest.Fake
	start         time.Time
	seen          map[uint64]bool
	claims, stops []time.Duration
	dispatch      *Writer
	giveUps       int
}

func newVerifyRun(t *testing.T, s *Store, fake *clocktest.Fake) *verifyRun {
	run := &verifyRun{t: t, z: testSummarizer(s, 0), pub: &recPub{}, logs: &logtest.Buffer{}, fake: fake, start: fake.Now(), seen: map[uint64]bool{}}
	run.logger = logging.NewWithWriter("test", run.logs)
	return run
}

func (run *verifyRun) until(offset time.Duration) {
	run.t.Helper()
	for ; run.fake.Now().Sub(run.start) <= offset; run.fake.Advance(30 * time.Second) {
		at := run.fake.Now()
		stops := strings.Count(run.logs.String(), verifyGaveUp)
		run.z.pass(run.t.Context(), run.pub, run.logger, at.UnixMilli())
		if run.pub.count() != 0 {
			run.t.Fatalf("published %d settlements at %v with no answer", run.pub.count(), at.Sub(run.start))
		}
		if wait, ok := waiting(run.z); ok && !run.seen[wait.generation] {
			run.seen[wait.generation] = true
			run.claims = append(run.claims, at.Sub(run.start))
			if run.dispatch != nil && len(run.claims) <= run.giveUps {
				if err := run.dispatch.DoneVerifying(context.Background(), listedRequest(run.t, run.dispatch, asked(run.t, run.z))); err != nil {
					run.t.Fatalf("delete the request of the episode that began at %v unanswered: %v", at.Sub(run.start), err)
				}
			}
		}
		if strings.Count(run.logs.String(), verifyGaveUp) > stops {
			run.stops = append(run.stops, at.Sub(run.start))
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAHeadWhoseReadDispatchGivesUpIsAskedAgainAfterADoublingBackoffAndPublished(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStoreWithTTL(t, conn, fake, 24*time.Hour)
	writer := dispatchWriter(t, conn)
	readyHead(t, s)
	run := newVerifyRun(t, s, fake)
	run.dispatch, run.giveUps = writer, 5

	run.until(106 * time.Minute)

	const minute = time.Minute
	wantClaims := []time.Duration{0, 7 * minute, 19 * minute, 41 * minute, 73 * minute, 105 * minute}
	wantStops := []time.Duration{2 * minute, 9 * minute, 21 * minute, 43 * minute, 75 * minute}
	if !slices.Equal(run.claims, wantClaims) || !slices.Equal(run.stops, wantStops) {
		t.Fatalf("with Dispatch giving five reads up, episodes began at %v and were given up at %v; want %v and %v", run.claims, run.stops, wantClaims, wantStops)
	}
	if gaveUp := strings.Count(run.logs.String(), verifyDeletedUnanswered); gaveUp != len(wantStops) {
		t.Fatalf("%d give-ups named Dispatch's delete of the request, want %d:\n%s", gaveUp, len(wantStops), run.logs.String())
	}
	answer(t, writer, asked(t, run.z), s)
	run.z.pass(t.Context(), run.pub, run.logger, fake.Now().UnixMilli())
	if run.pub.count() != 1 {
		t.Fatalf("the answer to the episode that began at %v published %d settlements, want 1", run.claims[len(run.claims)-1], run.pub.count())
	}
}

// If this test fails because it is brittle, delete it.
func TestAHeadGivenUpOnceItsRecordIsATTLOldWaitsForANewObservation(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	readyHead(t, s)
	fake.Advance(time.Hour)
	run := newVerifyRun(t, s, fake)

	run.until(130 * time.Minute)

	if !slices.Equal(run.claims, []time.Duration{0}) || !slices.Equal(run.stops, []time.Duration{verifyTimeout}) {
		t.Fatalf("an hour after the head's last observation, episodes began at %v and were given up at %v; want one, given up for good at %v", run.claims, run.stops, verifyTimeout)
	}
	if !strings.Contains(run.logs.String(), `"reason":"the head's last observation is the bucket's TTL old"`) {
		t.Fatalf("the give-up does not name the bucket's TTL:\n%s", run.logs.String())
	}
	if st, _ := recordRunsStored(t, s); st.Claim != nil || st.VerifyStopped != st.Hash() || st.VerifyRetryAt != 0 {
		t.Fatalf("the record after a give-up an hour after its last observation is %+v, want no claim and the episode stopped for good", st)
	}
	if _, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), verifyKeyPrefix+"."+verifyRecordKey); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("the verify request after the TTL give-up: %v, want key not found", err)
	}

	if _, err := s.Record(context.Background(), recordRunsCheck("lint", 2, "completed", "success", "2026-11-22T00:06:00Z")); err != nil {
		t.Fatalf("record: %v", err)
	}
	waitCacheChecks(t, s, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 2)
	run.z.pass(t.Context(), run.pub, run.logger, fake.Now().UnixMilli())
	answer(t, writer, asked(t, run.z), s)
	run.z.pass(t.Context(), run.pub, run.logger, fake.Now().UnixMilli())
	if run.pub.count() != 1 {
		t.Fatalf("the new observation's episode published %d settlements on its answer, want 1", run.pub.count())
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAnswerAfterThirtyMinutesSettlesTheHeadOnTheClaimItWaitedWith(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	const statusAt = "2026-11-22T00:05:30Z"
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, s *Store, statuses *Writer)
		back   bool
		want   int
	}{
		{name: "no observation in between", want: 1},
		{name: "an observation adds a check run", change: func(t *testing.T, s *Store, _ *Writer) {
			if _, err := s.Record(context.Background(), recordRunsCheck("lint", 2, "completed", "success", "2026-11-22T00:06:00Z")); err != nil {
				t.Fatalf("record lint: %v", err)
			}
		}},
		{name: "a status goes failure and back to success", back: true, change: func(t *testing.T, _ *Store, statuses *Writer) {
			for _, state := range []string{"failure", "success"} {
				if changed, err := recordStatus(t, statuses.store, h.status("ci/build", state, statusAt)); err != nil || !changed {
					t.Fatalf("record the status %s: changed %v, %v", state, changed, err)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
			writer := dispatchWriter(t, conn)
			statuses := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, clocktest.New(fake.Now()))))
			readyHead(t, s)
			if changed, err := recordStatus(t, statuses.store, h.status("ci/build", "success", statusAt)); err != nil || !changed {
				t.Fatalf("record the status: changed %v, %v", changed, err)
			}
			waitHeadCached(t, func(st State) bool { return len(st.Statuses) == 1 }, s)
			z, pub := testSummarizer(s, 0), &recPub{}
			logs := &logtest.Buffer{}
			logger := logging.NewWithWriter("test", logs)

			start := fake.Now()
			z.pass(t.Context(), pub, logger, start.UnixMilli())
			requested := asked(t, z)
			claimed, _ := recordRunsStored(t, s)
			if claimed.Claim == nil {
				t.Fatalf("the first pass claimed nothing: %+v", claimed)
			}
			var errorsAt []time.Duration
			for fake.Now().Sub(start) < 30*time.Minute {
				fake.Advance(30 * time.Second)
				at := fake.Now().Sub(start)
				logged := len(logtest.JSONLines(t, logs.String()))
				z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
				if pub.count() != 0 {
					t.Fatalf("published %d settlements at %v with no answer", pub.count(), at)
				}
				if wait, held := waiting(z); !held || wait.generation != claimed.Claim.Generation || wait.requested != requested {
					t.Fatalf("at %v the loop holds wait %+v (held %v), want the claim of generation %d it waited with, at its request %d", at, wait, held, claimed.Claim.Generation, requested)
				}
				lines := logtest.JSONLines(t, logs.String())
				if line, found := logtest.LineWhere(lines[logged:], func(line map[string]any) bool { return line["msg"] == verifyStillUnanswered }); found {
					if line["level"] != "ERROR" {
						t.Fatalf("at %v the still-unanswered request logged at %v, want ERROR: %+v", at, line["level"], line)
					}
					errorsAt = append(errorsAt, at)
				}
			}
			if want := []time.Duration{10 * time.Minute, 20 * time.Minute, 30 * time.Minute}; !slices.Equal(errorsAt, want) {
				t.Fatalf("the wait logged its ERROR at %v, want %v:\n%s", errorsAt, want, logs.String())
			}
			if st, _ := recordRunsStored(t, s); st.Claim == nil || st.Claim.Generation != claimed.Claim.Generation || st.Claim.ClaimedAt != fake.Now().UnixMilli() {
				t.Fatalf("after 30 minutes the record holds claim %+v, want the claim of generation %d refreshed at the last timeout", st.Claim, claimed.Claim.Generation)
			}

			if tc.change != nil {
				tc.change(t, s, statuses)
				changed, revision := recordRunsStored(t, s)
				if tc.back && (changed.Hash() != claimed.Hash() || changed.LastEventAt != claimed.LastEventAt || changed.Generation == claimed.Generation) {
					t.Fatalf("after the status came back the record has snapshot %s, last event %d and generation %d; the test needs the claim's snapshot %s and last event %d, and another generation than %d",
						changed.Hash(), changed.LastEventAt, changed.Generation, claimed.Hash(), claimed.LastEventAt, claimed.Generation)
				}
				testwait.Until(t, "the store's cache to hold the changed record", func() (cachedRecord, bool) {
					row, ok := s.cached(verifyRecordKey)
					return row, ok && row.Revision >= revision
				})
			}
			answer(t, writer, requested, s)
			z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
			z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
			if pub.count() != tc.want {
				t.Fatalf("%s: Dispatch's answer to the claim's request %d, 30 minutes after it, published %d settlements, want %d", tc.name, requested, pub.count(), tc.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestARequestDispatchGaveUpGivesTheEpisodeUp(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	readyHead(t, s)
	z, pub := testSummarizer(s, 0), &recPub{}
	logs := &logtest.Buffer{}
	logger := logging.NewWithWriter("test", logs)
	start := fake.Now()
	z.pass(t.Context(), pub, logger, start.UnixMilli())
	requested := asked(t, z)
	claimed, _ := recordRunsStored(t, s)
	if err := writer.DoneVerifying(context.Background(), listedRequest(t, writer, requested)); err != nil {
		t.Fatalf("delete the request unanswered: %v", err)
	}

	fake.Set(start.Add(verifyTimeout))
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	var gaveUp []map[string]any
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] == verifyGaveUp {
			gaveUp = append(gaveUp, line)
		}
	}
	if len(gaveUp) != 1 || gaveUp[0]["level"] != "ERROR" || gaveUp[0]["owner"] != verifyHead.Owner || gaveUp[0]["repo"] != verifyHead.Repo ||
		gaveUp[0]["number"] != verifyHead.Number || gaveUp[0]["sha"] != verifyHead.SHA || gaveUp[0]["reason"] != "Dispatch deleted the verify request unanswered" {
		t.Fatalf("the loop logged the give-ups %v at the timeout of a request Dispatch deleted unanswered, want one ERROR naming %s/%s#%s at %s and that delete:\n%s",
			gaveUp, verifyHead.Owner, verifyHead.Repo, verifyHead.Number, verifyHead.SHA, logs.String())
	}
	if wait, held := waiting(z); held {
		t.Fatalf("the loop still waits on the given-up episode at request %d", wait.requested)
	}
	then := fake.Now()
	if st, _ := recordRunsStored(t, s); st.Claim != nil || st.VerifyStopped != st.Hash() || st.VerifyStops != 1 || st.VerifyRetryAt != then.Add(verifyBackoff).UnixMilli() {
		t.Fatalf("the record after the give-up is %+v, want no claim and the episode marked stopped, once, until %d", st, then.Add(verifyBackoff).UnixMilli())
	}

	fake.Set(then.Add(verifyBackoff - time.Second))
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	if wait, held := waiting(z); held {
		t.Fatalf("the loop claimed the head within the give-up's backoff, at request %d", wait.requested)
	}
	fake.Set(then.Add(verifyBackoff))
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	wait, held := waiting(z)
	if !held || wait.generation <= claimed.Claim.Generation || wait.requested <= requested {
		t.Fatalf("at the end of the backoff the loop holds wait %+v (held %v), want a new claim past generation %d with a request past %d", wait, held, claimed.Claim.Generation, requested)
	}
	if pub.count() != 0 {
		t.Fatalf("published %d settlements with no answer", pub.count())
	}
}

func TestADeletedAnsweredRequestPublishesWhileTheCacheLags(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	readyHead(t, s)
	z, pub := testSummarizer(s, 0), &recPub{}
	logger := logging.New("test")
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	requested := asked(t, z)
	wait, _ := waiting(z)
	waitHeadCached(t, func(st State) bool {
		return st.Claim != nil && st.Claim.Generation == wait.generation
	}, s)
	s.StopWatch()

	stream := streamOf(t, writer)
	if changed, err := writer.MarkVerified(t.Context(), verifyHead, requested, stream); err != nil || !changed {
		t.Fatalf("answer the request while the cache is stopped: changed %v, %v", changed, err)
	}
	if err := writer.DoneVerifying(t.Context(), listedRequest(t, writer, requested)); err != nil {
		t.Fatalf("delete the answered request: %v", err)
	}
	if cached, ok := s.cached(verifyRecordKey); !ok || cached.VerifiedRev >= requested {
		t.Fatalf("the stopped cache holds %+v (held %v), want VerifiedRev below request %d", cached, ok, requested)
	}
	if st, _ := recordRunsStored(t, s); st.VerifiedRev != requested || st.VerifiedStream != stream || st.Claim == nil || st.Claim.Generation != wait.generation {
		t.Fatalf("the leader holds %+v, want the answer at request %d under the unchanged claim of generation %d", st, requested, wait.generation)
	}
	if _, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), verifyKeyPrefix+"."+verifyRecordKey); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("the answered verify request: %v, want key not found", err)
	}

	fake.Advance(verifyTimeout)
	z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
	if pub.count() != 1 {
		t.Fatalf("the deleted answered request published %d settlements with the cache behind, want 1", pub.count())
	}
}
