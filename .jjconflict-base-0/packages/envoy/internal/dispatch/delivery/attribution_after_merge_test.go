package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// TestAnEditAfterTheMergeMovesTheDeliveryRowWithTheHeadRow: GitHub lets a merged pull request's
// title and body be edited, and sends an `edited` envelope for it. The envelope re-attributes the
// head row (recordPullRequestHead), but a delivery row's inputs were read from GitHub once, at the
// merge, and nothing read them again, so the batch went on crediting the delivery row from the body
// as it was: two rows of one pull request disagreeing for good. The envelope now marks the
// delivery row's inputs stale, and the backfill reads them again from GitHub.
func TestAnEditAfterTheMergeMovesTheDeliveryRowWithTheHeadRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number = 502
	pull := firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + issues.bystander, branch: "topic",
		commits: []string{"Do the work"}, merged: true,
	}
	fake := newFakeGitHub(t)
	serveFirstSourcePull(t, fake, number, &pull)
	client := fake.newTestClient()

	// The merge as Dispatch stores it: the head row read from GitHub, and the delivery row completed
	// from the same answer, both credited to the issue the body's trailer names.
	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/gadgets", number, time.Now()); err != nil {
		t.Fatalf("read #%d: %v", number, err)
	}
	storeFirstSourceDelivery(t, ctx, pool, number, pull, &issues.bystander)

	// The edit after the merge, as the listener's normalizer delivers it.
	pull.body, pull.updated = "Dispatch: "+issues.own, "2026-11-28T13:30:00Z"
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor())
	if _, err := intake.handlePullRequestEnvelope(ctx, nil, firstSourceEnvelope(t, number, "edited", pull)); err != nil {
		t.Fatalf("handle the edited envelope of #%d: %v", number, err)
	}

	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
		t.Fatalf("read the unread attribution inputs: %v", err)
	}
	if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil {
		t.Fatalf("attribute the stored rows: %v", err)
	}
	head := creditedTo(readHead(t, ctx, pool, "acme/gadgets", number).IssueKey)
	if delivery := storedIssueKey(t, ctx, pool, "acme/gadgets", number); head != issues.own || delivery != issues.own {
		t.Fatalf("after the edit and a pass #%d's head row is credited to %q and its delivery row to %q, want both %s, the issue the edited trailer names",
			number, head, delivery, issues.own)
	}
}
