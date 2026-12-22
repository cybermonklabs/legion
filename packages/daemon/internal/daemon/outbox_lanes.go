package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"

	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The outbox runs its rows on lanes. A lane is one issue's rows of one kind of work
// (record.OutboxLane names each lane and the kinds it runs), run one at a time in the order they
// are due, on a goroutine of its own that lives only while the issue has such rows. The project's
// state events (record.LaneState) are one lane more, keyed by the bare Dispatch project key that
// every state row carries as its issue, so a wake of that key and any state kind, the sweep and the
// timer start and run it as they do an issue's: its rows run one message at a time (stateEvents),
// strictly in sequence order (record's outboxInOrder). A lane is woken by the write that commits
// one of its rows (projectRecords, through pg.OnCommit), by the timer it arms for its next row
// due later, and by the sweep, which every sweepInterval lists the lanes with a row still in the
// outbox (record.Store.UnfinishedLanes) and wakes each: a row whose run ended without its finish or
// retry recorded — a lost database connection, a daemon that died mid-row — keeps its lease until
// it lapses, and the sweep after the lapse wakes its lane, which lists it due again and runs it.
// The registry lock (outbox.mu) guards only the lane map and the running flag, and is never held
// across a database call or an executor: a wake comes from inside a committed fact's hook, on the
// intake's goroutine, and the API's, and must return at once whatever a lane is doing; a lane
// blocked on GitHub must hold up nothing but its own issue.

// outboxLane is one issue's lane as the registry runs it: the goroutine that drains its due rows
// (runLane) and the one-slot wake that tells it a row of its kinds was written or came due.
type outboxLane struct {
	key     record.LaneKey
	wake    chan struct{}
	permit  <-chan struct{}
	waiting bool
}

// outboxHoldRecheck is how soon a row the test's hold defers (outbox.hold) is due again, and
// errOutboxRowHeld the last error such a row records, where no GitHub rate limit stands on the
// row's kind: a limit that stands (deferral) takes precedence, and the row is due at its end with
// the deferral behind that limit as its last error. Neither is reached in production, where
// nothing holds a row.
const outboxHoldRecheck = 100 * time.Millisecond

var errOutboxRowHeld = errors.New("held by the outbox's test hold until it lets the row through")

// A missed claim can mean the first due row was rewritten unreadable after listing.
// A caller must not use the rest of that lane's old list.
var errOutboxListStale = errors.New("outbox row was not claimed from the lane's list")

var errOutboxClaimedUnreadable = errors.New("claimed outbox row is unreadable")
var errOutboxReleaseHoldNotRecorded = errors.New("claimed outbox row was not put back by the project release")

// timers is the clock the lanes' timers are armed on: the outbox's, or the wall clock for an outbox
// a test built by hand without one.
func (r *outbox) timers() supervise.Clock {
	if r.clock == nil {
		return supervise.RealClock{}
	}
	return r.clock
}

// nowFor is the moment rows of kinds are listed, claimed, renewed and retried at: the workflow
// core's clock (coreTime) for the core-point lane, whose one kind is due at the point's runner time,
// and the wall clock (now) for every other lane, whose rows the store writes due at the database's
// now(). One lane's kinds share one clock, so a lane's list and each of its rows read the same.
func (r *outbox) nowFor(kinds ...record.OutboxKind) time.Time {
	if slices.Contains(kinds, record.OutboxKindCorePoint) {
		return r.coreTime()
	}
	return r.now().UTC()
}

// coreTime is the moment on the workflow core's clock (coreNow).
func (r *outbox) coreTime() time.Time {
	return r.coreNow().UTC()
}

// nudge wakes the one-slot channel without ever blocking: a wake already waiting is the same wake.
func nudge(wake chan struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func laneBound(pool *store.Pool) int {
	return max(1, int(pool.Config().MaxConns)/2)
}

// lanePermits queues requests in wake order. A granted channel is closed under
// mu; cancellation can therefore distinguish a queued request from a grant.
type lanePermits struct {
	mu          sync.Mutex
	bound, held int
	queue       []chan struct{}
	observe     func(int)
}

func newLanePermits(bound int) *lanePermits {
	return &lanePermits{bound: bound}
}

func (p *lanePermits) ask() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	ch := make(chan struct{})
	if p.held < p.bound {
		p.held++
		if p.observe != nil {
			p.observe(p.held)
		}
		close(ch)
	} else {
		p.queue = append(p.queue, ch)
	}
	return ch
}

