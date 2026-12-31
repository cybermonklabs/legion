package access

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

func (s *Server) TelemetryScope(ctx context.Context, r *http.Request, project string) (telemetry.Scope, error) {
	viewer, err := s.RequestViewer(ctx)
	if errors.Is(err, core.ErrNoRequestViewer) {
		viewer, err = s.CallerViewer(r.WithContext(ctx))
	}
	if err != nil {
		return telemetry.Scope{}, err
	}
	if !slices.Contains(viewer.Sees, project) {
		return telemetry.Scope{}, core.ErrProjectNotFound()
	}
	return telemetry.Scope{Project: project, Visible: viewer.Sees}, nil
}
