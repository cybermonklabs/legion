package api

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func mergeReportOwnerRuleFaults(routes []apiRoute) []string {
	var faults []string
	for _, route := range routes {
		if !slices.Contains(route.OwnerRules, store.OwnerReadsMergeReports) {
			continue
		}
		name := route.Method + " " + route.Pattern
		if name != "GET /api/v2/merge-window/decisions" && name != "GET /api/v1/merge-window/repos/{owner}/{name}/tail" {
			faults = append(faults, name+": declares the merge-report owner read, which only GET /api/v2/merge-window/decisions and GET /api/v1/merge-window/repos/{owner}/{name}/tail may declare")
		}
	}
	return faults
}
