//go:build testhooks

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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	heldReads
}

type heldReads struct {
	ahead atomic.Int64

	mu   sync.Mutex
	held chan struct{}
}

func (g *heldReads) watch(t *testing.T, s *Store) {
	t.Helper()
	base := s.watcher.KV()
	s.watcher.Stop()
	s.watcher = kvwatch.New("cistore", base, ciCache{s}, kvwatch.WithBeforeApply(g.beforeApply), kvwatchtest.WithoutStreamProbe(),
		kvwatch.WithNow(func() time.Time { return time.Now().Add(time.Duration(g.ahead.Load())) }))
	s.watcher.Start()
	t.Cleanup(s.StopWatch)
	t.Cleanup(g.letReadGoOn)
}

func (g *heldReads) beforeApply(kvwatch.Read) {
	g.mu.Lock()
	held := g.held
	g.mu.Unlock()
	if held != nil {
		<-held
	}
}

func (g *heldReads) hold() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held = make(chan struct{})
}

func (g *heldReads) letReadGoOn() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held != nil {
		close(g.held)
		g.held = nil
	}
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
	r.watch(t, r.s)
	r.awaitFollowing()
	return r
}

func (r *behindRig) awaitFollowing() {
	r.t.Helper()
	if err := r.s.watcher.WaitFollowing(testwait.Context(r.t)); err != nil {
		r.t.Fatalf("wait for the copy to follow its bucket: %v", err)
	}
}

func (r *behindRig) fallBehind() {
	r.t.Helper()
	r.hold()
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

func (r *behindRig) ask(ctx context.Context, sha string) <-chan directAnswer {
	answered := make(chan directAnswer, 1)
	go func() {
		heads, unread, err := r.s.headsOfCommit(ctx, "acme", "widgets", sha)
		answered <- directAnswer{heads: heads, unread: unread, err: err}
	}()
	return answered
}

func (r *behindRig) takePlaces() {
	for range cap(r.s.direct.slots) {
		r.s.direct.slots <- struct{}{}
	}
}

func (r *behindRig) waiting() int {
	r.s.direct.mu.Lock()
	defer r.s.direct.mu.Unlock()
	waiting := 0
	for _, ask := range r.s.direct.unasked {
		waiting += ask.waiting
	}
	return waiting
}

func (r *behindRig) awaitWaiting(n int) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("%d events to wait for their questions to be sent", n), func() (int, bool) {
		waiting := r.waiting()
		return waiting, waiting == n
	})
}

func (r *behindRig) streamInfos() int {
	infos := 0
	for _, request := range r.proxy.Traffic().APIRequests {
		if request.Subject == "$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket {
			infos++
		}
	}
	return infos
}

func (r *behindRig) recreateBucket() {
	r.t.Helper()
	if err := r.s.watcher.KV().Streams().DeleteKeyValue(testnats.Context(r.t), bus.CIStateBucket); err != nil {
		r.t.Fatalf("delete the bucket: %v", err)
	}
	js, err := r.conn.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	recreated := testnats.RecreateKeyValue(r.t, js, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour})
	if err := r.s.watcher.Check(); err != nil || r.s.watcher.Err() == nil {
		r.t.Fatalf("the check of the recreated bucket answered %v and left the watch's error %v, want the watch ended in an error", err, r.s.watcher.Err())
	}
	if _, err := recreated.Put("unrelated", []byte("{}")); err != nil {
		r.t.Fatalf("store a record for the next read to stop at: %v", err)
	}
}

