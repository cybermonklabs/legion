package cistore

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

func connectOwnNATS(t *testing.T) *natsgo.Conn {
	t.Helper()
	_, url := testnats.Start(t)
	conn := bustest.Connect(t, url)
	t.Cleanup(conn.Close)
	return conn
}

func connectWithNoReadLimit(t *testing.T) *natsgo.Conn {
	t.Helper()
	_, url := testnats.Start(t)
	return bustest.Fixture(bustest.Client(t, url, bus.WithBucketReadTimeout(time.Hour)).Connection())
}

type copyGate struct {
	ciCache
	held    sync.RWMutex
	reached chan string
	silence atomic.Pointer[leaderSilence]
	asked   chan struct{}
}

type leaderSilence struct {
	first, last int32
	questions   atomic.Int32
}

func (s *leaderSilence) covers() bool {
	question := s.questions.Add(1)
	return s.first <= question && (s.last == 0 || question <= s.last)
}

func (g *copyGate) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	select {
	case g.reached <- entry.Key:
	default:
	}
	g.held.RLock()
	defer g.held.RUnlock()
	g.ciCache.Apply(entry, read)
}

func gateCopy(t *testing.T, s *Store) *copyGate {
	t.Helper()
	base := s.watcher.KV()
	s.watcher.Stop()
	gate := &copyGate{ciCache: ciCache{s}, reached: make(chan string, 1), asked: make(chan struct{}, 1)}
	s.watcher = kvwatch.New("cistore", bus.NewKeyValue(base.Legacy(), base.WatchHandle(), askedStreams{base.Streams(), gate}), gate)
	s.watcher.Start()
	if err := s.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the gated copy's first read: %v", err)
	}
	return gate
}

func (g *copyGate) hold(t *testing.T) (release func()) {
	t.Helper()
	g.held.Lock()
	select {
	case <-g.reached:
	default:
	}
	release = sync.OnceFunc(g.held.Unlock)
	t.Cleanup(release)
	return release
}

func (g *copyGate) awaitUnapplied(t *testing.T, h head) {
	t.Helper()
	if key := testwait.Receive(t, "the held copy to be given the record", g.reached); key != h.key() {
		t.Fatalf("the held copy was given %s first, want the record %s", key, h.key())
	}
	if heads := g.s.heldHeads(h.owner, h.repo, h.sha); slices.ContainsFunc(heads, func(held contracts.CIHead) bool { return held.Number == h.number }) {
		t.Fatalf("the held copy names %v, want it without the record of pull request %s", heads, h.number)
	}
	if level, err := g.s.watcher.Level(testwait.Context(t)); err != nil || level {
		t.Fatalf("the held copy is level: %t (%v), want it behind", level, err)
	}
}

func (g *copyGate) unanswered(t *testing.T, fake *clocktest.Fake, write func(context.Context) error) error {
	t.Helper()
	return g.during(t, &leaderSilence{first: 1}, fake, write)
}

func (g *copyGate) during(t *testing.T, silence *leaderSilence, fake *clocktest.Fake, write func(context.Context) error) error {
	t.Helper()
	g.silence.Store(silence)
	defer g.silence.Store(nil)
	answered := make(chan error, 1)
	go func() { answered <- write(asking(t.Context())) }()
	testwait.Receive(t, "the stream's leader to be asked", g.asked)
	fake.Advance(heldLeaderWait)
	return testwait.Receive(t, "the write to give up on the stream's leader", answered)
}

type askingKey struct{}

func asking(ctx context.Context) context.Context {
	return context.WithValue(ctx, askingKey{}, true)
}

type askedStreams struct {
	jetstream.JetStream
	gate *copyGate
}