func (p *lanePermits) cancel(ask <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, ch := range p.queue {
		if ch == ask {
			copy(p.queue[i:], p.queue[i+1:])
			p.queue[len(p.queue)-1] = nil
			p.queue = p.queue[:len(p.queue)-1]
			return
		}
	}
	p.releaseLocked()
}

func (p *lanePermits) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.releaseLocked()
}

func (p *lanePermits) releaseLocked() {
	if len(p.queue) == 0 {
		p.held--
		if p.observe != nil {
			p.observe(p.held)
		}
		return
	}
	next := p.queue[0]
	p.queue[0] = nil
	p.queue = p.queue[1:]
	if p.observe != nil {
		p.observe(p.held)
	}
	close(next)
}

func (p *lanePermits) running() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.held
}

// Run runs the lanes until ctx ends. It opens the registry, sweeps at once — a restart recovers
// every unfinished row, and the rows written while the outbox was not yet attached, without waiting
// for a wake — and then sweeps every sweepInterval on the clock. A sweep whose read fails (a Postgres
// restart drops the pool's connections) is logged and tried again at the next tick, so the runner
// outlives the failure instead of ending with it. Once ctx ends it closes the registry, so no wake
// starts a lane, and waits for every lane to return: a row mid-run ends and settles first
// (runRow), so the daemon's stop is a real join. Every call a lane makes to GitHub counts as the
// outbox's (callerOutbox).
func (r *outbox) Run(ctx context.Context) {
	ctx = githubrate.WithCaller(ctx, callerOutbox)
	if r.log == nil {
		r.log = slog.Default()
	}
	r.mu.Lock()
	if r.permits == nil {
		r.permits = newLanePermits(laneBound(r.pool))
		r.permits.observe = r.laneCount
	}
	r.running, r.laneCtx = true, ctx
	if r.lanes == nil {
		r.lanes = map[record.LaneKey]*outboxLane{}
	}
	r.mu.Unlock()
	clock := r.timers()
	poke := make(chan struct{}, 1)
	for {
		r.sweep(ctx)
		tick := clock.AfterFunc(r.sweepInterval(), func() { nudge(poke) })
		select {
		case <-ctx.Done():
			tick.Stop()
			r.mu.Lock()
			r.running = false
			r.mu.Unlock()
			r.wg.Wait()
			return
		case <-poke:
		}
	}
}

// sweepInterval is how often Run sweeps: the outbox's own sweepEvery, or outboxLease where it sets
// none, which is every daemon's. An interval at most outboxLease finds a lapsed lease within one
// interval of its lapse. A running row renews its lease every third of outboxLease, whatever the
// sweep's interval, so while the database answers its lease stays live; if renewals are held back
// past the lease, the sweep wakes the row's own lane, which is still running it.
func (r *outbox) sweepInterval() time.Duration {
	if r.sweepEvery > 0 {
		return r.sweepEvery
	}
	return outboxLease
}

// sweep reads the project's pause into the daemon's flag (refreshPause, decision 18 of
// dispatch://INFRA-3759) and wakes every lane of the project with a row still in the outbox
// (wakeUnfinished). A pause read that fails is logged and the flag keeps what it held: the next
// sweep reads it again, and the outbox's own claim reads the pause from the store at every row
// regardless (record's outboxPauseFree).
func (r *outbox) sweep(ctx context.Context) {
	if r.refreshPause != nil {
		if err := r.refreshPause(ctx); err != nil && ctx.Err() == nil {
			r.log.Error("pause: the outbox sweep could not read whether the project is paused; the flag keeps what it held until the next sweep", "error", err)
		}
	}
	r.wakeUnfinished(ctx)
}

// wakeUnfinished wakes every lane of the project with a row still in the outbox: due, running,
// backing off or held. A lane that has nothing to run goes back to waiting, so it costs an idle
// lane one list; a lane whose rows a lapsed lease held back is the one it is for, and so is every
// lane a resume lets its held rows out on (decision 22), and every lane a row this build cannot
// read holds, which arms no timer of its own (runGranted). The sweep forgets only
// absent lanes whose warning history has not grown since it began (unreadableRows.forget).
func (r *outbox) wakeUnfinished(ctx context.Context) {
	warnings := r.unread.loggedBefore()
	var lanes []record.LaneKey
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		lanes, err = r.records.UnfinishedLanes(ctx, tx, r.dispatchProject)
		return err
	}); err != nil {
		if ctx.Err() == nil {
			r.log.Error("outbox sweep failed; the next tick tries again", "error", err)
		}
		return
	}
	r.unread.forget(lanes, warnings)
	for _, key := range lanes {
		r.wakeLane(key)
	}
}

