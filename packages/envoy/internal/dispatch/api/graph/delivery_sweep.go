package graph

import (
	"context"

	"fmt"
	"log/slog"

	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	dispatchenvoy "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"

	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const deliverySweepWorkers = 4

func (s *Server) SendOwedSideQuestions(ctx context.Context, owed []string) (wait func() error) {
	if len(owed) == 0 {
		return func() error { return nil }
	}
	if apiMoveCore.SweepStopped(ctx) {
		return func() error { return core.ErrSweepCutoff }
	}
	slog.Info("dispatch: resume side questions a process left owed", "questions", len(owed))
	workers := min(deliverySweepWorkers, len(owed))
	pending := make(chan string, workers)
	ready := make(chan struct{}, workers)
	var sends duty.Work
	var taken atomic.Int64
	for range workers {
		ready <- struct{}{}
		sends.Go(func() {
			for definitionID := range pending {
				if !apiMoveCore.SweepStopped(ctx) {
					worker, err := poolguard.ForConcurrentRead(ctx)
					if err == nil {
						err = graphkit.Of(s.Server).ResumeSideQuestion(worker, context.WithoutCancel(worker), definitionID)
					}
					failure := core.SweepPassError(ctx, err)
					if failure != nil {
						slog.Error("dispatch: resume an owed side question", "definition", definitionID, "error", failure)
					}
					if err == nil || failure != nil {
						taken.Add(1)
					}
				}
				ready <- struct{}{}
			}
		})
	}
	sends.Go(func() {
		defer close(pending)
		for _, definitionID := range owed {
			if apiMoveCore.SweepStopped(ctx) {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ready:
			}
			if apiMoveCore.SweepStopped(ctx) {
				return
			}
			pending <- definitionID
		}
	})
	return func() error {
		sends.Wait()
		if taken.Load() < int64(len(owed)) {
			return core.ErrSweepCutoff
		}
		return nil
	}
}

func (s *Server) OwedSideQuestions(ctx context.Context) ([]string, error) {
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select id::text from definitions
		where agent_answer is null and `+graphkit.SideQuestionClaimable+`
		  and created_at < now() - $1::interval and created_at + $2::interval > now()
		order by created_at
		limit $4
	`, conversationkit.IntervalOf(dispatchenvoy.CallWindow), conversationkit.IntervalOf(core.SideQuestionWait), conversationkit.IntervalOf(graphkit.SideQuestionClaimBound), conversationkit.Of(s.Server).SweepBatchSize())
	if err != nil {
		return nil, fmt.Errorf("read the owed side questions: %w", err)
	}
	questions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the owed side questions: %w", err)
	}
	return questions, nil
}

const lapsedSideQuestion = graphkit.SideQuestionClaimable + ` and (agent_answer is not null or created_at + $1::interval <= now())`

func (s *Server) SettleLapsedSideQuestions(ctx context.Context) error {
	var total int64
	defer func() {
		if total > 0 {
			slog.Info("dispatch: settled side questions whose wait ended or that an answer reached", "definitions", total)
		}
	}()
	for {
		if core.SweepStopped(ctx) {
			return core.ErrSweepCutoff
		}
		settled, err := s.Deps.Store.Pool.Exec(ctx, `
			update definitions set `+graphkit.SettleUnsentSideQuestionSet+`
			where `+lapsedSideQuestion+` and id in (
				select id from definitions
				where `+lapsedSideQuestion+`
				order by created_at
				limit $2
			)`, conversationkit.IntervalOf(core.SideQuestionWait), conversationkit.Of(s.Server).SweepBatchSize(), conversationkit.IntervalOf(graphkit.SideQuestionClaimBound))
		if err != nil {
			return fmt.Errorf("settle the side questions nothing sends any more: %w", err)
		}
		total += settled.RowsAffected()
		if settled.RowsAffected() < int64(conversationkit.Of(s.Server).SweepBatchSize()) {
			return nil
		}
	}
}
