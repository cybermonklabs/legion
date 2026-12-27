package catchup

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
)

// servingCause is one of the facts a replica serves only while every one holds (setServing).
type servingCause uint8

const (
	// servingStartWait holds once every fact the start check reads lets the replica serve
	// (startCheck), and never turns false again in the process.
	servingStartWait servingCause = iota
	// servingHubCheck holds while the hub check passes on every connection the replica holds open.
	servingHubCheck
	// servingSendConn holds while the replica holds a usable sending connection.
	servingSendConn
	// servingRecordForm holds while every record the replica reads is of a form it knows.
	servingRecordForm
	// servingReplyPrefix holds while the hub lets the answering connection take answers under the
	// reply prefix the catch-up identity names (checkReplyPrefix).
	servingReplyPrefix
	servingCauses
)

func (c servingCause) String() string {
	switch c {
	case servingStartWait:
		return "start_wait"
	case servingHubCheck:
		return "hub_check"
	case servingSendConn:
		return "sending_connection"
	case servingRecordForm:
		return "record_form"
	case servingReplyPrefix:
		return "reply_prefix"
	}
	return fmt.Sprintf("cause_%d", c)
}

type servingGate struct {
	mu          sync.Mutex
	notHolding  [servingCauses]bool
	registered  bool
	registering chan struct{}
	held        chan struct{}

	failed   string
	retrying bool
	stops    []func(ctx context.Context)
}

// allHold reports whether every cause holds.
func (g *servingGate) allHold() bool {
	for _, not := range g.notHolding {
		if not {
			return false
		}
	}
	return true
}

func (s *Service) setServing(cause servingCause, holds bool, reason string) {
	if s.causeHolds(cause) == holds {
		return
	}
	s.servingMu.Lock()
	gate := &s.gate
	gate.mu.Lock()
	if gate.notHolding[cause] == !holds {
		gate.mu.Unlock()
		s.servingMu.Unlock()
		return
	}
	defer func() {
		s.servingMu.Unlock()
		if !holds {
			s.logger.Warn("catch-up serves nothing while a cause does not hold", "cause", cause.String(), "reason", reason)
		}
	}()
	gate.notHolding[cause] = !holds
	if holds && gate.held != nil {
		close(gate.held)
		gate.held = nil
	}
	allHold, registered := gate.allHold(), gate.registered
	if !allHold {
		gate.registered = false
	}
	gate.mu.Unlock()
	switch {
	case registered && !allHold:
		s.stopEndpoints()
		ctx, cancel := serviceboot.FromStop(context.Background(), s.stop)
		for _, stop := range gate.stops {
			stop(ctx)
		}
		cancel()
	case !registered && allHold:
		s.registerLocked()
	}
}

func (s *Service) registerLocked() {
	gate := &s.gate
	gate.mu.Lock()
	gate.registering = make(chan struct{})
	gate.mu.Unlock()
	defer func() {
		gate.mu.Lock()
		close(gate.registering)
		gate.registering = nil
		gate.mu.Unlock()
	}()
	ctx, cancel := serviceboot.FromStop(context.Background(), s.stop)
	defer cancel()
	s.mu.Lock()
	answer := s.answer
	s.mu.Unlock()
	if err := s.serveEndpoints(ctx, answer); err != nil {
		s.stopEndpoints()
		if ctx.Err() == nil {
			gate.failed = err.Error()
			s.report(listenerwire.HealthUnhealthy, gate.failed)
			s.logger.Error("catch-up could not serve its endpoints", "error", err)
			s.retryRegistration()
		}
		return
	}
	gate.mu.Lock()
	gate.registered = true
	gate.mu.Unlock()
	if failed := gate.failed; failed != "" {
		gate.failed = ""
		s.mu.Lock()
		if !s.stopping && s.health.Status == listenerwire.HealthUnhealthy && s.health.Error == failed {
			s.health = listenerwire.Health{Status: listenerwire.HealthHealthy}
		}
		s.mu.Unlock()
	}
	s.goTracked(func() {
		ctx, cancel := serviceboot.FromStop(context.Background(), s.stop)
		defer cancel()
		if err := s.takeWork(ctx); err != nil && ctx.Err() == nil {
			s.report(listenerwire.HealthUnhealthy, err.Error())
			s.logger.Error("catch-up could not take requests again", "error", err)
		}
	})
}

func (s *Service) retryRegistration() {
	if s.gate.retrying {
		return
	}
	s.gate.retrying = s.goTracked(func() {
		ctx, cancel := serviceboot.FromStop(context.Background(), s.stop)
		defer cancel()
		due, stop := s.hooks.registrationTick(ctx, storeRetryWait)
		defer stop()
		select {
		case <-ctx.Done():
		case <-due:
		}
		s.servingMu.Lock()
		defer s.servingMu.Unlock()
		s.gate.retrying = false
		s.gate.mu.Lock()
		register := !s.gate.registered && s.gate.allHold()
		s.gate.mu.Unlock()
		if ctx.Err() == nil && register {
			s.registerLocked()
		}
	})
}

