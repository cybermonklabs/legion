package requestkit

import (
	"strings"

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
	path, ok := strings.CutPrefix(route.Pattern, core.VersionPrefix(route.Version))
	if !ok || route.Sight != core.SightPathForAPI || route.ProjectOf != core.ProjectPathProjectForAPI {
		return ""
	}
	return path
}
