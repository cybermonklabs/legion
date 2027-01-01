package daemon

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

const defaultRankOrderWait = 4 * time.Second

type orderNeed int

const (
	orderUnneeded orderNeed = iota
	orderWanted
	orderRequired
)

func orderNeedOf(hint intake.IssueHint) orderNeed {
	switch hint.Kind {
	case report.TaskDependencyChangedEvent, "plan.recorded", "pull_request.finalized", "issue.pull_request_attribution_changed":
		return orderRequired
	}
	if hint.Kind == "issue.closed" || hint.Lifecycle || hint.Blockers {
		return orderRequired
	}
	return orderUnneeded
}

func (q *taskIssueQueue) readOrderFor(ctx context.Context, issue string, need orderNeed) error {
	if need == orderUnneeded || q.work.admission == nil {
		return nil
	}
	life := ctx
	if q.life != nil {
		life = pg.Worker(q.life, pg.ClassFacts)
	}
	read := q.orders.join(life, q.work.readRankOrder)
	if need == orderRequired {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-read.done:
			return read.err
		}
	}
	limit := q.work.rankReadClock().NewTimer(q.rankOrderWait)
	defer limit.Stop()
	var err error
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-read.done:
		err = read.err
	case <-limit.C():
		err = fmt.Errorf("no answer from Dispatch within %s", q.rankOrderWait)
	}
	if err != nil && ctx.Err() == nil {
		q.work.log.Warn("could not read Dispatch's committed order before an issue event, so the event is applied with the order the daemon has",
			"issue", issue, "error", err)
	}
	return ctx.Err()
}

type orderRead struct {
	done chan struct{}
	err  error
}

type orderReads struct {
	mu      sync.Mutex
	work    sync.WaitGroup
	closed  bool
	running bool
	next    *orderRead
}

func (r *orderReads) join(life context.Context, load func(context.Context) error) *orderRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		ended := &orderRead{done: make(chan struct{}), err: context.Canceled}
		close(ended.done)
		return ended
	}
	if r.next == nil {
		r.next = &orderRead{done: make(chan struct{})}
	}
	joined := r.next
	if !r.running {
		r.running = true
		r.work.Go(func() { r.run(life, load) })
	}
	return joined
}

func (r *orderReads) run(life context.Context, load func(context.Context) error) {
	for {
		r.mu.Lock()
		current := r.next
		r.next = nil
		r.running = current != nil
		r.mu.Unlock()
		if current == nil {
			return
		}
		current.err = load(life)
		close(current.done)
	}
}

func (r *orderReads) close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.work.Wait()
}
