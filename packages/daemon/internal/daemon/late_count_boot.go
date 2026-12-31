package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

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

type stepEndReader interface {
	IssueStepEnds(context.Context, string) ([]dispatch.StepEnd, error)
}

type legacyEndIssue struct {
	key     string
	counts  []record.LateCount
	due     time.Time
	delay   time.Duration
	expiry  time.Time
	lastErr error
}

type legacyEndResult struct {
	issue  legacyEndIssue
	expiry time.Time
	err    error
}

func (w *workflowRuntime) runDeliveredEndRecovery(running context.Context, window time.Duration) {
	if w.engine == nil {
		return
	}
	defer w.engine.FinishDeliveredEndRecovery()
	reading, cancel := context.WithTimeout(running, window)
	defer cancel()
	if err := w.recoverDeliveredLateCounts(reading, running, true); err != nil && running.Err() == nil {
		w.log.Warn("workflow: delivered legacy step end recovery finished with unresolved counts", "error", err)
	}
}

func (w *workflowRuntime) recoverDeliveredLateCounts(reading, writing context.Context, retry bool) error {
	reader, ok := w.dispatch.(stepEndReader)
	if !ok || w.engine == nil {
		return nil
	}
	records := record.NewStore()
	var counts []record.LateCount
	load := func(ctx context.Context) error {
		attempt, cancel := context.WithTimeout(ctx, keepFinalBound)
		defer cancel()
		var err error
		counts, err = store.ReadOnly(attempt, w.pool, "read the project's legacy counts", func(ctx context.Context, tx pgx.Tx) ([]record.LateCount, error) {
			return records.LegacyLateCounts(ctx, tx, w.dispatchProject)
		})
		return err
	}
	if retry {
		retryUntilApplied(reading, w.log, bootRetryFirst, bootRetryMax, "list legacy counts for delivered end recovery", load)
	} else if err := load(reading); err != nil {
		return err
	}

	var queue []legacyEndIssue
	byIssue := make(map[string]int)
	for _, count := range counts {
		i, exists := byIssue[count.Issue]
		if !exists {
			i = len(queue)
			byIssue[count.Issue] = i
			queue = append(queue, legacyEndIssue{key: count.Issue, delay: bootRetryFirst})
		}
		queue[i].counts = append(queue[i].counts, count)
	}
	return w.runLegacyEndReads(reading, writing, reader, queue, retry)
}

func (w *workflowRuntime) runLegacyEndReads(reading, writing context.Context, reader stepEndReader, queue []legacyEndIssue, retry bool) error {
	jobs := make(chan legacyEndIssue)
	results := make(chan legacyEndResult)
	var workers sync.WaitGroup
	for range min(legacyStepEndReaders, len(queue)) {
		workers.Go(func() {
			readCtx, writeCtx := pg.ForConcurrentWorker(reading), pg.ForConcurrentWorker(writing)
			for issue := range jobs {
				pending, expiry, err := w.recoverLegacyIssue(readCtx, writeCtx, reader, issue)
				issue.counts = pending
				results <- legacyEndResult{issue: issue, expiry: expiry, err: err}
			}
		})
	}
	defer workers.Wait()
	defer close(jobs)

	timer := time.NewTimer(0)
	timer.Stop()
	defer timer.Stop()
	done := reading.Done()
	var failures error
	for active := 0; active != 0 || len(queue) != 0; {
		if err := reading.Err(); err != nil {
			for _, issue := range queue {
				failures = errors.Join(failures, fmt.Errorf("recover %s's delivered step ends: %w", issue.key, errors.Join(issue.lastErr, err)))
			}
			queue, done = nil, nil
			if active == 0 {
				break
			}
		}
		var dispatchJob chan<- legacyEndIssue
		var next legacyEndIssue
		var wake <-chan time.Time
		if len(queue) != 0 {
			next = queue[0]
			now := time.Now()
			if delay := next.due.Sub(now); delay > 0 {
				timer.Reset(delay)
				wake = timer.C
			} else {
				if !next.expiry.After(now) {
					next.expiry = time.Time{}
				}
				dispatchJob = jobs
			}
		}
		select {
		case <-done:
		case <-wake:
		case dispatchJob <- next:
			queue = queue[1:]
			active++
		case result := <-results:
			active--
			issue := result.issue
			if retry && len(issue.counts) != 0 && reading.Err() == nil {
				now := time.Now()
				issue.due = now.Add(issue.delay)
				if !result.expiry.IsZero() {
					issue.expiry = result.expiry
				}
				if !issue.expiry.IsZero() && issue.expiry.Before(issue.due) {
					issue.due = issue.expiry
				}
				w.log.Error("legion daemon could not recover delivered legacy step ends; retrying",
					"issue", issue.key, "retryIn", issue.due.Sub(now), "error", result.err)
				issue.delay = min(2*issue.delay, bootRetryMax)
				issue.lastErr = result.err
				i, _ := slices.BinarySearchFunc(queue, issue, func(a, b legacyEndIssue) int { return a.due.Compare(b.due) })
				queue = slices.Insert(queue, i, issue)
			} else {
				failures = errors.Join(failures, result.err)
			}
		}
		timer.Stop()
	}
	return failures
}