func (r *behindRig) requireRound(n int, reads, found, failed float64) map[string]any {
	r.t.Helper()
	lines := testwait.Until(r.t, fmt.Sprintf("%d lines %q", n, directRoundLine), func() ([]map[string]any, bool) {
		lines := warnings(r.logs, directRoundLine)
		return lines, len(lines) >= n
	})
	if line := lines[n-1]; len(lines) != n || line["level"] != "INFO" || line["reads"] != reads || line["found"] != found || line["failed"] != failed {
		r.t.Fatalf("the rounds' lines are %v, want %d, the last at INFO with %v reads, %v found, %v failed", lines, n, reads, found, failed)
	}
	return lines[n-1]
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
	if line := r.requireRound(1, 4, 2, 1); line["questions"] != 3.0 || line["from_copy"] != 0.0 {
		t.Fatalf("the round's line is %v, want 3 questions, none for the event that had ended, and no event answered from the copy", line)
	}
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
	r.recreateBucket()
	for _, step := range []func(){func() {}, r.fallBehind} {
		step()
		if err := r.send(testwait.Context(t), heldCommit); err != nil {
			t.Fatalf("an event while the copy is behind answered %v", err)
		}
	}
	r.catchUp()
	r.requireRound(1, 2, 0, 0)
}

func TestWaitingEventsTakeTheAnswerOfACopyThatFollowsAgain(t *testing.T) {
	t.Parallel()
	r := newBehindRig(t)
	r.fallBehind()
	const events = 12
	commit := func(i int) string { return fmt.Sprintf("%040x", 0xc00+i) }
	for i := range events {
		settledRecord(t, r.other, head{"acme", "widgets", "7", commit(i)}, r.fake)
	}
	r.s.clock = r.fake
	r.takePlaces()
	answered := make(chan error, events)
	for i := range events {
		go func() { answered <- r.send(t.Context(), commit(i)) }()
	}
	r.awaitWaiting(events)
	r.catchUp()
	for range events {
		if err := testwait.Receive(t, "the answer to an event that waited for a place while the copy came back", answered); err != nil {
			t.Fatalf("an event that waited while the copy came back answered %v, want it recorded", err)
		}
	}
	for i := range events {
		if st := getState(t, r.other, "acme", "widgets", "7", commit(i)); st.Checks["lint"].CheckRunID != 500 {
			t.Errorf("the event of commit %s does not stand in its record", commit(i))
		}
	}
	if taken := len(r.s.direct.slots); taken != cap(r.s.direct.slots) {
		t.Errorf("%d places are taken, want the %d that no event had", taken, cap(r.s.direct.slots))
	}
	if line := r.requireRound(1, events, events, 0); line["questions"] != 0.0 || line["from_copy"] != float64(events) {
		t.Errorf("the round's line is %v, want no question and %d events answered from the copy", line, events)
	}
}

func TestATurnThatComesAsTheCopyFollowsAsksTheStoreNothing(t *testing.T) {
	t.Parallel()
	r := newBehindRig(t)
	r.fallBehind()
	settledRecord(t, r.other, head{"acme", "widgets", "7", heldCommit}, r.fake)
	r.takePlaces()
	answered := r.ask(t.Context(), heldCommit)
	r.awaitWaiting(1)
	r.s.direct.mu.Lock()
	<-r.s.direct.slots
	testwait.Until(t, "the question to take the free place", func() (int, bool) {
		taken := len(r.s.direct.slots)
		return taken, taken == cap(r.s.direct.slots)
	})
	r.catchUp()
	r.s.direct.mu.Unlock()
	if answer := testwait.Receive(t, "the answer to the event", answered); answer.err != nil || len(answer.heads) != 1 {
		t.Fatalf("the event answered %+v, want the commit's one record", answer)
	}
	if line := r.requireRound(1, 1, 1, 0); line["questions"] != 0.0 || line["from_copy"] != 1.0 {
		t.Errorf("the round's line is %v, want no question and the event answered from the copy", line)
	}
}

