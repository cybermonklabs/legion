package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func newDaemonMetrics(cfg config.Config) *metrics.Registry {
	return metrics.New(cfg.Project, metrics.BuildInfo{Version: cfg.Release, Commit: cfg.Revision}, daemonMetricSets(cfg))
}

func daemonMetricSets(cfg config.Config) metrics.Sets {
	sets := metrics.Sets{Routes: api.RoutePatterns(), FrameClasses: shimwire.FrameTypes(), GitHubCallers: githubCallers}
	for _, kind := range record.OutboxKinds() {
		sets.OutboxKinds = append(sets.OutboxKinds, string(kind))
	}
	for _, p := range phase.AllValues() {
		sets.Phases = append(sets.Phases, string(p))
	}
	for _, role := range cfg.OverlayRoles() {
		sets.Roles = append(sets.Roles, string(role))
	}
	for _, state := range supervise.AllStates() {
		sets.ClaimStates = append(sets.ClaimStates, string(state))
	}
	for _, app := range appauth.Roles {
		sets.Apps = append(sets.Apps, string(app))
	}
	return sets
}

func backgroundMetrics(registry *metrics.Registry) context.Context {
	return metrics.With(context.Background(), registry)
}
