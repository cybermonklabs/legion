package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/defects/{defect_id}/withdraw", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Resource: "defects", Kind: kindComputation,
		Description: "Withdraw a defect without removing its evidence.",
		Handler:     s.postDefectWithdraw,
		Body:        requestBody{Kind: bodyJSON, Type: engineevent.EngineDefectWithdrawRequest{}},
		Shape:       routeShape{Status: http.StatusOK, Response: engineevent.EngineHTTPAnswer{}},
		Scope:       scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true,
		CLI: []cliBinding{{Path: "defect withdraw",
			Bind:     []cliBind{{cliInput: cliInput{partPath, "key"}, Flag: "--issue"}, {cliInput: cliInput{partPath, "defect_id"}, Flag: "--defect"}, {cliInput: cliInput{partBody, "reason"}, Flag: "--reason"}},
			Examples: []string{"defect withdraw --issue CORE-1 --defect 00000000-0000-4000-8000-000000000001 --reason fixed", "defect withdraw --issue CORE-1 --defect 00000000-0000-4000-8000-000000000001 --reason invalid"},
		}},
	}
})
