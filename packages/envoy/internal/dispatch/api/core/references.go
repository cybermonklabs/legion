package core

import (
	"context"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
)

const ReferencesSinceWait = time.Second

// sinceHorizon is the event log's horizon for a read of the present, as Horizon.AwaitWithin
// answers it within wait: proven where it is at or above every event committed before the call.
func (s *Server) SinceHorizon(ctx context.Context, wait time.Duration) (int64, bool, error) {
	asked := s.Clock().Now()
	bound, cancel := s.Clock().WithTimeout(ctx, wait)
	defer cancel()
	defer func() { accesslog.TimingOf(ctx).AddHorizonWait(s.Clock().Now().Sub(asked)) }()
	return s.Horizon().AwaitWithin(ctx, bound)
}
