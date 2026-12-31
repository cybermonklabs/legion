package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// withResultsFacts is the one switch of the results GET's fallback (INFRA-8661 rule 18558ccf,
// step 1): under it, a GET of an issue's results reads each fact it finds missing from GitHub, as
// main's reader does, and each GitHub send of the read asks a permit first
// (delivery.ResultsPermit): none past the read's time limit (delivery.ResultsFactStop), none below
// the installation's floor, and one of the hour's comparisons or facts share. Each missing-fact
// read that sent is counted and logged once (delivery.ReadFact). Step 2 (INFRA-7179) removes this
// switch, and the GET then answers from the stored facts alone.
//
// Only the two GET routes take it (ReadIssueChecksView with no CI gate). The merge bot's gate read
// (gate_results.go) and the close's reads stay as main has them.
func (s *Server) withResultsFacts(ctx context.Context, issueKey string, readOnly bool) (context.Context, func()) {
	client := s.Deps.ResultsGitHubForAPI()
	if client == nil {
		return ctx, func() {}
	}
	pool := s.Deps.Store.Pool
	permit, done := delivery.NewResultsPermit(delivery.ResultsComparisonAllowance(pool), delivery.ResultsFactAllowance(pool),
		client.InstallationRemaining, &s.ResultsFactSharing)
	read := &delivery.ResultsRead{Issue: issueKey, ReadOnly: readOnly, Log: s.Log(), Meters: s.ResultsFactMeters}
	if actor, resolved := resolvedActor(ctx); resolved {
		read.AskerKind, read.Asker = actor.Kind, actor.ID
	}
	return delivery.WithResultsRead(ctx, read, permit), done
}
