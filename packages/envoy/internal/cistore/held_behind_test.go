package cistore

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const directRoundLine = "ci store asked in place of a copy that did not follow it"

type behindRig struct {
	t     *testing.T
	s     *Store
	other *Store
	conn  *natsgo.Conn
	proxy *testnats.Proxy
	fake  *clocktest.Fake
	logs  *logtest.Buffer
	ahead atomic.Int64

	mu   sync.Mutex
	held chan struct{}
}

func newBehindRig(t *testing.T) *behindRig {
	t.Helper()
	return newBehindRigOver(t, testnats.URL(t))
}

func newBehindRigOver(t *testing.T, url string) *behindRig {
	t.Helper()
	proxy := testnats.StartProxy(t, url)
	r := &behindRig{t: t, conn: bustest.Connect(t, proxy.URL()), proxy: proxy, fake: standingFake(), logs: &logtest.Buffer{}}
	t.Cleanup(r.conn.Close)
	direct := bustest.Connect(t, testnats.URL(t))
	t.Cleanup(direct.Close)
	r.other = openStore(t, direct, WithClock(stampsOn(t, r.fake)))
	r.s = openStoreLogging(t, r.conn, logging.NewWithWriter("test", r.logs), WithClock(stampsOn(t, r.fake)))
	settledRecord(t, r.other, head{"acme", "gadgets", "1", heldCommit2}, r.fake)
	base := r.s.watcher.KV()
	r.s.watcher.Stop()
	r.s.watcher = kvwatch.New("cistore", base, ciCache{r.s}, kvwatch.WithBeforeApply(r.beforeApply), kvwatch.WithStreamProbeInterval(0),
		kvwatch.WithNow(func() time.Time { return time.Now().Add(time.Duration(r.ahead.Load())) }))
	r.s.watcher.Start()
	t.Cleanup(r.s.StopWatch)
	t.Cleanup(r.letReadGoOn)
	r.awaitFollowing()
	return r
}

func (r *behindRig) beforeApply(kvwatch.Read) {
	r.mu.Lock()
	held := r.held
	r.mu.Unlock()
	if held != nil {
		<-held
	}
}

func (r *behindRig) letReadGoOn() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.held != nil {
		close(r.held)
		r.held = nil
	}
}

func (r *behindRig) awaitFollowing() {
	r.t.Helper()
	if err := r.s.watcher.WaitFollowing(testwait.Context(r.t)); err != nil {
		r.t.Fatalf("wait for the copy to follow its bucket: %v", err)
	}
}

func (r *behindRig) fallBehind() {
	r.t.Helper()
	r.mu.Lock()
	r.held = make(chan struct{})
	r.mu.Unlock()
	if err := r.s.Rewatch(testwait.Context(r.t), r.conn); err != nil {
		r.t.Fatalf("start a new read of the bucket: %v", err)
	}
	if err := r.s.watcher.Servable(); r.s.watcher.Following() || err != nil {
		r.t.Fatalf("with its new read held the copy follows %t, servable %v; want one that stopped following within its stale bound", r.s.watcher.Following(), err)
	}
}

func (r *behindRig) catchUp() {
	r.t.Helper()
	r.letReadGoOn()
	r.awaitFollowing()
}

func (r *behindRig) send(ctx context.Context, sha string) error {
	_, err := r.s.RecordHeld(ctx, heldRun("acme", "widgets", sha))
	return err
}

func (r *behindRig) requireRound(n int, reads, found, failed float64) {
	r.t.Helper()
	lines := testwait.Until(r.t, fmt.Sprintf("%d lines %q", n, directRoundLine), func() ([]map[string]any, bool) {
		lines := warnings(r.logs, directRoundLine)
		return lines, len(lines) >= n
	})
	if line := lines[n-1]; len(lines) != n || line["level"] != "INFO" || line["reads"] != reads || line["found"] != found || line["failed"] != failed {
		r.t.Fatalf("the rounds' lines are %v, want %d, the last at INFO with %v reads, %v found, %v failed", lines, n, reads, found, failed)
	}
}

type copyBehind struct {
	name string
	set  func(*behindRig)
}

