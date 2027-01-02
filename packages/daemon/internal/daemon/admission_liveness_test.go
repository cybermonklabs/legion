package daemon

import (
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const livenessProject = "LIVE"

var livenessStart = time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)

type livenessRig struct {
	t       *testing.T
	clock   *readerClock
	w       *workflowRuntime
	board   *livenessBoard
	cap     int
	bound   time.Duration
	facts   atomic.Int64
	eventID int64
	trace   []string

	arrived []string
	started map[string]bool
	closed  map[string]bool
	changed map[string]time.Time
	silent  time.Time
	stalled time.Time

	ctx       context.Context
	loops     sync.WaitGroup
	rereading atomic.Bool
}

type passRead struct{}

type readerClock struct {
	*clocktest.Fake
	wakes atomic.Pointer[time.Time]
}

func (c *readerClock) Sleep(ctx context.Context, d time.Duration) error {
	at := c.Now().Add(d)
	timer := c.NewTimerAt(at)
	defer timer.Stop()
	c.wakes.Store(&at)
	defer c.wakes.Store(nil)
	select {
	case <-timer.C():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *readerClock) asleep() bool {
	at := c.wakes.Load()
	return at != nil && at.After(c.Now())
}

func (c *readerClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return c.Fake.WithTimeout(context.WithValue(ctx, passRead{}, true), d)
}

func newLivenessRig(t *testing.T, capacity int, latency, longest time.Duration, options ...func(*livenessBoard)) *livenessRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	logger := quietLogger()
	clock := &readerClock{Fake: clocktest.New(livenessStart)}
	engine := workflow.New(records, workflow.Config{Project: livenessProject, Repositories: testRepositories}, logger, workflowtest.Core)
	a := admit.New(records, engine, capacity, livenessProject, logger)
	a.UseClock(clock.Now)
	r := &livenessRig{t: t, clock: clock, cap: capacity, bound: 2*longest + 10*time.Second,
		started: map[string]bool{}, closed: map[string]bool{}, changed: map[string]time.Time{}}
	r.board = &livenessBoard{clock: clock.Fake, issues: map[string]*livenessIssue{}, latency: func() time.Duration { return latency }}
	for _, option := range options {
		option(r.board)
	}
	r.w = &workflowRuntime{pool: pool, admission: a, dispatch: r.board, dispatchProject: livenessProject, bootID: "liveness",
		log: logger, rankClock: clock, owedPasses: newOwedPassTimer(),
		handlers: append([]intake.Handler{factCount{&r.facts}}, admit.Handlers(records, livenessProject, engine, a)...)}
	r.w.owedPasses.clock = clock.Fake
	a.UseOwedPassTimer(r.w.owedPasses)
	r.w.rankWake = make(chan struct{}, 1)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := a.Reconcile(ctx, tx, nil, intake.NoBarrier(), intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatalf("boot the liveness rig: %v", err)
	}
	var cancel context.CancelFunc
	r.ctx, cancel = context.WithCancel(pg.Worker(t.Context(), pg.ClassSupervise))
	r.loops.Go(func() { r.w.wakeForOwedPasses(r.ctx) })
	t.Cleanup(func() {
		cancel()
		testwait.Returns(t, "the order's reader and the owed pass's loop to return after their cancel", r.loops.Wait)
	})
	return r
}

type factCount struct{ n *atomic.Int64 }

func (c factCount) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	c.n.Add(1)
	return intake.Result{}, nil
}

func livenessKey(n int) string { return fmt.Sprintf("%s-%d", livenessProject, n) }

func (r *livenessRig) logf(format string, args ...any) {
	r.trace = append(r.trace, fmt.Sprintf("+%s %s", r.clock.Now().Sub(livenessStart), fmt.Sprintf(format, args...)))
}

