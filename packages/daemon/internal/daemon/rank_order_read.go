package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var errOrderLate = errors.New("Dispatch did not give the order in time")

type orderReads struct {
	work  *workflowRuntime
	limit time.Duration
	gate  sharedGate

	mu     sync.Mutex
	closed bool
	onTime context.Context
	late   context.CancelFunc
	again  sync.WaitGroup
}

func newOrderReads(w *workflowRuntime, ackWait time.Duration) *orderReads {
	o := &orderReads{work: w, limit: ackWait * 4 / 5}
	o.onTime, o.late = context.WithCancel(context.Background())
	o.gate.gate = func(ctx context.Context) error { return w.readRankOrder(pg.Worker(ctx, pg.ClassFacts)) }
	return o
}

func (o *orderReads) readBefore(ctx context.Context, issues ...string) {
	if o == nil || len(issues) == 0 {
		return
	}
	if err := o.read(ctx); err != nil && ctx.Err() == nil {
		o.work.log.Warn("could not read Dispatch's committed order before a change that can free a slot or move the line, so the daemon goes by the order it has",
			"issue", strings.Join(issues, ","), "error", err)
	}
}

func (o *orderReads) read(ctx context.Context) error {
	o.mu.Lock()
	onTime := o.onTime
	o.mu.Unlock()
	if onTime.Err() != nil {
		return errOrderLate
	}
	timed, cancel := o.work.rankReadClock().WithTimeoutCause(ctx, o.limit, errOrderLate)
	defer cancel()
	waiting, leave := context.WithCancelCause(timed)
	defer leave(nil)
	defer context.AfterFunc(onTime, func() { leave(errOrderLate) })()
	err := o.gate.run(waiting)
	if errors.Is(context.Cause(waiting), errOrderLate) {
		o.passLimit(onTime)
	}
	return err
}

func (o *orderReads) passLimit(onTime context.Context) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.closed || onTime != o.onTime || onTime.Err() != nil {
		return
	}
	o.late()
	o.again.Go(o.readUntilAnswered)
}

func (o *orderReads) readUntilAnswered() {
	clock := o.work.rankReadClock()
	for o.work.life.Err() == nil {
		bounded, cancel := clock.WithTimeoutCause(o.work.life, o.limit, errOrderLate)
		err := o.gate.run(bounded)
		cancel()
		if err == nil {
			o.mu.Lock()
			o.onTime, o.late = context.WithCancel(context.Background())
			o.mu.Unlock()
			return
		}
		if clock.Sleep(o.work.life, rankRetryBase) != nil {
			return
		}
	}
}

func (o *orderReads) close() {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()
	o.again.Wait()
	o.gate.close()
}

func (w *workflowRuntime) readOrderForMovedBlockers(ctx context.Context) error {
	if w.orders == nil {
		return nil
	}
	moved, err := store.ReadOnly(ctx, w.pool, "read which blockers moved since the last admission pass", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		return w.admission.MovedBlockers(ctx, tx)
	})
	if err != nil {
		return err
	}
	w.orders.readBefore(ctx, moved...)
	return nil
}