func copiesBehind() []copyBehind {
	return []copyBehind{
		{"a copy that stopped following", (*behindRig).fallBehind},
		{"a copy past its stale bound", func(r *behindRig) {
			r.t.Helper()
			r.fallBehind()
			r.ahead.Store(int64(3 * time.Minute))
			if err := r.s.watcher.Servable(); !errors.Is(err, kvwatch.ErrRefilling) {
				r.t.Fatalf("three minutes on the copy is servable %v, want %v", err, kvwatch.ErrRefilling)
			}
		}},
		{"a copy before its first read", func(r *behindRig) { unread(r.t, r.s) }},
	}
}

type heldEvent struct {
	name   string
	record func(ctx context.Context, s *Store, sha string) error
	stands func(State) bool
}

func heldEvents() []heldEvent {
	const owner, repo = "acme", "widgets"
	return []heldEvent{
		{"a commit status", func(ctx context.Context, s *Store, sha string) error {
			_, err := s.RecordStatusHeld(ctx, heldStatus(owner, repo, sha, "success", "2026-12-17T03:10:00Z"))
			return err
		}, func(st State) bool { return st.Statuses["ci/preview"].State == "success" }},
		{"a check run", func(ctx context.Context, s *Store, sha string) error {
			_, err := s.RecordHeld(ctx, heldRun(owner, repo, sha))
			return err
		}, func(st State) bool { return st.Checks["lint"].CheckRunID == 500 }},
		{"a workflow run's suite", func(ctx context.Context, s *Store, sha string) error {
			_, err := s.RecordSuiteEventHeld(ctx, contracts.SuiteEventObservation{Owner: owner, Repo: repo, SHA: sha, SuiteID: "901", Event: "push", RunID: "70"})
			return err
		}, func(st State) bool { return st.SuiteFacts["901"].Event == "push" }},
		{"a run the verdict rule drops", func(ctx context.Context, s *Store, sha string) error {
			_, err := s.NoteDroppedRun(ctx, contracts.CIObservation{Owner: owner, Repo: repo, SHA: sha, SuiteID: "901", CheckRunID: 5001})
			return err
		}, func(st State) bool { return slices.Contains(st.DroppedRuns["901"], 5001) }},
		{"a job of a second attempt", func(ctx context.Context, s *Store, sha string) error {
			_, err := s.NoteJobAttempt(ctx, contracts.JobAttempt{Owner: owner, Repo: repo, SHA: sha, JobID: 5002, Attempt: 2})
			return err
		}, func(st State) bool { return st.JobAttempts[5002] == 2 }},
	}
}

// TestAHeldEventReachesTheRecordsItsCopyMissed: a CI event that names no pull request arrives while the
// listener's copy does not follow the bucket. One commit has a record from before that and one from
// after it, another commit has only one from after it, and the event stands in each of the three.
func TestAHeldEventReachesTheRecordsItsCopyMissed(t *testing.T) {
	t.Parallel()
	for _, behind := range copiesBehind() {
		t.Run(behind.name, func(t *testing.T) {
			t.Parallel()
			r := newBehindRig(t)
			events := heldEvents()
			partly := func(i int) string { return fmt.Sprintf("%040x", 0xa00+i) }
			wholly := func(i int) string { return fmt.Sprintf("%040x", 0xb00+i) }
			for i := range events {
				h := head{"acme", "widgets", "7", partly(i)}
				settledRecord(t, r.other, h, r.fake)
				waitCached(t, r.s, h.key(), func(State) bool { return true })
			}
			behind.set(r)
			for i := range events {
				settledRecord(t, r.other, head{"Acme", "Widgets", "8", partly(i)}, r.fake)
				settledRecord(t, r.other, head{"acme", "widgets", "9", wholly(i)}, r.fake)
			}
			r.fake.Advance(time.Second)
			for i, event := range events {
				for _, sha := range []string{partly(i), wholly(i)} {
					if err := event.record(testwait.Context(t), r.s, sha); err != nil {
						t.Errorf("%s of %s answered %v, want it recorded", event.name, sha, err)
					}
				}
				for _, h := range []head{{"acme", "widgets", "7", partly(i)}, {"Acme", "Widgets", "8", partly(i)}, {"acme", "widgets", "9", wholly(i)}} {
					if st := getState(t, r.other, h.owner, h.repo, h.number, h.sha); !event.stands(st) {
						t.Errorf("%s does not stand in the record of %s", event.name, h.key())
					}
				}
			}
		})
	}
}

