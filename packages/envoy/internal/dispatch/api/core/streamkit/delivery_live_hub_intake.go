package streamkit

import (
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/eventkit"
)

const (
	hubReadRetry      = time.Second
	LegionLookUpLimit = 2 * time.Second
)

type HubInbox struct {
	mu       sync.Mutex
	heard    HubHeard
	Filled   chan struct{} `json:"-" dispatch:"private"`
	retrying bool
}

type HubHeard struct {
	Connected, Events bool                `json:"-" dispatch:"private"`
	States, Runs      map[string]struct{} `json:"-" dispatch:"private"`
}

func (b *HubInbox) Put(add func(*HubHeard)) {
	b.mu.Lock()
	add(&b.heard)
	b.mu.Unlock()
	eventkit.Signal(b.Filled)
}

func (b *HubInbox) RetryEvents(clock HubClock) bool {
	if !b.firstToRetry() {
		return false
	}
	clock.At(clock.Now().Add(hubReadRetry), func() {
		b.Put(func(heard *HubHeard) {
			b.retrying = false
			heard.Events = true
		})
	})
	return true
}

func (b *HubInbox) firstToRetry() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.retrying {
		return false
	}
	b.retrying = true
	return true
}

func (b *HubInbox) Take() HubHeard {
	b.mu.Lock()
	defer b.mu.Unlock()
	heard := b.heard
	b.heard = HubHeard{}
	return heard
}