// wake tells the lane that runs kind for issue that a row of it was written or made due. Before
// Run and after its stop there is no lane to tell: the boot sweep finds every row then.
func (r *outbox) wake(issue string, kind record.OutboxKind) {
	r.wakeLane(record.LaneKey{Issue: issue, Lane: record.LaneOf(kind)})
}

// runsLane is whether this outbox runs lane: every lane but where runs says otherwise, which the
// boot's own runner of the gateway-class lane and the outbox attach builds beside it say, so each
// runs the lanes the other leaves (workflowRuntime.startGatewayClassLane).
func (r *outbox) runsLane(lane record.OutboxLane) bool {
	return r.runs == nil || r.runs(lane)
}

// wakeLane wakes the lane key names, starting it if it is not running. The wake is sent under the
// registry lock, where it never blocks (nudge), because a lane decides to exit under the same lock
// after finding no wake pending: a wake sent after that decision would be a wake to a lane that is
// gone, while one sent under the lock either reaches the lane before it decides or finds the lane
// already deleted and starts a new one. A new lane's wake is sent before its goroutine starts, so
// it is pending when the lane first looks: a lane that looked first would make a pass no wake asked
// for and then a second for the wake that came after, re-arming its timer and retrying a row whose
// claim just failed. A lane this runner leaves to another (runsLane) is not started here: the
// other runner's own sweep and wakes run it.
func (r *outbox) wakeLane(key record.LaneKey) {
	if !r.runsLane(key.Lane) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.running {
		return
	}
	if lane, ok := r.lanes[key]; ok {
		r.nudgeLaneLocked(lane)
		return
	}
	lane := &outboxLane{key: key, wake: make(chan struct{}, 1), permit: r.permits.ask()}
	r.lanes[key] = lane
	nudge(lane.wake)
	r.wg.Add(1)
	go r.runLane(r.laneCtx, lane)
}

// nudgeLaneLocked reserves a place when an idle lane wakes, before another
// wake can pass it. A running lane already has a permit; its wake is coalesced.
func (r *outbox) nudgeLaneLocked(lane *outboxLane) {
	if lane.waiting {
		lane.permit = r.permits.ask()
		lane.waiting = false
	}
	nudge(lane.wake)
}

func (r *outbox) wakeLaneTimer(lane *outboxLane) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running && r.lanes[lane.key] == lane {
		r.nudgeLaneLocked(lane)
	}
}

// runLane is one lane's life: drain the rows due now, arm one timer for the row due next, and
// wait for a wake. It exits once nothing is due, nothing is due later and no wake is pending — a
// lane whose only rows another runner holds exits too, and the sweep starts it again once that
// lease lapses — and once its list stops at a row this build cannot read, which the sweep looks at
// again. A lane whose list failed, or that left a due row behind on a failed claim, does not
// exit: it waits for a wake or the sweep, which comes within sweepInterval.
func (r *outbox) runLane(ctx context.Context, lane *outboxLane) {
	defer r.wg.Done()
	// Lanes run beside each other and beside the sweep, each opening transactions of its own, so
	// every lane takes a hold mark of its own for the pool (pg.Worker): on the
	// registry's one context the first lane to open a transaction would have the pool refuse
	// every other lane its first connection, while on a mark apiece a lane is refused only the
	// second connection it asks for while holding one (poolguard.ErrNestedAcquire).
	ctx = pg.Worker(ctx, pg.ClassOutbox)
	except := r.excepted()
	clock := r.timers()
	var next supervise.Cancel
	defer func() {
		if next != nil {
			next.Stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			r.permits.cancel(lane.permit)
			return
		case <-lane.permit:
		}
		drained, later, stop := r.runGranted(ctx, lane, except, clock, &next)
		if stop {
			return
		}
		r.mu.Lock()
		select {
		case <-lane.wake:
			lane.permit = r.permits.ask()
			r.mu.Unlock()
			continue
		default:
		}
		if drained && !later {
			delete(r.lanes, lane.key)
			r.mu.Unlock()
			return
		}
		lane.waiting = true
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			r.mu.Lock()
			if !lane.waiting {
				r.permits.cancel(lane.permit)
			}
			r.mu.Unlock()
			return
		case <-lane.wake:
		}
	}
}

