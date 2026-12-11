package sandbox

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var _ runtime.MemoryKillReportWaiter = (*Runtime)(nil)

const memoryKillLifetime = 24 * time.Hour

// memoryKillQueues owns reports independently of launcher sessions. A token's predecessor and
// replacement share a queue, so a reconnect cannot overtake a report already received. Only tokens
// with pending reports have an entry or a worker. ctx and clock are set before runtime startup
// exposes its resolver; direct launcher tests use the constructor's background lifetime and clock.
type memoryKillQueues struct {
	ctx              context.Context
	clock            clock.Clock
	guardKilled      runtime.MemoryGuardKilled
	controllerKilled runtime.ControllerMemoryGuardKilled
	log              *slog.Logger

	mu      sync.Mutex
	pending map[claim.Token]*memoryKillQueue
	workers sync.WaitGroup
}

// A linked queue appends and removes reports without copying the waiting reports. All links and
// heads are protected by memoryKillQueues.mu; one worker alone delivers a queue's head.
type memoryKillQueue struct {
	head, tail *pendingMemoryKill
}

type pendingMemoryKill struct {
	issue     string
	token     claim.Token
	podUID    string
	report    shimwire.LauncherMemoryKill
	expiresAt time.Time
	attempt   int
	next      *pendingMemoryKill
}

func newMemoryKillQueues(killed runtime.MemoryGuardKilled, controllerKilled runtime.ControllerMemoryGuardKilled, log *slog.Logger) memoryKillQueues {
	return memoryKillQueues{ctx: context.Background(), clock: clock.Real(), guardKilled: killed, controllerKilled: controllerKilled, log: log}
}

// WaitMemoryKillReports waits for this runtime's lifetime to end and for every pending kill-report
// worker to finish, including its loss warnings. The daemon calls it after cancelling the runtime,
// even if boot failed before Observe began. The join has no timeout. The normal serving path has
// an outer stop budget, but early boot cleanup joins synchronously without that bound.
func (r *Runtime) WaitMemoryKillReports() {
	q := &r.launchers.memoryKills
	<-q.ctx.Done()
	// An enqueue can have read a live context just before cancellation. Let it finish its
	// check/Add critical section before Wait: no enqueue can add a worker after this barrier.
	q.mu.Lock()
	q.mu.Unlock()
	q.workers.Wait()
}

func (q *memoryKillQueues) enqueue(issue string, token claim.Token, podUID string, report shimwire.LauncherMemoryKill) {
	item := &pendingMemoryKill{issue: issue, token: token, podUID: podUID, report: report,
		expiresAt: q.clock.Now().Add(memoryKillLifetime)}
	q.mu.Lock()
	if err := q.ctx.Err(); err != nil {
		q.mu.Unlock()
		q.lost(item, err)
		return
	}
	if queue := q.pending[token]; queue != nil {
		queue.tail.next, queue.tail = item, item
		q.mu.Unlock()
		return
	}
	queue := &memoryKillQueue{head: item, tail: item}
	if q.pending == nil {
		q.pending = make(map[claim.Token]*memoryKillQueue)
	}
	q.pending[token] = queue
	q.workers.Add(1)
	q.mu.Unlock()
	go q.run(token, queue)
}

func (q *memoryKillQueues) run(token claim.Token, queue *memoryKillQueue) {
	defer q.workers.Done()
	q.mu.Lock()
	for queue.head != nil {
		item := queue.head
		q.mu.Unlock()
		q.deliver(item)
		q.mu.Lock()
		queue.head = item.next
		item.next = nil
	}
	delete(q.pending, token)
	if len(q.pending) == 0 {
		q.pending = nil
	}
	q.mu.Unlock()
}

func (q *memoryKillQueues) deliver(item *pendingMemoryKill) {
	// The deadline was fixed at arrival, not when this report reached the queue's head. It
	// bounds both the backoff and an in-flight call, and inherits the daemon's cancellation.
	ctx, cancel := q.clock.WithDeadline(q.ctx, item.expiresAt)
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			q.lost(item, err)
			return
		}
		if !q.clock.Now().Before(item.expiresAt) {
			q.lost(item, context.DeadlineExceeded)
			return
		}
		calling, stop := q.clock.WithTimeout(ctx, apiTimeout)
		if err := calling.Err(); err != nil {
			stop()
			q.lost(item, err)
			return
		}
		item.attempt++
		var err error
		if item.issue == "" {
			err = q.controllerKilled(calling, item.token, item.podUID, item.report)
		} else {
			err = q.guardKilled(calling, item.issue, item.token, item.podUID, item.report)
		}
		stop()
		if err == nil {
			return
		}
		q.log.Warn("launcher memory guard: kill report attempt failed",
			"issue", item.issue, "launcher", item.token, "pod", item.podUID, "guard", item.report.Guard,
			"sequence", item.report.Sequence, "pid", item.report.PID, "attempt", item.attempt, "error", err)
		if err := q.clock.Sleep(ctx, backoff.Wait(time.Second, item.attempt)); err != nil {
			q.lost(item, err)
			return
		}
	}
}

func (q *memoryKillQueues) lost(item *pendingMemoryKill, err error) {
	q.log.Warn("launcher memory guard: pending kill report lost at daemon shutdown or 24-hour expiry",
		"issue", item.issue, "launcher", item.token, "pod", item.podUID, "guard", item.report.Guard,
		"sequence", item.report.Sequence, "pid", item.report.PID, "attempt", item.attempt, "error", err)
}