func (a askedStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	silence := a.gate.silence.Load()
	if ctx.Value(askingKey{}) == nil || silence == nil || !silence.covers() {
		return a.JetStream.Stream(ctx, name)
	}
	select {
	case a.gate.asked <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

const heldSuite = "23001"

type heldResult struct {
	name  string
	write func(context.Context, *Store) error
	holds func(State) bool
}

func heldResults(h head) []heldResult {
	return []heldResult{
		{"a check run", func(ctx context.Context, s *Store) error {
			_, err := s.RecordHeld(ctx, heldRun(h.owner, h.repo, h.sha))
			return err
		}, func(st State) bool { return st.Checks["lint"].CheckRunID == 500 }},
		{"a check suite", func(ctx context.Context, s *Store) error {
			observation := completedSuite(h, heldSuite, 1, "2026-11-19T16:00:00Z")
			observation.Number = ""
			_, err := s.RecordHeld(ctx, observation)
			return err
		}, func(st State) bool { return st.Suites[heldSuite].ObservedAt == "2026-11-19T16:00:00Z" }},
		{"a commit status", func(ctx context.Context, s *Store) error {
			_, err := s.RecordStatusHeld(ctx, contracts.StatusObservation{
				Owner: h.owner, Repo: h.repo, SHA: h.sha, ID: "9001", Context: "deploy", State: "success", CreatedAt: "2026-11-19T16:00:00Z",
			})
			return err
		}, func(st State) bool { return len(st.Statuses) == 1 }},
		{"a workflow run", func(ctx context.Context, s *Store) error {
			_, err := s.RecordSuiteEventHeld(ctx, contracts.SuiteEventObservation{
				Owner: h.owner, Repo: h.repo, SHA: h.sha, SuiteID: heldSuite, Event: "pull_request",
				Path: ".github/workflows/ci.yaml", RunID: "4866812923001", Attempt: 1, RunStartedAt: "2026-11-19T15:30:00Z",
			})
			return err
		}, func(st State) bool { return st.SuiteFacts[heldSuite].Event == "pull_request" }},
		{"a dropped check run", func(ctx context.Context, s *Store) error {
			return s.NoteDroppedRun(ctx, contracts.CIObservation{
				Owner: h.owner, Repo: h.repo, SHA: h.sha, AppID: contracts.GithubActionsAppID, CheckName: "review", CheckRunID: 700, SuiteID: heldSuite,
			})
		}, func(st State) bool { return len(st.DroppedRuns[heldSuite]) == 1 }},
		{"the attempt of a job", func(ctx context.Context, s *Store) error {
			return s.NoteJobAttempt(ctx, contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 100, Attempt: 2})
		}, func(st State) bool { return st.JobAttempts[100] == 2 }},
	}
}

func recordBuild(t *testing.T, s *Store, h head) {
	t.Helper()
	if err := s.Record(t.Context(), actionsRun(h, "build", 100, heldSuite, "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z")); err != nil {
		t.Fatalf("make the record of pull request %s at the commit: %v", h.number, err)
	}
}

func storedRevision(t *testing.T, s *Store, h head) uint64 {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
	if err != nil {
		t.Fatalf("read the record of %s: %v", h.key(), err)
	}
	return entry.Revision()
}

func TestAResultIsWrittenOntoEachRecordOfItsCommitThatTheLeaderHolds(t *testing.T) {
	t.Parallel()
	s := openStore(t, connectOwnNATS(t), WithClock(standingFake()))
	gate := gateCopy(t, s)
	commits := 0
	for _, known := range []int{0, 1} {
		for i, kind := range heldResults(head{}) {
			commits++
			sha := fmt.Sprintf("%040x", 0x7100+commits)
			records := []head{{"example-org", "example-repo", fmt.Sprint(1000 + commits), sha}, {"example-org", "example-repo", fmt.Sprint(2000 + commits), sha}}[:known+1]
			result := heldResults(records[0])[i]
			t.Run(fmt.Sprintf("%s where the copy names %d of %d records", kind.name, known, len(records)), func(t *testing.T) {
				for _, h := range records[:known] {
					recordBuild(t, s, h)
					awaitRowAtStored(t, s, h)
				}
				release := gate.hold(t)
				recordBuild(t, s, records[known])
				gate.awaitUnapplied(t, records[known])
				if err := result.write(t.Context(), s); err != nil {
					t.Errorf("the write answered %v, want none", err)
				}
				for _, h := range records {
					if st := getState(t, s, h.owner, h.repo, h.number, h.sha); !result.holds(st) {
						t.Errorf("the record of pull request %s lost the result: %+v", h.number, st)
					}
				}
				release()
				for _, h := range records {
					awaitRowAtStored(t, s, h)
				}
			})
		}
	}
}

type pausedStreams struct {
	jetstream.JetStream
	asked, resume chan struct{}
}

func (p pausedStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := p.JetStream.Stream(ctx, name)
	if ctx.Value(askingKey{}) != nil {
		select {
		case p.asked <- struct{}{}:
		default:
		}
		<-p.resume
	}
	return stream, err
}

type steppedCopy struct {
	ciCache
	open, rest chan struct{}
	upto       atomic.Uint64
}

func (c *steppedCopy) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	<-c.open
	if entry.Revision > c.upto.Load() {
		<-c.rest
	}
	c.ciCache.Apply(entry, read)
}

