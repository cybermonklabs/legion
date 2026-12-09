package daemon

//ci:reads packages/daemon/internal/workflow/prfoldmodel/** TestPullRequestFoldModelCatchUpAgreesWithTheCode drives the production boot window

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestPullRequestFoldModelCatchUpAgreesWithTheCode(t *testing.T) {
	t.Parallel()
	start, next, committed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	source := &foldCatchUpSource{awaitingDispatch: &awaitingDispatch{events: []json.RawMessage{askOpened(catchUpHandout+1, "model-one"), askOpened(catchUpHandout+2, "model-two")}}, start: start}
	pool, w := catchUpRig(t, source, 0)
	root := captureRoot(phase.AwaitingPerson, &record.Awaiting{Ask: "prior-question", Since: record.EventMark{Seq: catchUpHandout}})
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutIssue(ctx, tx, root)
	})
	calls := &foldCatchUpPassCalls{next: w.admission}
	w.handlers = []intake.Handler{w.engine, calls, foldCatchUpCommit{committed: committed, next: next}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type outcome struct {
		through int64
		err     error
	}
	finished := make(chan outcome, 1)
	q := modelreplay.Quint(t)
	for _, trace := range q.Run(t, modelreplay.RunOptions{Main: "packages/daemon/internal/workflow/prfoldmodel/replay.qnt", Module: "fold_replay_catch_up", Seed: "0x626604", Traces: 1, Samples: 1, Steps: 4}) {
		modelreplay.Replay(t, trace, func(st modelreplay.State) error {
			s := foldDaemonVar(st.Vars, "s").(modelreplay.Record)
			a := s["a"].(modelreplay.Record)
			e := foldDaemonVar(st.Vars, "last").(modelreplay.Record)
			switch e["k"] {
			case "catch-up-begin":
				w.admission.HoldForCatchUp(root.Key)
				go func() {
					through, _, err := w.catchUpWindow(ctx, catchUpRoot{issue: root}, 0)
					finished <- outcome{through, err}
				}()
			case "catch-up-event":
				if a["catchUpEvents"].(interface{ Int64() int64 }).Int64() == 1 {
					close(start)
				} else {
					select {
					case next <- struct{}{}:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				select {
				case <-committed:
				case done := <-finished:
					return fmt.Errorf("window ended before its event committed: %v", done.err)
				case <-ctx.Done():
					return ctx.Err()
				}
			case "catch-up-end":
				select {
				case next <- struct{}{}:
				case <-ctx.Done():
					return ctx.Err()
				}
				select {
				case done := <-finished:
					if done.err != nil {
						return done.err
					}
					if err := w.finishCatchUp(ctx, catchUpRoot{issue: root}, done.through); err != nil {
						return err
					}
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if got, want := calls.calls.Load(), a["passes"].(interface{ Int64() int64 }).Int64(); got != want {
				return fmt.Errorf("production boot loop invoked admission %d times; model passes=%d", got, want)
			}
			return nil
		})
	}
}

// This spy observes calls the production boot loop makes, not calls made by the replay adapter.
// It always forwards to the real admission; it has no decision, record state or success fallback.
type foldCatchUpPassCalls struct {
	next  intake.Handler
	calls atomic.Int64
}

func (o *foldCatchUpPassCalls) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	o.calls.Add(1)
	return o.next.Apply(ctx, tx, fact)
}

type foldCatchUpSource struct {
	*awaitingDispatch
	start <-chan struct{}
}

func (s *foldCatchUpSource) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	select {
	case <-s.start:
		return s.awaitingDispatch.EventsAfter(ctx, key, after)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type foldCatchUpCommit struct {
	committed chan<- struct{}
	next      <-chan struct{}
}

func (o foldCatchUpCommit) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if _, ok := fact.(intake.DispatchAskOpened); ok {
		store.OnCommit(ctx, func() {
			select {
			case o.committed <- struct{}{}:
			case <-ctx.Done():
				return
			}
			select {
			case <-o.next:
			case <-ctx.Done():
			}
		})
	}
	return intake.Result{}, nil
}