// runGranted drains the lane once while it holds its permit. One owner releases that permit: a
// deferred release that fires on every return, so no path through this body — an added error
// return included — can leak it (TestRunGrantedReleasesItsPermitOnEveryExit). It reports whether
// the drain finished and whether a later row is now armed, and whether the lane goroutine must
// stop because ctx ended; next holds the armed timer across the loop's iterations. A drain held by
// a row this build cannot read is finished and arms nothing: no timer can make that row readable,
// and the sweep lists it again once a sweepInterval.
func (r *outbox) runGranted(ctx context.Context, lane *outboxLane, except []record.OutboxKind, clock supervise.Clock, next *supervise.Cancel) (drained, later, stop bool) {
	defer r.permits.release()
	if ctx.Err() != nil {
		return false, false, true
	}
	// The wake that brought the lane here is spent before the list, not after: a row committed
	// after the list sends another, which the lane sees, while one spent after the list would
	// make a lane whose claim just failed look again at once rather than wait for the sweep.
	select {
	case <-lane.wake:
	default:
	}
	drain, now := r.drain(ctx, lane.key, except)
	if ctx.Err() != nil {
		return false, false, true
	}
	if *next != nil {
		(*next).Stop()
		*next = nil
	}
	switch drain {
	case drainHeld:
		return true, false, false
	case drainFailed:
		return false, false, false
	}
	at, ok, err := r.nextDue(ctx, lane.key.Issue, lane.key.Lane, except, now)
	switch {
	case err != nil:
		r.log.Error("outbox lane could not read when its issue is next due; it waits for a wake or the sweep",
			"issue", lane.key.Issue, "lane", lane.key.Lane, "error", err)
		return false, false, false
	case ok:
		*next = clock.AfterFunc(at.Sub(now), func() { r.wakeLaneTimer(lane) })
		return true, true, false
	}
	return true, false, false
}

// drainOutcome is how a lane's drain ended.
type drainOutcome int

const (
	// drainFailed is a list or claim error, or a repeatedly listed row the lane cannot claim.
	drainFailed drainOutcome = iota
	// drainEmpty is a last list that found nothing due.
	drainEmpty
	// drainHeld means the lane met a row this build cannot read, on its list or after claim.
	drainHeld
)

// drain runs the lane's due rows until a list finds none: a row that ran may have made the next one
// claimable (an issue's second status write, once its first finished), so the list is repeated. It
// reads every listed row before it claims any, and runs only the rows before the first it cannot
// read (readableHead); a list that starts with such a row ends the drain held. It reports how it
// ended and the moment of the last list, which the lane's read of its next due row shares so no row
// that comes due between the two is missed by both. A list that fails is logged, and the lane
// waits for a wake or the sweep rather than exiting; so does a lane one of whose claims failed.
// A missed claim discards the rest of the list and lists again before the lane can run more.
func (r *outbox) drain(ctx context.Context, key record.LaneKey, except []record.OutboxKind) (drainOutcome, time.Time) {
	var missed int64
	for {
		now := r.nowFor(record.LaneKinds(key.Lane)...)
		rows, err := r.listDue(ctx, key.Issue, key.Lane, except, now)
		if err != nil {
			if ctx.Err() == nil {
				r.log.Error("outbox lane could not list its due rows; it waits for a wake or the sweep", "issue", key.Issue, "lane", key.Lane, "error", err)
			}
			return drainFailed, now
		}
		runs := r.readableHead(key, rows)
		if len(rows) == 0 {
			return drainEmpty, now
		}
		if len(runs) == 0 {
			return drainHeld, now
		}
		for _, row := range runs {
			if ctx.Err() != nil {
				return drainFailed, now
			}
			err := r.runRow(ctx, row)
			switch err {
			case errOutboxListStale:
				if missed == row.ID {
					// A repeatedly unclaimable row must not spin the lane.
					return drainFailed, now
				}
				missed = row.ID
			case errOutboxClaimedUnreadable, errOutboxReleaseHoldNotRecorded:
				// A re-list could omit the row while its lease is still live.
				return drainHeld, now
			case nil:
				missed = 0
				continue
			default:
				return drainFailed, now
			}
			break
		}
	}
}

