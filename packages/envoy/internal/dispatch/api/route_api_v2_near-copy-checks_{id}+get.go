package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/near-copy-checks/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightUntilPrivateForAPI,
		Read:  s.DeclaredRead("GET /api/v1/near-copy-checks/{id}"),
		Description: "One near-copy gate answer by id: the row GET /api/v2/projects/{key}/near-copy-checks lists, with " +
			"spec, the spec as sent, on a refused row alone (absent on every other, whose issue holds it; empty for a " +
			"refused create that sent none). 404 NEAR_COPY_CHECK_NOT_FOUND for an id no answer has, a value that is no " +
			"uuid among them.",
		OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys},
		Handler:    (&server{Server: s}).getNearCopyCheckV2,
		Resource:   "near-copy-checks", Kind: core.KindItemForAPI, Key: "{id}",
		Shape:    core.RouteShape{Status: http.StatusOK, Response: model.NearCopyCheck{}},
		IDs:      &core.IdRoute{Reason: "a near-copy check id: one answer of the near-copy gate"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, nearCopyCheckMissingRefusal},
	}
})
