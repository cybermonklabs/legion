//go:build testhooks

package testserver

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (place DocumentPlace) TargetOf(route core.ApiRouteForTest) string {
	switch {
	case TargetWildcard(route) == "id":
		return place.Document
	case strings.Contains(route.Pattern, "/issues/{key}"):
		return place.Issue
	default:
		return place.Project
	}
}
