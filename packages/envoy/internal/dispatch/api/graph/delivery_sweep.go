package graph

import (
	"context"

	"fmt"
	"log/slog"

	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"

	"github.com/sjawhar/envoy/poolguard"
)

const deliverySweepWorkers = 4

func (s *Server) SendOwedSideQuestions(ctx context.Context, owed []string) (wait func()) {
	if len(owed) == 0 || apiMoveCore.SweepStopped(ctx) {
		return func() {}
	}
	slog.Info("dispatch: resume side questions a process left owed", "questions", len(owed))
	workers := min(deliverySweepWorkers, len(owed))
	pending := make(chan string, workers)
	ready := make(chan struct{}, workers)
	var sends sync.WaitGroup
	for range workers {
		ready <- struct{}{}
		sends.Go(func() {
			for definitionID := range pending {
				if !apiMoveCore.SweepStopped(ctx) {
					worker, err := poolguard.ForConcurrentRead(ctx)
					if err == nil {
						err = s.ResumeSideQuestion(worker, context.WithoutCancel(worker), definitionID)
					}
					if err := core.SweepPassError(ctx, err); err != nil {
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
		  and created_at < now() - $1::interval and `+core.SideQuestionSendable("$2::interval")+`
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

func (s *Server) OweSideQuestionsAgain(ctx context.Context) error {
	if core.SweepStopped(ctx) {
		return nil
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, core.OweSideQuestionsAgainSQL)
	if err != nil {
		return fmt.Errorf("owe again the side questions an older release settled unsent: %w", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("owe again the side questions an older release settled unsent: %w", err)
	}
	if len(owed) > 0 {
		slog.Info("dispatch: owe again side questions an older release settled unsent within their intent day", "definitions", owed)
	}
	return nil
}

var lapsedSideQuestion = apiMoveCore.SideQuestionClaimable + ` and (agent_answer is not null or (created_at + $1::interval <= now() and ` +
	apiMoveCore.SideQuestionUnavailableEnded + `))`

func (s *Server) SettleLapsedSideQuestions(ctx context.Context) error {
	var answered, unsent []string
	defer func() {
		if len(answered) > 0 {
			slog.Info("dispatch: settled side questions that an answer reached", "definitions", answered)
		}
		if len(unsent) > 0 {
			slog.Info("dispatch: settled side questions unsent, their wait ended", "definitions", unsent)
		}
	}()
	for !core.SweepStopped(ctx) {
		rows, err := s.Deps.Store.Pool.Query(ctx, `
			update definitions set `+core.SettleUnsentSideQuestionSet+`
			where `+lapsedSideQuestion+` and id in (
				select id from definitions
				where `+lapsedSideQuestion+`
				order by created_at
				limit $2
			)
			returning id::text, agent_answer is not null`, core.IntervalOf(core.SideQuestionWait), s.SweepBatchSize(), core.IntervalOf(core.SideQuestionClaimBound))
		if err != nil {
			return fmt.Errorf("settle the side questions nothing sends any more: %w", err)
		}
		var id string
		var reached bool
		settled := 0
		_, err = pgx.ForEachRow(rows, []any{&id, &reached}, func() error {
			settled++
			if reached {
				answered = append(answered, id)
			} else {
				unsent = append(unsent, id)
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("settle the side questions nothing sends any more: %w", err)
		}
		if settled < s.SweepBatchSize() {
			break
		}
	}
	return nil
}
