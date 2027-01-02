package delivery

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	mergebotops "github.com/sjawhar/envoy/dispatchops/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
)

func (h mergeBotHandlers) decisions(ctx context.Context, in *mergebotops.DecisionsInput) (*mergebotops.DecisionsAnswer, error) {
	answer := &mergebotops.DecisionsAnswer{}
	return answer, h.windowDay(ctx, &in.DayInput, func(tx pgx.Tx, repo string, day time.Time) error {
		page, err := mergebotops.DecisionPaging.Open(in.Address(), in.Limit)
		if err != nil {
			return err
		}
		events, next, total, err := resource.Read(ctx, tx, page, resource.Rows[windowRow[mergeWindowDecisionEventV2]]{
			Select: mergeWindowDecisionsSelect, From: mergeWindowDecisionsDay, Arguments: windowDayArguments(repo, day), Scan: scanMergeWindowDecision,
			Place: windowPlace(func(event mergeWindowDecisionEventV2) time.Time { return event.EventAt }),
		})
		if err != nil {
			return err
		}
		answer.Body.Items, answer.Body.Next, answer.Body.Total = windowRows(events), next, total
		answer.Body.RepositoryReads, err = readMergeWindowRepositoryReads(ctx, tx, repo)
		return err
	})
}

func (h mergeBotHandlers) labels(ctx context.Context, in *mergebotops.LabelsInput) (*mergebotops.LabelsAnswer, error) {
	answer := &mergebotops.LabelsAnswer{}
	return answer, h.windowDay(ctx, &in.DayInput, func(tx pgx.Tx, repo string, day time.Time) error {
		page, err := mergebotops.LabelPaging.Open(in.Address(), in.Limit)
		if err != nil {
			return err
		}
		writes, next, total, err := resource.Read(ctx, tx, page, resource.Rows[windowRow[mergeWindowLabelWriteV2]]{
			Select: mergeWindowLabelsSelect, From: mergeWindowLabelsDay, Arguments: windowDayArguments(repo, day), Scan: scanMergeWindowLabelWrite,
			Place: windowPlace(func(write mergeWindowLabelWriteV2) time.Time { return write.WrittenAt }),
		})
		answer.Body.Items, answer.Body.Next, answer.Body.Total = windowRows(writes), next, total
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

type windowRow[T any] struct {
	id  int64
	row T
}

func windowDayArguments(repo string, day time.Time) []any {
	return []any{repo, day, day.AddDate(0, 0, 1)}
}

func windowPlace[T any](at func(T) time.Time) func(windowRow[T]) keyset.Place {
	return func(stored windowRow[T]) keyset.Place {
		return keyset.Place{keyset.IntegerValue(at(stored.row).UnixMicro()), keyset.IntegerValue(stored.id)}
	}
}

func windowRows[T any](stored []windowRow[T]) []T {
	rows := make([]T, len(stored))
	for i, row := range stored {
		rows[i] = row.row
	}
	return rows
}
