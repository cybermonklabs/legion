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

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type outboxLane struct {
	key     record.LaneKey
	wake    chan struct{}
	permit  <-chan struct{}
	waiting bool
}

const outboxHoldRecheck = 100 * time.Millisecond

var errOutboxRowHeld = errors.New("held by the outbox's test hold until it lets the row through")

const corePointLaneTimer supervise.TimerKind = "core_point_lane"

func (r *outbox) timers() supervise.Clock {
	if r.clock == nil {
		return supervise.RealClock{}
	}
	return r.clock
}

func (r *outbox) nowFor(kinds ...record.OutboxKind) time.Time {
	if slices.Contains(kinds, record.OutboxKindCorePoint) {
		return r.coreTime()
	}
	return r.now().UTC()
}

func (r *outbox) coreTime() time.Time {
	return r.coreNow().UTC()
}

func nudge(wake chan struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func laneBound(pool *store.Pool) int {
	return max(1, int(pool.Config().MaxConns)/2)
}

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
	r.expediteReleaseHeldStarts(ctx)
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

func (r *outbox) sweepInterval() time.Duration {
	if r.sweepEvery > 0 {
		return r.sweepEvery
	}
	return outboxLease
}

func (r *outbox) sweep(ctx context.Context) bool {
	if r.stagedSweepBlock(ctx) != nil {
		return false
	}
	var pauseErr error
	if r.refreshPause != nil {
		pauseErr = r.refreshPause(ctx)
	}
	if pauseErr != nil && ctx.Err() == nil {
		r.log.Error("pause: the outbox sweep could not read whether the project is paused; the flag keeps what it held until the next sweep", "error", pauseErr)
	}
	r.watchSendFaults(ctx)
	readAge := pauseErr == nil && r.ownerMetrics != nil
	work, err := r.readUnfinished(ctx, readAge)
	if err != nil && ctx.Err() != nil {
		return false
	}
	if err == nil || work.ageErr != nil {
		r.wakeLanes(work.lanes)
	}
	switch {
	case work.ageErr != nil:
		r.ownerMetrics.OutboxAgeReadFailed()
		r.log.Error("outbox overdue age read failed; waking the lanes already read", "error", work.ageErr)
		return false
	case err != nil:
		r.log.Error("outbox sweep failed; the next tick tries again", "error", err)
		return false
	case readAge:
		r.ownerMetrics.OutboxRan(r.now(), work.age)
	}
	return pauseErr == nil
}

// unfinishedWork is one read of the lanes with work left. ageErr set means that read answered and
// only the age did not, so its lanes are every lane the project has.
type unfinishedWork struct {
	lanes  []record.LaneKey
	age    float64
	ageErr error
}

func (r *outbox) readUnfinished(ctx context.Context, readAge bool) (unfinishedWork, error) {
	var work unfinishedWork
	options := pgx.TxOptions{AccessMode: pgx.ReadOnly}
	if readAge {
		options.IsoLevel = pgx.RepeatableRead
	}
	err := store.TransactWith(ctx, r.pool, options, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if work.lanes, err = r.records.UnfinishedLanes(ctx, tx, r.dispatchProject); err != nil || !readAge {
			return err
		}
		if work.ageErr = r.stagedAgeReadFault(ctx, tx); work.ageErr == nil {
			work.age, work.ageErr = r.records.OldestOverdueLifecycle(ctx, tx, r.dispatchProject, r.now().UTC())
		}
		return work.ageErr
	})
	return work, err
}

func (r *outbox) wakeUnfinished(ctx context.Context) {
	work, err := r.readUnfinished(ctx, false)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Error("the outbox could not read its unfinished lanes; the next sweep wakes them", "error", err)
		}
		return
	}
	r.wakeLanes(work.lanes)
}

func (r *outbox) wakeLanes(lanes []record.LaneKey) {
	for _, key := range lanes {
		r.wakeLane(key)
	}
}

func (r *outbox) wake(issue string, kind record.OutboxKind) {
	r.wakeLane(record.LaneKey{Issue: issue, Lane: record.LaneOf(kind)})
}

func (r *outbox) runsLane(lane record.OutboxLane) bool {
	return r.runs == nil || r.runs(lane)
}

func gatewayClassLaneOnly(lane record.OutboxLane) bool { return lane == record.LaneGatewayClass }

func everyLaneButGatewayClass(lane record.OutboxLane) bool { return lane != record.LaneGatewayClass }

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