func (r *livenessRig) fail(format string, args ...any) {
	r.t.Helper()
	state, err := store.ReadOnly(r.t.Context(), r.w.pool, "read the liveness rig's rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return record.NewStore().RankState(ctx, tx, livenessProject)
	})
	unread := "none"
	if state.Unread != nil {
		unread = fmt.Sprintf("%q since +%s", state.Unread.Reason, state.Unread.Since.Sub(livenessStart))
	}
	reads, answers := r.board.counts()
	r.t.Fatalf("at +%s: %s\nthe order %v, unread %s (%v); Dispatch read %d times and answered %d\nlast steps:\n%s",
		r.clock.Now().Sub(livenessStart), fmt.Sprintf(format, args...), state.Decision.Keys(), unread, err, reads, answers,
		strings.Join(r.trace[max(len(r.trace)-40, 0):], "\n"))
}

func (r *livenessRig) apply(source, id string, fact intake.Fact) {
	r.t.Helper()
	result, err := intake.ApplyFact(pg.Worker(r.t.Context(), pg.ClassSupervise), r.w.pool, source, id, fact, r.w.handlers...)
	if err != nil || result.Refusal != nil {
		r.fail("apply %s %s: refusal %+v, %v", source, id, result.Refusal, err)
	}
}

func (r *livenessRig) publish(key, typ string, changed ...string) {
	r.t.Helper()
	r.publishBy(key, typ, busPerson, changed...)
}

func (r *livenessRig) publishBy(key, typ string, actor map[string]any, changed ...string) {
	r.t.Helper()
	issue := r.board.issue(key)
	r.eventID++
	raw := busEvent{ID: r.eventID, Key: key, Type: typ, Seq: issue.seq, Actor: actor, At: r.clock.Now(), Payload: map[string]any{
		"key": key, "status": issue.status, "title": issue.title, "rank": issue.rank, "labels": []string{"legion"}, "parent": nil,
		"resolved_repo": liveRepo, "changed": changed, "last_seq": issue.seq, "blocked_by": []string{}, "claim": nil,
	}}.raw()
	fact, _, err := intake.DecodeDispatchEvent(livenessProject, key, raw)
	if err != nil || fact == nil {
		r.fail("decode %s's %s: %v", key, typ, err)
	}
	r.apply("dispatch", fmt.Sprintf("dispatch-%d", r.eventID), fact)
}

func (r *livenessRig) arrive(key, rank string) {
	r.t.Helper()
	r.board.put(key, &livenessIssue{title: key, rank: rank, status: "todo", seq: 1})
	r.arrived = append(r.arrived, key)
	r.changed[key] = r.clock.Now()
	r.logf("%s arrives at rank %s", key, rank)
	r.publish(key, "issue.created")
	r.quiet()
	r.check()
}

func (r *livenessRig) edit(key string) {
	r.t.Helper()
	r.board.change(key, func(i *livenessIssue) {
		i.seq++
		i.title = fmt.Sprintf("%s, edited at seq %d", key, i.seq)
	})
	r.logf("%s's title edited", key)
	r.publish(key, "issue.updated", "title")
	r.quiet()
	r.check()
}

func (r *livenessRig) rerank(key, rank string) {
	r.t.Helper()
	r.changed[key] = r.clock.Now()
	r.board.change(key, func(i *livenessIssue) {
		i.seq++
		i.rank = rank
	})
	r.logf("%s moves to rank %s", key, rank)
	r.publish(key, "issue.updated", "rank")
	r.quiet()
	r.check()
}

func (r *livenessRig) finish(key string) {
	r.t.Helper()
	r.closed[key] = true
	r.logf("%s finishes", key)
	r.apply("api", "close-"+key, intake.CloseRoot{Issue: key, Reason: "finished"})
	r.board.change(key, func(i *livenessIssue) {
		i.seq++
		i.status = "done"
	})
	r.publishBy(key, "issue.closed", map[string]any{"kind": "session", "id": dispatch.DaemonSession(key)}, "status")
	r.quiet()
	r.check()
}

