package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
)

type DashboardAssets = documents.DashboardAssets

var ErrDashboardAssetNotFound = documents.ErrDashboardAssetNotFound

func (s *server) bindDocuments() {
	s.sourceMaps = documents.NewSourceMaps(documents.SourceMapsDeps{
		DashboardAssets: s.deps.DashboardAssets,
		Clock: s.clock,
		RequireAuthenticated: s.requireAuthenticated,
		WriteHandlerError: s.writeHandlerError,
		WriteError: writeError,
		WriteRetryAfter: func(w http.ResponseWriter, r *http.Request, code apicode.Code, retryAfter int, message string) {
			busy := errorf(code, "%s", message)
			busy.retryAfter = retryAfter
			s.writeHandlerError(w, r, busy)
		},
		AnswerNotModified: answerNotModified,
	})
}

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(documents.SourceMapRoute(s.sourceMaps.Get))
	row.Refusals = append([]apicode.Refusal{undeclaredKeyRefusal}, row.Refusals...)
	return row
})
