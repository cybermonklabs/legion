package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/limit-set", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightDeployment,
		Read:  s.declaredRead("GET /api/v1/limits"),
		Description: "The bounds a write is held to, each read from the constant that enforces it: block_units, how " +
			"long one block of a body may be; item_blocks, how many blocks a body may hold; ask_options and " +
			"ask_units, how many options an ask may have and how long its question and options are together; " +
			"ask_question_units, how long a new ask's question may be; approval_summary_units, how long an " +
			"approval request's summary may be, both in UTF-16 code units; " +
			"event_body_units, how long a body an event carries whole may be; request_bytes, document_bytes and " +
			"handoff_bytes, the bytes a request, a document and a handoff body may hold; and file_bytes, the largest " +
			"file an upload may hold, with file_too_large, the words this server refuses a larger upload with, " +
			"which name the deployment's place for larger files where it has one.",
		Handler:  s.getLimitSet,
		Resource: "limit-set", Kind: kindSingleton,
		Shape:       routeShape{Status: http.StatusOK, Response: model.DispatchLimitSet{}},
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal},
		RefusalForm: RefusalProblem,
	}
})