func (r *livenessRig) waiting() []string {
	return slices.DeleteFunc(slices.Clone(r.arrived), func(key string) bool { return r.started[key] || r.closed[key] })
}

func (r *livenessRig) holders() []string {
	r.t.Helper()
	keys, err := store.ReadOnly(r.t.Context(), r.w.pool, "read the liveness rig's slots", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		issues, err := record.NewStore().SlottedIssues(ctx, tx, livenessProject)
		keys := make([]string, 0, len(issues))
		for _, issue := range issues {
			keys = append(keys, issue.Key)
		}
		return keys, err
	})
	if err != nil {
		r.fail("read the slots: %v", err)
	}
	slices.SortFunc(keys, r.board.compare)
	return keys
}

func (r *livenessRig) check() {
	r.t.Helper()
	holders := r.holders()
	if len(holders) > r.cap {
		r.fail("%d roots hold a slot, %v, over the cap of %d", len(holders), holders, r.cap)
	}
	waiting := r.waiting()
	var fresh []string
	for _, key := range holders {
		if !r.started[key] {
			fresh = append(fresh, key)
		}
	}
	known := func(key string) bool {
		seen := r.changed[key].Add(r.bound)
		return seen.Before(r.clock.Now()) && (r.silent.IsZero() || seen.Before(r.silent))
	}
	for _, key := range fresh {
		for _, other := range waiting {
			if !slices.Contains(fresh, other) && known(other) && known(key) && r.board.compare(other, key) < 0 {
				r.fail("%s started while %s, which Dispatch has long ranked above it, still waits", key, other)
			}
		}
		r.started[key] = true
		r.board.change(key, func(i *livenessIssue) { i.status = "in_progress" })
		r.logf("%s starts", key)
	}
	waiting = r.waiting()
	now := r.clock.Now()
	switch free := r.cap - len(holders); {
	case free <= 0 || len(waiting) == 0:
		r.stalled = time.Time{}
	case len(fresh) > 0 || r.stalled.IsZero():
		r.stalled = now
	case now.Sub(r.stalled) > r.bound:
		r.fail("%d slots stood free from +%s with %v waiting and no root starting, past the bound of %s",
			free, r.stalled.Sub(livenessStart), waiting, r.bound)
	}
}

func (r *livenessRig) quiet() {
	r.t.Helper()
	for {
		before := r.activity()
		r.reread()
		r.passesParked()
		if r.activity() == before && (r.rereading.Load() || len(r.w.rankWake) == 0) {
			return
		}
	}
}

func (r *livenessRig) silence() {
	r.silent = r.clock.Now()
	r.board.silence()
	r.logf("Dispatch stops answering")
}

func (r *livenessRig) reread() {
	r.t.Helper()
	if !r.rereading.Load() {
		select {
		case <-r.w.rankWake:
			r.rereading.Store(true)
			r.loops.Go(func() {
				defer r.rereading.Store(false)
				r.w.readUntilOrdered(r.ctx)
			})
		default:
		}
	}
	if !testwait.Holds(testwait.Remaining(r.t), 100*time.Microsecond, func() bool {
		return !r.rereading.Load() || r.clock.asleep() || r.board.holding(false)
	}) {
		r.fail("the order's reader neither waits nor reads")
	}
}

func (r *livenessRig) activity() [3]int64 {
	reads, answers := r.board.counts()
	return [3]int64{r.facts.Load(), int64(reads), int64(answers)}
}

func (r *livenessRig) passesParked() {
	r.t.Helper()
	held := func() bool { return r.board.holding(true) }
	for range 2 {
		select {
		case r.w.owedPasses.moved <- struct{}{}:
		default:
		}
		if !testwait.Holds(testwait.Remaining(r.t), 100*time.Microsecond, func() bool { return len(r.w.owedPasses.moved) == 0 || held() }) {
			r.fail("the owed pass's timer took no wake")
		}
		if held() {
			return
		}
	}
}

