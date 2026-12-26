//go:build natslive || catchupload

package catchup

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// The external load program links the service without its package's _test exports.
func SetLoadPagePassed(cfg *Config, f func(context.Context, string, uint64, int, bool)) {
	cfg.hooks.pagePassed = f
}

func SetLoadCollectionEntering(cfg *Config, f func(context.Context)) {
	cfg.hooks.passEntered = f
}

func SetLoadSinglePageRead(s *Service, on bool) {
	s.singlePageRead.Store(on)
}

func SetLoadGuardReads(cfg *Config, wrap func(bus.JetStreamAPI) bus.JetStreamAPI) {
	cfg.hooks.guardReads = wrap
}

func SetLoadGuardWriting(cfg *Config, f func(context.Context, string, string)) {
	cfg.hooks.guardWriting = func(ctx context.Context, kind writeKind, subject string) {
		f(ctx, string(kind), subject)
	}
}

func SetLoadSlotsChanged(s *Service, f func(int, time.Time, uint64)) error {
	clock, ok := s.slots.clock.(processClock)
	if !ok {
		return fmt.Errorf("load slot observations require the service's real process clock")
	}
	s.slots.mu.Lock()
	defer s.slots.mu.Unlock()
	s.slots.loadChanges = append(s.slots.loadChanges, func(held int, at time.Duration, order uint64) {
		f(held, clock.start.Add(at), order)
	})
	return nil
}

func SetLoadReadAdmitted(s *Service, f func(listenerwire.CatchupStoredReadKind, []int, time.Time, uint64)) error {
	clock, ok := s.slots.clock.(processClock)
	if !ok {
		return fmt.Errorf("load token observations require the service's real process clock")
	}
	s.hooks.readAdmitted = func(kind listenerwire.CatchupStoredReadKind, slots []int, at time.Duration, order uint64) {
		f(kind, slots, clock.start.Add(at), order)
	}
	return nil
}

// ServingForTest reports whether s serves its endpoints now, so catchuptest.StartService waits for
// the replica it started rather than for the interest another replica's endpoints already give.
func ServingForTest(s *Service) bool { return s.serving() }
