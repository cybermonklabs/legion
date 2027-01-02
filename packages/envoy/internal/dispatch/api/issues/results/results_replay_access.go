package results

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var seesRepeatedResultStatement = `select exists (select 1 from check_results kept where kept.id = $1 and ` + access.RepeatedResultClause("kept", "$2") + `)`

// SeesKeptResult is whether the caller sees what a kept result names: the issue of its check, which can be the parent of
// the issue in the path, and the words that a carried pass repeats. A result that doesn't say counts as one that they
// don't see.
func (s *Server) SeesKeptResult(ctx context.Context, stored []byte) (bool, error) {
	var recorded checkResultRecorded
	if json.Unmarshal(stored, &recorded) != nil || recorded.Result.CheckIssueKey == "" {
		return false, nil
	}
	keys, err := core.SeenIssueKeys(ctx, s.Deps.Store.Pool, []string{recorded.Result.CheckIssueKey})
	viewer, held := core.ViewerFrom(ctx)
	if err != nil || len(keys) == 0 || recorded.Result.CarriedFrom == nil || !held {
		return len(keys) != 0, err
	}
	defer core.AuthTimeOf(ctx).Span()()
	var seen bool
	err = store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerJudgesChecks, func(q store.Queryer) error {
		return q.QueryRow(ctx, seesRepeatedResultStatement, recorded.Result.ID, access.VisibilityArgument(viewer)).Scan(&seen)
	})
	if err != nil {
		return false, fmt.Errorf("read whether the caller sees the kept result %s: %w", recorded.Result.ID, err)
	}
	return seen, nil
}
