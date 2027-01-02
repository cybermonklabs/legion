package results

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// SeesKeptResult is whether the caller sees what a kept result names: the issue of its check, which can be the parent of
// the issue in the path, and the words that a carried pass repeats. A result that doesn't say counts as one that they
// don't see.
func (s *Server) SeesKeptResult(ctx context.Context, stored []byte) (bool, error) {
	var recorded checkResultRecorded
	if json.Unmarshal(stored, &recorded) != nil || recorded.Result.CheckIssueKey == "" {
		return false, nil
	}
	keys, err := core.SeenIssueKeys(ctx, s.Deps.Store.Pool, []string{recorded.Result.CheckIssueKey})
	if err != nil || len(keys) == 0 || recorded.Result.CarriedFrom == nil {
		return len(keys) != 0, err
	}
	return core.SeesResult(ctx, s.Deps.Store.Pool, recorded.Result.ID)
}
