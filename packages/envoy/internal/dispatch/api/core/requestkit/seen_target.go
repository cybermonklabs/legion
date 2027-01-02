package requestkit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var issueTargetRows = map[string]string{
	"/issues/{key}/comments":        http.MethodPost,
	"/issues/{key}/notice-comments": http.MethodPost,
	"/issues/{key}/notices":         http.MethodPost,
}

func MisplacedIssueTargets(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		if route.TargetsPathIssue && !RowHeld(issueTargetRows, route.RowAddress().Method, route.RowAddress().Pattern) {
			refused = append(refused, route.Method+" "+route.Pattern)
		}
	}
	return refused
}