func (r *livenessRig) runUntil(at time.Time) {
	r.t.Helper()
	for {
		r.quiet()
		r.check()
		next := at
		if armed := r.clock.Armed(); len(armed) > 0 && armed[0].Before(next) {
			next = armed[0]
		}
		if !next.After(r.clock.Now()) {
			return
		}
		r.clock.Set(next)
	}
}

func (r *livenessRig) runFor(d time.Duration) { r.runUntil(r.clock.Now().Add(d)) }

type livenessIssue struct {
	title, rank, status string
	seq                 int64
}

type livenessBoard struct {
	dispatch.Client
	clock          *clocktest.Fake
	mu             sync.Mutex
	issues         map[string]*livenessIssue
	latency        func() time.Duration
	silent         bool
	noRoute        bool
	revision       int64
	reads, answers int
	held           map[bool]heldRead
}

type heldRead struct{ asked, answered context.Context }

func (b *livenessBoard) put(key string, issue *livenessIssue) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.issues[key] = issue
	b.revision++
}

func (b *livenessBoard) change(key string, edit func(*livenessIssue)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	edit(b.issues[key])
	b.revision++
}

func (b *livenessBoard) issue(key string) livenessIssue {
	b.mu.Lock()
	defer b.mu.Unlock()
	return *b.issues[key]
}

func (b *livenessBoard) compare(x, y string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return cmp.Or(cmp.Compare(b.issues[x].rank, b.issues[y].rank), cmp.Compare(x, y))
}

func (b *livenessBoard) silence() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.silent = true
}

func (b *livenessBoard) counts() (reads, answers int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reads, b.answers
}

func (b *livenessBoard) holding(pass bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	read, held := b.held[pass]
	return held && read.asked.Err() == nil && read.answered.Err() == nil
}

func (b *livenessBoard) ProjectWork(ctx context.Context, project string) (issues.ProjectWork, error) {
	pass := ctx.Value(passRead{}) != nil
	b.mu.Lock()
	b.reads++
	known := make([]testrank.Issue, 0, len(b.issues))
	for key, issue := range b.issues {
		known = append(known, testrank.Issue{Key: key, Rank: issue.rank})
	}
	work, err := issues.ProjectWork{Project: project, Revision: b.revision, Keys: testrank.Keys(known)}, error(nil)
	if b.noRoute {
		work, err = issues.ProjectWork{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE"}
	}
	read := heldRead{asked: ctx, answered: context.Background()}
	if !b.silent {
		answered, stop := b.clock.WithTimeout(context.WithoutCancel(ctx), b.latency())
		defer stop()
		read.answered = answered
	}
	if b.held == nil {
		b.held = map[bool]heldRead{}
	}
	b.held[pass] = read
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.held, pass)
	}()
	select {
	case <-read.answered.Done():
	case <-ctx.Done():
		return issues.ProjectWork{}, ctx.Err()
	}
	b.mu.Lock()
	b.answers++
	b.mu.Unlock()
	return work, err
}

func TestAdmissionStartsWaitingRootsWhileUnrelatedEditsOutpaceDispatchsAnswers(t *testing.T) {
	t.Parallel()
	const latency = 20 * time.Second
	r := newLivenessRig(t, 2, latency, latency)
	for n := 1; n <= 6; n++ {
		r.arrive(livenessKey(n), fmt.Sprintf("r%02d", n))
	}
	for step := 1; step <= 72; step++ {
		r.runFor(5 * time.Second)
		if step%12 == 0 {
			if holders := r.holders(); len(holders) > 0 {
				r.finish(holders[0])
			}
		}
		if waiting := r.waiting(); len(waiting) > 0 {
			r.edit(waiting[step%len(waiting)])
		}
	}
	if waiting := r.waiting(); len(waiting) != 0 {
		r.fail("%v still wait after six minutes of a free slot each minute", waiting)
	}
}

