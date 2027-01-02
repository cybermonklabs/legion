package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// projectKeptRefusal leaves a kept refusal its status and its code alone for a caller who doesn't see every project.
// Its words can name a hidden item, and they can quote what the request sent: a rule that looked for hidden names in
// them would tell the sender which of the names exist. A 404 keeps its words, since every caller gets those for a row
// that isn't there. The routes that change an issue have a rule of their own (ProjectKeptIssueKeys).
func (s *Server) projectKeptRefusal(ctx context.Context, status int, body []byte) ([]byte, error) {
	route, mounted := MountedRoute(ctx)
	if !mounted || status < http.StatusBadRequest || status == http.StatusNotFound ||
		route.Sight != routing.SightPath && route.Sight != routing.SightProjectSettings && route.Sight != routing.SightOwner ||
		answersIssue(route.Shape) || refusesOverIssues(route.Shape, status) {
		return body, nil
	}
	misses, err := CallerMissesProject(ctx, s.Deps.Store.Pool)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit the reason of a kept refusal whose reader is unverified", "route", RouteName(ctx), "error", err)
	} else if !misses {
		return body, nil
	}
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &refusal); err != nil {
		return nil, fmt.Errorf("decode a kept refusal: %w", err)
	}
	refusal.Error = keptRefusalText
	alone, err := json.Marshal(refusal)
	return append(alone, '\n'), err
}
