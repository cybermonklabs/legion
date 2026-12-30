package core

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/runlimit"
)

// OutlivingFor is runlimit.OutlivingFor on the server's clock.
func (s *Server) OutlivingFor(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return runlimit.OutlivingFor(ctx, s.Clock(), bound)
}

// DetachedFrom is runlimit.Outliving of ctx without the request's access-log line and without its
// auth timer, whose open reads the request's answer waits for (AuthTime.Join).
func DetachedFrom(ctx context.Context) (context.Context, context.CancelFunc) {
	return runlimit.Outliving(WithoutAuthTime(accesslog.Detached(ctx)))
}