func TestAdmissionRefillsFreedSlotsByItsOrderWhenDispatchStopsAnswering(t *testing.T) {
	t.Parallel()
	const latency = 5 * time.Second
	r := newLivenessRig(t, 2, latency, latency)
	for n := 1; n <= 6; n++ {
		r.arrive(livenessKey(n), fmt.Sprintf("r%02d", n))
	}
	r.runFor(30 * time.Second)
	if holders := r.holders(); !slices.Equal(holders, []string{livenessKey(1), livenessKey(2)}) {
		r.fail("holders after the first reads = %v, want %s and %s", holders, livenessKey(1), livenessKey(2))
	}
	r.silence()
	for range 4 {
		r.runFor(time.Minute)
		r.finish(r.holders()[0])
	}
	r.runFor(time.Minute)
	if waiting := r.waiting(); len(waiting) != 0 {
		r.fail("%v still wait after four slots came free", waiting)
	}
}

func TestARootThatArrivesAfterTheLastReadStartsInItsTurn(t *testing.T) {
	t.Parallel()
	for _, noRoute := range []bool{false, true} {
		name := map[bool]string{false: "Dispatch stops answering", true: "Dispatch has no route for the order"}[noRoute]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const latency = 5 * time.Second
			r := newLivenessRig(t, 2, latency, latency, func(b *livenessBoard) { b.noRoute = noRoute })
			for n := 1; n <= 4; n++ {
				r.arrive(livenessKey(n), fmt.Sprintf("r%02d", n))
			}
			r.runFor(30 * time.Second)
			if holders := r.holders(); !slices.Equal(holders, []string{livenessKey(1), livenessKey(2)}) {
				r.fail("holders after the first reads = %v, want %s and %s", holders, livenessKey(1), livenessKey(2))
			}
			if !noRoute {
				r.silence()
			}
			r.arrive(livenessKey(9), "r00")
			r.runFor(10 * time.Second)
			r.finish(livenessKey(1))
			r.runFor(time.Minute)
			if noRoute {
				if holders := r.holders(); !slices.Equal(holders, []string{livenessKey(9), livenessKey(2)}) {
					r.fail("holders a minute after %s finished = %v, want %s first in the order before the reader release, and %s",
						livenessKey(1), holders, livenessKey(9), livenessKey(2))
				}
				return
			}
			if holders := r.holders(); !slices.Equal(holders, []string{livenessKey(2), livenessKey(3)}) {
				r.fail("holders a minute after %s finished = %v, want %s and %s, which the order has", livenessKey(1), holders, livenessKey(2), livenessKey(3))
			}
			r.finish(livenessKey(2))
			r.runFor(time.Minute)
			if holders := r.holders(); !slices.Equal(holders, []string{livenessKey(3), livenessKey(4)}) {
				r.fail("holders a minute after %s finished = %v, want %s and %s, which the order has", livenessKey(2), holders, livenessKey(3), livenessKey(4))
			}
			r.finish(livenessKey(3))
			r.runFor(time.Minute)
			if holders := r.holders(); !slices.Equal(holders, []string{livenessKey(9), livenessKey(4)}) {
				r.fail("holders a minute after %s finished = %v, want %s, which the order does not have, and %s", livenessKey(3), holders, livenessKey(9), livenessKey(4))
			}
		})
	}
}

func TestAdmissionKeepsItsRuleThroughSeededEvents(t *testing.T) {
	t.Parallel()
	for seed := uint64(1); seed <= 8; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			runSeededAdmission(t, seed, 120)
		})
	}
}