// A server that holds messages back for a slow copy sends a record written again meanwhile in its new
// revision alone. The copy then comes to the revision the leader named without the record, and stands
// there until the new one.
func TestARecordWrittenAgainWhileTheCopyCatchesUpGetsTheResult(t *testing.T) {
	t.Parallel()
	s := openStore(t, connectOwnNATS(t), WithClock(standingFake()))
	base := s.watcher.KV()
	s.watcher.Stop()
	behind := &steppedCopy{ciCache: ciCache{s}, open: make(chan struct{}), rest: make(chan struct{})}
	asked, resume := make(chan struct{}, 1), make(chan struct{})
	s.watcher = kvwatch.New("cistore", bus.NewKeyValue(base.Legacy(), base.WatchHandle(), pausedStreams{base.Streams(), asked, resume}), behind)
	s.watcher.Start()
	if err := s.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the copy's first read: %v", err)
	}
	kv := s.watcher.KV()
	filler := []byte(`{"kind":"pending-jobs","owner":"` + strings.Repeat("x", 900<<10) + `"}`)
	for i := range 340 {
		value := filler
		if i < 300 {
			value = filler[:32]
		}
		if _, err := kv.Put(fmt.Sprintf("filler.%d", i), value); err != nil {
			t.Fatalf("fill the copy's subscription: %v", err)
		}
	}
	h, other := head{"example-org", "example-repo", "71", fmt.Sprintf("%040x", 0x71)}, head{"example-org", "example-repo", "72", fmt.Sprintf("%040x", 0x72)}
	recordBuild(t, s, h)
	recordBuild(t, s, other)
	named := storedRevision(t, s, other)

	answered := make(chan error, 1)
	go func() {
		_, err := s.RecordHeld(asking(t.Context()), heldRun(h.owner, h.repo, h.sha))
		answered <- err
	}()
	testwait.Receive(t, "the stream's leader to be asked", asked)
	if err := s.Record(t.Context(), actionsRun(h, "test", 102, heldSuite, "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z")); err != nil {
		t.Fatalf("write the record again: %v", err)
	}
	behind.upto.Store(named)
	close(behind.open)
	awaitRowAtStored(t, s, other)
	if heads := s.heldHeads(h.owner, h.repo, h.sha); len(heads) != 0 {
		t.Fatalf("the copy came to the leader's revision %d and names %v, want it to have passed over the record written again", named, heads)
	}
	close(resume)
	err := testwait.Receive(t, "the result to be answered", answered)
	close(behind.rest)
	awaitRowAtStored(t, s, h)
	if st := getState(t, s, h.owner, h.repo, h.number, h.sha); err != nil || st.Checks["lint"].CheckRunID != 500 || st.Checks["test"].CheckRunID != 102 {
		t.Fatalf("RecordHeld answered %v and the record holds %+v, want the result beside the run written meanwhile", err, st.Checks)
	}
}

func rigOn(t *testing.T, conn *natsgo.Conn, options ...Option) *missedRig {
	t.Helper()
	fake := clocktest.New(time.Date(2026, 11, 19, 17, 0, 0, 0, time.UTC))
	store, logs := openStore(t, conn, append([]Option{WithClock(fake), WithVerify(false)}, options...)...), &logtest.Buffer{}
	return &missedRig{fake: fake, heldRig: &heldRig{
		t: t, store: store, z: testSummarizer(store, heldDebounce), pub: &recPub{}, logs: logs, logger: logging.NewWithWriter("test", logs),
	}}
}

func TestAHeadWhoseRunningCheckComesBeforeTheCopyHoldsItsRecordIsNotSettled(t *testing.T) {
	t.Parallel()
	r, h := rigOn(t, connectOwnNATS(t)), missedHead(24)
	gate := gateCopy(t, r.store)
	release := gate.hold(t)
	r.record(actionsRun(h, "build", 2401, "", "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z"))
	gate.awaitUnapplied(t, h)
	heads := r.answer(actionsRun(h, "deploy", 2402, "", "2026-11-19T15:36:00Z", ""))
	release()
	if settlements := r.settle(h); settlements != 0 {
		t.Fatalf("RecordHeld answered %+v and the head was published settled %d times while its check deploy runs, want none", heads, settlements)
	}
	r.answer(actionsRun(h, "deploy", 2402, "", "2026-11-19T15:36:00Z", "2026-11-19T15:40:00Z"))
	if settlements := r.settle(h); settlements != 1 {
		t.Fatalf("%d settlements once deploy ended, want 1", settlements)
	}
}