func TestOneQuestionAnswersEachEventOfACommitThatWaits(t *testing.T) {
	t.Parallel()
	r := newBehindRig(t)
	r.fallBehind()
	h := head{"acme", "widgets", "7", heldCommit}
	settledRecord(t, r.other, h, r.fake)
	requireHead := func(what string, answered <-chan directAnswer) {
		t.Helper()
		if answer := testwait.Receive(t, "the answer to "+what, answered); answer.err != nil || answer.unread != nil || len(answer.heads) != 1 || answer.heads[0].Number != h.number {
			t.Fatalf("%s answered %+v, want #%s", what, answer, h.number)
		}
	}
	before := r.streamInfos()
	requireHead("an event alone", r.ask(t.Context(), h.sha))
	alone := r.streamInfos() - before
	if alone == 0 {
		t.Fatal("an event alone asked for no stream info, so the test cannot count questions")
	}

	const events = 300
	r.takePlaces()
	var answers []<-chan directAnswer
	for range events {
		answers = append(answers, r.ask(t.Context(), h.sha))
	}
	r.awaitWaiting(events)
	before = r.streamInfos()
	<-r.s.direct.slots
	for _, answered := range answers {
		requireHead("an event that waited", answered)
	}
	if sent := r.streamInfos() - before; sent != alone {
		t.Fatalf("%d events of one commit sent %d requests for the stream's info, want the %d of one question", events, sent, alone)
	}
	if free := cap(r.s.direct.slots) - len(r.s.direct.slots); free != 1 {
		t.Errorf("after the question %d places are free, want the one it took", free)
	}
	r.catchUp()
	if line := r.requireRound(1, events+1, events+1, 0); line["questions"] != 2.0 {
		t.Errorf("the round's line is %v, want 2 questions", line)
	}
}

func TestALaterEventIsNotAnsweredByAQuestionThatWasSentBeforeIt(t *testing.T) {
	t.Parallel()
	r := newBehindRig(t)
	r.fallBehind()
	early, late := head{"acme", "widgets", "7", heldCommit}, head{"acme", "widgets", "8", heldCommit}
	settledRecord(t, r.other, early, r.fake)
	lists := r.proxy.WithholdDelivery("", early.key())
	t.Cleanup(lists.Release)
	first := make(chan error, 1)
	go func() { first <- r.send(t.Context(), heldCommit) }()
	testwait.Receive(t, "the store's answer to the first event's question", lists.Held())
	settledRecord(t, r.other, late, r.fake)
	event := heldEvents()[0]
	second := make(chan error, 1)
	go func() { second <- event.record(t.Context(), r.s, heldCommit) }()
	testwait.Until(t, "the later event to send a question or to join the one before it", func() (string, bool) {
		answers, waiting := lists.Requests(), r.waiting()
		return fmt.Sprintf("%d answers held back, %d events waiting", answers, waiting), answers == 2 || waiting == 2
	})
	lists.Release()
	for name, answered := range map[string]<-chan error{"the first event": first, "the later event": second} {
		if err := testwait.Receive(t, "the answer to "+name, answered); err != nil {
			t.Fatalf("%s answered %v, want it recorded", name, err)
		}
	}
	for _, h := range []head{early, late} {
		if st := getState(t, r.other, h.owner, h.repo, h.number, h.sha); !event.stands(st) {
			t.Errorf("the later event does not stand in the record of %s, which was there before it", h.key())
		}
	}
}

