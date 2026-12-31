//go:build testhooks

package testserver

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func withRelatedBound(s *api.ServerForTest, bound time.Duration) *api.ServerForTest {
	if bound != 0 {
		(*api.ServerMeaningBoundForTest(s)), (*api.ServerCrossProjectWaitForTest(s)) = bound, bound
		(*api.ServerSuggestionTimeoutForTest(s)) = bound + core.RelatedCheckAllowanceForTest - core.RelatedMeaningAllowanceForTest
	}
	return s
}
