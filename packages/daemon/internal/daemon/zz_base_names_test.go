package daemon

import (
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var errTaskChildBindingChanged = errors.New("the child's parent-task binding changed during recovery")

type listedProofHistory struct {
	*eventLogDispatch
}

func (b listedProofHistory) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	if err := b.logErrs[key]; err != nil {
		return dispatch.EventPage{}, err
	}
	return storedEventsPage(key, after, b.logs[key])
}

func (w *workflowRuntime) listingWaitsForMissedStop(context.Context, record.Issue, int64) (bool, error) {
	return false, nil
}
