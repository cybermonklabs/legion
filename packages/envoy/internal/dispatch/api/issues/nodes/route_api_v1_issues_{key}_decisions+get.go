package nodes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/decisions",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "The issue's decision records: {entries, document, open_questions, decisions}. entries is the read of the store: one entry for each ask node of a question the issue asked, on any of its documents or on the issue itself, and each `decision` block node of any of its documents that the caller may see, each at any state but gone, found by its node and not by a block-index row; a copy of an answered ask is no entry. Open asks come first, oldest first, then every other entry by its time (an answer's, a resolution's, or the version its words last changed in). Each entry names the node that holds it (node {kind, id}, ref, document {artifact_id, ref, block_id, block}) and that node's state (live, proposed, settled or overtaken), kind person for an ask, agent for a decision and declined for an ask the person declined, its text (an ask's question, a decision's own words) and text_sha256, an ask's question, options, urgency and multiple from its row and its answer_state, answer, selected, answered_by, answered_at and resolution from its node, declined and declined_note (a declined ask carries no answer), a decision's uncertainty, uncertainty_reason, kept_by and kept_text_sum, decided_by (the far end of its decided_by tuple, {kind, id, title?}: title is a session's, the newest title it stamped on anything it wrote, absent for a person and for a session that stamped none), from_ask (a decision's, the id of each ask its from_ask tuples reach; [] on an ask), replaced, kept, waiting_review, changed_version and changed_at (the version its own words last changed in, readings left out), shaped (one link for each spec node a shaped tuple reaches, with the tuple's event, the event that wrote the version the node's text last changed in, text_changed_event, stale, true when the decision's own words changed after the tuple and the node's text has not changed since they did, and changed_since_tie, true when the node's text changed after the tuple), and readings (each reading node, at any state but gone, whose part_of reaches it and whose document the caller may see, in the order the readings were made, each with its state, its created_at, the time its node was made, which a server of an earlier build leaves out, its text, the reading's own words without its fence lines, null where the block index holds no text of it, and its authored_by, null where it holds none). An entry whose stored value does not parse is left out and logged. open_questions are the issue's open asks whose block is in its spec, oldest first. document and decisions are kept for one release for a page of the release before, and answer from the store: decisions is each decision node and each answered ask of entries in its old shape (kind agent or person, links from shaped, kept and waiting_review from the people's agreements with it), and document is the dispatch:// address of the issue's decisions document, or null if none stands. A retired document stands again if it has a version newer than its latest retirement, or a content-changing update or checkpoint above its retirement's update mark. No read answers from that document's text. index_owed, in the shape that GET /api/v1/issues/{key}/coverage answers, names the documents of the issue that can hold a question or a decision and whose newest version the block index does not hold yet: until it does, the answer can lack a question or a decision of such a document, or give an earlier text of it. The answer has no index_owed where no document is behind.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getIssueDecisions(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/issues/{key}/decisions"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory, WriteNote: core.DocsCompactionNote},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: issueDecisions{}, Params: issueDecisionsViewQuery{}},
})

type issueDecisionsViewQuery struct {
	View string `query:"view" enum:"spec-marks" description:"Read only decisions that shaped blocks in the issue's primary document, without duplicate compatibility members or open questions."`
}
