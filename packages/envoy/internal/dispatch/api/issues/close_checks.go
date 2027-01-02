package issues

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (run *StatusChangeRun) readClosingChecks(ctx context.Context, steps []core.StatusChangeStep) error {
	for key, edit := range run.Change.ClosingSteps(run.Key, steps) {
		read, err := issuekit.Of(run.Server).ReadCloseChecks(ctx, key, edit, run.Change.DryRun)
		if err != nil {
			return err
		}
		if read == nil {
			continue
		}
		if read.Refusal != nil {
			return read.Refusal
		}
		if run.CloseReads == nil {
			run.CloseReads = make(map[string]*core.CloseCheckRead)
		}
		run.CloseReads[key] = read
	}
	return nil
}

func (run *StatusChangeRun) settleClosingChecks(ctx context.Context, steps []core.StatusChangeStep) error {
	s := run.Server
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	for _, step := range steps {
		if run.CloseReads[step.Key] != nil {
			if err := issuekit.Of(s).SettleIssueBeforeClose(run.Outliving, step.Key); err != nil {
				return err
			}
		}
	}
	for _, step := range steps {
		read := run.CloseReads[step.Key]
		if read == nil {
			continue
		}
		readCtx := ctx
		_, err := issuekit.Of(s).ConfirmCloseCheckRead(ctx, pool, step.Key, read)
		if err == nil && read.Schema != pmdoc.ServedSchema() {
			readCtx, err = checkkit.WithGitHubFacts(ctx, read.Facts), core.ErrStaleCloseChecks
		}
		if errors.Is(err, core.ErrStaleCloseChecks) {
			read, err = issuekit.Of(s).ReadCloseChecks(readCtx, step.Key, read.Edit, false)
			if err == nil && read != nil {
				err = read.Refusal
			}
			run.CloseReads[step.Key] = read
		}
		if err != nil {
			return err
		}
	}
	return nil
}
