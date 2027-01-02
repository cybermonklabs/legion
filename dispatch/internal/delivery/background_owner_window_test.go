//go:build testhooks

package delivery

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func TestAMoveOfAPullRequestHeadWaitsForEachBusyIssueBeforeItChangesARow(t *testing.T) {
	t.Parallel()
	for index, name := range []string{"the issue that it leaves", "the issue that it reaches"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			left, reached := seedHeadIssue(t, ctx, pool, 101), seedHeadIssue(t, ctx, pool, 102)
			broker := events.NewBroker()
			if err := UpsertPullRequestHead(ctx, pool, broker, attributedHeadRow(201, &left, sourceTitleBody)); err != nil {
				t.Fatalf("store the head attributed to %s: %v", left, err)
			}
			busy := []string{left, reached}[index]

			requireNoChangedRowInTheWait(t, pool, holdIssueOwnerLock(t, ctx, pool, busy), "the move of the head", func(writer *store.Pool) error {
				return UpsertPullRequestHead(ctx, writer, broker, attributedHeadRow(201, &reached, sourceBranch))
			})

			if from, to := len(attributionEvents(t, ctx, pool, left)), len(attributionEvents(t, ctx, pool, reached)); from != 2 || to != 1 {
				t.Errorf("%s holds %d attribution events and %s holds %d, want 2 (the first credit and the move) and 1", left, from, reached, to)
			}
		})
	}
}

func TestAStoredPassWaitsForABusyIssueBeforeItChangesARow(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2322
	storeFirstSourceDelivery(t, m.ctx, m.pool, number, firstSourcePull{
		title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-48", commits: []string{"Do the work"}, merged: true,
	}, &m.issues.own)
	want := m.moves()
	want[m.issues.own]++
	m.defaultRepository(nil)

	requireNoChangedRowInTheWait(t, m.pool, holdIssueOwnerLock(t, m.ctx, m.pool, m.issues.own), "the stored pass", func(writer *store.Pool) error {
		_, err := NewAttributor().AttributePullRequests(m.ctx, writer, m.broker, AttributionResolveBatch)
		return err
	})

	if got := m.moves(); !sameCounts(got, want) {
		t.Errorf("the issues hold %v attribution events, want %v: one move away from %s", got, want, m.issues.own)
	}
}

func TestADeployFanOutWaitsForABusyIssueBeforeItLocksOrChangesARow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	busy, free := seedLiveCheck(t, ctx, pool, 1101, ""), seedLiveCheck(t, ctx, pool, 1102, "")
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}

	requireNoChangedRowInTheWait(t, pool, holdIssueOwnerLock(t, ctx, pool, busy), "the fan-out", func(writer *store.Pool) error {
		_, err := FanOutDeploys(ctx, writer, events.NewBroker())
		return err
	})

	if got := deployEventsOf(t, ctx, pool); got[busy] != 1 || got[free] != 1 {
		t.Errorf("the deploy's events are %v, want one on %s and one on %s", got, busy, free)
	}
}
