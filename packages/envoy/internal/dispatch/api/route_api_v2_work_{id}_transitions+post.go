package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/workgraph"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/work/{id}/transitions", Auth: authAny, Versions: onlyV2,
		Description: "Prepare and commit an operation-bound change of a bound original, or prepare a disposition for the single selection writer. " +
			"A transition changes only what it names, each change from the value it names as current: the manager (a handover, which changes the manager alone), " +
			"parent_change (a reparent into containing_workflow_id, or a detach, each naming expected_containing_workflow_id, the work's current containing workflow or null for none) " +
			"and allocation_change (assigned_allocation, naming expected_assigned_allocation). " +
			"A body that leaves out the manager, parent_change or allocation_change keeps the stored manager, containing workflow or allocation, so an omission is never a release or a detach. " +
			"A change whose expected current value is not the stored one is refused 409 WORK_REVISION_CONFLICT and nothing changes; a transition that names no change is refused 400 WORK_INPUT, " +
			"and so is a disposition that also names a manager, parent_change or allocation_change. " +
			"It needs the consent of each distinct manager whose workflow it changes, the work's current manager and the managers of the containing workflow the work leaves and of the one it joins, " +
			"and of the manager it hands over to; a manager who holds two of these consents gives one. " +
			"A disposition, a transfer or a cancel, takes the work out of its containing workflow, so it needs that workflow's manager's consent too, " +
			"beside the work's current manager's, a transfer's destination's manager's and a cancel's execution holder's. " +
			"The caller's own proven authority counts only for what it manages. " +
			"Every containing workflow a parent change names, the containing workflow a disposition takes the work out of, and every destination, names its expected management revision in expected_management_revisions; " +
			"a disposition that does not name the work's current containing workflow there is refused 409 WORK_REVISION_CONFLICT before any write, and is never stored pending. " +
			"Consent and the immutable prepared source-state reference are checked under all owner locks. " +
			"A handover preserves the running execution reservation and original source identity. " + canonicalWriteDescription,
		Handler: s.postWorkTransition, Resource: "transitions", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: canonicalTransitionInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: workgraph.WorkOperationReceipt{}, Also: []routeAnswer{{Status: http.StatusAccepted, Body: workgraph.WorkOperationReceipt{}}}},
		Scope: scopeProject, ProjectOf: projectPathCanonicalWork,
		IDs:      &idRoute{Reason: "the canonical WorkID of original work, not a document or daemon task/run id; prefixes are not accepted"},
		Replay:   replayRecovered(s, s.replayWorkOperation),
		Refusals: canonicalWriteRefusals(),
	}
})
