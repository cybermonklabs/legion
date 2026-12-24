package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/work-record/reports", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Resource: "work-record-reports", Kind: kindComputation,
		Description: "Report the outcome of this worker's assigned attempt.",
		Handler:     s.postWorkReport,
		Body:        requestBody{Kind: bodyJSON, Type: engineevent.EngineWorkReportRequest{}},
		Shape:       routeShape{Status: http.StatusOK, Response: engineevent.EngineHTTPAnswer{}},
		Scope:       scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true,
		CLI: []cliBinding{{
			Path:     "work report",
			Bind:     []cliBind{{cliInput: cliInput{partPath, "key"}, Flag: "--issue"}},
			Examples: []string{
				"work report --issue CORE-1 --file report.json",
				"work report --issue CORE-1 --file -",
			},
		}},
	}
})
