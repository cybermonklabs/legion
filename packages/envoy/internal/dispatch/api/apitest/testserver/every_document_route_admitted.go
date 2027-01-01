//go:build testhooks

package testserver

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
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
