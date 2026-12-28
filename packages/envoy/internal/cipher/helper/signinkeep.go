//go:build linux

package helper

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipherclient"
)

func (b *Broker) keepSignIns(ctx context.Context) {
	every := b.signInKeepEvery
	if every <= 0 {
		every = cipherclient.SignInAskEvery
	}
	ticks := clock.NewTicker(b.clock(), every, false)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
			ticks.Took()
			if b.signInHolds.needed(time.Now()) {
				if _, err := b.SignIns.Current(ctx); err != nil && ctx.Err() == nil {
					b.logger().Warn("the helper could not trade the sign-in on this box to keep its launcher credential live; it asks again at the next tick", "error", b.URL.Error(err))
				}
			}
			ticks.Next()
		}
	}
}

type signInHolds struct {
	mu       sync.Mutex
	sessions map[string]heldEnrollment
}

type heldEnrollment struct {
	until   time.Time
	machine bool
}

func (h *signInHolds) needed(now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, held := range h.sessions {
		if !held.machine && held.until.After(now) {
			return true
		}
	}
	return false
}

func (h *signInHolds) session(id string, until time.Time, signIn bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sessions == nil {
		h.sessions = map[string]heldEnrollment{}
	}
	h.sessions[id] = heldEnrollment{until: until, machine: !signIn}
}

func (h *signInHolds) renewed(id string, until time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sessions == nil {
		h.sessions = map[string]heldEnrollment{}
	}
	held := h.sessions[id]
	held.until = until
	h.sessions[id] = held
}

func (h *signInHolds) ended(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.sessions, id)
}