// listDue is the rows of lane a lane may run at now, in their order, less the kinds of except,
// leasing none (record.Store.DueRows); issue "" is every issue of the project, lane "" every lane.
func (r *outbox) listDue(ctx context.Context, issue string, lane record.OutboxLane, except []record.OutboxKind, now time.Time) ([]record.OutboxRow, error) {
	var rows []record.OutboxRow
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = r.records.DueRows(ctx, tx, r.dispatchProject, issue, lane, except, now)
		return err
	}); err != nil {
		return nil, err
	}
	return rows, nil
}

// nextDue is when the lane's next row comes due after now, if one does (record.Store.NextDue).
func (r *outbox) nextDue(ctx context.Context, issue string, lane record.OutboxLane, except []record.OutboxKind, now time.Time) (time.Time, bool, error) {
	var at time.Time
	var ok bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		at, ok, err = r.records.NextDue(ctx, tx, issue, lane, except, now)
		return err
	}); err != nil {
		return time.Time{}, false, err
	}
	return at, ok, nil
}

// runRow claims the listed row and, if the claim is its, runs it to its settle: the effect runs
// outside every transaction with the lease renewed under it, and the finish or retry fences on the
// lease token. A row queued again during the run (record's queuedAgainMark) is freed by that
// finish rather than deleted, and the lane's drain lists it again at once. It reports a claim that
// failed, and a test hold's deferral it could not record (below). A claim that returns nothing
// can mean another lease, a new ordering constraint, or an unreadable rewrite; the caller must
// discard its remaining view of the lane. A claimed row whose kind
// spends a GitHub budget a limit still stands on (deferral) runs nothing and is retried at that
// limit's end, so it never meets the limit again. A claimed row the daemon's project release
// holds runs nothing either and is put back unrun, with no attempt counted (releaseHolds,
// holdForRelease). The settle runs even once ctx has ended: the effect ran, so what it came to is
// recorded on a bounded context of its own (outboxSettleTimeout) rather than left to run again at
// the next boot.
//
// The test hold (outbox.hold) runs on the listed row before any claim, outside every transaction,
// and takes no lease, so a held row that no other runner has leased since the list still waits: a
// read ask made while it is held finds it (record.Store.OutboxWaiting) and reuses it rather than
// queue a second read (workflow's askCloseRead). The hold's retry fences on the listed token,
// empty or a lapsed lease's, so a lease another runner took since the list is not cleared.
func (r *outbox) runRow(ctx context.Context, listed record.OutboxRow) error {
	if r.hold != nil && r.hold(listed) {
		now := r.nowFor(listed.Kind)
		nextAt, cause := now.Add(outboxHoldRecheck), errOutboxRowHeld
		if limit, ok := r.deferral(listed.Kind, now); ok {
			nextAt = limit.until
			cause = fmt.Errorf("deferred until %s behind row %d's GitHub rate limit: %w", limit.until.Format(time.RFC3339), limit.row, limit.err)
		}
		if err := r.retryAt(ctx, listed, nextAt, cause); err != nil {
			r.log.Error("outbox row hold not recorded; it waits for a wake or the sweep", "row", listed.ID, "error", err)
			return err
		}
		return nil
	}
	now := r.nowFor(listed.Kind)
	var row record.OutboxRow
	var claimed bool
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, claimed, err = r.records.ClaimRow(ctx, tx, listed.ID, now, outboxLease)
		return err
	}); err != nil {
		if ctx.Err() == nil {
			r.log.Error("outbox row claim failed", "row", listed.ID, "kind", listed.Kind, "issue", listed.Issue, "error", err)
		}
		return err
	}
	if !claimed {
		return errOutboxListStale
	}
	if limit, ok := r.deferral(row.Kind, r.now().UTC()); ok {
		cause := fmt.Errorf("deferred until %s behind row %d's GitHub rate limit: %w", limit.until.Format(time.RFC3339), limit.row, limit.err)
		if err := r.retryAt(ctx, row, limit.until, cause); err != nil {
			r.log.Error("outbox row deferral not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
		}
		return nil
	}
	if r.releaseHolds(row) {
		return r.holdForRelease(ctx, row)
	}
	// The renewal's ticks run on timer goroutines of their own (renewLease), beside the row's
	// effect, so they are a second caller of the pool and take a hold mark of their own
	// (pg.Worker). On the lane's mark a tick that came while the effect was inside
	// a transaction would be refused its connection (poolguard.ErrNestedAcquire), and three refusals in
	// a row would lapse the lease while the database answers: the row would then read as free to a
	// claim and as not running to its issue's lifecycle lane while it still runs here, and only a
	// catch-up naming kept decisions is kept from a drop of its issue's catch-ups while its claim
	// stands (record.Store.DropCatchUps). A tick that held its connection would have the row's own
	// call refused. One mark serves every tick of the row, because a tick arms the next only as it
	// ends (renewLease's tick, leaseRenewal.arm), so no two ticks of one renewal ever run together.
	// The mark is fresh for each row, so a tick still in flight when its row stops (renewOnce)
	// shares none with the next row's ticks, and it is taken here, where the lane holds no
	// connection: the claim's transaction has committed. A run that ends after the last lease its
	// renewal committed is logged once at Warn before its settle.
	renewal := r.renewLease(pg.Worker(ctx, pg.ClassOutbox), row, now)
	err := r.execute(ctx, row)
	leaseUntil := renewal.stop()
	var unreadable *outboxkit.UnreadableRowError
	if errors.As(err, &unreadable) {
		// A fresh list need not include this row until its lease expires. Stop
		// this lane without settling it or running from the old list.
		return errOutboxClaimedUnreadable
	}
	if ended := r.nowFor(row.Kind); ended.After(leaseUntil) {
		r.log.Warn("outbox row ran past its lease; its finish or retry fences on the token, and a drop of its issue's catch-ups keeps a catch-up naming kept decisions while its claim stands",
			"row", row.ID, "kind", row.Kind, "issue", row.Issue, "lease_until", leaseUntil, "ended", ended)
	}
	settleCtx, cancel := settleContext(ctx)
	defer cancel()
	r.settle(settleCtx, row, err)
	return nil
}

