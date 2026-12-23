package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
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
	clock   *clocktest.Fake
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
	ranked  map[string]bool
	readAt  time.Time
	stalled time.Time
}

func newLivenessRig(t *testing.T, capacity int, latency, longest time.Duration, options ...func(*livenessBoard)) *livenessRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	logger := quietLogger()
	clock := clocktest.New(livenessStart)
	engine := workflow.New(records, workflow.Config{Project: livenessProject, Repositories: testRepositories}, logger, workflowtest.Core)
	a := admit.New(records, engine, capacity, livenessProject, logger)
	a.UseClock(clock.Now)
	r := &livenessRig{t: t, clock: clock, cap: capacity, bound: 2*longest + 10*time.Second,
		started: map[string]bool{}, closed: map[string]bool{}, changed: map[string]time.Time{}}
	r.board = &livenessBoard{clock: clock, issues: map[string]*livenessIssue{}, latency: func() time.Duration { return latency }}
	for _, option := range options {
		option(r.board)
	}
	r.w = &workflowRuntime{pool: pool, admission: a, dispatch: r.board, dispatchProject: livenessProject, bootID: "liveness",
		log: logger, rankClock: clock, owedPasses: newOwedPassTimer(),
		handlers: append([]intake.Handler{factCount{&r.facts}}, admit.Handlers(records, livenessProject, engine, a)...)}
	r.w.owedPasses.clock = clock
	a.UseOwedPassTimer(r.w.owedPasses)
	r.w.useRankWake()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := a.Reconcile(ctx, tx, nil, 0, intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatalf("boot the liveness rig: %v", err)
	}
	ctx, cancel := context.WithCancel(pg.Worker(t.Context(), pg.ClassSupervise))
	var loops sync.WaitGroup
	loops.Go(func() { r.w.readDeliveryRank(ctx) })
	loops.Go(func() { r.w.wakeForOwedPasses(ctx) })
	t.Cleanup(func() {
		cancel()
		testwait.Returns(t, "the rank reader's and the owed pass's loops to return after their cancel", loops.Wait)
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
	r.t.Fatalf("at +%s: %s\nrank state: decision stored %t, unread %s (%v); Dispatch read %d times and answered %d\nlast steps:\n%s",
		r.clock.Now().Sub(livenessStart), fmt.Sprintf(format, args...), state.Decision != nil, unread, err, reads, answers,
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
	issue := r.board.issue(key)
	r.eventID++
	raw := busEvent{ID: r.eventID, Key: key, Type: typ, Seq: issue.seq, Actor: busPerson, At: r.clock.Now(), Payload: map[string]any{
		"key": key, "status": issue.status, "title": issue.title, "rank": issue.rank, "labels": []string{"legion"}, "parent": nil,
		"resolved_repo": liveRepo, "changed": changed, "last_seq": issue.seq, "blocked_by": []string{}, "claim": nil,
		"rank_revision": issue.revision,
	}}.raw()
	fact, _, err := intake.DecodeDispatchEvent(livenessProject, key, raw)
	if err != nil || fact == nil {
		r.fail("decode %s's %s: %v", key, typ, err)
	}
	r.apply("dispatch", fmt.Sprintf("dispatch-%d", r.eventID), fact)
}

func (r *livenessRig) arrive(key, rank string) {
	r.t.Helper()
	r.board.put(key, &livenessIssue{title: key, rank: rank, status: "todo", seq: 1, revision: 1})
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
		i.revision++
		i.rank = rank
	})
	r.logf("%s moves to rank %s", key, rank)
	r.publish(key, "issue.updated", "rank")
	r.quiet()
	r.check()
}

