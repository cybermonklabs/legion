package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

const checkStatesReaders = 16

type checkStatesIssue struct {
	key    string
	cursor int64
}

type checkStatesProgress struct {
	after, failed, saved, passedSerial int64
	done                               bool
}

func (p checkStatesProgress) cursor() int64 {
	if p.failed > 0 {
		return p.failed - 1
	}
	return p.after
}

func (w *workflowRuntime) catchUpCheckStates(ctx context.Context) error {
	if w.dispatch == nil {
		return nil
	}
	var issues []checkStatesIssue
	listing, cancel := context.WithTimeout(ctx, bootTimeoutOf(ctx))
	err := store.TransactWith(listing, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := w.records.Issues(ctx, tx)
		if err != nil {
			return err
		}
		keys := make([]string, 0, len(recorded))
		for _, issue := range recorded {
			if issue.Phase == phase.Done || issue.Lingers() {
				continue
			}
			keys = append(keys, issue.Key)
		}
		cursors, err := w.records.CheckStatesSeqs(ctx, tx, keys)
		if err != nil {
			return err
		}
		issues = make([]checkStatesIssue, 0, len(keys))
		for _, key := range keys {
			issues = append(issues, checkStatesIssue{key: key, cursor: cursors[key]})
		}
		return nil
	})
	cancel()
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return &dispatch.TransientError{Err: fmt.Errorf("list the issues whose check states to catch up: %w", err)}
		}
		return fmt.Errorf("list the issues whose check states to catch up: %w", err)
	}
	if w.checkStatesRead == nil {
		w.checkStatesRead = map[string]*checkStatesProgress{}
	}
	unread := make([]string, 0, len(issues))
	for _, issue := range issues {
		progress, ok := w.checkStatesRead[issue.key]
		if !ok {
			progress = &checkStatesProgress{after: issue.cursor, saved: issue.cursor}
			if listed, named := w.listedSeqs[issue.key]; named && listed <= issue.cursor {
				progress.done = true
			}
			w.checkStatesRead[issue.key] = progress
		}
		if !progress.done {
			unread = append(unread, issue.key)
		}
	}
	var expired error
	var expiredOnce sync.Once
	group, reading := errgroup.WithContext(ctx)
	group.SetLimit(checkStatesReaders)
	for _, key := range unread {
		progress := w.checkStatesRead[key]
		group.Go(func() error {
			if err := reading.Err(); err != nil {
				return err
			}
			err := w.catchUpIssueStates(pg.Worker(reading, pg.ClassBoot), key, progress)
			var transient *dispatch.TransientError
			if err != nil && reading.Err() == nil && errors.As(err, &transient) && errors.Is(err, context.DeadlineExceeded) {
				expiredOnce.Do(func() { expired = err })
				return nil
			}
			if err != nil {
				return err
			}
			progress.done = true
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	if expired != nil {
		return expired
	}
	w.listedSeqs = nil
	return nil
}

func (w *workflowRuntime) catchUpIssueStates(ctx context.Context, key string, progress *checkStatesProgress) error {
	for {
		more := false
		skipped, err := w.readWithRetries(ctx, key, "the check states of an issue", func(attempt context.Context) error {
			var err error
			more, err = w.catchUpStatesPage(attempt, key, progress)
			return err
		})
		if err != nil || skipped || !more {
			return err
		}
	}
}

func (w *workflowRuntime) catchUpStatesPage(ctx context.Context, key string, progress *checkStatesProgress) (bool, error) {
	page, err := w.dispatch.EventsPage(ctx, key, progress.after)
	if err != nil {
		return false, fmt.Errorf("read the events of %s after %d: %w", key, progress.after, err)
	}
	var held *record.HeldCheckStateSeqs
	for _, event := range page.Events {
		var header struct {
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(event, &header); err != nil {
			return false, fmt.Errorf("read the events of %s: %w", key, err)
		}
		if header.Type == "check.state_changed" {
			if held == nil {
				seqs, err := w.heldCheckStateSeqs(ctx, key)
				if err != nil {
					return false, err
				}
				held = &seqs
			}
			cursor, err := w.catchUpStateEvent(ctx, key, header.Seq, event, *held, progress)
			if err != nil {
				return false, err
			}
			if cursor > progress.saved {
				progress.saved = cursor
			}
		}
		progress.after = header.Seq
	}
	end := checkStatesProgress{after: page.Last, failed: progress.failed}
	if cursor := end.cursor(); cursor > progress.saved {
		if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
			return w.records.SetCheckStatesSeq(ctx, tx, key, cursor, progress.passedSerial)
		}); err != nil {
			return false, err
		}
		progress.saved = cursor
	}
	progress.after = page.Last
	return page.More, nil
}

func (w *workflowRuntime) heldCheckStateSeqs(ctx context.Context, key string) (record.HeldCheckStateSeqs, error) {
	var held record.HeldCheckStateSeqs
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = w.records.HeldCheckStateSeqs(ctx, tx, key)
		return err
	})
	return held, err
}

func (w *workflowRuntime) catchUpStateEvent(ctx context.Context, key string, seq int64, event json.RawMessage, held record.HeldCheckStateSeqs,
	progress *checkStatesProgress,
) (int64, error) {
	fact, unread, err := intake.DecodeDispatchEvent(w.dispatchProject, key, event)
	if err != nil {
		w.log.Warn("boot catch-up passed over a state event it could not read", "issue", key, "seq", seq, "error", err)
		return 0, nil
	}
	if len(unread) > 0 {
		w.log.Warn("boot catch-up read a state event with fields it took as unknown", "issue", key, "seq", seq, "unread", unread)
	}
	raised := checkStatesProgress{after: seq, failed: progress.failed}
	var serial int64
	if state, ok := fact.(intake.DispatchCheckState); ok {
		if progress.failed == 0 {
			serial = state.Serial
		}
		if held.Carries(state.Repo, state.Head, state.Check, seq) {
			progress.passedSerial = max(progress.passedSerial, serial)
			return 0, nil
		}
	}
	if err := w.applyCheckStateCatchUp(ctx, key, seq, raised.cursor(), serial, fact); err != nil {
		if ctx.Err() != nil {
			return 0, err
		}
		w.log.Error("boot catch-up failed to apply a state event, and reads it again at the next boot", "issue", key, "seq", seq, "error", err)
		if progress.failed == 0 || seq < progress.failed {
			progress.failed = seq
		}
		return 0, nil
	}
	return raised.cursor(), nil
}

func (w *workflowRuntime) applyCheckStateCatchUp(ctx context.Context, issue string, seq, cursor, serial int64, fact intake.Fact) error {
	id := fmt.Sprintf("check-states-catch-up:%s:%d:%s", issue, seq, w.bootID)
	handlers := append(w.handlers[:len(w.handlers):len(w.handlers)], checkStatesCursor{records: w.records, issue: issue, seq: cursor, serial: serial})
	if _, err := intake.ApplyFact(ctx, w.pool, catchUpSource, id, fact, handlers...); err != nil {
		return fmt.Errorf("apply %s: %w", id, err)
	}
	return nil
}

type checkStatesCursor struct {
	records     record.Store
	issue       string
	seq, serial int64
}

func (c checkStatesCursor) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	return intake.Result{}, c.records.SetCheckStatesSeq(ctx, tx, c.issue, c.seq, c.serial)
}
