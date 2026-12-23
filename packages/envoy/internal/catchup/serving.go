package catchup

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
)

// servingCause is one of the facts a replica serves only while every one holds (setServing).
type servingCause uint8

const (
	// servingStartWait holds once the start check has read Dispatch's native removal step on and
	// fan-out's partitions owned (startCheck), and never turns false again in the process.
	servingStartWait servingCause = iota
	// servingHubCheck holds while the hub check passes on every connection the replica holds open.
	servingHubCheck
	// servingSendConn holds while the replica holds a usable sending connection.
	servingSendConn
	// servingRecordForm holds while every record the replica reads is of a form it knows.
	servingRecordForm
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
	}
	return fmt.Sprintf("cause_%d", c)
}

// servingGate is the replica's serving gate: which causes do not hold, whether the endpoints are
// registered, and what runs when the replica stops serving. Service.servingMu guards it.
type servingGate struct {
	notHolding [servingCauses]bool
	registered bool
	stops      []func(ctx context.Context)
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
// connection, so it holds no endpoint subscription and answers no $SRV.PING, runs each function
// registered with onStopServing, and logs reason. When every cause holds again, it adds the service
// and its endpoints again (serveEndpoints); a registration that fails reports the replica
// unhealthy, since nothing then serves while every cause holds.
func (s *Service) setServing(cause servingCause, holds bool, reason string) {
	s.servingMu.Lock()
	defer s.servingMu.Unlock()
	gate := &s.gate
	if gate.notHolding[cause] == !holds {
		return
	}
	gate.notHolding[cause] = !holds
	if !holds {
		s.logger.Warn("catch-up serves nothing while a cause does not hold", "cause", cause.String(), "reason", reason)
	}
	switch {
	case gate.registered && !gate.allHold():
		gate.registered = false
		s.mu.Lock()
		service := s.service
		s.service = nil
		s.mu.Unlock()
		if service != nil {
			if err := service.Stop(); err != nil {
				s.logger.Error("catch-up stop of its endpoints failed", "error", err)
			}
		}
		ctx, cancel := serviceboot.FromStop(context.Background(), s.stop)
		for _, stop := range gate.stops {
			stop(ctx)
		}
		cancel()
	case !gate.registered && gate.allHold():
		ctx, cancel := serviceboot.FromStop(context.Background(), s.stop)
		defer cancel()
		s.mu.Lock()
		answer := s.answer
		s.mu.Unlock()
		if err := s.serveEndpoints(ctx, answer); err != nil {
			if ctx.Err() == nil {
				s.report(listenerwire.HealthUnhealthy, err.Error())
				s.logger.Error("catch-up could not serve its endpoints", "error", err)
			}
			return
		}
		gate.registered = true
	}
}

// serving reports whether every cause holds.
func (s *Service) serving() bool {
	s.servingMu.Lock()
	defer s.servingMu.Unlock()
	return s.gate.allHold()
}

// causeHolds reports whether cause holds.
func (s *Service) causeHolds(cause servingCause) bool {
	s.servingMu.Lock()
	defer s.servingMu.Unlock()
	return !s.gate.notHolding[cause]
}

// onStopServing registers stop to run each time the replica stops serving, under a context that
// ends with the replica's stop.
func (s *Service) onStopServing(stop func(ctx context.Context)) {
	s.servingMu.Lock()
	defer s.servingMu.Unlock()
	s.gate.stops = append(s.gate.stops, stop)
}
