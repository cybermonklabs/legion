package api

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const closeBasisPreviewText = " A status change to done may carry external_links, repo or parent only with dry_run: true. " +
	"Dispatch checks the proposed comparison basis without storing any discovery or changing the issue. " +
	"A new unjudged merged basis returns 409 ISSUE_CLOSE_BASIS_CHANGED."

func (run *statusChangeRun) readClosingChecks(ctx context.Context, steps []core.StatusChangeStep) error {
	for _, step := range steps {
		if !step.ChangesStatus() || *step.StatusAfter != "done" {
			continue
		}
		var edit *core.CloseBasisEdit
		if step.Key == run.key {
			edit = run.change.CloseEdit
		}
		read, err := run.server.ReadCloseChecks(ctx, step.Key, edit, run.change.DryRun)
		if err != nil {
			return err
		}
		if read == nil {
			continue
		}
		if read.Refusal != nil {
			return read.Refusal
		}
		if run.closeReads == nil {
			run.closeReads = make(map[string]*core.CloseCheckRead)
		}
		run.closeReads[step.Key] = read
	}
	return nil
}

func (run *statusChangeRun) settleClosingChecks(ctx context.Context, steps []core.StatusChangeStep) error {
	s := run.server
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	for _, step := range steps {
		if run.closeReads[step.Key] != nil {
			s.SettleIssueBeforeClose(run.outliving, step.Key)
		}
	}
	for _, step := range steps {
		read := run.closeReads[step.Key]
		if read == nil {
			continue
		}
		_, err := s.ConfirmCloseCheckRead(ctx, pool, step.Key, read)
		if errors.Is(err, core.ErrStaleCloseChecks) {
			read, err = s.ReadCloseChecks(ctx, step.Key, read.Edit, false)
			if err == nil && read != nil {
				err = read.Refusal
			}
			run.closeReads[step.Key] = read
		}
		if err != nil {
			return err
		}
	}
	return nil
}
