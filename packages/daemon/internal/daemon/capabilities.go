// Package daemon: this file holds the deployment's capabilities — what the configuration alone
// states (Deployment) and what a boot, a live session or a repository cache adds to it
// (supervision.deploymentWith, supervision.caches) — and the live sessions' capability reports:
// how they are kept (capabilityReportStore), taken from a session's ready
// (supervision.capabilityReported), copied for the state route (supervision.capabilityReports),
// read from the store at boot (reportsOfClaims), and logged when the open set changes
// (supervision.reportCapabilities).
package daemon

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Deployment is the deployment's capabilities as the configuration alone states them
// (capabilities.Deployment): the decisions, the runtime, the pods that reserve no CPU and memory
// (config.Reservation.Reserved) and the pods that request less cpu or memory than their limit
// (config.Reservation.Burstable) — the issue pod, and the controller's pod when the daemon
// launches it. What boot learns (the broker login, the probe, model fallback) is the
// supervision's to add (supervision.deploymentWith); `legion config check` reports from this
// alone.
func Deployment(cfg config.Config) capabilities.Deployment {
	d := capabilities.Deployment{Decided: cfg.Capabilities.Decided, Runtime: cfg.Runtime.Name}
	k := cfg.Runtime.Kubernetes
	if k == nil {
		return d
	}
	measure := func(pod capabilities.Pod, reservation config.Reservation) {
		switch {
		case !reservation.Reserved():
			d.UnreservedPods = append(d.UnreservedPods, pod)
		case reservation.Burstable():
			d.BurstablePods = append(d.BurstablePods, pod)
		}
	}
	measure(capabilities.PodIssue, k.Resources.Issue)
	if cfg.ControllerLaunch == config.ControllerLaunchDaemon {
		measure(capabilities.PodController, k.Resources.Controller)
	}
	return d
}

func (s *supervision) deployment() capabilities.Deployment {
	var statuses []sandbox.CacheStatus
	if s.cacheStatuses != nil {
		statuses = s.cacheStatuses()
	}
	return s.deploymentWith(statuses)
}

func (s *supervision) deploymentWith(statuses []sandbox.CacheStatus) capabilities.Deployment {
	d := Deployment(s.cfg)
	if s.plan.secretsLogin != nil {
		d.SecretsLogin = s.plan.secretsLogin.LoginStatus().State
	}
	d.Probed, d.ModelFallback = s.probed, s.imageReport.ModelFallback
	d.ProbeCapacityWaits, d.ProbeCapacityReason = s.imageReport.CapacityWaits, s.imageReport.CapacityReason
	d.Caches = s.caches(statuses)
	if s.supervisor == nil {
		return d
	}
	s.reportMu.Lock()
	defer s.reportMu.Unlock()
	for _, m := range s.supervisor.supervised() {
		c := m.Published()
		report, ok := s.reports[c.Token]
		if !ok || c.Locator == nil || report.Locator.Incarnation != c.Locator.Incarnation {
			continue
		}
		if supervise.SaidReady(c.State) {
			d.Sessions = append(d.Sessions, capabilities.Session{Role: c.Role, Issue: c.Issue, Report: report})
		}
	}
	slices.SortFunc(d.Sessions, func(a, b capabilities.Session) int {
		return strings.Compare(string(a.Report.Claim), string(b.Report.Claim))
	})
	return d
}

func (s *supervision) caches(statuses []sandbox.CacheStatus) []capabilities.Cache {
	caches := make([]capabilities.Cache, 0, len(statuses))
	for _, status := range statuses {
		cache := capabilities.Cache{Repo: status.Repo.String(), Claim: status.Claim}
		if health := status.Health; health != nil {
			cache.Read, cache.Bytes, cache.VolumeError = true, health.Bytes, health.VolumeError
			cache.FetchOutOfSpaceAt, cache.RepackOutOfSpaceAt = health.FetchOutOfSpaceAt, health.RepackOutOfSpaceAt
			if health.VolumeBytes != nil {
				cache.VolumeBytes = *health.VolumeBytes
			}
			if health.AvailableBytes != nil {
				cache.AvailableBytes = *health.AvailableBytes
			}
			cache.Reported = health.VolumeBytes != nil || health.VolumeError != "" ||
				!health.FetchOutOfSpaceAt.IsZero() || !health.RepackOutOfSpaceAt.IsZero()
		}
		caches = append(caches, cache)
	}
	return caches
}

type capabilityReportStore interface {
	PutCapabilityReport(ctx context.Context, report capabilities.Report) error
}

func (s *supervision) capabilityReported(ctx context.Context, c supervise.Claim, report capabilities.Report) {
	s.reportMu.Lock()
	if s.reports == nil {
		s.reports = map[claim.Token]capabilities.Report{}
	}
	s.reports[c.Token] = report
	s.reportMu.Unlock()
	if err := s.reportStore.PutCapabilityReport(ctx, report); err != nil {
		s.log.Error("capabilities: the session's report could not be persisted; it is kept until the daemon stops", "claim", c.Token, "error", err)
	}
	encoded, _ := json.Marshal(report.Rows)
	log := s.log.With("claim", c.Token, "role", c.Role, "issue", c.Issue,
		"locator", report.Locator.Label(), "incarnation", report.Locator.Incarnation)
	log.Info("capabilities: session reported", "elapsedMs", report.ElapsedMs, "rows", string(encoded))
	for _, row := range report.Rows {
		if !row.OK {
			log.Warn(capabilities.State{Name: row.Name, Detail: row.Detail}.OpenLine(), "capability", string(row.Name))
		}
	}
}

func (s *supervision) capabilityReports() map[claim.Token]capabilities.Report {
	s.reportMu.Lock()
	defer s.reportMu.Unlock()
	return maps.Clone(s.reports)
}

func reportsOfClaims(reports []capabilities.Report, claims []supervise.Claim) map[claim.Token]capabilities.Report {
	tokens := make(map[claim.Token]bool, len(claims))
	for _, c := range claims {
		tokens[c.Token] = true
	}
	own := make(map[claim.Token]capabilities.Report, len(reports))
	for _, report := range reports {
		if tokens[report.Claim] {
			own[report.Claim] = report
		}
	}
	return own
}

func (s *supervision) reportCapabilities() []string {
	d := s.deployment()
	open := d.Open()
	names := make([]string, len(open))
	for i, name := range open {
		names[i] = string(name)
	}
	s.reportMu.Lock()
	defer s.reportMu.Unlock()
	if !slices.Equal(names, s.reportedGaps) {
		d.Log(s.log)
		s.reportedGaps = names
	}
	return names
}
