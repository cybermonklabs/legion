package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/workgraph"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/work-selections", Auth: authAny, Versions: onlyV2,
		Description: "Atomically select original public source coordinates and definitions, bindings, reservations and dispositions under the expected composition and per-work revisions. " +
			"A disposition, a transfer or a cancel, takes the work out of its containing workflow, so it needs the consent of each distinct manager whose workflow it changes: " +
			"the work's current manager, the manager of the containing workflow the work leaves and a transfer's destination's manager; a cancel also needs the work's execution holder's. " +
			"A manager who holds two of these consents gives one, and the caller's own proven authority counts only for what it manages. " +
			"The selection names the work's current containing workflow and every destination in expected_management_revisions; " +
			"a disposition whose containing workflow it does not name there is refused 409 WORK_REVISION_CONFLICT before any write, and is never stored pending. " +
			"Each entry of agreed_verification is a check {\"issue\", \"check\", \"version\"}: the issue it checks, the check's block id and its version, with a nonblank issue and check, a version of 1 or more and no other member. " +
			"An agreed_verification that is null or no list, or that holds any other entry, is refused 400 WORK_INPUT before any write; a body that leaves it out adds no check. " +
			"The existing original composition workflow receives one selection fact, including an empty selection. " + canonicalWriteDescription,
		Handler: s.postWorkSelection, Resource: "work-selections", Kind: kindCollection,
		Body:     requestBody{Kind: bodyJSON, Type: canonicalSelectionInput{}},
		Shape:    routeShape{Status: http.StatusOK, Response: workgraph.WorkOperationReceipt{}, Also: []routeAnswer{{Status: http.StatusAccepted, Body: workgraph.WorkOperationReceipt{}}}},
		Scope:    scopeProjectInBody,
		Replay:   replayRecovered(s, s.replayWorkOperation),
		Refusals: canonicalWriteRefusals(),
	}
})
