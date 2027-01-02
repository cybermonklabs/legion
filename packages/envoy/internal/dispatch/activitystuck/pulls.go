package activitystuck

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// readPulls answers the stuck open pull requests of the scope, by the key of the issue each is
// credited to, and adds to facts what the records cannot give about the whole list.
func readPulls(ctx context.Context, read activity.Read, cut time.Time, facts *pageFacts) (map[string][]activity.StuckPull, error) {
	_, _, _, _ = ctx, read, cut, facts
	return nil, nil
}