func TestAnEventThatLeavesItsQuestionLeavesTheOthersTheirAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		event int
		leave func(r *behindRig, end context.CancelFunc)
		want  error
	}{
		{"the first event runs out of time", 0, func(r *behindRig, _ context.CancelFunc) { r.fake.Advance(RecordWait - time.Second) }, context.DeadlineExceeded},
		{"the first event's request ends", 0, func(_ *behindRig, end context.CancelFunc) { end() }, context.Canceled},
		{"a later event's request ends", 1, func(_ *behindRig, end context.CancelFunc) { end() }, context.Canceled},
	} {
		for when, sent := range map[string]bool{"before the question is sent": false, "while the store has the question": true} {
			t.Run(row.name+" "+when, func(t *testing.T) {
				t.Parallel()
				r := newBehindRig(t)
				r.fallBehind()
				settledRecord(t, r.other, head{"acme", "widgets", "7", heldCommit}, r.fake)
				r.s.clock = r.fake
				r.takePlaces()
				list := r.proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket, "*.*.*."+heldCommit)
				t.Cleanup(list.Release)
				var ends []context.CancelFunc
				var answers []<-chan directAnswer
				for i := range 3 {
					ctx, end := context.WithCancel(t.Context())
					t.Cleanup(end)
					ends, answers = append(ends, end), append(answers, r.ask(ctx, heldCommit))
					r.awaitWaiting(i + 1)
					if i == 0 {
						r.fake.Advance(time.Second)
					}
				}
				if sent {
					<-r.s.direct.slots
					testwait.Receive(t, "the question to the store", list.Held())
				}
				row.leave(r, ends[row.event])
				if answer := testwait.Receive(t, "the answer to the event that left", answers[row.event]); !errors.Is(answer.err, row.want) {
					t.Fatalf("the event that left answered %+v, want %v", answer, row.want)
				}
				if !sent {
					<-r.s.direct.slots
				}
				list.Release()
				for i, answered := range answers {
					if i == row.event {
						continue
					}
					if answer := testwait.Receive(t, "the answer to an event that stayed", answered); answer.err != nil || len(answer.heads) != 1 {
						t.Errorf("event %d, which stayed, answered %+v, want the commit's one record", i, answer)
					}
				}
			})
		}
	}
}

func TestAnUnreadRecordIsAnsweredToEachEventOfItsQuestion(t *testing.T) {
	t.Parallel()
	keys := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	r := newBehindRigOver(t, keys.URL())
	r.fallBehind()
	healthy, broken := head{"acme", "widgets", "7", heldCommit}, head{"acme", "widgets", "8", heldCommit}
	for _, h := range []head{healthy, broken} {
		settledRecord(t, r.other, h, r.fake)
	}
	keys.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, broken.key()), -1)
	r.takePlaces()
	var answers []<-chan directAnswer
	for range 3 {
		answers = append(answers, r.ask(t.Context(), heldCommit))
	}
	r.awaitWaiting(len(answers))
	<-r.s.direct.slots
	for i, answered := range answers {
		answer := testwait.Receive(t, "the answer to an event beside an unread record", answered)
		if answer.err != nil || !errors.Is(answer.unread, bus.ErrUnreadableSubject) || len(answer.heads) != 1 {
			t.Errorf("event %d answered %+v, want #%s and %v", i, answer, healthy.number, bus.ErrUnreadableSubject)
		}
	}
}

func TestAWaitingEventIsNotAnsweredByACopyWhoseWatchStopped(t *testing.T) {
	t.Parallel()
	r := newBehindRig(t)
	r.fallBehind()
	const events = 12
	commit := func(i int) string { return fmt.Sprintf("%040x", 0xd00+i) }
	for i := range events {
		settledRecord(t, r.other, head{"acme", "widgets", "7", commit(i)}, r.fake)
	}
	r.s.StopWatch()
	r.takePlaces()
	answered := make(chan error, events)
	for i := range events {
		go func() { answered <- r.send(t.Context(), commit(i)) }()
	}
	testwait.Until(t, "every event to wait for its question", func() (string, bool) {
		waiting, early := r.waiting(), len(answered)
		return fmt.Sprintf("%d wait and %d are answered", waiting, early), waiting == events || early > 0
	})
	if early := len(answered); early > 0 {
		t.Fatalf("%d events were answered before a question was sent, by a copy whose watch had stopped", early)
	}
	<-r.s.direct.slots
	for range events {
		if err := testwait.Receive(t, "the answer to an event whose copy has no watch", answered); err != nil {
			t.Fatalf("an event whose copy has no watch answered %v, want it recorded", err)
		}
	}
	for i := range events {
		if st := getState(t, r.other, "acme", "widgets", "7", commit(i)); st.Checks["lint"].CheckRunID != 500 {
			t.Errorf("the event of commit %s was answered and does not stand in its record", commit(i))
		}
	}
}

