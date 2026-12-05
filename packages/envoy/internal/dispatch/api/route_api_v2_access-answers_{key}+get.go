package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/access-answers/{key}", Caller: callerRule{Kind: callerAccessAccount, Refusal: apicode.AccessAccountRequired}, Versions: onlyV2,
		Read:        readNoHistory,
		Description: "Read whether the person named by ?person= can see the project. With no person, visible is true only for a public project. closed_to_developer_boxes is true while the project is in its closing state or private, and from at most 30 seconds after the closing state is visible (the secrets broker's answer cache) the broker mints and renews no developer-box token that lists it. Only a verified service account listed in DISPATCH_ACCESS_ACCOUNTS can read this answer. Other authenticated callers receive 403 ACCESS_ACCOUNT_REQUIRED. An unknown project is 404 PROJECT_NOT_FOUND.",
		Handler:     s.getProjectAccessAnswerV2,
		Resource:    "access-answers", Kind: kindItem, Key: "{key}",
		Query:    projectAccessAnswerParams{},
		Shape:    routeShape{Status: http.StatusOK, Response: model.AccessAnswer{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, accessAccountRefusal, projectMissingRefusal, databaseUnavailableRefusal},
	}
})
