package requestkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func SightReadsPathRow(sight routing.SightClass) bool {
	return sight == routing.SightPath || sight == routing.SightProjectSettings
}

var (
	AdminsReachRows         = []string{"/projects/{key}/access", "/projects/{key}/access/persons/{email}"}
	AccessAccountsReachRows = []string{"/projects/{key}/membership"}
)

func RowHeld(rows map[string]string, method, path string) bool {
	held, named := rows[path]
	return named && held == method
}

func ReachPath(route core.ApiRoute) string {
	path := route.RowAddress().Pattern
	if path == route.Pattern || route.Sight != routing.SightPath || route.ProjectOf != routing.ProjectPathProject {
		return ""
	}
	return path
}
