//go:build testhooks

package issues

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BoundIssueReadAtCutForTest = boundIssueReadAtCut

const EventFeedRouteForTest = eventFeedRoute

const IssueReadAtCutStatementTimeoutForTest = issueReadAtCutStatementTimeout

type ResolvedCheckForTest = ResolvedCheck

var ServerResolveCheckForTest = (*Server).resolveCheck

// RequireCIAbsenceForTest is main's RequireCIAbsence(ctx, check, tested) on this branch's path, as
// resolveResultCommit takes it once tested is known: the serving mode's reader, the CI records of
// tested's commit (resultCIRecords), then requireCIAbsence over them.
func (s *Server) RequireCIAbsenceForTest(ctx context.Context, check ResolvedCheck, tested checkkit.CheckStateSubject) error {
	q := s.Deps.Store.Pool
	event, err := s.Deps.EventCIServing(ctx, q)
	if err != nil {
		return err
	}
	var evidence cievents.Reader
	if event {
		evidence = s.Deps.CiEvidence()
	}
	selected, err := s.resultCIRecords(ctx, check, CIResultSubject{CheckStateSubject: tested, candidates: []checkkit.CheckStateSubject{tested}}, evidence)
	if err != nil {
		return err
	}
	return s.requireCIAbsence(ctx, q, check, selected.records, evidence)
}
