package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const legacyStepEndReaders = 8

var heldLegacyRead atomic.Pointer[chan struct{}]

func (w *workflowRuntime) recoverLateCounts(ctx context.Context, budget time.Duration) error {
	if w.engine == nil {
		return nil
	}
	bounded, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	return store.TransactScoped(bounded, w.pool, "count the late finals at boot", treelock.Exclusive(), w.engine.CountStoredFinals)
}

type stepEndReader interface {
	IssueStepEnds(context.Context, string) ([]report.StepRecord, error)
}

type legacyEndCount struct {
	record.LateCount
	expiry time.Time
}

type legacyEndIssue struct {
	key     string
	counts  []legacyEndCount
	due     time.Time
	delay   time.Duration
	lastErr error
}

type legacyEndResult struct {
	issue legacyEndIssue
	err   error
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
		queue[i].counts = append(queue[i].counts, legacyEndCount{LateCount: count})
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
				started := time.Now()
				for i := range issue.counts {
					if !issue.counts[i].expiry.After(started) {
						issue.counts[i].expiry = time.Time{}
					}
				}
				pending, err := w.recoverLegacyIssue(readCtx, writeCtx, reader, issue)
				issue.counts = pending
				results <- legacyEndResult{issue: issue, err: err}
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
				for _, count := range issue.counts {
					if !count.expiry.IsZero() && count.expiry.Before(issue.due) {
						issue.due = count.expiry
					}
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
	legacyEndCount
	end time.Time
}

func (w *workflowRuntime) recoverLegacyIssue(reading, writing context.Context, reader stepEndReader, issue legacyEndIssue) ([]legacyEndCount, error) {
	var retained []legacyEndProof
	var remote []legacyEndCount
	var pending []legacyEndCount
	var diagnostics error
	attempt, cancel := context.WithTimeout(reading, keepFinalBound)
	_, err := store.ReadOnly(attempt, w.pool, "read retained legacy step ends", func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
		for _, count := range issue.counts {
			end, found, err := record.LegacyLateCountEnd(ctx, tx, count.LateCount)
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
				retained = append(retained, legacyEndProof{legacyEndCount: count, end: end})
			}
		}
		return struct{}{}, nil
	})
	cancel()
	if err != nil {
		return issue.counts, fmt.Errorf("read %s's retained step ends: %w", issue.key, err)
	}
	err = w.applyLegacyEndProofs(writing, retained, &pending)
	diagnostics = errors.Join(diagnostics, err)
	if len(remote) == 0 {
		return pending, diagnostics
	}

	attempt, cancel = context.WithTimeout(reading, 2*time.Second)
	readEnded := make(chan struct{})
	heldLegacyRead.Store(&readEnded)
	var ends []report.StepRecord
	if err = attempt.Err(); err == nil {
		ends, err = reader.IssueStepEnds(attempt, issue.key)
		if err == nil {
			err = attempt.Err()
		}
	}
	cancel()
	close(readEnded)
	if err != nil {
		return append(pending, remote...),
			errors.Join(diagnostics, fmt.Errorf("read %s's delivered step ends: %w", issue.key, err))
	}
	var proofs []legacyEndProof
	for _, count := range remote {
		end, absent := deliveredLegacyStepEnd(count.LateCount, ends)
		if !end.IsZero() || absent {
			proofs = append(proofs, legacyEndProof{legacyEndCount: count, end: end})
		} else {
			pending = append(pending, count)
			diagnostics = errors.Join(diagnostics, fmt.Errorf("read %s's delivered step ends: ambiguous end for step %s", issue.key, count.Record.ID))
		}
	}
	err = w.applyLegacyEndProofs(writing, proofs, &pending)
	return pending, errors.Join(diagnostics, err)
}

func (w *workflowRuntime) applyLegacyEndProofs(ctx context.Context, proofs []legacyEndProof, pending *[]legacyEndCount) error {
	if len(proofs) == 0 {
		return nil
	}
	slices.SortFunc(proofs, func(a, b legacyEndProof) int {
		return cmp.Compare(a.Record.ID, b.Record.ID)
	})
	records := record.NewStore()
	var waiting []legacyEndCount
	attempt, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
	defer cancel()
	err := store.Transact(attempt, w.pool, func(ctx context.Context, tx pgx.Tx) error {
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
				count := proof.legacyEndCount
				if !result.Expiry.IsZero() {
					count.expiry = result.Expiry
				}
				waiting = append(waiting, count)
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
			*pending = append(*pending, proof.legacyEndCount)
		}
		return fmt.Errorf("recover %s's legacy step counts: %w", proofs[0].Issue, err)
	}
	*pending = append(*pending, waiting...)
	if len(waiting) != 0 {
		return fmt.Errorf("the legacy count for %s is still waiting for an end or expiry", waiting[0].Record.ID)
	}
	return nil
}

func deliveredLegacyStepEnd(count record.LateCount, ends []report.StepRecord) (end time.Time, absent bool) {
	write := count.Record
	for _, candidate := range ends {
		if candidate.ID != write.ID {
			continue
		}
		if !end.IsZero() || candidate.Agent != write.Agent || candidate.Generation != int64(write.Generation) ||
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
