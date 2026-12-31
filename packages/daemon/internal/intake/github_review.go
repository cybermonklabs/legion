package intake

import (
	"context"
	"encoding/json"
	"fmt"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
)

// GitHubReviewSubmittedEvent is the actionable issue notification of a submitted review.
const GitHubReviewSubmittedEvent = wireevents.GitHubReviewSubmittedEvent

// ReadGitHubReview validates the notification against the issue event Dispatch stored.
func ReadGitHubReview(ctx context.Context, read taskIssueEventReader, hint IssueHint) (wireevents.GitHubReviewSubmitted, bool, error) {
	event, found, err := readTaskIssueEvent(ctx, read, hint)
	if err != nil || !found || event.Type != GitHubReviewSubmittedEvent ||
		event.Actor.Kind != "system" || event.Actor.ID != wireevents.GitHubReviewIntakeActor {
		return wireevents.GitHubReviewSubmitted{}, false, err
	}
	var review wireevents.GitHubReviewSubmitted
	if err := json.Unmarshal(event.Payload, &review); err != nil {
		return review, false, fmt.Errorf("decode stored GitHub review event %d: %w", event.ID, err)
	}
	if review.Valid() && !review.ScopedRead {
		return review, false, fmt.Errorf("Dispatch did not return the scoped read of GitHub review event %d", event.ID)
	}
	return review, review.Valid(), nil
}
