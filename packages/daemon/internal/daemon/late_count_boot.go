package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const legacyStepEndReaders = 8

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
	records := record.NewStore()
	type legacyCount struct {
		record.LateCount
		end      time.Time
		retained bool
		absent   bool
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
			pending = append(pending, legacyCount{LateCount: count, end: end, retained: retained})
		}
		return pending, nil
	})
	cancel()
	if err != nil || len(counts) == 0 {
		return err
	}
	type read struct {
		ends []dispatch.StepEnd
		err  error
	}
	byIssue := make(map[string]*read)
	var readers errgroup.Group
	readers.SetLimit(legacyStepEndReaders)
	for _, count := range counts {
		if count.retained || byIssue[count.Issue] != nil {
			continue
		}
		issue := count.Issue
		answer := &read{}
		byIssue[issue] = answer
		readers.Go(func() error {
			attempt, cancel := context.WithTimeout(ctx, keepFinalBound)
			defer cancel()
			answer.ends, answer.err = reader.IssueStepEnds(attempt, issue)
			if answer.err != nil {
				return fmt.Errorf("read %s's delivered step ends: %w", issue, answer.err)
			}
			return nil
		})
	}
	readErr := readers.Wait()
	hasRecovery := false
	for i := range counts {
		count := &counts[i]
		if count.retained {
			hasRecovery = hasRecovery || !count.end.IsZero()
			continue
		}
		answer := byIssue[count.Issue]
		if answer.err == nil {
			count.end, count.absent = deliveredLegacyStepEnd(count.LateCount, answer.ends)
			hasRecovery = hasRecovery || count.absent || !count.end.IsZero()
			if count.end.IsZero() && !count.absent && readErr == nil {
				readErr = fmt.Errorf("read %s's delivered step ends: ambiguous end for step %s", count.Issue, count.Record.ID)
			}
		}
	}
	if !hasRecovery {
		return readErr
	}
	var waiting string
	err = w.recoveryMirrorTransaction(ctx, "recover delivered step ends and count their finals", func(ctx context.Context, tx pgx.Tx) error {
		waiting = ""
		for _, count := range counts {
			if count.end.IsZero() && !count.absent {
				continue
			}
			dropped, pending, err := records.ResolveLegacyStepEnd(ctx, tx, count.LateCount, count.end)
			if err != nil {
				return err
			}
			if pending && waiting == "" {
				waiting = count.Record.ID
			}
			if dropped {
				pg.OnCommit(ctx, func() {
					w.log.Warn("workflow: Dispatch returned no original step end and none is retained, so the late count is dropped with unknown calls",
						"issue", count.Issue, "step", count.Record.ID, "agent", count.Record.Agent, "pending_launches", count.Awaits)
				})
			}
		}
		return w.engine.CountStoredFinals(ctx, tx)
	})
	if err == nil && waiting != "" && readErr == nil {
		readErr = fmt.Errorf("the legacy count for %s is still waiting for an end or expiry", waiting)
	}
	return errors.Join(err, readErr)
}

func deliveredLegacyStepEnd(count record.LateCount, ends []dispatch.StepEnd) (end time.Time, absent bool) {
	write := count.Record
	for _, candidate := range ends {
		if candidate.ID != write.ID {
			continue
		}
		if !end.IsZero() || candidate.Agent != write.Agent || candidate.Generation != write.Generation ||
			candidate.Task != write.Task || candidate.Step != write.Step || candidate.Kind != write.Kind ||
			candidate.Role != write.Role || candidate.Type != write.Type || count.StartedAt.IsZero() ||
			candidate.StartedAt == nil || !candidate.StartedAt.Equal(count.StartedAt) ||
			candidate.EndedAt == nil || candidate.EndedAt.Before(count.StartedAt) {
			return time.Time{}, false
		}
		end = *candidate.EndedAt
	}
	return end, end.IsZero()
}
