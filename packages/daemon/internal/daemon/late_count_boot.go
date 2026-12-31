package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (w *workflowRuntime) recoverLateCounts(ctx context.Context, budget time.Duration) error {
	if w.engine == nil {
		return nil
	}
	bounded, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	return store.TransactScoped(bounded, w.pool, "count the late finals at boot", treelock.Exclusive(), w.engine.CountStoredFinals)
}

func (w *workflowRuntime) recoverDeliveredLateCounts(ctx context.Context) error {
	reader, ok := w.dispatch.(interface {
		IssueStepEnds(context.Context, string) ([]dispatch.StepEnd, error)
	})
	if !ok || w.engine == nil {
		return nil
	}
	reading, cancel := context.WithTimeout(ctx, keepFinalBound)
	defer cancel()
	records := record.NewStore()
	type legacyCount struct {
		record.LateCount
		end      time.Time
		retained bool
	}
	counts, err := store.ReadOnly(reading, w.pool, "read legacy counts and their retained ends", func(ctx context.Context, tx pgx.Tx) ([]legacyCount, error) {
		counts, err := records.LegacyLateCounts(ctx, tx, w.dispatchProject)
		if err != nil {
			return nil, err
		}
		pending := make([]legacyCount, 0, len(counts))
		for _, count := range counts {
			end, retained, err := record.LegacyLateCountEnd(ctx, tx, count)
			if err != nil {
				return nil, err
			}
			pending = append(pending, legacyCount{count, end, retained})
		}
		return pending, nil
	})
	if err != nil || len(counts) == 0 {
		return err
	}
	type read struct {
		ends []dispatch.StepEnd
		err  error
	}
	byIssue := make(map[string]read)
	var readErrors error
	hasProof := false
	for i := range counts {
		count := &counts[i]
		if count.retained {
			hasProof = hasProof || !count.end.IsZero()
			continue
		}
		answer, readBefore := byIssue[count.Issue]
		if !readBefore {
			answer.ends, answer.err = reader.IssueStepEnds(reading, count.Issue)
			byIssue[count.Issue] = answer
			if answer.err != nil {
				readErrors = errors.Join(readErrors, fmt.Errorf("read %s's delivered step ends: %w", count.Issue, answer.err))
			}
		}
		if answer.err == nil {
			count.end = deliveredLegacyStepEnd(count.LateCount, answer.ends)
			hasProof = hasProof || !count.end.IsZero()
		}
	}
	if !hasProof {
		return readErrors
	}
	err = w.recoveryMirrorTransaction(ctx, "recover delivered step ends and count their finals", func(ctx context.Context, tx pgx.Tx) error {
		for _, count := range counts {
			if !count.end.IsZero() {
				if err := records.KeepLegacyStepEnd(ctx, tx, count.LateCount, count.end); err != nil {
					return err
				}
			}
		}
		return w.engine.CountStoredFinals(ctx, tx)
	})
	return errors.Join(err, readErrors)
}

func deliveredLegacyStepEnd(count record.LateCount, ends []dispatch.StepEnd) time.Time {
	write := count.Record
	var end time.Time
	for _, candidate := range ends {
		if candidate.ID != write.ID {
			continue
		}
		if !end.IsZero() || candidate.Agent != write.Agent || candidate.Generation != write.Generation ||
			candidate.Task != write.Task || candidate.Step != write.Step || candidate.Kind != write.Kind ||
			candidate.Role != write.Role || candidate.Type != write.Type || count.StartedAt.IsZero() ||
			candidate.StartedAt == nil || !candidate.StartedAt.Equal(count.StartedAt) ||
			candidate.EndedAt == nil || candidate.EndedAt.Before(count.StartedAt) {
			return time.Time{}
		}
		end = *candidate.EndedAt
	}
	return end
}
