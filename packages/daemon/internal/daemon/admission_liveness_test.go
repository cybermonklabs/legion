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

// livenessProject is the project the liveness rig's daemon runs.
const livenessProject = "LIVE"

// livenessStart is the first moment of the liveness rig's clock.
var livenessStart = time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)

// livenessRig runs admission as the daemon runs it, on a clock the test moves. Every fact goes
// through the project's fact chain (admit.Handlers: the Dispatch mirror, the workflow engine and
// admission) over a database of the rig's own, as intake.ApplyFact applies it, and the rank
// reader's loop (readDeliveryRank) and the owed pass's timer (wakeForOwedPasses) run on goroutines
// of their own. Admission, both loops and the stand-in Dispatch (livenessBoard) read one
// clocktest.Fake, so a rank read Dispatch answers late is answered when the rig moves the clock
// past it, and one it never answers holds the reader for the rest of the run. Each Dispatch event
// the rig makes up is decoded as the Dispatch consumer decodes it (intake.DecodeDispatchEvent).
//
// The rig moves the clock only while both loops are quiet (quiet), to the next moment a timer is
// armed for (runUntil), and at each moment it stops at it checks the rule a run must keep (check):
// the project never holds more slots than its cap, a root starts only where no waiting root ranks
// above it, and a slot never stands free while a root waits for longer than bound with no start.
type livenessRig struct {
	t     *testing.T
	clock *clocktest.Fake
	w     *workflowRuntime
	board *livenessBoard
	cap   int
	// bound is the longest a slot may stand free while a root waits with no root starting; zero
	// checks no bound.
	bound time.Duration
	// facts counts the facts the chain began to apply, the rig's own and both loops'.
	facts   atomic.Int64
	eventID int64
	trace   []string

	arrived []string // every root handed to Legion, in the order it arrived
	started map[string]bool
	closed  map[string]bool
	// changed is when each root arrived or last moved rank, and ranked and readAt the roots the
	// decision admission stored at the last check ranks and when Dispatch read it: a start is held
	// to the board's rank only against roots that decision ranks and neither of which changed
	// after its read (check).
	changed map[string]time.Time
	ranked  map[string]bool
	readAt  time.Time
	// stalled is when a slot last came to stand free with a root waiting and none starting, zero
	// while that is not so.
	stalled time.Time
}

// newLivenessRig boots admission with capacity slots over an empty project, with Dispatch's rank
// reads answered after latency (livenessBoard.latency) on a board each of options sets, and starts
// both loops. The run's bound is what the longest answer takes twice (one read the line change
// finds under way, which admission discards, and the read of the changed line), plus 10 s: the owed
// pass's 2 s rest before the pass that asks, the reader's first retry wait of at most 1 s, and room
// for the pass the answer runs.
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

// factCount is the first handler of the rig's chain: it counts each fact the chain begins to apply.
type factCount struct{ n *atomic.Int64 }

func (c factCount) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	c.n.Add(1)
	return intake.Result{}, nil
}

// livenessKey is the rig's issue n.
func livenessKey(n int) string { return fmt.Sprintf("%s-%d", livenessProject, n) }

// logf records what the run did at the clock's moment, for a failure to print.
func (r *livenessRig) logf(format string, args ...any) {
	r.trace = append(r.trace, fmt.Sprintf("+%s %s", r.clock.Now().Sub(livenessStart), fmt.Sprintf(format, args...)))
}

// fail ends the run with why, the run's last steps and the rank state admission stored.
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

// apply applies fact as the fact's source does, through the whole chain.
func (r *livenessRig) apply(source, id string, fact intake.Fact) {
	r.t.Helper()
	result, err := intake.ApplyFact(pg.Worker(r.t.Context(), pg.ClassSupervise), r.w.pool, source, id, fact, r.w.handlers...)
	if err != nil || result.Refusal != nil {
		r.fail("apply %s %s: refusal %+v, %v", source, id, result.Refusal, err)
	}
}

// publish applies key's Dispatch event of type typ, which changed fields, carrying the issue as
// the board holds it, as the Dispatch consumer applies a delivery of it.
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

// arrive hands a new root key, at rank, to Legion: Dispatch's event of the issue made in todo with
// the label.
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

// edit is an edit of key that changes no rank input, a title, which advances its sequence and
// leaves its rank revision.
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

// rerank moves key to rank, a change of a rank input, which advances its sequence and its rank
// revision.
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

// finish closes key, a root holding a slot, as its architect closes it (intake.CloseRoot), and the
// board shows it done.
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

// waiting is every root that arrived and has neither started nor finished, in arrival order.
func (r *livenessRig) waiting() []string {
	return slices.DeleteFunc(slices.Clone(r.arrived), func(key string) bool { return r.started[key] || r.closed[key] })
}

// holders is the roots holding a slot now, in rank order.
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

// check holds the run to its rule at the clock's moment: no more slots held than the cap; no root
// starts while a root waits that the last decision ranks above it, where neither root arrived or
// moved rank after Dispatch read that decision (an arrival waits for the next read, and a move
// reorders the line at it); and a slot stands free while a root waits no longer than bound with no
// root starting.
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

// rankState is the rank state admission stored.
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

