//go:build multiprocess && testhooks

package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// listenerHold holds each call of one ask until it is released. The caller ends a call after its window and asks
// again, so arrived names each subject once.
type listenerHold struct {
	arrived chan string
	release chan struct{}
	once    sync.Once

	mu   sync.Mutex
	seen map[string]bool
}

func (h *listenerHold) Release() { h.once.Do(func() { close(h.release) }) }

func (h *listenerHold) next(t *testing.T, what string) string {
	t.Helper()
	return testwait.Receive(t, what+" to reach Envoy", h.arrived)
}

func (h *listenerHold) await(ctx context.Context, subject string) error {
	select {
	case <-h.release:
		return nil
	default:
	}
	h.mu.Lock()
	first := !h.seen[subject]
	h.seen[subject] = true
	h.mu.Unlock()
	if first {
		h.arrived <- subject
	}
	select {
	case <-h.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// fakeListener is an Envoy that holds its callers, or that is being replaced.
type fakeListener struct {
	*busEnvoy

	// sending, where a test sets it before a process starts, sees each question of a send from its arrival on.
	sending func(key string) (ended func())

	mu             sync.Mutex
	known          []string
	holds          map[string]*listenerHold
	takeOverFrom   time.Time
	takeOverPhases [4]time.Duration
	takeOverReads  map[string]int
	gateMet        map[string]time.Time
}

func startFakeListener(t *testing.T, natsURL string, sessions ...envoytest.Session) *fakeListener {
	t.Helper()
	f := &fakeListener{
		busEnvoy: serveBusEnvoy(t, natsURL), holds: map[string]*listenerHold{},
		takeOverReads: map[string]int{}, gateMet: map[string]time.Time{},
	}
	f.setSessions(sessions...)
	f.Before(f.meet)
	return f
}

const quickMaintenanceSweep = 2 * time.Second

func (f *fakeListener) quickSweepEnv() map[string]string {
	env := f.env()
	env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = quickMaintenanceSweep.String()
	return env
}

func (f *fakeListener) setSessions(sessions ...envoytest.Session) {
	f.t.Helper()
	f.Forget(f.known...)
	f.known = nil
	f.Set(sessions...)
	for _, session := range sessions {
		f.known = append(f.known, session.ID)
	}
}

func (f *fakeListener) sessionListings() int { return f.Calls(envoytest.AskRoles, "") }

// hold holds each call of ask from now on: envoytest.AskResolve for the sends, by key, or envoytest.AskRead for
// the lookups of a session, by session.
func (f *fakeListener) hold(ask string) *listenerHold {
	hold := &listenerHold{arrived: make(chan string, 4096), release: make(chan struct{}), seen: map[string]bool{}}
	f.mu.Lock()
	defer f.mu.Unlock()
	if previous := f.holds[ask]; previous != nil {
		previous.Release()
	}
	f.holds[ask] = hold
	return hold
}

func (f *fakeListener) sendsUnder(key string) []envoytest.Send {
	f.t.Helper()
	var sends []envoytest.Send
	for _, send := range f.Sends() {
		if send.Key == key {
			sends = append(sends, send)
		}
	}
	return sends
}

type listenerTakeOverPhase int

const (
	takeOverOver listenerTakeOverPhase = iota
	takeOverRefusing
	takeOverStarting
	takeOverHandingOver
	takeOverUnknown
)

func (f *fakeListener) takeOver(refuse, starting, handingOver, unknown time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.takeOverFrom = time.Now()
	f.takeOverPhases = [4]time.Duration{refuse, starting, handingOver, unknown}
}

func (f *fakeListener) endTakeOver() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.takeOverFrom = time.Time{}
}

func (f *fakeListener) takeOverPhase(key string) listenerTakeOverPhase {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.takeOverFrom.IsZero() {
		return takeOverOver
	}
	elapsed := time.Since(f.takeOverFrom)
	for index, phase := range []listenerTakeOverPhase{takeOverRefusing, takeOverStarting, takeOverHandingOver, takeOverUnknown} {
		if elapsed -= f.takeOverPhases[index]; elapsed < 0 {
			return phase
		}
		if phase == takeOverHandingOver {
			met, ok := f.gateMet[key]
			if !ok {
				return takeOverHandingOver
			}
			elapsed = min(elapsed, time.Since(met))
		}
	}
	return takeOverOver
}

func (f *fakeListener) readsDuringTakeOver(sessionID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.takeOverReads[sessionID]
}

func (f *fakeListener) metStartingGate(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.gateMet[key].IsZero()
}

func (f *fakeListener) meet(ctx context.Context, call envoytest.Call) error {
	key, subject := "", ""
	if len(call.Sessions) > 0 {
		subject = call.Sessions[0]
	}
	if call.Ask == envoytest.AskResolve {
		key = call.Send.Key
		subject = key
		if f.sending != nil {
			defer f.sending(key)()
		}
	}
	phase := f.takeOverPhase(key)
	if call.Ask == envoytest.AskRead && phase != takeOverOver && phase != takeOverHandingOver {
		f.mu.Lock()
		f.takeOverReads[subject]++
		f.mu.Unlock()
	}
	switch {
	case phase == takeOverRefusing:
		return envoytest.Unavailable("no responders")
	case phase == takeOverStarting:
		return envoytest.Unavailable("service starting")
	case phase == takeOverHandingOver && call.Ask == envoytest.AskResolve:
		f.mu.Lock()
		if f.gateMet[key].IsZero() {
			f.gateMet[key] = time.Now()
		}
		f.mu.Unlock()
		return envoytest.Unavailable("service starting")
	}
	f.mu.Lock()
	hold := f.holds[call.Ask]
	f.mu.Unlock()
	if hold != nil {
		if err := hold.await(ctx, subject); err != nil {
			return err
		}
	}
	if phase == takeOverUnknown && call.Ask == envoytest.AskResolve {
		return envoytest.NoSession(call.Send.Session)
	}
	return nil
}
