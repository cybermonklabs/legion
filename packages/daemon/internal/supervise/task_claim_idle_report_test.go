package supervise

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// TestTheEndOfADeliveryOfNoTaskLaunchOnAClaimTheTaskPathHoldsReportsTheIdleClaim: a claim that the task
// path holds takes a delivery that names no task launch, a news-only start or a person's message. A pass
// of the claim's task that meets the delivery waits for its end (taskgraph MissingMessageEnd). The
// delivery's turn ends and its prompt's result comes, in either order. The later of the two reports the
// claim idle once, with the delivery retired from the published view, because that report is the only
// wake of the waiting pass. Where the custody cannot be read, the end is reported too: each reader of the
// report reads the store again. A claim that the task path does not hold reports nothing, as
// TestTheRetirementOfADeliveryOfNoTaskLaunchThatIsNotTheRelaunchSentenceReportsNothing holds for a claim
// with no custody reader. A news-only start queued before the task path held the claim is reported the
// same way, because the custody that counts is the one at the delivery's end.
func TestTheEndOfADeliveryOfNoTaskLaunchOnAClaimTheTaskPathHoldsReportsTheIdleClaim(t *testing.T) {
	t.Parallel()
	news := RequestDeliver{Claim: testToken, ID: "outbox:29", Phase: phase.Implementing, Generation: 5,
		Task: "The approved design of LEGION-208 changed.", News: []byte(newsOnlyNews), NewsOnly: true}
	message := RequestDeliver{Claim: testToken, Task: "Please also read the design's new section."}
	for _, row := range []struct {
		name    string
		request RequestDeliver
		custody func(context.Context, claim.Token) (bool, error)
		heldAt  string
		want    []ClaimState
	}{
		{name: "a news-only start on a claim the task path holds", request: news, custody: heldByTheTaskPath, want: []ClaimState{StateIdle}},
		{name: "a person's message on a claim the task path holds", request: message, custody: heldByTheTaskPath, want: []ClaimState{StateIdle}},
		{name: "a news-only start where the custody cannot be read", request: news, custody: custodyUnread, want: []ClaimState{StateIdle}},
		{name: "a news-only start queued before the task path held the claim", request: news, custody: notHeldByTheTaskPath, heldAt: "turn start", want: []ClaimState{StateIdle}},
		{name: "a news-only start on a claim the task path does not hold", request: news, custody: notHeldByTheTaskPath},
		{name: "a person's message on a claim the task path does not hold", request: message, custody: notHeldByTheTaskPath},
	} {
		for _, order := range turnEndAndResultOrders {
			t.Run(row.name+": "+order.name, func(t *testing.T) {
				t.Parallel()
				h := newHarness(t)
				h.reach(StateReady)
				h.m.deps.TaskClaim = row.custody
				reports := &durableReports{}
				reports.listen(h)
				h.must(row.request)
				delivery := h.pending()
				if delivery.Relaunch() || delivery.TaskLaunch != nil || delivery.NewsOnly != row.request.NewsOnly {
					t.Fatalf("the claim holds %+v, want the requested delivery, which names no task launch", delivery)
				}
				h.must(StreamTurnStart{Claim: testToken})
				if heard, _ := reports.take(); !slices.Contains(heard, StateWorking) {
					t.Fatalf("the delivery's turn start reported the durable states %v, want working among them: the listener hears no report", heard)
				}
				if row.heldAt == "turn start" {
					h.m.deps.TaskClaim = heldByTheTaskPath
				}

				order.finish(h, delivery.ID)

				if c := h.claim(); c.State != StateIdle || c.Pending != nil {
					t.Fatalf("after the delivery's turn and result the claim stands %s holding %+v, want it idle with the delivery retired", c.State, c.Pending)
				}
				heard, published := reports.take()
				if !slices.Equal(heard, row.want) {
					t.Fatalf("the end of the delivery reported the durable states %v, want %v: a task pass that met the delivery waits for its end, "+
						"and only this report wakes it", heard, row.want)
				}
				if len(published) > 0 && published[0] != nil {
					t.Fatalf("when the idle report reached the daemon, the claim's published view still held %s pending: the wake reads that view "+
						"and offers the claim nothing", published[0].ID)
				}
			})
		}
	}
}

func heldByTheTaskPath(_ context.Context, token claim.Token) (bool, error) {
	return token == testToken, nil
}

func notHeldByTheTaskPath(context.Context, claim.Token) (bool, error) { return false, nil }

func custodyUnread(context.Context, claim.Token) (bool, error) {
	return false, errors.New("the store does not answer")
}