func (r *outbox) runLane(ctx context.Context, lane *outboxLane) {
	defer r.wg.Done()
	ctx = pg.Worker(ctx, pg.ClassOutbox)
	kinds := record.LaneKinds(lane.key.Lane)
	if lane.key.Lane == record.LaneBoard && r.putProjectController == nil {
		kinds = slices.DeleteFunc(kinds, func(kind record.OutboxKind) bool {
			return kind == record.OutboxKindProjectControllerPublish
		})
	}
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
		drained, later, stop := r.runGranted(ctx, lane, kinds, clock, &next)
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

func (r *outbox) runGranted(ctx context.Context, lane *outboxLane, kinds []record.OutboxKind, clock supervise.Clock, next *supervise.Cancel) (drained, later, stop bool) {
	defer r.permits.release()
	if ctx.Err() != nil {
		return false, false, true
	}
	select {
	case <-lane.wake:
	default:
	}
	drained, now := r.drain(ctx, lane.key.Issue, kinds)
	if ctx.Err() != nil {
		return false, false, true
	}
	if *next != nil {
		(*next).Stop()
		*next = nil
	}
	if drained {
		at, ok, err := r.nextDue(ctx, lane.key.Issue, kinds, now)
		switch {
		case err != nil:
			r.log.Error("outbox lane could not read when its issue is next due; it waits for a wake or the sweep",
				"issue", lane.key.Issue, "lane", lane.key.Lane, "error", err)
			drained = false
		case ok:
			later = true
			wake := func() { r.wakeLaneTimer(lane) }
			if held, test := r.coreClock.(supervise.KindClock); test && lane.key.Lane == record.LaneCorePoint {
				*next = held.AtKind(corePointLaneTimer, at, wake)
			} else {
				*next = clock.AfterFunc(at.Sub(now), wake)
			}
		}
	}
	return drained, later, false
}

func (r *outbox) drain(ctx context.Context, issue string, kinds []record.OutboxKind) (drained bool, now time.Time) {
	for {
		now = r.nowFor(kinds...)
		rows, err := r.listDue(ctx, issue, kinds, now)
		if err != nil {
			if ctx.Err() == nil {
				r.log.Error("outbox lane could not list its due rows; it waits for a wake or the sweep", "issue", issue, "kinds", kinds, "error", err)
			}
			return false, now
		}
		if len(rows) == 0 {
			return true, now
		}
		for _, row := range rows {
			if ctx.Err() != nil {
				return false, now
			}
			if err := r.runRow(ctx, row); err != nil {
				return false, now
			}
		}
	}
}

func (r *outbox) listDue(ctx context.Context, issue string, kinds []record.OutboxKind, now time.Time) ([]record.OutboxRow, error) {
	var rows []record.OutboxRow
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = r.records.DueRows(ctx, tx, r.dispatchProject, issue, kinds, now)
		return err
	}); err != nil {
		return nil, err
	}
	return rows, nil
}

func (r *outbox) nextDue(ctx context.Context, issue string, kinds []record.OutboxKind, now time.Time) (time.Time, bool, error) {
	var at time.Time
	var ok bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		at, ok, err = r.records.NextDue(ctx, tx, issue, kinds, now)
		return err
	}); err != nil {
		return time.Time{}, false, err
	}
	return at, ok, nil
}

