package graph

import (
	"context"

	"fmt"
	"log/slog"

	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	dispatchenvoy "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"

	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const deliverySweepWorkers = 4

func (s *Server) SendOwedSideQuestions(ctx context.Context, owed []string) (wait func()) {
	if len(owed) == 0 || apiMoveCore.SweepStopped(ctx) {
		return func() {}
	}
	slog.Info("dispatch: resume side questions a process left owed", "questions", len(owed))
	sending := context.WithoutCancel(ctx)
	if apiMoveCore.SweepCutoffFrom(ctx).Clock != nil {
		sending = context.WithValue(sending, apiMoveCore.SweepCutoffKey{}, apiMoveCore.SweepCutoff{})
	}
	workers := min(deliverySweepWorkers, len(owed))
	pending := make(chan string, workers)
	ready := make(chan struct{}, workers)
	var sends sync.WaitGroup
	for range workers {
		ready <- struct{}{}
		sends.Go(func() {
			for definitionID := range pending {
				if !apiMoveCore.SweepStopped(ctx) {
					worker, err := poolguard.ForConcurrentRead(sending)
					if err == nil {
						err = s.ResumeSideQuestion(worker, definitionID)
					}
					if err != nil {
						slog.Error("dispatch: resume an owed side question", "definition", definitionID, "error", err)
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
	return sends.Wait
}

func (s *Server) OwedSideQuestions(ctx context.Context) ([]string, error) {
	if core.SweepStopped(ctx) {
		return nil, nil
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select id::text from definitions
		where agent_answer is null and `+core.SideQuestionClaimable+`
		  and created_at < now() - $1::interval and created_at + $2::interval > now()
		order by created_at
		limit $4
	`, core.IntervalOf(dispatchenvoy.CallWindow), core.IntervalOf(core.SideQuestionWait), core.IntervalOf(core.SideQuestionClaimBound), s.SweepBatchSize())
	if err != nil {
		return nil, fmt.Errorf("read the owed side questions: %w", err)
	}
	questions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the owed side questions: %w", err)
	}
	return questions, nil
}

const lapsedSideQuestion = apiMoveCore.SideQuestionClaimable + ` and (agent_answer is not null or created_at + $1::interval <= now())`

func (s *Server) SettleLapsedSideQuestions(ctx context.Context) error {
	var total int64
	defer func() {
		if total > 0 {
			slog.Info("dispatch: settled side questions whose wait ended or that an answer reached", "definitions", total)
		}
	}()
	for !core.SweepStopped(ctx) {
		settled, err := s.Deps.Store.Pool.Exec(ctx, `
			update definitions set `+core.SettleUnsentSideQuestionSet+`
			where `+lapsedSideQuestion+` and id in (
				select id from definitions
				where `+lapsedSideQuestion+`
				order by created_at
				limit $2
			)`, core.IntervalOf(core.SideQuestionWait), s.SweepBatchSize(), core.IntervalOf(core.SideQuestionClaimBound))
		if err != nil {
			return fmt.Errorf("settle the side questions nothing sends any more: %w", err)
		}
		total += settled.RowsAffected()
		if settled.RowsAffected() < int64(s.SweepBatchSize()) {
			break
		}
	}
	return nil
}