// releaseHolds is whether the daemon's project release holds row: while the mark is held, every
// row that would start or prompt a role waits (record.HeldByProjectRelease), and the asks of this
// process's release go, running or finished (projectRelease.ownRound): once it finished, such an
// ask meets the claim-round read and finishes without a publish (updateAsk). A row whose payload
// does not decode is left to execute, which refuses it with its own error.
func (r *outbox) releaseHolds(row record.OutboxRow) bool {
	if !r.release.held() {
		return false
	}
	payload, unreadable := record.DecodeOutboxPayload(row)
	if unreadable != nil {
		return false
	}
	return record.HeldByProjectRelease(payload, r.release.ownRound())
}

// holdForRelease puts a row the project release holds (releaseHolds) back in the outbox, unrun,
// until the daemon's next boot has ended the release. The row is due
// again after releaseHoldSpacing and keeps its attempts (record.Store.HoldOutbox): nothing of it
// was tried, and a kind that bounds its work by its attempts, as the merge-queue read bounds its
// reads of GitHub (mergeStateLadderReads), would otherwise spend that bound on the release. The
// wait is routine (errProjectReleased), so it is logged at info the first time the release holds
// the row, which is while the row's last error is not yet this wait, and at debug from then on.
// If the store does not put the row back, stop this lane: a fresh list might
// hide the row under its still-live lease.
func (r *outbox) holdForRelease(ctx context.Context, row record.OutboxRow) error {
	cause := fmt.Errorf("outbox row %d: %w", row.ID, errProjectReleased)
	level := slog.LevelDebug
	if row.LastError != cause.Error() {
		level = slog.LevelInfo
	}
	nextAt := r.now().UTC().Add(releaseHoldSpacing)
	var held bool
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = r.records.HoldOutbox(ctx, tx, row.ID, row.LeaseToken, nextAt, cause.Error())
		return err
	}); err != nil {
		r.log.Error("outbox row hold not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
		return errOutboxReleaseHoldNotRecorded
	}
	if !held {
		return errOutboxReleaseHoldNotRecorded
	}
	r.logWait(ctx, level, row, cause.Error())
	return nil
}

// settleContext is the context a row's run records what it came to on, once its effect ran: ctx
// while ctx lives, and once the daemon's stop has ended ctx, a context of its own bounded by
// outboxSettleTimeout, since a record the stop cut short would leave the row to run again at the
// next boot as though it had not.
func settleContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx.Err() == nil {
		return ctx, func() {}
	}
	return context.WithTimeout(context.WithoutCancel(ctx), outboxSettleTimeout)
}

