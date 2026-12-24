package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/reviewresults"
)

type CIStamp = reviewresults.CIStamp
type CIStamps = reviewresults.CIStamps

func (s *server) bindReviewResults() {
	s.ciVerification = reviewresults.NewCIVerification(reviewresults.CIVerificationDeps{
		Stamps:            s.deps.CIStamps,
		ReadyPool:         s.readyPool,
		ActingViewer:      s.actingViewer,
		Query:             v2Query[reviewresults.CIVerificationQuery],
		WriteHandlerError: s.writeHandlerError,
		Errorf:            apiErrorf,
		WriteJSON:         WriteJSON,
	})
}

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(reviewresults.CIVerificationRoute(s.ciVerification.Get))
	row.Refusals = append([]apicode.Refusal{undeclaredKeyRefusal}, row.Refusals...)
	return row
})
