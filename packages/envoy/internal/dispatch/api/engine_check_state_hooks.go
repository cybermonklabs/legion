package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type engineCheckStateCommit func(context.Context, pgx.Tx, engineIssue) ([]model.Event, error)
type engineCheckStateHook func(context.Context, *checkStatesSettler, string, *checkStatesComputed) (engineCheckStateCommit, error)

var engineCheckStateHooks []engineCheckStateHook

func (c *checkStatesSettler) prepareEngineCheckStateHooks(ctx context.Context, issue string, computed *checkStatesComputed) error {
	for _, hook := range engineCheckStateHooks {
		commit, err := hook(ctx, c, issue, computed)
		if err != nil {
			return err
		}
		if commit != nil {
			computed.engineHooks = append(computed.engineHooks, commit)
		}
	}
	return nil
}
