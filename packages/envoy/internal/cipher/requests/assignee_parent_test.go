package requests

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type assigneeParentReader struct {
	entered chan context.Context
	ended   chan error
}

func (r assigneeParentReader) Assignee(ctx context.Context, _ string) (string, error) {
	r.entered <- ctx
	<-ctx.Done()
	err := ctx.Err()
	r.ended <- err
	return "", err
}

func TestTheAssigneeLookupOwnsItsThreeSecondParent(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	fake := clocktest.New(time.Now())
	m.Clock = fake
	reader := assigneeParentReader{entered: make(chan context.Context, 1), ended: make(chan error, 1)}
	m.Assignees = reader
	pod, key := newClaimPod(t, m, legionPlanner)
	start := fake.Now()
	answered := askingShared(t, m, pod, key)
	ctx := testwait.Receive(t, "the assignee lookup's own child context", reader.entered)
	fake.AwaitArmedAt(t, "the assignee lookup's three-second bound", start.Add(3*time.Second))
	fake.Set(start.Add(3*time.Second - time.Nanosecond))
	if ctx.Err() != nil {
		t.Fatalf("assignee context ended before its bound: %v", ctx.Err())
	}
	fake.Set(start.Add(3 * time.Second))
	if err := testwait.Receive(t, "the assignee read's cancellation", reader.ended); err == nil {
		t.Fatal("assignee read was not canceled")
	}
	got := testwait.Receive(t, "Create after its assignee bound", answered)
	requireSharedPending(t, got.value, got.err)
}
