package graph

import (
	"context"

	"fmt"
	"log/slog"
	"time"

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
	twice := make([]string, 0, 2*len(owed))
	for _, definitionID := range owed {
		twice = append(twice, definitionID, definitionID)
	}
	owed = twice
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

type lapsedQuestion struct {
	ID, Session string
	Answered    bool
}

func (s *Server) SettleLapsedSideQuestions(ctx context.Context) error {
	total := 0
	defer func() {
		if total > 0 {
			slog.Info("dispatch: settled side questions whose wait ended or that an answer reached", "definitions", total)
		}
	}()
	for {
		if core.SweepStopped(ctx) {
			return core.ErrSweepCutoff
		}
		rows, err := s.Deps.Store.Pool.Query(ctx, `
			update definitions set `+graphkit.SettleUnsentSideQuestionSet+` from (
				select id as lapsed_id, coalesce(writer, '') as asked, agent_answer is not null as answered from definitions
				where `+lapsedSideQuestion+`
				order by created_at
				limit $2
			) lapsed
			where `+lapsedSideQuestion+` and id = lapsed_id
			returning id::text, asked, answered`, conversationkit.IntervalOf(core.SideQuestionWait), conversationkit.Of(s.Server).SweepBatchSize(), conversationkit.IntervalOf(graphkit.SideQuestionClaimBound))
		if err != nil {
			return fmt.Errorf("settle the side questions nothing sends any more: %w", err)
		}
		settled, err := pgx.CollectRows(rows, pgx.RowToStructByPos[lapsedQuestion])
		if err != nil {
			return fmt.Errorf("settle the side questions nothing sends any more: %w", err)
		}
		for _, question := range settled {
			if !question.Answered {
				graphkit.Of(s.Server).LogUnsentSideQuestion(question.ID, question.Session, time.Time{}, graphkit.SideQuestionWaitEnded, nil)
			}
		}
		total += len(settled)
		if len(settled) < conversationkit.Of(s.Server).SweepBatchSize() {
			return nil
		}
	}
}