func (r *livenessRig) finish(key string) {
	r.t.Helper()
	r.board.change(key, func(i *livenessIssue) {
		i.seq++
		i.revision++
		i.status = "done"
	})
	r.closed[key] = true
	r.logf("%s finishes", key)
	r.apply("api", "close-"+key, intake.CloseRoot{Issue: key, Reason: "finished"})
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
	settled := func(key string) bool { return r.changed[key].Before(r.readAt) }
	for _, key := range fresh {
		for _, other := range waiting {
			if !slices.Contains(fresh, other) && r.ranked[other] && settled(other) && settled(key) && r.board.compare(other, key) < 0 {
				r.fail("%s started while %s, which the decision ranks above it, still waits", key, other)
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
	case r.bound > 0 && now.Sub(r.stalled) > r.bound:
		r.fail("%d slots stood free from +%s with %v waiting and no root starting, past the bound of %s",
			free, r.stalled.Sub(livenessStart), waiting, r.bound)
	}
	r.ranked, r.readAt = map[string]bool{}, time.Time{}
	if decision := r.rankState().Decision; decision != nil {
		r.readAt = decision.ReadAt
		for _, band := range decision.Bands {
			for _, key := range slices.Concat(band.Returned, band.Starting) {
				r.ranked[key] = true
			}
		}
	}
}

func (r *livenessRig) rankState() record.RankState {
	r.t.Helper()
	state, err := store.ReadOnly(r.t.Context(), r.w.pool, "read the liveness rig's rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return record.NewStore().RankState(ctx, tx, livenessProject)
	})
	if err != nil {
		r.t.Fatalf("read the rank state: %v", err)
	}
	return state
}

func (r *livenessRig) quiet() {
	r.t.Helper()
	for {
		before := r.activity()
		r.parked("the rank reader", r.w.rankWake, r.board.holding)
		r.parked("the owed pass's timer", r.w.owedPasses.moved, func() bool { return false })
		if r.activity() == before {
			return
		}
	}
}

func (r *livenessRig) activity() [3]int64 {
	reads, answers := r.board.counts()
	return [3]int64{r.facts.Load(), int64(reads), int64(answers)}
}

func (r *livenessRig) parked(loop string, wake chan struct{}, held func() bool) {
	r.t.Helper()
	for range 2 {
		select {
		case wake <- struct{}{}:
		default:
		}
		if !testwait.Holds(testwait.Remaining(r.t), 100*time.Microsecond, func() bool { return len(wake) == 0 || held() }) {
			r.fail("%s took no wake", loop)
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
	seq, revision       int64
}

type livenessBoard struct {
	dispatch.Client
	clock          *clocktest.Fake
	mu             sync.Mutex
	issues         map[string]*livenessIssue
	latency        func() time.Duration
	silent         bool
	noRoute        bool
	reads, answers int
	inRead         bool
	answered       context.Context
	afterStart     func(context.Context)
}

func (b *livenessBoard) put(key string, issue *livenessIssue) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.issues[key] = issue
}

func (b *livenessBoard) change(key string, edit func(*livenessIssue)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	edit(b.issues[key])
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

func (b *livenessBoard) holding() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.inRead && b.answered.Err() == nil
}

func (b *livenessBoard) DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	b.mu.Lock()
	b.reads++
	answer := dispatch.DeliveryRankAnswer{Decision: b.decide(project, returned, starting, holding, waiting)}
	var err error
	if b.noRoute {
		answer, err = dispatch.DeliveryRankAnswer{}, fmt.Errorf("%w: 404 page not found", dispatch.ErrNoDeliveryRankRoute)
	}
	latency := b.latency()
	b.inRead, b.answered = true, context.Background()
	if !b.silent {
		answered, stop := b.clock.WithTimeout(context.WithoutCancel(ctx), latency)
		defer stop()
		b.answered = answered
	}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.inRead = false
	}()
	if b.afterStart != nil {
		b.afterStart(ctx)
	}
	select {
	case <-b.answered.Done():
	case <-ctx.Done():
		return dispatch.DeliveryRankAnswer{}, ctx.Err()
	}
	b.mu.Lock()
	b.answers++
	b.mu.Unlock()
	return answer, err
}

func (b *livenessBoard) decide(project string, returned, starting, holding, waiting []string) *dispatch.RankDecision {
	ask := intake.RankAsk{Project: project, Returned: returned, Starting: starting, Holding: holding, Waiting: waiting}
	d := testrank.Decision(ask, record.PriorityFirst, b.clock.Now(), func(key string) testrank.Issue {
		return testrank.Issue{Rank: b.issues[key].rank, Seq: b.issues[key].seq}
	})
	bands := make([]record.RankBand, len(d.Bands))
	for i, band := range d.Bands {
		bands[i] = record.RankBand{Band: band.Band, Returned: append([]string{}, band.Returned...), Starting: append([]string{}, band.Starting...)}
	}
	revisions := make(map[string]int64, len(d.ReadSet.Issues))
	for key := range d.ReadSet.Issues {
		revisions[key] = b.issues[key].revision
	}
	wire, err := json.Marshal(map[string]any{
		"project": d.Project, "rank_order": d.Setting, "bands": bands, "first": d.First, "holders": d.Holders,
		"read_set": d.ReadSet, "rank_revisions": map[string]any{"issues": revisions, "projects": d.ReadSet.Projects},
		"hidden_inputs": false, "read_at": d.ReadAt,
	})
	if err != nil {
		panic(err)
	}
	var decision dispatch.RankDecision
	if err := json.Unmarshal(wire, &decision); err != nil {
		panic(err)
	}
	return &decision
}

