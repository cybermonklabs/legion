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
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// `legion config check` has only the configuration, not the boot probe or live sessions.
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

// Read each claim's published state without waiting for a relaunch. A report from an earlier
// process does not describe the replacement, even if it resumes the same session.
func (s *supervision) deployment() capabilities.Deployment {
	d := Deployment(s.cfg)
	if s.plan.secretsLogin != nil {
		d.SecretsLogin = s.plan.secretsLogin.LoginStatus().State
	}
	d.Probed, d.ModelFallback = s.probed, s.imageReport.ModelFallback
	d.ProbeCapacityWaits, d.ProbeCapacityReason = s.imageReport.CapacityWaits, s.imageReport.CapacityReason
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

// capabilityReportStore is the store's keeping of each claim's latest capability report
// (store.Store.PutCapabilityReport), as capabilityReported persists one.
type capabilityReportStore interface {
	PutCapabilityReport(ctx context.Context, report capabilities.Report) error
}

// capabilityReported takes a session's report of the live rows, which its ready carried
// (api.Options.CapabilityReported): kept as its claim's latest, persisted, and logged — one line
// naming the session and every row it measured, then one warning per row whose check failed, so
// an operator reading the log at the ready sees what this session lacks without waiting for the
// tick's report. A store that refuses the write is logged and the report kept in memory all the
// same: the daemon runs the session and reports what it lacks, so a lost persistence loses a
// report at the next boot, never a claim.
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
	// A slice of strings and booleans always marshals.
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

// capabilityReports is a copy of every claim's latest report, for the state route
// (source.reports): the projection shows each claim its own, whatever process reported it, with
// the incarnation a reader compares to the claim's locator.
func (s *supervision) capabilityReports() map[claim.Token]capabilities.Report {
	s.reportMu.Lock()
	defer s.reportMu.Unlock()
	return maps.Clone(s.reports)
}

// reportsOfClaims is the stored reports of claims, by claim: the store is shared across projects,
// and another legion's sessions are not this deployment's.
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

// A controller tick reads the report only when it queues a wake. Logging on changes to the open
// set keeps each unresolved gap from producing a warning at every tick.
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