type legacyEndProof struct {
	record.LateCount
	end time.Time
}

func (w *workflowRuntime) recoverLegacyIssue(reading, writing context.Context, reader stepEndReader, issue legacyEndIssue) ([]record.LateCount, time.Time, error) {
	var retained []legacyEndProof
	var remote []record.LateCount
	var pending []record.LateCount
	var diagnostics error
	attempt, cancel := context.WithTimeout(reading, keepFinalBound)
	_, err := store.ReadOnly(attempt, w.pool, "read retained legacy step ends", func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
		for _, count := range issue.counts {
			end, found, err := record.LegacyLateCountEnd(ctx, tx, count)
			if err != nil {
				return struct{}{}, err
			}
			switch {
			case !found:
				remote = append(remote, count)
			case end.IsZero():
				pending = append(pending, count)
				diagnostics = errors.Join(diagnostics, fmt.Errorf("read %s's retained step ends: ambiguous end for step %s", issue.key, count.Record.ID))
			default:
				retained = append(retained, legacyEndProof{LateCount: count, end: end})
			}
		}
		return struct{}{}, nil
	})
	cancel()
	if err != nil {
		return issue.counts, time.Time{}, fmt.Errorf("read %s's retained step ends: %w", issue.key, err)
	}
	_, err = w.applyLegacyEndProofs(writing, retained, &pending)
	diagnostics = errors.Join(diagnostics, err)
	if len(remote) == 0 {
		return pending, time.Time{}, diagnostics
	}

	attempt, cancel = context.WithTimeout(reading, keepFinalBound)
	var ends []dispatch.StepEnd
	if err = attempt.Err(); err == nil {
		ends, err = reader.IssueStepEnds(attempt, issue.key)
		if err == nil {
			err = attempt.Err()
		}
	}
	cancel()
	if err != nil {
		return append(pending, remote...), time.Time{},
			errors.Join(diagnostics, fmt.Errorf("read %s's delivered step ends: %w", issue.key, err))
	}
	var proofs []legacyEndProof
	for _, count := range remote {
		end, absent := deliveredLegacyStepEnd(count, ends)
		if !end.IsZero() || absent {
			proofs = append(proofs, legacyEndProof{LateCount: count, end: end})
		} else {
			pending = append(pending, count)
			diagnostics = errors.Join(diagnostics, fmt.Errorf("read %s's delivered step ends: ambiguous end for step %s", issue.key, count.Record.ID))
		}
	}
	expiry, err := w.applyLegacyEndProofs(writing, proofs, &pending)
	return pending, expiry, errors.Join(diagnostics, err)
}

func (w *workflowRuntime) applyLegacyEndProofs(ctx context.Context, proofs []legacyEndProof, pending *[]record.LateCount) (time.Time, error) {
	if len(proofs) == 0 {
		return time.Time{}, nil
	}
	records := record.NewStore()
	var waiting []record.LateCount
	var expiry time.Time
	err := w.recoveryMirrorTransaction(ctx, "recover delivered step ends and count their finals", func(ctx context.Context, tx pgx.Tx) error {
		waiting, expiry = nil, time.Time{}
		for _, proof := range proofs {
			result, err := records.ResolveLegacyStepEnd(ctx, tx, proof.LateCount, proof.end)
			if err != nil {
				return err
			}
			if result.Resolved != nil {
				if err := w.engine.SettleLateCount(ctx, tx, *result.Resolved); err != nil {
					return err
				}
			}
			if result.Pending {
				waiting = append(waiting, proof.LateCount)
				if !result.Expiry.IsZero() && (expiry.IsZero() || result.Expiry.Before(expiry)) {
					expiry = result.Expiry
				}
			}
			if result.Dropped {
				pg.OnCommit(ctx, func() {
					w.log.Warn("workflow: Dispatch returned no original step end and none is retained, so the late count is dropped with unknown calls",
						"issue", proof.Issue, "step", proof.Record.ID, "agent", proof.Record.Agent, "pending_launches", proof.Awaits)
				})
			}
		}
		return nil
	})
	if err != nil {
		for _, proof := range proofs {
			*pending = append(*pending, proof.LateCount)
		}
		return time.Time{}, fmt.Errorf("recover %s's legacy step counts: %w", proofs[0].Issue, err)
	}
	*pending = append(*pending, waiting...)
	if len(waiting) != 0 {
		return expiry, fmt.Errorf("the legacy count for %s is still waiting for an end or expiry", waiting[0].Record.ID)
	}
	return expiry, nil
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