func TestAResultWhoseLeaderDoesNotAnswerIsWrittenOntoTheKnownRecordAndRefused(t *testing.T) {
	t.Parallel()
	fake := standingFake()
	s := openStore(t, connectWithNoReadLimit(t), WithClock(fake))
	gate := gateCopy(t, s)
	for i, kind := range heldResults(head{}) {
		h := head{"example-org", "example-repo", fmt.Sprint(3000 + i), fmt.Sprintf("%040x", 0x7300+i)}
		result := heldResults(h)[i]
		t.Run(kind.name, func(t *testing.T) {
			recordBuild(t, s, h)
			awaitRowAtStored(t, s, h)
			err := gate.unanswered(t, fake, func(ctx context.Context) error { return result.write(ctx, s) })
			if err == nil || errors.Is(err, bus.ErrRefused) {
				t.Errorf("a write whose leader did not answer answered %v, want an error that has the delivery sent again", err)
			}
			if st := getState(t, s, h.owner, h.repo, h.number, h.sha); !result.holds(st) {
				t.Fatalf("the record the copy names lacks the result: %+v", st)
			}
			awaitRowAtStored(t, s, h)
			before := storedRevision(t, s, h)
			if err := result.write(t.Context(), s); err != nil {
				t.Fatalf("the result sent again: %v", err)
			}
			if after := storedRevision(t, s, h); after != before {
				t.Fatalf("the result sent again wrote the record again, revision %d after %d", after, before)
			}
		})
	}
}

func TestTheTimeForTheLeaderAlsoEndsTheReadOfTheCommitsRecords(t *testing.T) {
	t.Parallel()
	fake := standingFake()
	s := openStore(t, connectWithNoReadLimit(t), WithClock(fake))
	gate := gateCopy(t, s)
	h := head{"example-org", "example-repo", "31", fmt.Sprintf("%040x", 0x7401)}
	release := gate.hold(t)
	recordBuild(t, s, h)
	gate.awaitUnapplied(t, h)
	err := gate.during(t, &leaderSilence{first: 2}, fake, func(ctx context.Context) error {
		_, err := s.RecordHeld(ctx, heldRun(h.owner, h.repo, h.sha))
		return err
	})
	if err == nil || errors.Is(err, bus.ErrRefused) {
		t.Fatalf("a leader that named its revision and then fell silent answered %v, want an error that has the delivery sent again", err)
	}
	release()
	awaitRowAtStored(t, s, h)
}

func TestASilentLeaderIsAnsweredBeforeARecordPastItsBounds(t *testing.T) {
	t.Parallel()
	fake := standingFake()
	s := openStore(t, connectWithNoReadLimit(t), WithClock(fake))
	gate := gateCopy(t, s)
	sha := fmt.Sprintf("%040x", 0x7402)
	full, other := head{"example-org", "example-repo", "32", sha}, head{"example-org", "example-repo", "33", sha}
	name := func(i int) string { return fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i) }
	var refused error
	for i := 0; i < 200 && refused == nil; i++ {
		refused = recordCheck(s, full.owner, full.repo, full.number, sha, name(i), strconv.Itoa(1000+i),
			"https://example-host/runs/"+strconv.Itoa(1000+i), "completed", "success", "2026-12-17T03:00:00Z")
	}
	if !errors.Is(refused, bus.ErrTooLarge) {
		t.Fatalf("filling the record answered %v, want a check past its bound refused with bus.ErrTooLarge", refused)
	}
	waitCached(t, s, full.key(), func(st State) bool { return st.Overflowed })
	recordBuild(t, s, other)
	awaitRowAtStored(t, s, other)
	big := heldRun(full.owner, full.repo, sha)
	big.CheckName, big.CheckRunID = name(900), 4000
	err := gate.unanswered(t, fake, func(ctx context.Context) error {
		_, err := s.RecordHeld(ctx, big)
		return err
	})
	if err == nil || errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("a silent leader beside a full record answered %v, want the leader's error: the route answers 200 to a full record's", err)
	}
	if run := getState(t, s, other.owner, other.repo, other.number, sha).Checks[contracts.CheckNameKey(big.CheckName)]; run.CheckRunID != 4000 {
		t.Fatalf("the record with room holds %+v, want run 4000", run)
	}
}

