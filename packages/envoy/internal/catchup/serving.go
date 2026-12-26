package catchup

import (
	"context"
	"fmt"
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

// servingGate is the replica's serving gate: which causes do not hold, whether the endpoints are
// registered, what runs when the replica stops serving, and the channel that closes when a cause
// next turns to hold (causesHold). Service.servingMu guards it.
type servingGate struct {
	notHolding [servingCauses]bool
	registered bool
	failed     string
	retrying   bool
	stops      []func(ctx context.Context)
	held       chan struct{}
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

// setServing records whether cause holds, with reason naming why it does not. When the replica
// served and cause turns false, it at once stops the NATS Services service on the answering
// connection (stopEndpoints), so it holds no endpoint subscription and answers no $SRV.PING, runs
// each function registered with onStopServing, and logs reason. When every cause holds again, it
// adds the service and its endpoints again (serveEndpoints) and starts again the consumptions it
// stopped (takeWork). A registration that fails stops what it added and reports the replica
// unhealthy, and the replica serves nothing (serving) until a later registration succeeds.
func (s *Service) setServing(cause servingCause, holds bool, reason string) {
	s.servingMu.Lock()
	gate := &s.gate
	if gate.notHolding[cause] == !holds {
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
	switch {
	case gate.registered && !gate.allHold():
		gate.registered = false
		s.stopEndpoints()
		ctx, cancel := serviceboot.FromStop(context.Background(), s.stop)
		for _, stop := range gate.stops {
			stop(ctx)
		}
		cancel()
	case !gate.registered && gate.allHold():
		s.registerLocked()
	}
}

func (s *Service) registerLocked() {
	gate := &s.gate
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
	gate.registered = true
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
		if ctx.Err() == nil && !s.gate.registered && s.gate.allHold() {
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

// serving reports whether the replica serves: its endpoints are registered, which setServing keeps
// only while every cause holds, so a replica whose registration failed serves nothing.
func (s *Service) serving() bool {
	s.servingMu.Lock()
	defer s.servingMu.Unlock()
	return s.gate.registered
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

// causeHolds reports whether cause holds.
func (s *Service) causeHolds(cause servingCause) bool {
	s.servingMu.Lock()
	defer s.servingMu.Unlock()
	return !s.gate.notHolding[cause]
}

// causesHold reports whether every one of causes holds, and the channel that closes when a cause
// next turns to hold, both under one lock, so a caller that waits on it for the last of causes to
// hold misses no turn.
func (s *Service) causesHold(causes ...servingCause) (bool, <-chan struct{}) {
	s.servingMu.Lock()
	defer s.servingMu.Unlock()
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
	s.workMu.Lock()
	defer s.workMu.Unlock()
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
	s.hooks.workDrops(ctx)
	s.workMu.Lock()
	defer s.workMu.Unlock()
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
