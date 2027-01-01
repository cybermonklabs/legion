package requestkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func SightReadsPathRow(sight core.SightClassForAPI) bool {
	return sight == core.SightPathForAPI || sight == core.SightProjectSettingsForAPI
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
	if path == route.Pattern || route.Sight != core.SightPathForAPI || route.ProjectOf != core.ProjectPathProjectForAPI {
		return ""
	}
	return path
}