func TestTheAttemptOfAJobWithNoRecordIsKeptWhereTheLeaderAnswersLate(t *testing.T) {
	t.Parallel()
	fake := standingFake()
	s := openStore(t, connectWithNoReadLimit(t), WithClock(fake))
	gate := gateCopy(t, s)
	h := head{"example-org", "example-repo", "34", fmt.Sprintf("%040x", 0x7403)}
	if err := gate.during(t, &leaderSilence{first: 1, last: 1}, fake, func(ctx context.Context) error {
		return s.NoteJobAttempt(ctx, contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 100, Attempt: 2})
	}); err != nil {
		t.Fatalf("the attempt of a job whose commit has no record answered %v, want none: it is kept for the record", err)
	}
	recordBuild(t, s, h)
	if st := getState(t, s, h.owner, h.repo, h.number, h.sha); st.JobAttempts[100] != 2 {
		t.Fatalf("the record made later holds the attempts %v, want job 100 in attempt 2", st.JobAttempts)
	}
}

func TestARefusedDeliverySentAgainIsPublishedOnceAndSettlesNothingAgain(t *testing.T) {
	t.Parallel()
	r, h := rigOn(t, connectOwnNATS(t)), missedHead(25)
	gate := gateCopy(t, r.store)
	r.record(actionsRun(h, "build", 2501, "", "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z"))
	if settlements := r.settle(h); settlements != 1 {
		t.Fatalf("%d settlements of the head before the delivery, want 1", settlements)
	}
	publisher := &heldRoutePublisher{}
	status := 0
	_ = gate.unanswered(t, r.fake, func(ctx context.Context) error {
		status = postHeldRun(ctx, t, r.store, publisher, h.owner, h.repo, h.sha, "lint", "main")
		return nil
	})
	if status != http.StatusServiceUnavailable || publisher.count() != 0 {
		t.Fatalf("the webhook answered %d and published %d envelopes while the leader did not answer, want 503 and none", status, publisher.count())
	}
	r.record(completedSuite(h, "901", 1, "2026-12-17T03:11:00Z"))
	if settlements := r.settle(h); settlements != 2 {
		t.Fatalf("%d settlements after the refused delivery's result, want 2: the record the copy named has it", settlements)
	}
	if status := postHeldRun(t.Context(), t, r.store, publisher, h.owner, h.repo, h.sha, "lint", "main"); status != http.StatusOK || publisher.count() != 1 {
		t.Fatalf("the delivery sent again answered %d and %d envelopes are published, want 200 and one", status, publisher.count())
	}
	if settlements := r.settle(h); settlements != 2 {
		t.Fatalf("%d settlements after the delivery was sent again, want 2", settlements)
	}
}

func TestADeliveryIsRefusedWithNoConnectionToTheBus(t *testing.T) {
	t.Parallel()
	conn := connectOwnNATS(t)
	s := openStore(t, conn)
	publisher := &heldRoutePublisher{}
	if status := postHeldRun(t.Context(), t, s, publisher, "example-org", "example-repo", fmt.Sprintf("%040x", 0x73), "lint", "main"); status != http.StatusOK || publisher.count() == 0 {
		t.Fatalf("control: a delivery at a commit with no record answered %d and published %d envelopes, want 200 and its job envelope", status, publisher.count())
	}
	published := publisher.count()
	conn.Close()
	if status := postHeldRun(t.Context(), t, s, publisher, "example-org", "example-repo", fmt.Sprintf("%040x", 0x74), "lint", "main"); status != http.StatusServiceUnavailable || publisher.count() != published {
		t.Fatalf("with no connection to the bus the webhook answered %d and published %d more envelopes, want 503 and none", status, publisher.count()-published)
	}
}

