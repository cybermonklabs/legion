package raw

import (
	"testing"
	"time"
)

// A review its author started and never submitted is served in the timeline as `pending`, with
// `submitted_at` null (a timeline of the project's own repository read on 2026-12-02 held one, and
// the collection of a window stopped on it). It approves nothing, so the timeline keeps the
// submitted review beside it and drops the pending one; a submitted review that lacks its time
// is still refused.
func TestAPendingReviewIsNoReview(t *testing.T) {
	t.Parallel()
	page := []byte(`[
  {"event": "reviewed", "id": 5800920426, "state": "pending", "submitted_at": null,
   "commit_id": "279fc21815de7bb010c9c2e6eec90e68c45fc890", "user": {"login": "person-agent[bot]"}},
  {"event": "reviewed", "id": 5800920427, "state": "approved", "submitted_at": "2001-03-05T10:20:00Z",
   "commit_id": "279fc21815de7bb010c9c2e6eec90e68c45fc890", "user": {"login": "person-1"}}
]`)
	events, err := ParseTimeline(page)
	if err != nil {
		t.Fatalf("ParseTimeline: %v", err)
	}
	want := TimelineEvent{Kind: EventReviewed, ID: 5800920427, At: time.Date(2001, 3, 5, 10, 20, 0, 0, time.UTC),
		State: "approved", Commit: "279fc21815de7bb010c9c2e6eec90e68c45fc890", Actor: "person-1"}
	if len(events) != 1 || events[0] != want {
		t.Fatalf("ParseTimeline = %+v; want only %+v", events, want)
	}
	submittedWithNoTime := []byte(`[{"event": "reviewed", "id": 1, "state": "approved", "submitted_at": null,
  "commit_id": "279fc21815de7bb010c9c2e6eec90e68c45fc890"}]`)
	if _, err := ParseTimeline(submittedWithNoTime); err == nil {
		t.Fatal("ParseTimeline took a submitted review with no submitted_at; want it refused")
	}
}
