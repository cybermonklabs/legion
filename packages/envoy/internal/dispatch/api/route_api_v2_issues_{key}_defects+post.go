package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/defects", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Resource: "defects", Kind: kindComputation,
		Description: "Record a defect, its evidence and the work the defect affects.",
		Handler:     s.postDefect,
		Body:        requestBody{Kind: bodyJSON, Type: engineevent.EngineDefectRequest{}},
		Shape:       routeShape{Status: http.StatusOK, Response: engineevent.EngineHTTPAnswer{}},
		Scope:       scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true,
		CLI: []cliBinding{{Path: "defect report",
			Bind:     []cliBind{{cliInput: cliInput{partPath, "key"}, Flag: "--issue"}},
			Examples: []string{"defect report --issue CORE-1 --file defect.json", "defect report --issue CORE-1 --file -"},
		}},
	}
})
