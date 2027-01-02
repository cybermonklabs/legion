package graph

import (
	"context"

	"fmt"
	"log/slog"

	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"

	"github.com/sjawhar/envoy/poolguard"
)

const deliverySweepWorkers = 4

func (s *Server) SendOwedSideQuestions(ctx context.Context, owed []string) (wait func() error) {
	if len(owed) == 0 {
		return func() error { return nil }
	}
	if core.SweepStopped(ctx) {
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
				if !core.SweepStopped(ctx) {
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
			if core.SweepStopped(ctx) {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ready:
			}
			if core.SweepStopped(ctx) {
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
		  and created_at < now() - $1::interval and `+graphkit.SideQuestionSendable("$2::interval")+`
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

func (s *Server) OweSideQuestionsAgain(ctx context.Context) error {
	if core.SweepStopped(ctx) {
		return nil
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, graphkit.OweSideQuestionsAgainSQL)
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

var lapsedSideQuestion = graphkit.SideQuestionClaimable + ` and (agent_answer is not null or (created_at + $1::interval <= now() and ` +
	graphkit.SideQuestionUnavailableEnded + `))`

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
	for {
		if core.SweepStopped(ctx) {
			return core.ErrSweepCutoff
		}
		rows, err := s.Deps.Store.Pool.Query(ctx, `
			update definitions set `+graphkit.SettleUnsentSideQuestionSet+`
			where `+lapsedSideQuestion+` and id in (
				select id from definitions
				where `+lapsedSideQuestion+`
				order by created_at
				limit $2
			)
			returning id::text, agent_answer is not null`, conversationkit.IntervalOf(core.SideQuestionWait), conversationkit.Of(s.Server).SweepBatchSize(), conversationkit.IntervalOf(graphkit.SideQuestionClaimBound))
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
		if settled < conversationkit.Of(s.Server).SweepBatchSize() {
			return nil
		}
	}
}
