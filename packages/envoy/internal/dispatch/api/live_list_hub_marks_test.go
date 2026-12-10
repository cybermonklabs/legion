package api

import (
	"fmt"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An overflowed mark feed still keeps the relay's generation alive until its replacement stands.
// Otherwise the sole subscriber starts a new generation whose first cursor waits on the horizon,
// and the views cannot recover the changes their overflow lost until the old write ends.
func TestAnOverflowedSoleMarkFeedRecoversItsViewsWhileTheHorizonIsHeld(t *testing.T) {
	t.Parallel()
	kind := newTestListKind(rows(testListRow{ID: "a", Title: "before overflow"}))
	spec := kind.kind()
	// These marks do not move the view. Only taking the replacement feed can refresh it.
	spec.marks = func(*listView, listMark) bool { return false }
	rig := newLiveSocketRig(t, testServerOptions{listKinds: map[string]listKind{testListView: spec}}, nil)
	taken := make(chan struct{}, 8)
	resume := make(chan struct{})
	releaseIntake := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, releaseIntake)
	first := true
	rig.served.listHub.observe = func(note listHubNote) {
		if note.what == "marks taken" {
			taken <- struct{}{}
			if first {
				first = false
				<-resume
			}
		}
	}
	client := rig.dialBuild(t, "dev", asUser("alice"))
	client.send(t, liveSubscribe("l", testListLiveView(testListView), ""))
	client.snapshot(t, "l")
	testwait.Receive(t, "the sole mark feed, held before its first receive", taken)
	hub := rig.served.listHub
	testwait.Until(t, "the initial view and feed-take reads to finish", func() (string, bool) {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		for _, view := range hub.views {
			if view.marked || view.reading {
				return fmt.Sprintf("marked %t, reading %t", view.marked, view.reading), false
			}
		}
		return "idle", true
	})

	releaseHold := holdEventWrite(t, rig.database)
	kind.set(rows(testListRow{ID: "a", Title: "recovered after overflow"}))
	relay := rig.served.eventRelay
	relay.mu.Lock()
	generation := relay.generation
	if generation == nil || generation.subscribers != 1 || generation.marks.SubscriberCount() != 1 {
		relay.mu.Unlock()
		t.Fatal("the held intake is not the relay's sole mark subscription")
	}
	// Hold the real intake, not a smaller buffer: its production-sized feed must overflow.
	for range listMarkBuffer + 1 {
		generation.marks.Publish(listMark{Type: "test.overflow"})
	}
	remaining := generation.marks.SubscriberCount()
	relay.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("the deliberately overflowed mark stream still has %d subscribers", remaining)
	}
	releaseIntake()

	testwait.Until(t, "the replacement mark feed to stand without ending the held generation", func() (string, bool) {
		select {
		case <-generation.ended:
			t.Fatal("the sole overflowed subscription ended the relay generation before its replacement stood; a new first cursor must wait for the held horizon")
		case <-taken:
			return "replacement taken", true
		default:
		}
		return "waiting for replacement", false
	})
	delta := client.delta(t, "l")
	requireRowChanges(t, "the replacement feed's recovery delta before the hold ends", delta,
		[]testListRow{{ID: "a", Title: "recovered after overflow"}}, nil)
	relay.mu.Lock()
	same, subscribers := relay.generation == generation, generation.subscribers
	relay.mu.Unlock()
	if !same || subscribers != 1 {
		t.Fatalf("after recovery: same generation %t, subscriptions %d, want the original generation with its one replacement", same, subscribers)
	}
	releaseHold()
}