// leaseRenewal keeps a running row's lease live (renewLease): when the run began, the last
// lease_until committed (starting at the claim's own), the tick armed next, whether the run has
// ended, and what the ticks have already said, so each is said once per run. began is set once,
// before the first tick, and read without the lock.
type leaseRenewal struct {
	began      time.Time
	mu         sync.Mutex
	leaseUntil time.Time
	stopped    bool
	tick       supervise.Cancel
	unrenewed  bool
	warned     map[int64]bool
}

// renewed records the lease_until a renewal tick committed.
func (l *leaseRenewal) renewed(until time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if until.After(l.leaseUntil) {
		l.leaseUntil = until
	}
}

// arm schedules the next tick unless the run has ended, so a tick in flight when stop is called
// re-arms nothing.
func (l *leaseRenewal) arm(schedule func() supervise.Cancel) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return
	}
	l.tick = schedule()
}

// stop ends the chain: the tick armed is cancelled, and one running re-arms nothing. It returns
// the last lease_until committed for this run (the claim's own if no renewal committed).
func (l *leaseRenewal) stop() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = true
	if l.tick != nil {
		l.tick.Stop()
	}
	return l.leaseUntil
}

func (l *leaseRenewal) ended() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stopped
}

// unrenewedOnce marks the lease found no longer the row's, under another lane's lease or with the
// row finished, and reports whether this is the first tick to find it so.
func (l *leaseRenewal) unrenewedOnce() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	first := !l.unrenewed
	l.unrenewed = true
	return first
}

// warnOnce marks the held row warned about and reports whether this is the first tick to do so.
func (l *leaseRenewal) warnOnce(held int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.warned[held] {
		return false
	}
	l.warned[held] = true
	return true
}

// renewLease starts the chain of ticks that keeps the row's lease live while it runs: every third of
// the lease each tick moves the lease a whole lease ahead. The lease can still lapse, when the
// database cannot be reached for the whole lease or when the ticks are held back past it, as in a
// process the scheduler stalls (outboxLease). A renewal that fails is logged and tried
// at the next tick; a lease found no longer the row's is logged once, and the run goes on to its
// end, since nothing cancels a row mid-effect — the finish or retry then fences on the token and
// records nothing. A lifecycle row's tick also reads the rows its issue holds behind it, and logs
// each once it has waited heldWarnAfter behind it (warnHeld): the lane runs one row at a time, so a
// row that runs long is what an operator looks at when a stop or a start of the issue does not
// happen. began is when the row's run began, the moment of its claim (runRow). row is the row as its
// claim returned it, so its lease_until is the lease the claim wrote (record.Store.ClaimRow sets one
// on every row it claims), and the renewal starts from it.
func (r *outbox) renewLease(ctx context.Context, row record.OutboxRow, began time.Time) *leaseRenewal {
	renewal := &leaseRenewal{began: began, leaseUntil: *row.LeaseUntil, warned: map[int64]bool{}}
	clock := r.timers()
	lifecycle := record.LaneOf(row.Kind) == record.LaneLifecycle
	var tick func()
	schedule := func() supervise.Cancel { return clock.AfterFunc(outboxLease/3, tick) }
	tick = func() {
		if renewal.ended() {
			return
		}
		now := r.nowFor(row.Kind)
		r.renewOnce(ctx, row, renewal, now)
		if lifecycle {
			r.warnHeld(ctx, row, renewal, now)
		}
		renewal.arm(schedule)
	}
	renewal.arm(schedule)
	return renewal
}

