package daemon

import (
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const livenessProject = "LIVE"

const livenessBound = 10 * time.Second

var livenessStart = time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)

type livenessIssue struct {
	title, rank, status string
	eligible            bool
	seq                 int64
}

type livenessRig struct {
	t        *testing.T
	clock    *clocktest.Fake
	w        *workflowRuntime
	cap      int
	facts    atomic.Int64
	eventID  int64
	revision int64
	issues   map[string]*livenessIssue
	order    []string
	trace    []string

	arrived []string
	started map[string]bool
	closed  map[string]bool
	stalled time.Time
}

func newLivenessRig(t *testing.T, capacity int) *livenessRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	logger := quietLogger()
	clock := clocktest.New(livenessStart)
	engine := workflow.New(records, workflow.Config{Project: livenessProject, Repositories: testRepositories}, logger, workflowtest.Core)
	a := admit.New(records, engine, capacity, livenessProject, logger)
	a.UseClock(clock.Now)
	r := &livenessRig{t: t, clock: clock, cap: capacity, issues: map[string]*livenessIssue{},
		started: map[string]bool{}, closed: map[string]bool{}}
	r.w = &workflowRuntime{pool: pool, admission: a, dispatchProject: livenessProject, bootID: "liveness",
		log: logger, owedPasses: newOwedPassTimer(),
		handlers: append([]intake.Handler{factCount{&r.facts}}, admit.Handlers(records, livenessProject, engine, a)...)}
	r.w.owedPasses.clock = clock
	a.UseOwedPassTimer(r.w.owedPasses)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := a.Reconcile(ctx, tx, nil, 0, intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatalf("boot the liveness rig: %v", err)
	}
	ctx, cancel := context.WithCancel(pg.Worker(t.Context(), pg.ClassSupervise))
	var loops sync.WaitGroup
	loops.Go(func() { r.w.wakeForOwedPasses(ctx) })
	t.Cleanup(func() {
		cancel()
		testwait.Returns(t, "the owed pass's loop to return after its cancel", loops.Wait)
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
	r.t.Fatalf("at +%s: %s\ncommitted order at revision %d: %v\nlast steps:\n%s", r.clock.Now().Sub(livenessStart),
		fmt.Sprintf(format, args...), r.revision, r.order, strings.Join(r.trace[max(len(r.trace)-40, 0):], "\n"))
}

func (r *livenessRig) apply(source, id string, fact intake.Fact) {
	r.t.Helper()
	result, err := intake.ApplyFact(pg.Worker(r.t.Context(), pg.ClassSupervise), r.w.pool, source, id, fact, r.w.handlers...)
	if err != nil || result.Refusal != nil {
		r.fail("apply %s %s: refusal %+v, %v", source, id, result.Refusal, err)
	}
}

func (r *livenessRig) publish(key, typ string, payload map[string]any) {
	r.t.Helper()
	issue := r.issues[key]
	issue.seq++
	r.eventID++
	raw := busEvent{ID: r.eventID, Key: key, Type: typ, Seq: issue.seq, Actor: busPerson, At: r.clock.Now(), Payload: payload}.raw()
	fact, _, err := intake.DecodeDispatchEvent(livenessProject, key, raw)
	if err != nil || fact == nil {
		r.fail("decode %s's %s: %v", key, typ, err)
	}
	r.apply("dispatch", fmt.Sprintf("dispatch-%d", r.eventID), fact)
}

func (r *livenessRig) publishIssue(key, typ string, changed ...string) {
	r.t.Helper()
	issue := r.issues[key]
	r.publish(key, typ, map[string]any{
		"key": key, "status": issue.status, "title": issue.title, "rank": issue.rank, "labels": []string{"legion"}, "parent": nil,
		"resolved_repo": liveRepo, "changed": changed, "eligible": issue.eligible, "claim": nil,
	})
}

func (r *livenessRig) publishOrder() {
	r.t.Helper()
	var open []string
	for _, key := range r.arrived {
		if r.issues[key].status != "done" {
			open = append(open, key)
		}
	}
	slices.SortFunc(open, func(a, b string) int { return cmp.Compare(r.issues[a].rank, r.issues[b].rank) })
	if slices.Equal(open, r.order) && r.revision > 0 {
		return
	}
	r.order, r.revision = open, r.revision+1
	r.eventID++
	r.apply("dispatch", fmt.Sprintf("dispatch-%d", r.eventID),
		intake.RankOrder{Project: livenessProject, Seq: r.eventID, Revision: r.revision, Keys: slices.Clone(open)})
	r.logf("Dispatch commits the order %v at revision %d", open, r.revision)
}

func (r *livenessRig) settle() {
	r.t.Helper()
	r.quiet()
	r.check()
}

func (r *livenessRig) arrive(key, rank string, eligible bool) {
	r.t.Helper()
	r.issues[key] = &livenessIssue{title: key, rank: rank, status: "todo", eligible: eligible}
	r.arrived = append(r.arrived, key)
	r.logf("%s arrives at rank %s, eligible %t", key, rank, eligible)
	r.publishIssue(key, "issue.created")
	r.publishOrder()
	r.settle()
}

func (r *livenessRig) edit(key string) {
	r.t.Helper()
	r.issues[key].title = fmt.Sprintf("%s, edited at seq %d", key, r.issues[key].seq+1)
	r.logf("%s's title edited", key)
	r.publishIssue(key, "issue.updated", "title")
	r.settle()
}

func (r *livenessRig) rerank(key, rank string) {
	r.t.Helper()
	r.issues[key].rank = rank
	r.logf("%s moves to rank %s", key, rank)
	r.publishIssue(key, "issue.updated", "rank")
	r.publishOrder()
	r.settle()
}

func (r *livenessRig) setEligible(key string, eligible bool) {
	r.t.Helper()
	r.issues[key].eligible = eligible
	r.logf("Dispatch reports %s eligible %t", key, eligible)
	r.publish(key, "issue.eligibility_changed", map[string]any{"key": key, "eligible": eligible})
	r.settle()
}

func (r *livenessRig) finish(key string) {
	r.t.Helper()
	r.issues[key].status = "done"
	r.issues[key].seq++
	r.closed[key] = true
	r.logf("%s finishes", key)
	r.apply("api", "close-"+key, intake.CloseRoot{Issue: key, Reason: "finished"})
	r.publishOrder()
	r.settle()
}

func (r *livenessRig) waiting() []string {
	return slices.DeleteFunc(slices.Clone(r.arrived), func(key string) bool { return r.started[key] || r.closed[key] })
}

func (r *livenessRig) eligibleWaiting() []string {
	return slices.DeleteFunc(r.waiting(), func(key string) bool { return !r.issues[key].eligible })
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
	slices.Sort(keys)
	return keys
}

func (r *livenessRig) before(a, b string) bool {
	left, right := slices.Index(r.order, a), slices.Index(r.order, b)
	switch {
	case left >= 0 && right >= 0:
		return left < right
	case left >= 0 || right >= 0:
		return left >= 0
	}
	number := func(key string) int {
		n, _ := strconv.Atoi(strings.TrimPrefix(key, livenessProject+"-"))
		return n
	}
	return number(a) < number(b)
}

func (r *livenessRig) check() {
	r.t.Helper()
	holders := r.holders()
	if len(holders) > r.cap {
		r.fail("%d roots hold a slot, %v, over the cap of %d", len(holders), holders, r.cap)
	}
	var fresh []string
	for _, key := range holders {
		if !r.started[key] {
			fresh = append(fresh, key)
		}
	}
	for _, key := range fresh {
		for _, other := range r.eligibleWaiting() {
			if !slices.Contains(fresh, other) && r.before(other, key) {
				r.fail("%s started while %s, eligible and above it in the committed order, still waits", key, other)
			}
		}
	}
	for _, key := range fresh {
		r.started[key] = true
		r.issues[key].status = "in_progress"
		r.logf("%s starts", key)
	}
	now := r.clock.Now()
	switch free := r.cap - len(holders); {
	case free <= 0 || len(r.eligibleWaiting()) == 0 || len(fresh) > 0:
		r.stalled = time.Time{}
	case r.stalled.IsZero():
		r.stalled = now
	case now.Sub(r.stalled) > livenessBound:
		r.fail("%d slots stood free from +%s with %v eligible and waiting and no root starting, past %s",
			free, r.stalled.Sub(livenessStart), r.eligibleWaiting(), livenessBound)
	}
}

func (r *livenessRig) quiet() {
	r.t.Helper()
	for {
		before := r.facts.Load()
		select {
		case r.w.owedPasses.moved <- struct{}{}:
		default:
		}
		if !testwait.Holds(testwait.Remaining(r.t), 100*time.Microsecond, func() bool { return len(r.w.owedPasses.moved) == 0 }) {
			r.fail("the owed pass's timer took no wake")
		}
		if r.facts.Load() == before {
			return
		}
	}
}

func (r *livenessRig) runUntil(at time.Time) {
	r.t.Helper()
	for {
		r.settle()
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

// Work conservation under R58 and R68: through seeded arrivals, edits, finishes, board moves and
// Dispatch's eligibility changes, with the committed order published after each change, a slot
// that stands free goes to the next eligible root of the order, and nothing eligible waits while a
// slot is free at the end of the run. A blocked root holds up no root behind it.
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
	capacity := 1 + draw.IntN(3)
	r := newLivenessRig(t, capacity)
	r.logf("seed %d: cap %d", seed, capacity)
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
		r.arrive(livenessKey(next), rank(), draw.IntN(4) != 0)
	}
	for range 3 + draw.IntN(4) {
		arrive()
	}
	for range steps {
		r.runFor(time.Duration(draw.Int64N(int64(15 * time.Second))))
		open := slices.Concat(r.waiting(), r.holders())
		switch roll := draw.IntN(100); {
		case roll < 30 && len(open) > 0:
			r.edit(open[draw.IntN(len(open))])
		case roll < 50 && len(r.holders()) > 0:
			holders := r.holders()
			r.finish(holders[draw.IntN(len(holders))])
		case roll < 65:
			arrive()
		case roll < 85 && len(open) > 0:
			key := open[draw.IntN(len(open))]
			r.setEligible(key, !r.issues[key].eligible)
		case roll < 95 && len(r.waiting()) > 0:
			waiting := r.waiting()
			r.rerank(waiting[draw.IntN(len(waiting))], rank())
		}
	}
	r.runFor(livenessBound)
	if waiting, holders := r.eligibleWaiting(), r.holders(); len(waiting) > 0 && len(holders) < capacity {
		r.fail("%v eligible and waiting with %d of %d slots held at the end of the run", waiting, len(holders), capacity)
	}
	if len(r.started) == 0 {
		r.fail("no root started in the run, so the run proves nothing")
	}
}
