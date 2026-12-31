package api

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const closeBasisPreviewText = " A status change to done may carry external_links, repo or parent only with dry_run: true. " +
	"Dispatch checks the proposed comparison basis without storing any discovery or changing the issue. " +
	"A new unjudged merged basis returns 409 ISSUE_CLOSE_BASIS_CHANGED."

func (run *statusChangeRun) readClosingChecks(ctx context.Context, steps []core.StatusChangeStep) error {
	for key, edit := range run.change.ClosingSteps(run.key, steps) {
		read, err := run.server.ReadCloseChecks(ctx, key, edit, run.change.DryRun)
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
		run.closeReads[key] = read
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
		readCtx := ctx
		_, err := s.ConfirmCloseCheckRead(ctx, pool, step.Key, read)
		if err == nil && read.Schema != pmdoc.ServedSchema() {
			readCtx, err = core.WithGitHubFacts(ctx, read.Facts), core.ErrStaleCloseChecks
		}
		if errors.Is(err, core.ErrStaleCloseChecks) {
			read, err = s.ReadCloseChecks(readCtx, step.Key, read.Edit, false)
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