func TestAResultThatComesAgainOrLateOnThreeServers(t *testing.T) {
	t.Parallel()
	conn := bustest.Connect(t, testnats.StartCluster(t, 3).URL())
	t.Cleanup(conn.Close)
	r := rigOn(t, conn, WithReplicas(3))
	settled := func(t *testing.T, h head) int {
		t.Helper()
		before := r.pub.count()
		recordBuild(t, r.store, h)
		r.record(completedSuite(h, heldSuite, 1, "2026-11-19T15:36:00Z"))
		count := r.settle(h)
		if count != before+1 {
			t.Fatalf("%d settlements of the head before the result, want 1", count-before)
		}
		return count
	}
	for i, kind := range heldResults(head{}) {
		h := missedHead(300 + i)
		result := heldResults(h)[i]
		t.Run(kind.name+" again", func(t *testing.T) {
			settled(t, h)
			if err := result.write(t.Context(), r.store); err != nil {
				t.Fatal(err)
			}
			count := r.settle(h)
			before, revision := getState(t, r.store, h.owner, h.repo, h.number, h.sha), storedRevision(t, r.store, h)
			if !result.holds(before) {
				t.Fatalf("the record lacks the result: %+v", before)
			}
			if err := result.write(t.Context(), r.store); err != nil {
				t.Fatal(err)
			}
			if again := storedRevision(t, r.store, h); again != revision {
				t.Errorf("the same result again wrote the record again:\n%+v\nwant\n%+v", getState(t, r.store, h.owner, h.repo, h.number, h.sha), before)
			}
			if again := r.settle(h); again != count {
				t.Errorf("the same result again published %d more settlements, want none", again-count)
			}
		})
	}

	failed := func(observation contracts.CIObservation) contracts.CIObservation {
		observation.Number, observation.Conclusion = "", "failure"
		return observation
	}
	held := func(s *Store, observation contracts.CIObservation) error {
		observation.Number = ""
		_, err := s.RecordHeld(t.Context(), observation)
		return err
	}
	status := func(s *Store, h head, id, state, created string) error {
		_, err := s.RecordStatusHeld(t.Context(), contracts.StatusObservation{Owner: h.owner, Repo: h.repo, SHA: h.sha, ID: id, Context: "deploy", State: state, CreatedAt: created})
		return err
	}
	attempt := func(s *Store, h head, n int, started string) error {
		_, err := s.RecordSuiteEventHeld(t.Context(), contracts.SuiteEventObservation{
			Owner: h.owner, Repo: h.repo, SHA: h.sha, SuiteID: heldSuite, Event: "pull_request", RunID: "4866812923001", Attempt: n, RunStartedAt: started,
		})
		return err
	}
	for i, late := range []struct {
		name         string
		newer, older func(*Store, head) error
		fact         func(State) any
	}{
		{"a check run's start after its end",
			func(s *Store, h head) error {
				return held(s, failed(actionsRun(h, "lint", 500, "", "2026-11-19T16:00:00Z", "2026-11-19T16:10:00Z")))
			},
			func(s *Store, h head) error {
				return held(s, actionsRun(h, "lint", 500, "", "2026-11-19T16:00:00Z", ""))
			},
			func(st State) any { return st.Checks }},
		{"an earlier check run of the name",
			func(s *Store, h head) error {
				return held(s, failed(actionsRun(h, "lint", 501, "", "2026-11-19T16:05:00Z", "2026-11-19T16:10:00Z")))
			},
			func(s *Store, h head) error {
				return held(s, actionsRun(h, "lint", 500, "", "2026-11-19T15:50:00Z", "2026-11-19T16:00:00Z"))
			},
			func(st State) any { return st.Checks }},
		{"an earlier completion of the suite",
			func(s *Store, h head) error {
				return held(s, failed(completedSuite(h, heldSuite, 1, "2026-11-19T16:10:00Z")))
			},
			func(s *Store, h head) error { return held(s, completedSuite(h, heldSuite, 1, "2026-11-19T16:00:00Z")) },
			func(st State) any { return st.Suites }},
		{"an earlier commit status",
			func(s *Store, h head) error { return status(s, h, "9002", "failure", "2026-11-19T16:10:00Z") },
			func(s *Store, h head) error { return status(s, h, "9001", "success", "2026-11-19T16:00:00Z") },
			func(st State) any { return st.Statuses }},
		{"an earlier attempt of the workflow run",
			func(s *Store, h head) error { return attempt(s, h, 2, "2026-11-19T16:05:00Z") },
			func(s *Store, h head) error { return attempt(s, h, 1, "2026-11-19T15:30:00Z") },
			func(st State) any {
				start, _ := attemptStart(st.SuiteFacts[heldSuite], 2)
				return fmt.Sprint(newestAttempt(st, heldSuite), start)
			}},
	} {
		h := missedHead(320 + i)
		t.Run(late.name+" late", func(t *testing.T) {
			settled(t, h)
			if err := late.newer(r.store, h); err != nil {
				t.Fatal(err)
			}
			count := r.settle(h)
			before := late.fact(getState(t, r.store, h.owner, h.repo, h.number, h.sha))
			if err := late.older(r.store, h); err != nil {
				t.Fatal(err)
			}
			if after := late.fact(getState(t, r.store, h.owner, h.repo, h.number, h.sha)); !reflect.DeepEqual(after, before) {
				t.Errorf("the older result changed the record to %+v, want %+v", after, before)
			}
			if again := r.settle(h); again != count {
				t.Errorf("the older result published %d more settlements, want none", again-count)
			}
		})
	}
}

