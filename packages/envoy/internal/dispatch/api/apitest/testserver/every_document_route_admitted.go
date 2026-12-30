//go:build testhooks

package testserver

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func (place DocumentPlace) TargetOf(route api.ApiRouteForTest) string {
	switch {
	case TargetWildcard(route) == "id":
		return place.Document
	case strings.Contains(route.Pattern, "/issues/{key}"):
		return place.Issue
	default:
		return place.Project
	}
}
