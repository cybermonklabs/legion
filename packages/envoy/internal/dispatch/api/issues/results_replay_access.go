package issues

import (
	"context"
	"encoding/json"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// SeesTheCheckOf is whether the caller sees the issue of the check that a kept result is of, which can be the parent of
// the issue in the path. A result that doesn't say counts as one that they don't see.
func (s *Server) SeesTheCheckOf(ctx context.Context, stored []byte) (bool, error) {
	var recorded checkResultRecorded
	if json.Unmarshal(stored, &recorded) != nil || recorded.Result.CheckIssueKey == "" {
		return false, nil
	}
	seen, err := core.SeenIssueKeys(ctx, s.Deps.Store.Pool, []string{recorded.Result.CheckIssueKey})
	return len(seen) != 0, err
}
