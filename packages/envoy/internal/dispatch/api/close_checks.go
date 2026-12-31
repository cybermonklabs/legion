package api

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const closeBasisPreviewText = " A status change to done may carry external_links, repo or parent only with dry_run: true. " +
	"Dispatch checks the proposed comparison basis without storing any discovery or changing the issue. " +
	"A new unjudged merged basis returns 409 ISSUE_CLOSE_BASIS_CHANGED."

func (run *statusChangeRun) readClosingChecks(ctx context.Context, steps []core.StatusChangeStep) error {
	for key, edit := range run.change.ClosingSteps(run.key, steps) {
		if run.change.DryRun {
			if err := run.previewClosingChecks(ctx, key, edit); err != nil {
				return err
			}
			continue
		}
		read, err := run.server.ReadCloseChecks(ctx, key, edit, run.authority(key))
		if err != nil {
			return err
		}
		if read == nil {
			continue
		}
		if run.closeReads == nil {
			run.closeReads = make(map[string]*core.CloseCheckRead)
		}
		run.closeReads[key] = read
		if read.Refusal == nil {
			continue
		}
		counts := core.NewCloseWindowCounts()
		counts.Refusal = read.Refusal
		if err := run.confirmClosingChecks(ctx, []string{key}, counts); errors.Is(err, core.ErrStaleCloseChecks) {
			return core.CloseChecksChanged(key, err)
		} else if err != nil {
			return err
		}
	}
	return nil
}

func (run *statusChangeRun) previewClosingChecks(ctx context.Context, key string, edit *delivery.CloseBasisEdit) error {
	for range core.CloseCheckAttempts {
		read, err := run.server.ReadCloseChecks(ctx, key, edit, run.authority(key))
		if err != nil || read == nil {
			return err
		}
		if !errors.Is(read.Refusal, core.ErrStaleCloseChecks) {
			return read.Refusal
		}
	}
	return core.CloseChecksChanged(key, core.ErrStaleCloseChecks)
}

func (run *statusChangeRun) closeEdit(key string) *delivery.CloseBasisEdit {
	if key == run.key {
		return run.change.CloseEdit
	}
	return nil
}

func (run *statusChangeRun) authority(key string) core.CloseAuthority {
	return run.server.stepCloseAuthority(run.writer, key, run.change.DryRun)
}

func (s *server) stepCloseAuthority(writer core.IssueWriter, key string, dryRun bool) core.CloseAuthority {
	if dryRun {
		return nil
	}
	return func(ctx context.Context) error {
		return s.RefuseUnauthorizedStepClose(ctx, writer, key)
	}
}

func (run *statusChangeRun) settleClosingChecks(ctx context.Context, steps []core.StatusChangeStep) error {
	if run.closeReads == nil {
		run.closeReads = make(map[string]*core.CloseCheckRead)
	}
	run.settled = make(map[string]bool, len(run.closeReads))
	for _, step := range steps {
		if !step.Closes() {
			continue
		}
		if run.closeReads[step.Key] != nil {
			if err := run.authority(step.Key)(ctx); err != nil {
				return err
			}
			run.server.SettleIssueBeforeClose(run.outliving, step.Key)
			run.settled[step.Key] = true
		}
		run.closing = append(run.closing, step.Key)
	}
	run.counts = core.NewCloseWindowCounts()
	return run.confirmClosingChecks(ctx, run.closing, run.counts)
}

func (run *statusChangeRun) readAgainInGroup(key string) func(ctx context.Context) (*core.CloseCheckRead, error) {
	return func(ctx context.Context) (*core.CloseCheckRead, error) {
		if err := run.confirmAgain(ctx, key); err != nil {
			return nil, err
		}
		return run.closeReads[key], nil
	}
}

func (run *statusChangeRun) confirmAgain(ctx context.Context, keys ...string) error {
	for _, key := range keys {
		run.closeReads[key] = nil
	}
	for _, key := range run.closing {
		if run.closeReads[key] == nil {
			run.counts.Confirmed[key] = 0
		}
	}
	return run.confirmClosingChecks(ctx, run.closing, run.counts)
}

const statusChangeCloseConfirmations = 1 + core.CloseCheckAttempts

func (run *statusChangeRun) confirmClosingChecks(ctx context.Context, keys []string, counts *core.CloseWindowCounts) error {
	s := run.server
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	return s.CloseWindows(ctx, keys, run.closeReads, statusChangeCloseConfirmations, counts, func(ctx context.Context, key string, read *core.CloseCheckRead) error {
		for {
			if read == nil || read.Schema != pmdoc.ServedSchema() {
				read, err = s.ReadCloseChecks(ctx, key, run.closeEdit(key), run.authority(key))
				run.closeReads[key] = read
				if err != nil || read == nil {
					return err
				}
			}
			if _, err = s.ConfirmCloseCheckRead(ctx, pool, key, read); read.Schema == pmdoc.ServedSchema() {
				return err
			}
		}
	})
}
