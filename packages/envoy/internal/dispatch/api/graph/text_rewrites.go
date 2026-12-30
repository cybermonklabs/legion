package graph

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func readAskRewrites(ctx context.Context, q core.Queryer, ids []string) (map[string]model.TextRewrite, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	bound := core.AskRewriteBound()
	rows, err := q.Query(ctx, inboxsql.AskRewrites, ids, core.IntervalOf(bound))
	if err != nil {
		return nil, err
	}
	rewrites := map[string]model.TextRewrite{}
	if err := core.ScanAskRewrites(rows, bound, rewrites); err != nil {
		return nil, err
	}
	return rewrites, nil
}
