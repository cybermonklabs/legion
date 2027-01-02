package documents

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const lostPlacesLease = "lost-places"

const lostPlacesRetry = 5 * time.Minute

func RunLostPlaces(ctx context.Context, documents *docs.Service, leases duty.Leases, retry time.Duration) {
	search.RunLeasedFill(ctx, clock.Real(), leases, lostPlacesLease, cmp.Or(retry, lostPlacesRetry), search.FillLoop{
		Fill:           documents.SettleLostPlaces,
		Done:           documents.LostPlacesSettled,
		Again:          true,
		Gone:           docs.ErrLostPlacesGone,
		ExpectedRetry:  docs.ErrLostPlacesLater,
		Table:          "lost_places_control",
		FailedLine:     "dispatch: the return of the lost places failed",
		DoneFailedLine: "dispatch: reading what the return of the lost places is asked for failed",
		GoneLine:       "dispatch: the return of the lost places has no control row, so this process does not look for it again",
	})
}
