package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/ci-targets", Auth: authAny, Versions: onlyV2,
		Read:        readNoHistory,
		Description: fmt.Sprintf("Read up to %d CI reports stored under this project for one target at a 40-hex commit of its default repository, newest first. No check needs to name the target. An unreadable or missing project is 404 PROJECT_NOT_FOUND; a missing target or invalid commit is 400 RESULT_INPUT.", citarget.MaxTargetRows),
		Handler:     s.getCITargetReports, Resource: "ci-targets", Kind: kindReport,
		Query:    ciTargetReportsQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: ciTargetReports{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, resultInputInvalidRefusal},
	}
})
