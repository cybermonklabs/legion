//go:build testhooks

package testserver

import (
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/search/searchkit"
)

func withRelatedBound(s *api.ServerForTest, bound time.Duration) *api.ServerForTest {
	if bound != 0 {
		(*api.ServerMeaningBoundForTest(s)), (*api.ServerCrossProjectWaitForTest(s)) = bound, bound
		(*api.ServerSuggestionTimeoutForTest(s)) = bound + searchkit.RelatedCheckAllowanceForTest - searchkit.RelatedMeaningAllowanceForTest
	}
	return s
}
