package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/review-standing", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory, Resource: "review-standing", Kind: kindReport,
		Description: "Read the review rounds, their receipts, and whether they still apply to the current pull request heads.",
		Handler:     s.getReviewStanding, Shape: routeShape{Status: http.StatusOK, Response: []engineevent.EngineReviewStanding{}},
	}
})

func (s *server) getReviewStanding(w http.ResponseWriter, r *http.Request) {
	if !s.allowsEvidenceRead(w, r) {
		return
	}
	rows, err := readReviewRounds(r.Context(), s.deps.Store.Pool, r.PathValue("key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	result := make([]engineevent.EngineReviewStanding, 0, len(rows))
	for _, row := range rows {
		result = append(result, row.Standing)
	}
	w.Header().Set("Cache-Control", "private, no-store")
	WriteJSON(w, http.StatusOK, result)
}
