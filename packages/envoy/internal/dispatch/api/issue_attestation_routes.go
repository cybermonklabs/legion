package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func (s *server) bindIssueRoutes() {
	s.attestations = issues.NewAttestations(issues.AttestationsDeps{
		Store:                s.deps.Store,
		RequireAuthenticated: s.requireAuthenticated,
		RequireIssue:         s.requireIssueV2,
		RequireIssueDaemon:   s.requireIssueDaemon,
		LockRecordedIssue:    s.lockRecordedIssue,
		Begin:                s.begin,
		Input:                v2Body[issues.AttestationInput],
		WriteHandlerError:    s.writeHandlerError,
		WriteError:           writeError,
		WriteJSON:            WriteJSON,
	})
	s.projectPipeline = issues.NewProjectPipeline(issues.ProjectPipelineDeps{
		Reader:                s.telemetry,
		Now:                   func() time.Time { return s.clock().Now() },
		Query:                 v2Query[issues.ProjectPipelineQuery],
		ParseRFC3339:          parseRFC3339,
		ProjectTelemetryScope: s.projectTelemetryScope,
		RequireAuthenticated:  s.requireAuthenticated,
		WriteError:            writeError,
		WriteJSON:             WriteJSON,
		LogReadFailure:        s.logTelemetryReadFailure,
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

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(issues.PullRequestAttestationsWriteRoute(s.attestations.PutPullRequest))
	row.Refusals = attestationWriteRefusals()
	return row
})

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(issues.ProjectPipelineRoute(s.projectPipeline.Get))
	row.Refusals = append([]apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal}, row.Refusals...)
	return row
})
