//go:build testhooks

package api

import "context"

// ServerRefreshExperimentResultsForTest runs the registered server's ordinary cache refresh.
func ServerRefreshExperimentResultsForTest(s *ServerForTest, ctx context.Context) bool {
	return s.refreshExperimentResults(ctx)
}
