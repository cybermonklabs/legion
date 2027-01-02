package activitystuck

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// readIssues answers the issues of the scope, each with its own line when the issue is stuck, and
// adds to facts what the records cannot give about the whole list.
func readIssues(ctx context.Context, read activity.Read, cut time.Time, facts *pageFacts) ([]issueFacts, error) {
	_, _, _, _ = ctx, read, cut, facts
	return nil, nil
}
