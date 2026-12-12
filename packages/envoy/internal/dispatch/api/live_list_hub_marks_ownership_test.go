package api

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An intake can receive a buffered mark just before its last view ends, then wait for the hub's
// lock while a replacement view is made. The cancelled intake owns neither the new view nor a
// delivery to it. Hold markWhere at its clock read, before it takes the lock, to prove the order
// without racing applyMarks's select between the mark and cancellation.
func TestACancelledListMarkIntakeCannotMarkANewView(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	selected, proceed := make(chan struct{}), make(chan struct{}, 1)
	defer close(proceed)
	fake := clocktest.New(time.Now())
	clock := clocktest.WithNow(fake, func() time.Time {
		close(selected)
		<-proceed
		return fake.Now()
	})
	hub := newListHub(&server{}, t.Context(), hubClockOf{clock: clock}, map[string]listKind{
		testListView: {marks: func(*listView, listMark) bool { return true }},
	})
	oldKey := listViewKey{kind: testListView, reader: "old"}
	hub.views[oldKey] = &listView{key: oldKey, kind: testListView}
	marks := make(chan listMark, 1)
	marks <- listMark{ID: 1, Type: "ask.opened"}
	ended := make(chan bool, 1)
	go func() { ended <- hub.applyMarks(ctx, marks) }()
	testwait.Receive(t, "the old intake to receive the buffered mark", selected)

	hub.mu.Lock()
	cancel()
	delete(hub.views, oldKey)
	newKey := listViewKey{kind: testListView, reader: "new"}
	view := &listView{key: newKey, kind: testListView}
	hub.views[newKey] = view
	hub.mu.Unlock()
	proceed <- struct{}{}

	if testwait.Receive(t, "the cancelled old intake to end", ended) {
		t.Error("the old intake reported a closed feed, want cancellation")
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if view.marked {
		t.Error("the cancelled old intake marked the new view with its buffered event")
	}
}