func TestACompletionOfAnEarlierAttemptThatComesAgainSettlesNothing(t *testing.T) {
	t.Parallel()
	r := rigOn(t, connectOwnNATS(t))
	const ended, start, end = "2026-11-19T15:36:00Z", "2026-11-19T15:41:00Z", "2026-11-19T15:45:00Z"
	concluded := func(conclusion string, observation contracts.CIObservation) contracts.CIObservation {
		observation.Conclusion = conclusion
		return observation
	}
	commits := 0
	for _, first := range []string{"success", "failure"} {
		for _, known := range []struct{ name, start string }{{"unknown", ""}, {"the second attempt 1 ended", ended}, {"later", "2026-11-19T15:40:00Z"}} {
			for _, second := range []struct {
				name string
				runs func(run func(name string, id uint64, ended string) contracts.CIObservation) []contracts.CIObservation
			}{
				{"runs", func(run func(string, uint64, string) contracts.CIObservation) []contracts.CIObservation {
					return []contracts.CIObservation{run("build", 201, ""), run("lint", 202, end)}
				}},
				{"failed", func(run func(string, uint64, string) contracts.CIObservation) []contracts.CIObservation {
					return []contracts.CIObservation{concluded("failure", run("build", 201, end)), run("lint", 202, end)}
				}},
				{"failed and its failed run is not recorded", func(run func(string, uint64, string) contracts.CIObservation) []contracts.CIObservation {
					return []contracts.CIObservation{run("lint", 202, end)}
				}},
			} {
				commits++
				h := missedHead(400 + commits)
				t.Run(fmt.Sprintf("attempt 1 ended in %s, attempt 2 %s, its start %s", first, second.name, known.name), func(t *testing.T) {
					run := func(name string, id uint64, ended string) contracts.CIObservation {
						return actionsRun(h, name, id, heldSuite, start, ended)
					}
					completion := concluded(first, completedSuite(h, heldSuite, 2, ended))
					r.record(
						concluded(first, actionsRun(h, "build", 101, heldSuite, "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z")),
						actionsRun(h, "lint", 102, heldSuite, "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z"), completion)
					r.job(h, 201, 2)
					r.job(h, 202, 2)
					if known.start != "" {
						r.attempt(h, heldSuite, 2, known.start)
					}
					r.record(second.runs(run)...)
					count := r.settle(h)
					r.answer(completion)
					if suite := getState(t, r.store, h.owner, h.repo, h.number, h.sha).Suites[heldSuite]; suite.CompletedAttempt != 2 {
						t.Fatalf("attempt 1's completion that came again is kept as %+v, want it taken for attempt 2's: the case is not reached", suite)
					}
					if again := r.settle(h); again != count {
						t.Fatalf("attempt 1's completion that came again published %s", r.pub.last().Payload)
					}
				})
			}
		}
	}
}

func TestEachLookForTheRecordsOfACommitIsCountedByItsResult(t *testing.T) {
	t.Parallel()
	fake, registry, logs := standingFake(), metrics.New(), &logtest.Buffer{}
	s := openStoreLogging(t, connectOwnNATS(t), logging.NewWithWriter("test", logs), WithClock(fake), WithHeldLookups(registry.NewHistogram("looks", "looks", []float64{1})))
	gate := gateCopy(t, s)
	h := head{"example-org", "example-repo", "101", fmt.Sprintf("%040x", 0x7701)}
	look := func(ctx context.Context) error {
		_, err := s.RecordHeld(ctx, heldRun(h.owner, h.repo, h.sha))
		return err
	}
	requireCounted := func(what string, lines ...string) {
		t.Helper()
		for _, line := range lines {
			if text := metricsText(registry); !strings.Contains(text, line+"\n") {
				t.Fatalf("after %s the numbers lack %q:\n%s", what, line, text)
			}
		}
	}
	quiet := logs.String()
	if err := look(t.Context()); err != nil {
		t.Fatalf("a look at a level copy: %v", err)
	}
	requireCounted("a look at a level copy", `looks_count{result="level"} 1`)
	if said := logs.String(); said != quiet {
		t.Fatalf("a look at a level copy logged %q, want nothing: each delivery makes one", strings.TrimPrefix(said, quiet))
	}
	release := gate.hold(t)
	recordBuild(t, s, h)
	gate.awaitUnapplied(t, h)
	if err := look(t.Context()); err != nil {
		t.Fatalf("a look at a copy that is behind: %v", err)
	}
	requireCounted("a look at a copy that is behind", `looks_count{result="leader"} 1`)
	release()
	awaitRowAtStored(t, s, h)
	if err := gate.unanswered(t, fake, look); err == nil {
		t.Fatal("a look the leader did not answer answered no error")
	}
	requireCounted("a look the leader did not answer", `looks_count{result="unanswered"} 1`, `looks_sum{result="unanswered"} 2`, `looks_count{result="level"} 1`)
}

