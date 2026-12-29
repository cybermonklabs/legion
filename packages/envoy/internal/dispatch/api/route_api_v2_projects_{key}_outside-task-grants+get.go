package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsTaskInputs, store.OwnerReadsTaskWorkflow},
		Method:     http.MethodGet, Pattern: "/projects/{key}/outside-task-grants", Caller: callerRule{Kind: callerReportDaemon}, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory, Scope: scopeProject, ProjectOf: projectPathProject,
		Description: "Read original tasks held by this project's teams outside their own issue. The project's proven daemon reads current grants, including grants whose release is still closing, for source projects its credential can read.",
		Handler:     s.listOutsideTaskGrants, Resource: "outside-task-grants", Kind: kindCollection,
		Shape:     routeShape{Status: http.StatusOK, Response: outsideTaskGrants{}},
		NoCommand: "program-only:task-workflow",
		Refusals:  []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, runReportForbiddenRefusal},
	}
})