// renewOnce is one tick's renewal of the row's lease. A tick that was in flight when the run ended
// may find the row gone because its own settle finished it; that is no lost lease, so a renewal that
// found nothing is reported only while the run is still on. While the run is on, a tick that finds
// the lease no longer the row's says why, once per run:
//   - a row another lane leases now is a lost lease, at Warn;
//   - a row whose own effect finishes it inside its run (finishesItsOwnRow: a left pod's close
//     check) found gone is that finish, at Info;
//   - a status write or a notice found gone may have been deleted under its claim by a newer write
//     of its issue (record's DropStatusWrites, DropSetBacksOver for a taken sign-off, DropOutboxRows,
//     or DropCatchUps for a catch-up naming no kept decisions — a catch-up naming kept decisions is
//     kept while its claim stands), as well as finished by another lane after this lease lapsed, at
//     Warn, and the line names both;
//   - any other row found gone, the idle release's check included, which never finishes its own
//     row, was finished by another lane after this lease lapsed, at Warn;
//   - a row found gone whose check this build cannot read says so with the error, at Warn: no
//     claimed row is one (finishesItsOwnRow).
func (r *outbox) renewOnce(ctx context.Context, row record.OutboxRow, renewal *leaseRenewal, now time.Time) {
	var held, gone bool
	until := now.Add(outboxLease)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, gone, err = r.records.RenewOutboxLease(ctx, tx, row.ID, row.LeaseToken, until)
		return err
	}); err != nil {
		if ctx.Err() == nil {
			r.log.Warn("outbox row lease not renewed; the next tick tries again", "row", row.ID, "kind", row.Kind, "issue", row.Issue, "error", err)
		}
		return
	}
	if held {
		renewal.renewed(until)
		return
	}
	if renewal.ended() || !renewal.unrenewedOnce() {
		return
	}
	attrs := []any{"row", row.ID, "kind", row.Kind, "issue", row.Issue}
	if !gone {
		r.log.Warn("outbox row lease lost; the row runs on to its end and its finish or retry fences on the token", attrs...)
		return
	}
	finishes, err := finishesItsOwnRow(row)
	switch {
	case err != nil:
		r.log.Warn("outbox row gone while its run goes on, and this build cannot read it to say what finished it; the run's finish or retry fences on the token", append(attrs, "error", err)...)
	case finishes:
		r.log.Info("outbox row finished while its run goes on: a left pod's close check finishes its own row; the lane's finish then deletes nothing", attrs...)
	case row.Kind == record.OutboxKindDispatchStatus || row.Kind == record.OutboxKindNotice:
		r.log.Warn("outbox row gone while its run goes on: a newer write of its issue may have dropped it (DropStatusWrites, DropSetBacksOver for a taken sign-off, DropOutboxRows, or DropCatchUps for a catch-up naming no kept decisions; a catch-up naming kept decisions is kept while its claim stands), or another lane finished it after this lease lapsed; the run's finish or retry fences on the token", attrs...)
	default:
		r.log.Warn("outbox row gone while its run goes on: another lane finished it after this lease lapsed; the run's finish or retry fences on the token", attrs...)
	}
}

// finishesItsOwnRow is whether row's own effect finishes the row inside its run: a left pod's close
// check (record.IssueWorkspaceCheck.LeftPodClose: CloseRoles, or the launcher's check with Close
// where no role runs in the pod), which finishes its row in the transaction that records what it
// decided (checkLeftPodWorkspace). The idle release's check, and the launcher's check of a pod no
// claim owns, are the same kind and never do.
func finishesItsOwnRow(row record.OutboxRow) (bool, error) {
	if row.Kind != record.OutboxKindIssueBundle {
		return false, nil
	}
	payload, unreadable := record.DecodeOutboxPayload(row)
	if unreadable != nil {
		return false, fmt.Errorf("decode outbox row %d: %s", row.ID, unreadable)
	}
	check, ok := payload.(record.IssueWorkspaceCheck)
	return ok && check.LeftPodClose(), nil
}

// warnHeld is one tick's look at the lifecycle rows of the row's issue held behind it
// (record.Store.HeldRows): each that has waited heldWarnAfter behind it is logged, once per run of
// this row. The wait is counted from the later of the held row's next_at and the moment this row's
// run began: a row a project's pause held keeps the next_at it had, which can be hours old when the
// resume lets it run, and the time before this row began is no wait behind it.
func (r *outbox) warnHeld(ctx context.Context, row record.OutboxRow, renewal *leaseRenewal, now time.Time) {
	var held []record.HeldRow
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = r.records.HeldRows(ctx, tx, r.dispatchProject, row.Issue, now)
		return err
	}); err != nil {
		if ctx.Err() == nil {
			r.log.Warn("outbox held rows not read; the next tick tries again", "row", row.ID, "issue", row.Issue, "error", err)
		}
		return
	}
	for _, waiting := range held {
		if waiting.WaitsOn != row.ID {
			continue
		}
		since := waiting.NextAt
		if renewal.began.After(since) {
			since = renewal.began
		}
		waited := now.Sub(since)
		if waited < heldWarnAfter || renewal.ended() || !renewal.warnOnce(waiting.ID) {
			continue
		}
		r.log.Warn("outbox row held behind its issue's running lifecycle row",
			"row", waiting.ID, "kind", waiting.Kind, "issue", waiting.Issue, "waitsOn", row.ID, "waited", waited)
	}
}
