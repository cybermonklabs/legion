package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/decisions", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/issues/{key}/decisions"),
		Description: "The issue's decisions, read from the store as GET /api/v1/issues/{key}/decisions answers its " +
			"decisions member: each live `decision` block node of any of its documents and each answered ask the issue " +
			"asked, in the order of that read's entries, with its block, ref and text, its text_sha256 (a decision's " +
			"own words, none of the readings it closes with), kind agent for a decision and person for an answered ask " +
			"or a decision a person decided that nobody kept, the asks it came from, its uncertainty, whether it is " +
			"replaced, the version its words last changed in, the keep a person recorded, whether it waits for review, " +
			"and one link per spec node it shaped, each stale when the decision's words changed after the tie and the " +
			"node's text has not changed since. No read answers from the text of a decisions document. limit 1 to 200 " +
			"(default 50) and offset; document is the dispatch:// address of the issue's decisions document, or null if none stands. " +
			"A retired document stands again if it has a version newer than its latest retirement, or a content-changing update or checkpoint above its retirement's update mark. " +
			"entries stands beside them, the issue's whole list on every page, as GET /api/v1/issues/{key}/decisions answers it from the same read, " +
			"with the same members in the same order: the read of the store, one entry for each live ask node of a question the issue asked, on any of " +
			"its documents or on the issue itself, and each live `decision` block node of any of its documents, found by its node and not by a " +
			"block-index row, so a document that still owes its block index lists its decisions; a copy of an answered ask is no entry. Open asks " +
			"come first, oldest first, then every other entry by its time (an answer's, a resolution's, or the version its words last changed in). " +
			"Each entry names the node that holds it (node {kind, id}, ref, document {artifact_id, ref, block_id, block}), kind person for an ask, " +
			"agent for a decision and declined for an ask the person declined, its text (an ask's question, a decision's own words) and " +
			"text_sha256, an ask's question, options, urgency and multiple from its row and its answer_state, answer, selected, answered_by, " +
			"answered_at and resolution from its node, declined and declined_note (a declined ask carries no answer), a decision's uncertainty, " +
			"uncertainty_reason, kept_by and kept_text_sum, decided_by (the far end of its decided_by tuple, {kind, id, title?}: title is a " +
			"session's, the newest title it stamped on anything it wrote, absent for a person and for a session that stamped none), from_ask (a " +
			"decision's, the id of each ask its from_ask tuples reach; [] on an ask), replaced, kept, waiting_review, changed_version and " +
			"changed_at (the version its own words last changed in, readings left out), shaped (one link for each spec node a shaped tuple " +
			"reaches, with the tuple's event, the event that wrote the version the node's text last changed in, text_changed_event, stale, true " +
			"when the decision's own words changed after the tuple and the node's text has not changed since they did, and changed_since_tie, " +
			"true when the node's text changed after the tuple), and readings (each reading node whose part_of reaches it, with its authored_by, " +
			"null where it holds none). An entry whose stored value does not parse is left out and logged. " +
			"include=open_questions adds open_questions beside them, its open asks whose " +
			"block is in its spec, oldest first, each as GET /api/v2/asks answers it. 404 ISSUE_NOT_FOUND.",
		Handler:  s.listIssueDecisionsV2,
		Resource: "decisions", Kind: kindCollection, Key: "{block_id}",
		Query:    issueDecisionsV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: issueDecisionsV2{}},
		Refusals: documentRefusals(listRefusals(issueMissingRefusal)...),
	}
})
