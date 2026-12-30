package api

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func mergeReportOwnerRuleFaults(routes []core.ApiRoute) []string {
	var faults []string
	for _, route := range routes {
		if !slices.Contains(route.OwnerRules, store.OwnerReadsMergeReports) {
			continue
		}
		if name := route.Method + " " + route.Pattern; name != "GET /api/v1/merge-window/repos/{owner}/{name}/tail" {
			faults = append(faults, name+": declares the merge-report owner read, which only GET /api/v1/merge-window/repos/{owner}/{name}/tail may declare")
		}
	}
	return faults
}
