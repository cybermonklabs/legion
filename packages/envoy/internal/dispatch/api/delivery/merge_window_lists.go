package delivery

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	mergebotops "github.com/sjawhar/envoy/dispatchops/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
)

func (h mergeBotHandlers) decisions(ctx context.Context, in *mergebotops.DecisionsInput) (*mergebotops.DecisionsAnswer, error) {
	answer := &mergebotops.DecisionsAnswer{}
	return answer, h.windowDay(ctx, &in.DayInput, func(tx pgx.Tx, repo string, day time.Time) error {
		page, err := mergebotops.DecisionPaging.Open(in.Page())
		if err != nil {
			return err
		}
		events, next, total, err := resource.Read(ctx, tx, page, resource.Rows[mergeWindowDecisionEventV2]{
			Select: mergeWindowDecisionsSelect, From: mergeWindowDecisionsDay, Arguments: windowDayArguments(repo, day), Scan: scanMergeWindowDecision,
		})
		if err != nil {
			return err
		}
		answer.Body.Items, answer.Body.Next, answer.Body.Total = events, next, total
		answer.Body.RepositoryReads, err = readMergeWindowRepositoryReads(ctx, tx, repo)
		return err
	})
}

func (h mergeBotHandlers) labels(ctx context.Context, in *mergebotops.LabelsInput) (*mergebotops.LabelsAnswer, error) {
	answer := &mergebotops.LabelsAnswer{}
	return answer, h.windowDay(ctx, &in.DayInput, func(tx pgx.Tx, repo string, day time.Time) error {
		page, err := mergebotops.LabelPaging.Open(in.Page())
		if err != nil {
			return err
		}
		writes, next, total, err := resource.Read(ctx, tx, page, resource.Rows[mergeWindowLabelWriteV2]{
			Select: mergeWindowLabelsSelect, From: mergeWindowLabelsDay, Arguments: windowDayArguments(repo, day), Scan: scanMergeWindowLabelWrite,
		})
		answer.Body.Items, answer.Body.Next, answer.Body.Total = writes, next, total
		return err
	})
}

func (h mergeBotHandlers) windowDay(ctx context.Context, in *mergebotops.DayInput, read func(tx pgx.Tx, repo string, day time.Time) error) error {
	repo, day, refused := mergeBotDayOf(in.Repo, in.Day)
	if refused != nil {
		return refused
	}
	pool, err := h.server().ReadyPool()
	if err != nil {
		return err
	}
	return pool.InSnapshot(ctx, func(tx pgx.Tx) error { return read(tx, repo, day) })
}

func windowDayArguments(repo string, day time.Time) []any {
	return []any{repo, day, day.AddDate(0, 0, 1)}
}
