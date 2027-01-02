package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Convert the issue's pre-mortem document {slug}, by slug, into nodes, once {prevented_by, dry_run?, actor?}, in one transaction, written by the caller: first a moved_to tuple from the document's address to the lens about to be written, and the document retired: it leaves the issue's document list, takes no new text, its address answers the lens on GET /api/v1/references?to=, and each prevented_by at a check of the document is retracted, since nobody runs a retired document's checks; then one lens of kind pre-mortem under the issue, whose verdict is the document's verdict followed by its two closing sections, What a world-class implementation looks like and The smallest first slice that proves the model, word for word; under it one risk for risk 0 and each numbered risk of the document's newest version, each with its heading, early warning and prevention; and a prevented_by tuple to each check its entry names. prevented_by holds one entry {risk, checks, reason} for each risk the document holds: its number as the document numbers it, the dispatch:// addresses of the check blocks that prevent it, of any issue of the issue's project, empty for none, and why. An entry for a number the document does not hold, a number twice, a risk with no entry, an address that names no check block that is not gone and that the caller may see, a blank reason or check, and an entry of any other shape or type are 400 ARTIFACT_INPUT, naming the entry by its position from 1 and its risk number, or the risk no entry names; an entry naming a check of another project, of a retired document or of the document {slug} itself, which the conversion retires, is 400 INVALID_POINTER, naming the entry, its risk and the check by its address, in a dry run as in a real one: the store's rule on prevented_by refuses the write, which is rolled back, and the document stays unretired; a body that is not JSON is 400 INVALID_JSON; no document {slug} of the issue is 404 ARTIFACT_NOT_FOUND, a deleted document 410 ARTIFACT_DELETED, naming who deleted it and when, in a dry run as in a real one, and a document that holds no verdict, risk or closing section, or that something other than a conversion retired, 400 ARTIFACT_INPUT; " + core.BlockIndexOwedDescription("an entry naming a check", "the entry, its risk, the document and that version, in a dry run as in a real one") + ". No refusal writes a node or retires the document. " +
		"Typing in the document that no version holds yet is first made a version, with that version's own event, and the conversion reads it; the version stays when the call is then refused. " +
		"Typing that gets no version is 409 STATE_STALE, which says what helps. " +
		"With dry_run every write runs in a savepoint that is rolled back, and the answer is what the call would write, with no address; " +
		"a dry run makes no version and reads the newest one, so the conversion can hold typing that its dry run lacked. " +
		"A call, a dry run too, stopped at the 5 s bound of one server transaction before its commit, behind another writer, is 503 TRANSACTION_TIMEOUT and converted nothing; " +
		"one whose bound ends while its commit runs is 503 TRANSACTION_OUTCOME_UNKNOWN. Sending either again is safe: a document that was converted answers its lens. " +
		"A document converted already, one whose address carries a moved_to tuple, answers 200, writes nothing and names its lens. The conversion itself appends one event, the document's document.retired, whose reason names the lens, published once the request commits. Answers 200 {document {address, id, version, moved_to}, dry_run, already_converted, lens {address, kind, on, verdict}, risks [{number, address, heading, early_warning, prevention, prevented_by, reason}], summary}. A caller that sent Dispatch-Trees: 1 is also given the lens's verdict_tree and heading_tree, early_warning_tree and prevention_tree on each risk, a dry run's as well: each text as the tree a reader is shown.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).convertPremortemRoute(arg0, arg1)
	},
	GoingExempt: core.GoingWriteLeftOutToolCall,
	WriteClass:  routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: PremortemReport{}, Request: PremortemConvertInput{},
		Refusals: []routing.StatusBody{{Status: http.StatusGone, Body: core.ArtifactDeletedBody{}}},
	},
	WithholdsStoredSuccess: graphkit.WithholdsStoredGraphNodes((*PremortemReport).nodes),
})
