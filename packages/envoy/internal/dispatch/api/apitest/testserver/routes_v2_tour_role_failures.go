//go:build testhooks

package testserver

import (
	"maps"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// TourRoleFailure is a failure of an agent as the issue's Legion daemon sends it, less the daemon's
// actor.
func TourRoleFailure() map[string]any {
	return map[string]any{
		"kind": "start_failed", "role": "implementer", "task": "default", "cause": "launch_refused",
		"detail": "the provider refused the launch", "launch": 1, "at": "2026-12-01T10:00:00Z",
	}
}

// RoleFailureRecord is the request of the issue's Legion daemon that records failure on issue.
func RoleFailureRecord(issue apitest.TourIssue, failure map[string]any) TourRequest {
	body := map[string]any{"actor": map[string]any{"kind": "session", "id": core.LegionDaemonSessionOfForTest(issue.Key)}}
	maps.Copy(body, failure)
	return TourRequest{Path: map[string]string{"key": issue.Key}, Body: body, As: TourBearer("agent-token")}
}
