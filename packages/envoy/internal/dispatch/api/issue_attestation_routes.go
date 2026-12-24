package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func (s *server) bindIssueAttestations() {
	s.attestations = issues.NewAttestations(issues.AttestationsDeps{
		Store: s.deps.Store,
		RequireAuthenticated: s.requireAuthenticated,
		RequireIssue: s.requireIssueV2,
		RequireIssueDaemon: s.requireIssueDaemon,
		LockRecordedIssue: s.lockRecordedIssue,
		Begin: s.begin,
		Input: v2Body[issues.AttestationInput],
		WriteHandlerError: s.writeHandlerError,
		WriteError: writeError,
		WriteJSON: WriteJSON,
	})
}

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(issues.AttestationsReadRoute(s.attestations.List))
	row.Refusals = []apicode.Refusal{issueMissingRefusal}
	return row
})

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(issues.AttestationsWriteRoute(s.attestations.Put))
	row.Refusals = attestationWriteRefusals()
	return row
})
