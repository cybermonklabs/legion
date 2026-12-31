package issues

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

func (run *StatusChangeRun) readClosingChecks(ctx context.Context, steps []core.StatusChangeStep) error {
	for key, edit := range run.Change.ClosingSteps(run.Key, steps) {
		if run.Change.DryRun {
			if err := run.previewClosingChecks(ctx, key, edit); err != nil {
				return err
			}
			continue
		}
		read, err := run.Server.ReadCloseChecks(ctx, key, edit, run.Authority(key))
		if err != nil {
			return err
		}
		if read == nil {
			continue
		}
		if run.CloseReads == nil {
			run.CloseReads = make(map[string]*core.CloseCheckRead)
		}
		run.CloseReads[key] = read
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

func (run *StatusChangeRun) previewClosingChecks(ctx context.Context, key string, edit *delivery.CloseBasisEdit) error {
	for range core.CloseCheckAttempts {
		read, err := run.Server.ReadCloseChecks(ctx, key, edit, run.Authority(key))
		if err != nil || read == nil {
			return err
		}
		if !errors.Is(read.Refusal, core.ErrStaleCloseChecks) {
			return read.Refusal
		}
	}
	return core.CloseChecksChanged(key, core.ErrStaleCloseChecks)
}

func (run *StatusChangeRun) closeEdit(key string) *delivery.CloseBasisEdit {
	if key == run.Key {
		return run.Change.CloseEdit
	}
	return nil
}

func (run *StatusChangeRun) Authority(key string) core.CloseAuthority {
	return (&Server{Server: run.Server}).StepCloseAuthority(run.Writer, key, run.Change.DryRun)
}

func (s *Server) StepCloseAuthority(writer core.IssueWriter, key string, dryRun bool) core.CloseAuthority {
	if dryRun {
		return nil
	}
	return func(ctx context.Context) error {
		return s.RefuseUnauthorizedStepClose(ctx, writer, key)
	}
}

func (run *StatusChangeRun) settleClosingChecks(ctx context.Context, steps []core.StatusChangeStep) error {
	if run.CloseReads == nil {
		run.CloseReads = make(map[string]*core.CloseCheckRead)
	}
	run.Settled = make(map[string]bool, len(run.CloseReads))
	for _, step := range steps {
		if !step.Closes() {
			continue
		}
		if run.CloseReads[step.Key] != nil {
			if err := run.Authority(step.Key)(ctx); err != nil {
				return err
			}
			run.Server.SettleIssueBeforeClose(run.Outliving, step.Key)
			run.Settled[step.Key] = true
		}
		run.closing = append(run.closing, step.Key)
	}
	run.counts = core.NewCloseWindowCounts()
	return run.confirmClosingChecks(ctx, run.closing, run.counts)
}

func (run *StatusChangeRun) readAgainInGroup(key string) func(ctx context.Context) (*core.CloseCheckRead, error) {
	return func(ctx context.Context) (*core.CloseCheckRead, error) {
		if err := run.confirmAgain(ctx, key); err != nil {
			return nil, err
		}
		return run.CloseReads[key], nil
	}
}

func (run *StatusChangeRun) confirmAgain(ctx context.Context, keys ...string) error {
	for _, key := range keys {
		run.CloseReads[key] = nil
	}
	for _, key := range run.closing {
		if run.CloseReads[key] == nil {
			run.counts.Confirmed[key] = 0
		}
	}
	return run.confirmClosingChecks(ctx, run.closing, run.counts)
}

const statusChangeCloseConfirmations = 1 + core.CloseCheckAttempts

func (run *StatusChangeRun) confirmClosingChecks(ctx context.Context, keys []string, counts *core.CloseWindowCounts) error {
	s := run.Server
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	return s.CloseWindows(ctx, keys, run.CloseReads, statusChangeCloseConfirmations, counts, func(ctx context.Context, key string, read *core.CloseCheckRead) error {
		for range 2 {
			if read == nil || read.Schema != pmdoc.ServedSchema() {
				read, err = s.ReadCloseChecks(ctx, key, run.closeEdit(key), run.Authority(key))
				run.CloseReads[key] = read
				if err != nil || read == nil {
					return err
				}
			}
			_, err = s.ConfirmCloseCheckRead(ctx, pool, key, read)
			if read.Schema == pmdoc.ServedSchema() || errors.Is(err, core.ErrStaleCloseChecks) {
				return err
			}
		}
		return pmdoc.ErrSchemaChangedTwice
	})
}
