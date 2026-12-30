//go:build testhooks

package testserver

import (
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/testwait"
)

type NotePause struct {
	mu    sync.Mutex
	armed *PausePoint
}

type PausePoint struct {
	match   func(api.DeliveryHubNoteForTest) bool
	reached chan struct{}
	note    api.DeliveryHubNoteForTest
	resume  chan struct{}
	once    sync.Once
}

func PauseNotes(hub *api.DeliveryHubForTest) *NotePause {
	pause := &NotePause{}
	observe, lifetime := (*api.DeliveryHubObserveForTest(hub)), api.DeliveryHubLifetimeForTest(hub)
	(*api.DeliveryHubObserveForTest(hub)) = func(note api.DeliveryHubNoteForTest) {
		observe(note)
		pause.mu.Lock()
		point := pause.armed
		if point == nil || !point.match(note) {
			pause.mu.Unlock()
			return
		}
		pause.armed = nil
		point.note = note
		pause.mu.Unlock()
		close(point.reached)
		select {
		case <-point.resume:
		case <-lifetime.Done():
		}
	}
	return pause
}

func (p *NotePause) At(match func(api.DeliveryHubNoteForTest) bool) *PausePoint {
	point := &PausePoint{match: match, reached: make(chan struct{}), resume: make(chan struct{})}
	p.mu.Lock()
	p.armed = point
	p.mu.Unlock()
	return point
}

func (p *PausePoint) Wait(t *testing.T, what string) api.DeliveryHubNoteForTest {
	t.Helper()
	testwait.Receive(t, "the hub's note "+what, p.reached)
	return p.note
}

func (p *PausePoint) Proceed() { p.once.Do(func() { close(p.resume) }) }

func NoteIs(what string) func(api.DeliveryHubNoteForTest) bool {
	return func(note api.DeliveryHubNoteForTest) bool { return api.DeliveryHubNoteWhatForTest(&note) == what }
}

func (r *HubRig) RecomputesSince(mark int) int {
	return r.Count(mark, RecomputeBegin(api.DeliveryCauseChangeForTest))
}