func (r *outbox) runRow(ctx context.Context, listed record.OutboxRow) error {
	if r.hold != nil && r.hold(listed) {
		now := r.nowFor(listed.Kind)
		nextAt, cause := now.Add(outboxHoldRecheck), errOutboxRowHeld
		if limit, ok := r.deferral(listed.Kind, now); ok {
			nextAt = limit.until
			cause = fmt.Errorf("deferred until %s behind row %d's GitHub rate limit: %w", limit.until.Format(time.RFC3339), limit.row, limit.err)
		}
		if err := r.deferAt(ctx, listed, nextAt, cause); err != nil {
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
		return nil
	}
	if limit, ok := r.deferral(row.Kind, r.now().UTC()); ok {
		cause := fmt.Errorf("deferred until %s behind row %d's GitHub rate limit: %w", limit.until.Format(time.RFC3339), limit.row, limit.err)
		if err := r.deferAt(ctx, row, limit.until, cause); err != nil {
			r.log.Error("outbox row deferral not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
		}
		return nil
	}
	if r.releaseHolds(row) {
		r.holdForRelease(ctx, row)
		return nil
	}
	renewal := r.renewLease(pg.Worker(ctx, pg.ClassOutbox), row, now)
	err := r.stagedExecute(ctx, row)
	ended := r.nowFor(row.Kind)
	if leaseUntil := renewal.stop(); ended.After(leaseUntil) {
		r.log.Warn("outbox row ran past its lease; its finish or retry fences on the token, and a drop of its issue's catch-ups keeps a catch-up naming kept decisions while its claim stands",
			"row", row.ID, "kind", row.Kind, "issue", row.Issue, "lease_until", leaseUntil, "ended", ended)
	}
	settleCtx, cancel := settleContext(ctx)
	defer cancel()
	r.settle(settleCtx, row, err)
	return nil
}

func (r *outbox) releaseHolds(row record.OutboxRow) bool {
	if !r.release.held() {
		return false
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return false
	}
	return record.HeldByProjectRelease(payload, r.release.ownRound())
}

func (r *outbox) holdForRelease(ctx context.Context, row record.OutboxRow) {
	held := record.ReleaseHoldText(row.ID, errProjectReleased.Error())
	level := slog.LevelDebug
	if row.LastError != held {
		level = slog.LevelInfo
	}
	r.logWait(ctx, level, row, held)
	nextAt := r.now().UTC().Add(releaseHoldSpacing)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.settleSendFault(ctx, tx, row, nil); err != nil {
			return err
		}
		return r.records.HoldOutbox(ctx, tx, row.ID, row.LeaseToken, nextAt, held)
	}); err != nil {
		r.log.Error("outbox row hold not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
	}
}

func (r *outbox) expediteReleaseHeldStarts(ctx context.Context) {
	if !r.runsLane(record.LaneOf(record.OutboxKindSupervise)) {
		return
	}
	write, cancel := context.WithTimeout(ctx, outboxSettleTimeout)
	defer cancel()
	var due int64
	if err := store.TransactScoped(write, r.pool, "make due the starts a project release held", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		due, err = r.records.ExpediteReleaseHeldStarts(ctx, tx, r.dispatchProject, errProjectReleased.Error(), r.now().UTC())
		return err
	}); err != nil {
		if ctx.Err() == nil {
			r.log.Error("outbox: the boot could not confirm that it made due the starts a project release held", "error", err)
		}
		return
	}
	if due > 0 {
		r.log.Info("outbox: the boot made due the starts a project release held", "rows", due)
	}
}

func settleContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx.Err() == nil {
		return ctx, func() {}
	}
	return context.WithTimeout(context.WithoutCancel(ctx), outboxSettleTimeout)
}

type leaseRenewal struct {
	began      time.Time
	mu         sync.Mutex
	leaseUntil time.Time
	stopped    bool
	tick       supervise.Cancel
	unrenewed  bool
	warned     map[int64]bool
}

func (l *leaseRenewal) renewed(until time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if until.After(l.leaseUntil) {
		l.leaseUntil = until
	}
}

func (l *leaseRenewal) arm(schedule func() supervise.Cancel) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return
	}
	l.tick = schedule()
}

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

func (l *leaseRenewal) unrenewedOnce() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	first := !l.unrenewed
	l.unrenewed = true
	return first
}

func (l *leaseRenewal) warnOnce(held int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.warned[held] {
		return false
	}
	l.warned[held] = true
	return true
}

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
	switch {
	case !gone:
		r.log.Warn("outbox row lease lost; the row runs on to its end and its finish or retry fences on the token", attrs...)
	case finishesItsOwnRow(row):
		r.log.Info("outbox row finished while its run goes on: a left pod's close check finishes its own row; the lane's finish then deletes nothing", attrs...)
	case row.Kind == record.OutboxKindDispatchStatus || row.Kind == record.OutboxKindNotice:
		r.log.Warn("outbox row gone while its run goes on: a newer write of its issue may have dropped it (DropStatusWrites, DropSetBacksOver for a taken sign-off, DropOutboxRows, or DropCatchUps for a catch-up naming no kept decisions; a catch-up naming kept decisions is kept while its claim stands), or another lane finished it after this lease lapsed; the run's finish or retry fences on the token", attrs...)
	default:
		r.log.Warn("outbox row gone while its run goes on: another lane finished it after this lease lapsed; the run's finish or retry fences on the token", attrs...)
	}
}

func finishesItsOwnRow(row record.OutboxRow) bool {
	return row.Kind == record.OutboxKindIssueBundle
}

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
