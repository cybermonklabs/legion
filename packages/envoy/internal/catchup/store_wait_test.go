package catchup

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A replica that reported healthy and then waits for its queue's durable, as its bind does when its
// serving gate opens again while the storage connection still reconnects, reports starting, naming
// the durable, and healthy again once the bind succeeds; a report another part of the replica makes
// during the wait stands.
func TestAHealthyReplicaWaitingForItsDurableReportsHealthyOnceItBinds(t *testing.T) {
	t.Parallel()
	const durable = "durable envoy-catchup of stream ENVOY_CATCHUP_REQUESTS"
	for _, row := range []struct {
		name        string
		during      func(s *Service)
		status, why string
	}{
		{"no other report", func(*Service) {}, listenerwire.HealthHealthy, ""},
		{"an unhealthy report during the wait", func(s *Service) {
			s.report(listenerwire.HealthUnhealthy, "the endpoints could not be added")
		}, listenerwire.HealthUnhealthy, "the endpoints could not be added"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := &Service{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			s.report(listenerwire.HealthHealthy, "")
			binds := 0
			var waitStatus, waitWhy string
			err := s.awaitStore(testwait.Context(t), storeRead{durable, func(context.Context) error {
				binds++
				if binds == 1 {
					return fmt.Errorf("bus: bind the %s: %w", durable, bus.ErrReconnecting)
				}
				waitStatus, waitWhy = reportedHealth(s)
				row.during(s)
				return nil
			}})
			if err != nil {
				t.Fatalf("the wait ended with %v, want nil once the bind succeeds", err)
			}
			if waitStatus != listenerwire.HealthStarting || !strings.HasPrefix(waitWhy, "waiting for "+durable+", whose read failed") {
				t.Errorf("during the wait the replica reported %s %q, want starting, naming the %s whose read failed", waitStatus, waitWhy, durable)
			}
			if status, why := reportedHealth(s); status != row.status || why != row.why {
				t.Fatalf("after the bind the replica reports %s %q, want %s %q", status, why, row.status, row.why)
			}
		})
	}
}

// reportedHealth is the status and why of the health s last reported.
func reportedHealth(s *Service) (status, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.health.Status, s.health.Error
}
