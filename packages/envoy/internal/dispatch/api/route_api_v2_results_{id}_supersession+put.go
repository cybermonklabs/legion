package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/results/{id}/supersession", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Record why the result {id} supersedes an earlier result. The body names that result in supersedes " +
			"and explains the repeated measurement in reason. The measurements must be unretracted and match in check, " +
			"check version and digest, subject, program, commit and recorded repository. The earlier result must have a strictly " +
			"earlier recorded time. Only a person or the session that recorded the later result can write this explanation. " +
			"A project-scoped credential must cover the check and both recording issues. " +
			"Both results and their verdicts stay readable. The explanation is stored on the later result and does not " +
			"affect which result counts. Recording an explanation appends result.superseded so Legion can refresh a " +
			"waiting close check. An identical request by the same actor returns the existing explanation.",
		Handler: s.putResultSupersessionV2, Resource: "supersession", Kind: kindSingleton,
		Body:  requestBody{Kind: bodyJSON, Type: checkResultSupersessionInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: displaymodel.CheckResultSupersession{}},
		Scope: scopeProject, ProjectOf: projectPathResult,
		IDs: &idRoute{Reason: "a check result id"},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, resultMissingRefusal,
			{Condition: apicode.ResultSupersessionInvalid, Code: apicode.ResultSupersessionInput},
			{Condition: apicode.ResultSupersessionByOther, Code: apicode.ResultSupersessionForbidden},
			{Condition: apicode.ResultSupersessionAlreadySet, Code: apicode.ResultSupersessionConflict},
			{Condition: apicode.ResultRetractedBefore, Code: apicode.ResultRetracted},
		},
	}
})