func (h hooks) registrationTick(ctx context.Context, d time.Duration) (<-chan time.Time, func()) {
	if h.registrationTimer != nil {
		ctx, cancel := context.WithCancel(ctx)
		return h.registrationTimer(ctx, d), cancel
	}
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

func (s *Service) serving() bool {
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	return s.gate.registered
}

func (s *Service) servingAfterRegistration(ctx context.Context) bool {
	for {
		s.gate.mu.Lock()
		registering, registered := s.gate.registering, s.gate.registered
		s.gate.mu.Unlock()
		if registering == nil {
			return registered
		}
		select {
		case <-registering:
			if ctx.Err() != nil {
				return false
			}
		case <-ctx.Done():
			return false
		}
	}
}

// stopEndpoints stops the NATS Services service on the answering connection, where one stands, so
// the replica holds no endpoint subscription and answers no $SRV.PING.
func (s *Service) stopEndpoints() {
	s.mu.Lock()
	service := s.service
	s.service = nil
	s.mu.Unlock()
	if service != nil {
		if err := service.Stop(); err != nil {
			s.logger.Error("catch-up stop of its endpoints failed", "error", err)
		}
	}
}

func (s *Service) causeHolds(cause servingCause) bool {
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	return !s.gate.notHolding[cause]
}

func (s *Service) causesHold(causes ...servingCause) (bool, <-chan struct{}) {
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	if s.gate.held == nil {
		s.gate.held = make(chan struct{})
	}
	for _, cause := range causes {
		if s.gate.notHolding[cause] {
			return false, s.gate.held
		}
	}
	return true, s.gate.held
}

// onStopServing registers stop to run each time the replica stops serving, under a context that
// ends with the replica's stop.
func (s *Service) onStopServing(stop func(ctx context.Context)) {
	s.servingMu.Lock()
	defer s.servingMu.Unlock()
	s.gate.stops = append(s.gate.stops, stop)
}

// takeWork starts the queue's consumption (consume) and the owner retirements' consumption
// (consumeRetirements), each where it does not run, while the replica serves; a stop of serving
// stops both (dropWork), so a replica that serves nothing pulls no request.
func (s *Service) takeWork(ctx context.Context) error {
	raceTrace("WORK take asked by=%s", raceCaller())
	s.workMu.Lock()
	defer s.workMu.Unlock()
	raceTrace("WORK take begins by=%s serving=%v working=%v", raceCaller(), s.serving(), s.working())
	defer func() { raceTrace("WORK take ends serving=%v working=%v", s.serving(), s.working()) }()
	defer s.hooks.workSettles(ctx, s.working)
	if !s.serving() || s.stopped() {
		return nil
	}
	s.mu.Lock()
	store, consuming, retiring := s.store, s.consumption != nil, s.retirements != nil
	s.mu.Unlock()
	if !consuming {
		if err := s.consume(ctx, store); err != nil {
			return err
		}
	}
	if !retiring {
		if err := s.consumeRetirements(ctx); err != nil {
			return err
		}
	}
	if !s.serving() || s.stopped() {
		s.dropWorkLocked()
	}
	return nil
}

// dropWork stops the queue's and the owner retirements' consumptions where the replica serves
// nothing once it holds workMu: each pulls no more and returns once its handlers have sent their
// outcomes. A stop of serving runs it on a goroutine of its own, as the next registration runs its
// takeWork, so whichever takes workMu last decides from the gate as it stands then: a stop that
// comes once the replica serves again keeps both consumptions, which that takeWork found running
// or started.
func (s *Service) dropWork() {
	ctx, cancel := serviceboot.FromStop(context.Background(), s.stop)
	defer cancel()
	raceTrace("WORK drop asked")
	s.hooks.workDrops(ctx)
	s.workMu.Lock()
	defer s.workMu.Unlock()
	raceTrace("WORK drop begins serving=%v", s.serving())
	defer func() { raceTrace("WORK drop ends serving=%v working=%v", s.serving(), s.working()) }()
	defer s.hooks.workSettles(ctx, s.working)
	if s.serving() && !s.stopped() {
		return
	}
	s.dropWorkLocked()
}

func (s *Service) working() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.consumption != nil && s.retirements != nil
}

func (s *Service) dropWorkLocked() {
	s.mu.Lock()
	consumption, retirements := s.consumption, s.retirements
	s.consumption, s.retirements = nil, nil
	s.mu.Unlock()
	for _, c := range []*bus.Consumption{consumption, retirements} {
		if c != nil {
			if err := c.Stop(); err != nil {
				s.logger.Warn("catch-up's stop of a consumption failed to send an outcome", "error", err)
			}
		}
	}
}
