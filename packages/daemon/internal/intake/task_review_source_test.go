package intake

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestGitHubReviewReceiptRequeuesTheIssueOnSnapshotFailure(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	const issue = "LEGION-208"
	recordPullRequest(t, pool, issue, 42)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.Project = "LEGION"
	type read struct {
		hint IssueHint
		done func(error)
	}
	reads := make(chan read, 2)
	spec.HandoffIssue = func(_ context.Context, hint IssueHint, done func(error)) bool {
		select {
		case reads <- read{hint: hint, done: done}:
			return true
		default:
			return false
		}
	}
	stop := startConsume(t, js, spec, pool, writeHandler("review source", nil))
	defer stop()
	sequence := publishAt(t, js, "notifications.github.sjawhar.legion.pr.42.review", capturedGitHubEnvelope(t, "review.json"))
	startRead := func() read {
		t.Helper()
		next := testwait.Until(t, "the recorded review to request a current issue read", func() (read, bool) {
			select {
			case offer := <-reads:
				return offer, true
			default:
				if got := consumerInfo(t, stream, githubConsumerName(spec.Project)).AckFloor.Stream; got >= sequence {
					t.Fatalf("review at sequence %d was acknowledged without requesting an issue read", sequence)
				}
				return read{}, false
			}
		})
		if next.hint.Issue != issue || !next.hint.Reload {
			t.Fatalf("review requested %+v, want a new read of %s", next.hint, issue)
		}
		if processedEvents(t, pool) != 1 || writeCount(t, pool) != 1 {
			t.Fatal("the review's source receipt did not commit once before handing over")
		}
		if got := consumerInfo(t, stream, githubConsumerName(spec.Project)).AckFloor.Stream; got >= sequence {
			t.Fatalf("review at sequence %d was acknowledged before the issue read, ack floor %d", sequence, got)
		}
		return next
	}
	startRead().done(errors.New("the workflow snapshot is unavailable"))
	startRead().done(nil)
	waitAcknowledged(t, stream, githubConsumerName(spec.Project), sequence)
	if got := writeCount(t, pool); got != 1 {
		t.Fatalf("redelivery committed %d source writes, want one", got)
	}
}