func TestAWaitingEventTakesTheAnswerOfACopyThatANewWatchFeeds(t *testing.T) {
	t.Parallel()
	r := newBehindRig(t)
	r.recreateBucket()
	r.other = openStore(t, r.conn, WithClock(stampsOn(t, r.fake)))
	h := head{"acme", "widgets", "7", heldCommit}
	settledRecord(t, r.other, h, r.fake)
	r.s.clock = r.fake
	r.takePlaces()
	answered := make(chan error, 1)
	go func() { answered <- r.send(t.Context(), h.sha) }()
	r.awaitWaiting(1)
	r.fallBehind()
	r.catchUp()
	if err := testwait.Receive(t, "the answer to an event that waited while a new watch began", answered); err != nil {
		t.Fatalf("an event that waited while a new watch began answered %v, want it recorded", err)
	}
	if st := getState(t, r.other, h.owner, h.repo, h.number, h.sha); st.Checks["lint"].CheckRunID != 500 {
		t.Errorf("the event does not stand in the record of %s", h.key())
	}
}

func TestAKeptJobAttemptAsksTheStoreWhileTheCopyFollows(t *testing.T) {
	t.Parallel()
	r := newBehindRig(t)
	job := contracts.JobAttempt{Owner: "acme", Repo: "widgets", SHA: heldCommit, JobID: 5002, Attempt: 2}
	list := r.proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket, "*.*.*."+job.SHA)
	t.Cleanup(list.Release)
	answered := make(chan error, 1)
	go func() {
		_, err := r.s.NoteJobAttempt(t.Context(), job)
		answered <- err
	}()
	testwait.UntilBeforeAnswer(t, "the note listed the commit's records", "the note", answered, func() (int, bool) {
		lists := list.Requests()
		return lists, lists > 0
	})
	list.Release()
	if err := testwait.Receive(t, "the note to return", answered); err != nil {
		t.Fatalf("the note answered %v, want no error", err)
	}
}

func TestKeptJobAttemptsOfTwoBucketsShareNoQuestion(t *testing.T) {
	t.Parallel()
	r := newBehindRig(t)
	settledRecord(t, r.other, head{"acme", "widgets", "7", heldCommit}, r.fake)
	state, err := r.s.kv().ReadLeadersState(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the state of the CI store's stream: %v", err)
	}
	r.takePlaces()
	look := func(made time.Time) <-chan error {
		answered := make(chan error, 1)
		go func() {
			_, _, err := r.s.headsOnLeader(t.Context(), made, "acme", "widgets", heldCommit)
			answered <- err
		}()
		return answered
	}
	notes := []struct {
		bucket   string
		answered <-chan error
		want     error
	}{
		{"the bucket", look(state.Created), nil},
		{"an older bucket", look(state.Created.Add(-time.Hour)), errKVRewatched},
	}
	r.awaitWaiting(len(notes))
	<-r.s.direct.slots
	for _, note := range notes {
		if err := testwait.Receive(t, "the last look of a note kept in "+note.bucket, note.answered); !errors.Is(err, note.want) {
			t.Errorf("the last look of a note kept in %s answered %v, want %v", note.bucket, err, note.want)
		}
	}
}

func TestAPanicOfAQuestionReachesEachEventThatWaits(t *testing.T) {
	t.Parallel()
	r := newBehindRig(t)
	r.fallBehind()
	const fault = "the store's handle is broken"
	r.s.kv = func() bus.KeyValue { panic(fault) }
	r.takePlaces()
	const events = 2
	panicked := make(chan any, events)
	for range events {
		go func() {
			defer func() { panicked <- recover() }()
			_ = r.send(t.Context(), heldCommit)
		}()
	}
	r.awaitWaiting(events)
	<-r.s.direct.slots
	for range events {
		if got := testwait.Receive(t, "the panic of the question", panicked); got != fault {
			t.Errorf("an event whose question panicked ended with the panic %v, want %q", got, fault)
		}
	}
	if free := cap(r.s.direct.slots) - len(r.s.direct.slots); free != 1 {
		t.Errorf("after the panic %d places are free, want the one that the question took", free)
	}
}