func runSeededAdmission(t *testing.T, seed uint64, steps int) {
	t.Helper()
	draw := rand.New(rand.NewPCG(seed, 0))
	longest := []time.Duration{0, 2 * time.Second, 10 * time.Second, 30 * time.Second}[draw.IntN(4)]
	capacity := 1 + draw.IntN(3)
	answers := rand.New(rand.NewPCG(seed, 1))
	r := newLivenessRig(t, capacity, 0, longest, func(b *livenessBoard) {
		b.latency = func() time.Duration { return time.Duration(answers.Int64N(int64(longest) + 1)) }
	})
	silentFrom := steps
	if draw.IntN(2) == 0 {
		silentFrom = steps/2 + draw.IntN(steps/2)
	}
	r.logf("seed %d: cap %d, Dispatch answers each read within %s, and stops answering at step %d of %d", seed, capacity, longest, silentFrom, steps)
	ranks := map[string]bool{}
	rank := func() string {
		for {
			if drawn := fmt.Sprintf("r%04d", draw.IntN(10000)); !ranks[drawn] {
				ranks[drawn] = true
				return drawn
			}
		}
	}
	next := 0
	arrive := func() {
		next++
		r.arrive(livenessKey(next), rank())
	}
	for range 3 + draw.IntN(4) {
		arrive()
	}
	arrived := r.clock.Now()
	for step := range steps {
		r.runFor(time.Duration(draw.Int64N(int64(15 * time.Second))))
		silent := step >= silentFrom
		if step == silentFrom {
			r.runUntil(arrived.Add(r.bound))
			r.silence()
		}
		live := slices.Concat(r.waiting(), r.holders())
		switch roll := draw.IntN(100); {
		case roll < 40 && len(live) > 0:
			r.edit(live[draw.IntN(len(live))])
		case roll < 65 && len(r.holders()) > 0:
			holders := r.holders()
			r.finish(holders[draw.IntN(len(holders))])
		case roll < 80 && !silent:
			arrive()
			arrived = r.clock.Now()
		case roll < 90 && len(r.waiting()) > 0:
			waiting := r.waiting()
			r.rerank(waiting[draw.IntN(len(waiting))], rank())
		}
	}
	r.runFor(r.bound)
	if waiting, holders := r.waiting(), r.holders(); len(waiting) > 0 && len(holders) < capacity {
		r.fail("%v wait with %d of %d slots held at the end of the run", waiting, len(holders), capacity)
	}
}

func TestAdmissionStartsWhileRankMovesOutpaceDispatchsAnswers(t *testing.T) {
	t.Parallel()
	for seed := uint64(1); seed <= 4; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			const latency = 30 * time.Second
			draw := rand.New(rand.NewPCG(seed, 2))
			rank := func() string { return fmt.Sprintf("r%04d", draw.IntN(10000)) }
			r := newLivenessRig(t, 2, latency, latency)
			next := 0
			arrive := func() {
				next++
				r.arrive(livenessKey(next), rank())
			}
			for range 8 {
				arrive()
			}
			end := r.clock.Now().Add(10 * time.Minute)
			due := func() time.Time {
				return r.clock.Now().Add(20*time.Second + time.Duration(draw.Int64N(int64(20*time.Second))))
			}
			finishAt, arriveAt, finished := due(), due(), 0
			for r.clock.Now().Before(end) {
				r.runFor(2*time.Second + time.Duration(draw.Int64N(int64(4*time.Second))))
				if waiting := r.waiting(); len(waiting) > 0 {
					r.rerank(waiting[draw.IntN(len(waiting))], rank())
				}
				if holders := r.holders(); len(holders) > 0 && !r.clock.Now().Before(finishAt) {
					r.finish(holders[draw.IntN(len(holders))])
					finishAt, finished = due(), finished+1
				}
				if !r.clock.Now().Before(arriveAt) {
					arrive()
					arriveAt = due()
				}
			}
			r.runFor(r.bound)
			if started := len(r.started); started < finished+2 {
				r.fail("%d roots started over %d finishes, want each freed slot taken again", started, finished)
			}
		})
	}
}
