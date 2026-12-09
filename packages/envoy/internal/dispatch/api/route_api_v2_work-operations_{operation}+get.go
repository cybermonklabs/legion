package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/work-operations/{operation}", Auth: authAny, Versions: onlyV2,
		Read: readNoHistory,
		Description: "Read a durable pending, refused or committed operation and its exact receipt after HTTP request-key expiry or a lost answer. " +
			"The credential must prove the initiating session/principal or a recorded participant, and retain access to every original source and contextual view. " +
			"The operation id and digest grant no authority. This read works while new canonical entry is disabled.",
		Handler: s.getWorkOperation, Resource: "work-operations", Kind: kindItem, Key: "{operation}",
		Shape: routeShape{Status: http.StatusOK, Response: model.WorkOperationReceipt{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal,
			{Condition: apicode.CanonicalInputInvalid, Code: apicode.WorkInput},
			{Condition: apicode.CanonicalRecordMissing, Code: apicode.WorkNotFound},
			{Condition: apicode.CanonicalSourceUnauthorized, Code: apicode.WorkUnauthorized}},
	}
})