// TestAHeldEventOfACommitWithNoRecordIsServedWhileTheCopyIsBehind: the store holds no record of the
// commit, so the listener answers the delivery 200 and writes nothing.
func TestAHeldEventOfACommitWithNoRecordIsServedWhileTheCopyIsBehind(t *testing.T) {
	t.Parallel()
	for _, behind := range copiesBehind() {
		t.Run(behind.name, func(t *testing.T) {
			t.Parallel()
			r := newBehindRig(t)
			behind.set(r)
			keys := bucketKeys(t, r.other)
			const sha = "c0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ff"
			if status := postHeldRun(t.Context(), t, r.s, &heldRoutePublisher{}, "acme", "widgets", sha, "lint", "feature/x"); status != http.StatusOK {
				t.Errorf("the webhook answered %d to a check run of a commit with no record, want 200", status)
			}
			if records, err := r.s.RecordStatusHeld(testwait.Context(t), heldStatus("acme", "widgets", sha, "success", "2026-12-17T03:10:00Z")); err != nil || len(records) != 0 {
				t.Errorf("a status of a commit with no record answered %+v, %v; want none and no error", records, err)
			}
			if got := bucketKeys(t, r.other); len(got) != len(keys) {
				t.Errorf("the bucket holds %v, want the %v it held before", got, keys)
			}
		})
	}
}

// TestAHeldEventIsRefusedWhenNeitherTheCopyNorTheStoreAnswers: the store does not answer the listener's
// request for the commit's records, so the webhook refuses the delivery, which GitHub's redelivery
// brings again, and writes nothing.
func TestAHeldEventIsRefusedWhenNeitherTheCopyNorTheStoreAnswers(t *testing.T) {
	t.Parallel()
	for _, behind := range copiesBehind() {
		t.Run(behind.name, func(t *testing.T) {
			t.Parallel()
			r := newBehindRig(t)
			h := head{"acme", "widgets", "7", heldCommit}
			before := settledRecord(t, r.other, h, r.fake)
			waitCached(t, r.s, h.key(), func(State) bool { return true })
			behind.set(r)
			unanswered := r.proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket, `"subjects_filter"`)
			t.Cleanup(unanswered.Release)
			r.s.clock = r.fake

			publisher := &heldRoutePublisher{}
			posted := make(chan int, 1)
			go func() {
				posted <- postHeldRun(t.Context(), t, r.s, publisher, h.owner, h.repo, h.sha, "lint", "feature/x")
			}()
			select {
			case <-unanswered.Held():
			case status := <-posted:
				t.Fatalf("the webhook answered %d without a request to the store for the commit's records", status)
			case <-testwait.Context(t).Done():
				t.Fatal("the webhook neither answered nor asked the store")
			}
			r.fake.Advance(RecordWait)
			if status := testwait.Receive(t, "the webhook's answer once its wait for the store ended", posted); status != http.StatusServiceUnavailable || publisher.count() != 0 {
				t.Errorf("the webhook answered %d and published %d envelopes, want 503 and none", status, publisher.count())
			}
			if st := getState(t, r.other, h.owner, h.repo, h.number, h.sha); st.Generation != before.Generation || len(st.Checks) != len(before.Checks) {
				t.Errorf("the record changed to generation %d with %d checks, want it as it was", st.Generation, len(st.Checks))
			}
			for _, event := range heldEvents() {
				end, answered := r.fake.Now().Add(RecordWait), make(chan error, 1)
				go func() { answered <- event.record(t.Context(), r.s, h.sha) }()
				r.fake.AwaitArmedAt(t, event.name+" waiting for the store", end)
				r.fake.Set(end)
				if err := testwait.Receive(t, "the answer to "+event.name+" once its wait for the store ended", answered); err == nil {
					t.Errorf("%s answered no error without an answer of the store", event.name)
				}
			}
		})
	}
}