// An edit that changes no rank input, a title, of an issue the decision read leaves the decision
// current, and an answer to a read under way when such an edit comes stands, so edits that come
// faster than Dispatch answers stop no start. Here Dispatch answers each read 20 s late, a waiting
// root's title changes every 5 s, and a holder finishes each minute: each free slot takes the next
// root within the bound.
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

// Admission's own starts leave its decision current: a start adds a holder and takes an entry out of
// the line, and neither changes the order of the roots that still wait. Here Dispatch answers the
// first reads and then stops answering, and a holder finishes each minute: each free slot takes the
// next root of the decision admission holds, in that decision's order, with no further read.
func TestAdmissionRefillsFreedSlotsFromItsDecisionWhenDispatchStopsAnswering(t *testing.T) {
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
	r.board.silence()
	r.logf("Dispatch stops answering")
	for range 4 {
		r.runFor(time.Minute)
		r.finish(r.holders()[0])
	}
	r.runFor(time.Minute)
	if waiting := r.waiting(); len(waiting) != 0 {
		r.fail("%v still wait after four slots came free", waiting)
	}
}

// Only a root the last decision does not rank waits for Dispatch: a root that arrives once Dispatch
// has stopped answering has no place in that decision and waits for a read that never comes, while
// the roots the decision ranks start as slots come free, though the new root ranks above them.
// Where Dispatch serves no delivery-rank route, the line takes the order before the reader release
// instead (record.LineBeforeRank) and starts the new root first.
func TestARootTheDecisionDoesNotCoverWaitsForDispatch(t *testing.T) {
	t.Parallel()
	for _, noRoute := range []bool{false, true} {
		name := map[bool]string{false: "Dispatch stops answering", true: "Dispatch serves no delivery-rank route"}[noRoute]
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
				r.board.silence()
				r.logf("Dispatch stops answering")
				r.bound = 0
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
				r.fail("holders a minute after %s finished = %v, want %s and %s, which the decision ranks", livenessKey(1), holders, livenessKey(2), livenessKey(3))
			}
			r.finish(livenessKey(2))
			r.finish(livenessKey(3))
			r.runFor(10 * time.Minute)
			if holders, waiting := r.holders(), r.waiting(); !slices.Equal(holders, []string{livenessKey(4)}) || !slices.Equal(waiting, []string{livenessKey(9)}) {
				r.fail("holders ten minutes after the last ranked root started = %v and waiting %v, want %s holding and %s waiting for the read",
					holders, waiting, livenessKey(4), livenessKey(9))
			}
		})
	}
}

// A rank read whose reader the machine holds back once Dispatch has taken the read, before the
// reader waits for the answer, is answered when the rig's clock reaches the answer's moment. The
// rig moves its clock while the stand-in Dispatch says the reader waits on an answer the clock has
// not reached (livenessBoard.holding), so that answer must be armed on the clock by then: one armed
// later, after the rig moved the clock past its moment, leaves the reader waiting on it while the
// board says the reader is free, and the rig waiting for ever for a wake the reader cannot take.
// Here the reader is held back at each read until the board no longer says it waits, and two roots
// arrive at a cap of one: the first starts once a read is answered.
func TestARankReadTheMachineHoldsBackIsAnsweredAtItsMoment(t *testing.T) {
	t.Parallel()
	const latency = 5 * time.Second
	r := newLivenessRig(t, 1, latency, latency, func(b *livenessBoard) {
		b.afterStart = func(ctx context.Context) {
			for b.holding() && ctx.Err() == nil {
				time.Sleep(testwait.Poll)
			}
		}
	})
	r.arrive(livenessKey(1), "r01")
	r.arrive(livenessKey(2), "r02")
	r.runFor(30 * time.Second)
	if holders := r.holders(); !slices.Equal(holders, []string{livenessKey(1)}) {
		r.fail("holders after the first reads = %v, want %s", holders, livenessKey(1))
	}
}

// Seeded runs of edits of waiting and started roots that change no rank input, starts, finishes
// that return a slot, new roots, moves of a waiting root's rank, and Dispatch answering each read
// up to a seed's longest latency late, or, from a step on, never, in an order and at moments each
// seed draws. Each run keeps the rig's rule (livenessRig.check). Once Dispatch has stopped
// answering, a run makes no new root, which would wait for a read that never comes
// (TestARootTheDecisionDoesNotCoverWaitsForDispatch), and Dispatch stops only a bound after the
// last new root, which an answer has ranked by then.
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
			r.board.silence()
			r.logf("Dispatch stops answering")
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

// A stream of rank moves faster than Dispatch answers never empties the line: an answer read
// before a move is kept as the last decision with a fresh read due, and admission starts from it,
// while each move reorders the line at the next answer. Here Dispatch answers each read 30 s late,
// a waiting root moves rank every 2 to 6 s, and a holder finishes and a new root arrives about
// every half minute.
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
