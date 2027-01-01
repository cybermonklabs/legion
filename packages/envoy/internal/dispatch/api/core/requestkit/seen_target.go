package requestkit

import (
	"net/http"

	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var issueTargetRows = map[string]string{"/issues/{key}/comments": http.MethodPost, "/issues/{key}/notice-comments": http.MethodPost}

func MisplacedIssueTargets(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		if route.TargetsPathIssue && !RowHeld(issueTargetRows, route.Method, strings.TrimPrefix(route.Pattern, core.VersionPrefix(route.Version))) {
			refused = append(refused, route.Method+" "+route.Pattern)
		}
	}
	return refused
}
