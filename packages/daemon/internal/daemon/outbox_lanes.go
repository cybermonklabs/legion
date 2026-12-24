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

// sweep reads the project's pause into the daemon's flag (refreshPause, decision 18 of
// dispatch://INFRA-3759) and wakes every lane of the project with a row still in the outbox
// (wakeUnfinished). A pause read that fails is logged and the flag keeps what it held: the next
// sweep reads it again, and the outbox's own claim reads the pause from the store at every row
// regardless (record's outboxPauseFree).
func (r *outbox) sweep(ctx context.Context) bool {
	if r.ownerFaults != "" && r.waitForOwnerFault(ctx, "block-outbox", "") != nil {
		return false
	}
	var pauseErr error
	if r.refreshPause != nil {
		pauseErr = r.refreshPause(ctx)
	}
	if pauseErr != nil && ctx.Err() == nil {
		r.log.Error("pause: the outbox sweep could not read whether the project is paused; the flag keeps what it held until the next sweep", "error", pauseErr)
	}
	readOverdue := pauseErr == nil && r.ownerMetrics != nil
	overdue, ok := r.wakeUnfinished(ctx, readOverdue)
	if readOverdue && ok {
		r.ownerMetrics.OutboxRan(r.now(), overdue)
	}
	return pauseErr == nil && ok
}

// wakeUnfinished wakes every lane of the project with a row still in the outbox: due, running,
// backing off or held. A lane that has nothing to run goes back to waiting, so it costs an idle
// lane one list; a lane whose rows a lapsed lease held back is the one it is for, and so is every
// lane a resume lets its held rows out on (decision 22).
func (r *outbox) wakeUnfinished(ctx context.Context, readOverdue bool) (float64, bool) {
	var lanes []record.LaneKey
	var overdue float64
	var ageErr error
	options := pgx.TxOptions{AccessMode: pgx.ReadOnly}
	if readOverdue {
		options.IsoLevel = pgx.RepeatableRead
	}
	if err := store.TransactWith(ctx, r.pool, options, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		lanes, err = r.records.UnfinishedLanes(ctx, tx, r.dispatchProject)
		if err == nil && readOverdue {
			if r.ownerFaults != "" && r.hasOwnerFault("fail-outbox-age", "") {
				_, ageErr = tx.Exec(ctx, `select 1/0`)
			} else {
				overdue, ageErr = record.OldestOverdueLifecycle(ctx, tx, r.dispatchProject, r.now().UTC())
			}
			return ageErr
		}
		return err
	}); err != nil {
		if ageErr != nil {
			r.ownerMetrics.OutboxAgeReadFailed()
		}
		if ctx.Err() != nil {
			return 0, false
		}
		if ageErr == nil {
			r.log.Error("outbox sweep failed; the next tick tries again", "error", err)
			return 0, false
		}
		// The lane read finished before the age query failed. The read-only transaction has
		// closed, so the sweep can recover those lanes without publishing a partial sample.
		r.log.Error("outbox overdue age read failed; waking the lanes already read", "error", ageErr)
	}
	for _, key := range lanes {
		r.wakeLane(key)
	}
	return overdue, ageErr == nil
}

func (r *outbox) wake(issue string, kind record.OutboxKind) {
	r.wakeLane(record.LaneKey{Issue: issue, Lane: record.LaneOf(kind)})
}

func (r *outbox) runsLane(lane record.OutboxLane) bool {
	return r.runs == nil || r.runs(lane)
}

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
		if err := r.retryAt(ctx, listed, nextAt, cause, nil); err != nil {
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
		if err := r.retryAt(ctx, row, limit.until, cause, nil); err != nil {
			r.log.Error("outbox row deferral not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
		}
		return nil
	}
	if r.releaseHolds(row) {
		r.holdForRelease(ctx, row)
		return nil
	}
	renewal := r.renewLease(pg.Worker(ctx, pg.ClassOutbox), row, now)
	var err error
	if r.ownerFaults != "" && record.LaneOf(row.Kind) == record.LaneLifecycle {
		err = r.executeOwnerFixture(ctx, row)
	} else {
		err = r.execute(ctx, row)
	}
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
	cause := fmt.Errorf("outbox row %d: %w", row.ID, errProjectReleased)
	level := slog.LevelDebug
	if row.LastError != cause.Error() {
		level = slog.LevelInfo
	}
	r.logWait(ctx, level, row, cause.Error())
	nextAt := r.now().UTC().Add(releaseHoldSpacing)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.HoldOutbox(ctx, tx, row.ID, row.LeaseToken, nextAt, cause.Error())
	}); err != nil {
		r.log.Error("outbox row hold not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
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
	if row.Kind != record.OutboxKindIssueBundle {
		return false
	}
	payload, err := record.DecodeOutboxPayload(row)
	check, ok := payload.(record.IssueWorkspaceCheck)
	return err == nil && ok && check.LeftPodClose()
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
