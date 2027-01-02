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

func Deployment(cfg config.Config) capabilities.Deployment {
	return capabilities.Deployment{Decided: cfg.Capabilities.Decided, Runtime: cfg.Runtime.Name}
}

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
