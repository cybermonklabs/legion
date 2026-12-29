//go:build testhooks

package testserver

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func withRelatedBound(s *api.ServerForTest, bound time.Duration) *api.ServerForTest {
	if bound != 0 {
		(*api.ServerMeaningBoundForTest(s)), (*api.ServerCrossProjectWaitForTest(s)) = bound, bound
		(*api.ServerSuggestionTimeoutForTest(s)) = bound + api.RelatedCheckAllowanceForTest - api.RelatedMeaningAllowanceForTest
	}
	return s
}