// quiet waits until neither loop has work left at the clock's moment: each is parked at its wait,
// or the reader waits on a read Dispatch answers at a later moment or never, and no fact began and
// Dispatch was neither read nor answered while the rig looked.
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

// parked wakes a loop twice through wake, its own wake channel, and waits each time until it takes
// the wake: a loop takes one only at its wait, so its second take says the iteration the first one
// woke ended at the wait again. held says the loop waits on something the clock has not reached,
// where it takes no wake.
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

// runUntil moves the clock to at, through each moment a timer is armed for on the way, and checks
// the run at each moment it stops at once both loops are quiet.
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

// runFor is runUntil, d past the clock's moment.
func (r *livenessRig) runFor(d time.Duration) { r.runUntil(r.clock.Now().Add(d)) }

// livenessIssue is an issue as the stand-in Dispatch holds it: its rank, which the board's decision
// orders starts by, its status, its sequence, which any change advances, and its rank revision,
// which only a change of a rank input does.
type livenessIssue struct {
	title, rank, status string
	seq, revision       int64
}

// livenessBoard is the stand-in Dispatch of the liveness rig. It answers a delivery-rank read from
// the issues it holds at the moment of the read, as testrank orders them by board rank, with each
// read issue's sequence and rank revision, latency after the read on the rig's clock; a read made
// while it is silent it never answers, and while it serves no route it answers as a Dispatch with no
// delivery-rank route does.
type livenessBoard struct {
	dispatch.Client
	clock   *clocktest.Fake
	mu      sync.Mutex
	issues  map[string]*livenessIssue
	latency func() time.Duration
	silent  bool
	noRoute bool
	// reads and answers count the reads made and answered; answered is the answer of the read
	// under way, a context the clock ends at the answer's moment, or one that never ends for a
	// read made while the board is silent.
	reads, answers int
	inRead         bool
	answered       context.Context
	// afterStart, where set, runs on the reader's goroutine once the board has taken a read and
	// let its mutex go, before the reader waits for the answer: a test holds the reader there, as
	// a loaded machine can.
	afterStart func(context.Context)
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

// compare orders two keys as the board's decision orders starts: by rank, then by key.
func (b *livenessBoard) compare(x, y string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return cmp.Or(cmp.Compare(b.issues[x].rank, b.issues[y].rank), cmp.Compare(x, y))
}

// silence makes every read from now on one the board never answers.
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

// holding says the reader waits on a read the board answers at a moment the clock has not
// reached, or never.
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
		// Armed under the mutex holding reads, and asked by holding whether its moment has come:
		// the rig moves the clock as soon as holding says the reader waits, so an answer armed
		// later, or a moment read apart from its arm, could fall past a move the rig already made,
		// and holding would call the reader free while it still waits for an answer no move reaches.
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
	// A silent board's answer never ends, and its Done is nil, so only ctx ends the wait.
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

// decide is the board's decision for the read, as Dispatch's wire carries it: the ask ordered by
// board rank, each read issue's sequence, and its rank revision. The caller holds the mutex.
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
// Without the delivery-rank route, no first run starts until Dispatch serves a decision again.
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
			if noRoute {
				// The fill bound applies only once admission has a ranking it can use.
				r.bound = 0
				r.arrive(livenessKey(9), "r00")
				r.runFor(30 * time.Second)
				state := r.rankState()
				if holders, waiting := r.holders(), r.waiting(); len(holders) != 0 ||
					!slices.Equal(waiting, []string{livenessKey(1), livenessKey(2), livenessKey(3), livenessKey(4), livenessKey(9)}) ||
					state.Decision != nil || state.Unread == nil {
					r.fail("without the rank route: holders %v, waiters %v, want no starts, all five roots waiting, and the route refusal recorded", holders, waiting)
				}
				r.board.mu.Lock()
				r.board.noRoute = false
				r.board.mu.Unlock()
				r.runFor(30 * time.Second)
				if holders := r.holders(); !slices.Equal(holders, []string{livenessKey(9), livenessKey(1)}) {
					r.fail("after Dispatch serves a decision: holders %v, want %s and %s in rank order", holders, livenessKey(9), livenessKey(1))
				}
				return
			}
			r.runFor(30 * time.Second)
			if holders := r.holders(); !slices.Equal(holders, []string{livenessKey(1), livenessKey(2)}) {
				r.fail("holders after the first reads = %v, want %s and %s", holders, livenessKey(1), livenessKey(2))
			}
			r.board.silence()
			r.logf("Dispatch stops answering")
			// Once the ranked roots have started, the new root can wait with a free slot.
			r.bound = 0
			r.arrive(livenessKey(9), "r00")
			r.runFor(10 * time.Second)
			r.finish(livenessKey(1))
			r.runFor(time.Minute)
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

// runSeededAdmission runs steps of seed's events (TestAdmissionKeepsItsRuleThroughSeededEvents).
func runSeededAdmission(t *testing.T, seed uint64, steps int) {
	t.Helper()
	draw := rand.New(rand.NewPCG(seed, 0))
	longest := []time.Duration{0, 2 * time.Second, 10 * time.Second, 30 * time.Second}[draw.IntN(4)]
	capacity := 1 + draw.IntN(3)
	// The board draws each read's latency on the reader's goroutine, under its mutex, from a
	// source of its own.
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