// TestHeldEventsAskTheStoreAFewAtATime: with every place taken, an event waits for one, within its bound,
// and sends the store nothing; it is recorded once a place is free.
func TestHeldEventsAskTheStoreAFewAtATime(t *testing.T) {
	t.Parallel()
	r := newBehindRig(t)
	r.fallBehind()
	h := head{"acme", "widgets", "7", heldCommit}
	settledRecord(t, r.other, h, r.fake)
	for range cap(r.s.direct.slots) {
		r.s.direct.slots <- struct{}{}
	}
	standing := r.s.clock
	r.s.clock = r.fake
	sent := r.conn.Stats().OutMsgs
	answered := make(chan error, 1)
	go func() {
		_, err := r.s.RecordHeld(t.Context(), heldRun(h.owner, h.repo, h.sha))
		answered <- err
	}()
	end := r.fake.Now().Add(RecordWait)
	r.fake.AwaitArmedAt(t, "the event's wait for a place", end)
	r.fake.Set(end)
	if err := testwait.Receive(t, "the event to end at its bound", answered); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an event with every place taken answered %v, want %v", err, context.DeadlineExceeded)
	}
	if got := r.conn.Stats().OutMsgs; got != sent {
		t.Fatalf("an event with every place taken sent %d messages, want none", got-sent)
	}
	<-r.s.direct.slots
	r.s.clock = standing
	if heads, err := r.s.RecordHeld(testwait.Context(t), heldRun(h.owner, h.repo, h.sha)); err != nil || len(heads) != 1 {
		t.Fatalf("with one place free RecordHeld answered %+v, %v; want #%s", heads, err, h.number)
	}
	if free := cap(r.s.direct.slots) - len(r.s.direct.slots); free != 1 {
		t.Fatalf("after the event %d places are free, want the one it took", free)
	}
}

// TestAKeptJobAttemptWaitsForAPlaceToAskTheStore: the listener's copy follows the bucket, so the note's one
// request for the commit's records is the one after its attempt was kept.
func TestAKeptJobAttemptWaitsForAPlaceToAskTheStore(t *testing.T) {
	t.Parallel()
	r := newBehindRig(t)
	r.s.clock = r.fake
	for range cap(r.s.direct.slots) {
		r.s.direct.slots <- struct{}{}
	}
	job := contracts.JobAttempt{Owner: "acme", Repo: "widgets", SHA: heldCommit, JobID: 5002, Attempt: 2}
	note := func() <-chan error {
		ctx, answered := testwait.Context(t), make(chan error, 1)
		go func() {
			_, err := r.s.NoteJobAttempt(ctx, job)
			answered <- err
		}()
		return answered
	}
	list := r.proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket, "*.*.*."+job.SHA)
	t.Cleanup(list.Release)
	end := r.fake.Now().Add(RecordWait)
	waiting := note()
	if listed := testwait.Until(t, "the note to wait for a place or to list the commit's records", func() (bool, bool) {
		listed := list.Requests() > 0
		return listed, listed || slices.ContainsFunc(r.fake.Armed(), end.Equal)
	}); listed {
		t.Fatal("the note listed the commit's records with every place taken")
	}
	r.fake.Set(end)
	if err := testwait.Receive(t, "the note to end at its bound", waiting); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a note with every place taken answered %v, want %v", err, context.DeadlineExceeded)
	}
	if got := list.Requests(); got != 0 {
		t.Fatalf("a note with every place taken listed the commit's records %d times, want none", got)
	}
	if pending, err := r.other.readPending(testwait.Context(t), job.Owner, job.Repo, job.SHA); err != nil || pending.Jobs[checkRunID(job.JobID)] != job.Attempt {
		t.Fatalf("the pending entry of the refused note is %+v (%v), want the job in attempt %d", pending, err, job.Attempt)
	}
	<-r.s.direct.slots
	again := note()
	testwait.Receive(t, "the note to list the commit's records", list.Held())
	if free := cap(r.s.direct.slots) - len(r.s.direct.slots); free != 0 {
		t.Fatalf("while the note asks %d places are free, want none", free)
	}
	list.Release()
	if err := testwait.Receive(t, "the note to return", again); err != nil {
		t.Fatalf("with one place free the note answered %v, want no error", err)
	}
	if free := cap(r.s.direct.slots) - len(r.s.direct.slots); free != 1 {
		t.Fatalf("after the note %d places are free, want the one it took", free)
	}
}

