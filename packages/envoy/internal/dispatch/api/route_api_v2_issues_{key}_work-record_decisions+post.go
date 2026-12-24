package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/work-record/decisions", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Scope: scopeProject, ProjectOf: projectPathIssue,
		Description: "Record the issue architect's decision at the record revision it read: the open obligations it " +
			"decides, and its actions, each a session_request for the Legion daemon to start (published as " +
			"work.session_requested with its runtime handle) or a verified close, which sets the issue done in the " +
			"same commit only while the close basis holds. The Idempotency-Key, a UUID, is the request id; the answer " +
			"is stored with the decision and answered again to a retry under the same key. Answers 200 with " +
			"answer committed, or refused with reason not_custodian, run_epoch_stale, mode_epoch_stale, mode_not_a2, " +
			"record_revision_stale or close_basis_unmet; a refused close publishes the close basis it read.",
		Handler: s.postWorkDecision, Resource: "work-record-decisions", Kind: kindComputation,
		Body:     requestBody{Kind: bodyJSON, Type: engineevent.EngineWorkDecisionRequest{}, Schema: engineBodySchema("EngineWorkDecisionRequest")},
		Shape:    routeShape{Status: http.StatusOK, Response: engineevent.EngineRequestAnswer{}},
		Replay:   replayRecovered(s, s.replayEngineAnswer),
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, issueClosedRefusal},
	}
})
