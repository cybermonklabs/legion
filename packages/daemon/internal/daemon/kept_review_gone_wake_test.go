package daemon

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAGoneKeptReviewRetainsItsEventWithoutAddressingANotice(t *testing.T) {
	t.Parallel()
	b := newReplayBoot(t)
	r := b.row(replayRowSpec{name: "gone-review-no-notice", at: phase.Reviewing, reviewer: true})
	b.boot(nil)
	r.runs(t)

	review := r.publishKind("review", "")
	r.awaitMark("github", review)
	if kept := r.kept(); len(kept) != 1 || kept[0] != "review" {
		t.Fatalf("kept facts before opening the pull request = %v, want the review", kept)
	}
	r.pull.failPermission(http.StatusGone)
	opened := r.publishKind("opened", "")
	r.awaitMark("github", opened)
	r.awaitRecorded("the pull request recorded after GitHub reported the kept review gone")
	given := r.giveUpOf(review)
	stored := r.storedMessage(review)
	if given.reason != string(record.GiveUpGone) || !given.open || given.subject != stored.Subject || string(given.payload) != string(stored.Data) {
		t.Fatalf("the give-up = %+v, want the gone review's original event", given)
	}
	var notices int
	if err := b.pool.QueryRow(t.Context(), `select count(*) from outbox_written
		where (kind = 'notice' and payload->>'kind' = 'event-given-up')
		   or (kind = 'controller_notice' and payload->>'kind' = 'intake-gave-up')`).Scan(&notices); err != nil || notices != 0 {
		t.Fatalf("give-up notices = %d, %v; want none for a GitHub delivery naming no recipient", notices, err)
	}
}