func metricsText(registry *metrics.Registry) string {
	answer := httptest.NewRecorder()
	registry.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return answer.Body.String()
}

func postCheckRun(ctx context.Context, t *testing.T, handler http.Handler, h head, id int, text string) int {
	t.Helper()
	pulls := []any{}
	if h.number != "" {
		number, err := strconv.Atoi(h.number)
		if err != nil {
			t.Fatalf("pull request number %q: %v", h.number, err)
		}
		pulls = append(pulls, map[string]any{"number": number, "head": map[string]any{"sha": h.sha}})
	}
	body, err := json.Marshal(map[string]any{
		"action": "completed",
		"check_run": map[string]any{
			"id": id, "name": "lint", "status": "completed", "conclusion": "success",
			"completed_at": "2026-12-17T03:10:00Z", "head_sha": h.sha, "html_url": fmt.Sprintf("https://example-host/runs/%d", id),
			"app": map[string]any{"id": 15368, "slug": "github-actions"}, "check_suite": map[string]any{"id": 901, "head_branch": "feature/x"},
			"pull_requests": pulls, "output": map[string]any{"text": text},
		},
		"sender":     map[string]any{"login": "github-actions[bot]", "type": "Bot"},
		"repository": map[string]any{"name": h.repo, "owner": map[string]any{"login": h.owner}, "full_name": h.owner + "/" + h.repo, "default_branch": "main"},
	})
	if err != nil {
		t.Fatalf("encode the delivery: %v", err)
	}
	mac := hmac.New(sha256.New, []byte("s"))
	mac.Write(body)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("d-%s-%d", h.sha, id))
	req.Header.Set("X-GitHub-Event", "check_run")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, req)
	return answer.Code
}

// The busiest minute of 21 to 27 December 2026 had 36 jobs a second, about two deliveries each. The
// deliveries here are ten times that for the whole of heldLeaderWait, each of twice the size of a
// usual check run delivery, in the body room a listener has by default.
func TestDeliveriesThatWaitForTheLeaderLeaveRoomForOneThatNamesItsPullRequest(t *testing.T) {
	t.Parallel()
	const (
		waiting = 10 * 72 * int(heldLeaderWait/time.Second)
		size    = 32 << 10
	)
	fake := standingFake()
	s := openStore(t, connectOwnNATS(t), WithClock(fake))
	gate := gateCopy(t, s)
	gate.silence.Store(&leaderSilence{first: 1})

	bodies := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	handler := webhook.GitHubHandler("s", "@legion", "", &heldRoutePublisher{}, s, bodies)
	text := strings.Repeat("x", size)
	statuses := make(chan int, waiting)
	for i := range waiting {
		go func() {
			h := head{"example-org", "example-repo", "", fmt.Sprintf("%040x", 0x7500000+i)}
			statuses <- postCheckRun(asking(t.Context()), t, handler, h, 7000+i, text)
		}()
	}
	fake.AwaitArmedCountAt(t, "every delivery to wait for the leader", fake.Now().Add(heldLeaderWait), waiting)
	held, _, over := bodies.Stats()
	if over || held < int64(waiting)*size {
		t.Fatalf("%d waiting deliveries hold %d bytes of the room (over it: %t), want each to hold its body and the room not full", waiting, held, over)
	}
	named := head{"example-org", "example-repo", "76", fmt.Sprintf("%040x", 0x76)}
	if status := postCheckRun(t.Context(), t, handler, named, 6000, text); status != http.StatusOK {
		t.Fatalf("a delivery that names its pull request answered %d beside %d that wait for the leader, want 200", status, waiting)
	}
	if run := getState(t, s, named.owner, named.repo, named.number, named.sha).Checks["lint"]; run.CheckRunID != 6000 {
		t.Fatalf("the record holds lint %+v, want run 6000", run)
	}
	fake.Advance(heldLeaderWait)
	for range waiting {
		if status := testwait.Receive(t, "a waiting delivery to be refused", statuses); status != http.StatusServiceUnavailable {
			t.Fatalf("a delivery whose leader did not answer was answered %d, want 503", status)
		}
	}
}