// TestOneLineTellsHowOftenARoundAskedTheStore: each time the copy follows its bucket again, one line
// counts the requests that its absence cost, with no name in it, and a round without any has no line. A
// copy that follows sends no request.
func TestOneLineTellsHowOftenARoundAskedTheStore(t *testing.T) {
	t.Parallel()
	r := newBehindRig(t)
	h := head{"acme", "widgets", "7", heldCommit}
	settledRecord(t, r.other, h, r.fake)
	waitCached(t, r.s, h.key(), func(State) bool { return true })
	const unknown = "c0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ff"

	r.fallBehind()
	ended, end := context.WithCancel(t.Context())
	end()
	for _, row := range []struct {
		ctx context.Context
		sha string
		err error
	}{{t.Context(), h.sha, nil}, {t.Context(), h.sha, nil}, {t.Context(), unknown, nil}, {ended, h.sha, context.Canceled}} {
		if err := r.send(row.ctx, row.sha); !errors.Is(err, row.err) {
			t.Fatalf("an event of %s while the copy is behind answered %v, want %v", row.sha, err, row.err)
		}
	}
	if lines := warnings(r.logs, directRoundLine); len(lines) != 0 {
		t.Fatalf("%d lines before the round ended, want none", len(lines))
	}
	r.catchUp()
	r.requireRound(1, 4, 2, 1)
	for _, name := range []string{h.owner, h.repo, h.sha, unknown} {
		if line := r.logs.Lines(directRoundLine); strings.Contains(line, name) {
			t.Fatalf("the round's line names %q: %s", name, line)
		}
	}

	asked := r.proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket, `"subjects_filter"`)
	if err := r.send(testwait.Context(t), unknown); err != nil {
		t.Fatalf("an event while the copy follows answered %v", err)
	}
	select {
	case <-asked.Held():
		t.Fatal("an event while the copy follows asked the store for its commit's records")
	default:
	}
	asked.Release()

	r.fallBehind()
	r.catchUp()

	r.fallBehind()
	if err := r.send(t.Context(), unknown); err != nil {
		t.Fatalf("an event in the third round answered %v", err)
	}
	r.catchUp()
	r.requireRound(2, 1, 0, 0)

	r.fallBehind()
	asked = r.proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket, `"subjects_filter"`)
	t.Cleanup(asked.Release)
	answered := make(chan error, 1)
	go func() { answered <- r.send(t.Context(), h.sha) }()
	testwait.Receive(t, "the event's request to the store", asked.Held())
	r.catchUp()
	asked.Release()
	if err := testwait.Receive(t, "the event whose request outlasted its round", answered); err != nil {
		t.Fatalf("an event whose request outlasted its round answered %v", err)
	}
	r.requireRound(3, 1, 1, 0)
}

// TestARequestThatFindsARecordBesideAnUnreadOneCountsInBoth: the store gives one record of the commit and
// cannot read the other, so the round's line counts the one request as found and as failed.
func TestARequestThatFindsARecordBesideAnUnreadOneCountsInBoth(t *testing.T) {
	t.Parallel()
	keys := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	r := newBehindRigOver(t, keys.URL())
	r.fallBehind()
	healthy, broken := head{"acme", "widgets", "7", heldCommit}, head{"acme", "widgets", "8", heldCommit}
	for _, h := range []head{healthy, broken} {
		settledRecord(t, r.other, h, r.fake)
	}
	keys.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, broken.key()), -1)
	if err := r.send(testwait.Context(t), heldCommit); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("an event beside the unread record of %s answered %v, want %v", broken.key(), err, bus.ErrUnreadableSubject)
	}
	keys.Heal()
	r.catchUp()
	r.requireRound(1, 1, 1, 1)
}

// TestARoundWhoseBucketWasRecreatedStillHasItsLine: the copy's watch ends in an error while the round
// lasts, and the line still comes once the new bucket is read, with the requests from both sides of it.
func TestARoundWhoseBucketWasRecreatedStillHasItsLine(t *testing.T) {
	t.Parallel()
	r := newBehindRig(t)
	if err := r.s.watcher.KV().Streams().DeleteKeyValue(testnats.Context(t), bus.CIStateBucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour})
	if err := r.s.watcher.Check(); err != nil || r.s.watcher.Err() == nil {
		t.Fatalf("the check of the recreated bucket answered %v and left the watch's error %v, want the watch ended in an error", err, r.s.watcher.Err())
	}
	if _, err := recreated.Put("unrelated", []byte("{}")); err != nil {
		t.Fatalf("store a record for the next read to stop at: %v", err)
	}
	for _, step := range []func(){func() {}, r.fallBehind} {
		step()
		if err := r.send(testwait.Context(t), heldCommit); err != nil {
			t.Fatalf("an event while the copy is behind answered %v", err)
		}
	}
	r.catchUp()
	r.requireRound(1, 2, 0, 0)
}
