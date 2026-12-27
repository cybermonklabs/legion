package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
<<<<<<< 05a4f6ee
	OwnerRules:  []store.OwnerRule{store.OwnerStatesDerivedGraph},
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
	Auth:        authAny,
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
	Auth:        authAny,
=======
	OwnerRules: []store.OwnerRule{store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost, Pattern: "/api/v1/issues/{key}/artifacts/{slug}/premortem-convert", Auth: authAny,
>>>>>>> origin/legion/i19-e812
	Sight:       sightPath,
	Description: "Convert the issue's pre-mortem document {slug}, by slug, into nodes, once {prevented_by, dry_run?, actor?}, in one transaction, written by the caller: first a moved_to tuple from the document's address to the lens about to be written, and the document retired: it leaves the issue's document list, takes no new text, its address answers the lens on GET /api/v1/references?to=, and each prevented_by at a check of the document is retracted, since nobody runs a retired document's checks; then one lens of kind pre-mortem under the issue, whose verdict is the document's verdict followed by its two closing sections, What a world-class implementation looks like and The smallest first slice that proves the model, word for word; under it one risk for risk 0 and each numbered risk of the document's newest version, each with its heading, early warning and prevention; and a prevented_by tuple to each check its entry names. prevented_by holds one entry {risk, checks, reason} for each risk the document holds: its number as the document numbers it, the dispatch:// addresses of the check blocks that prevent it, of any issue of the issue's project, empty for none, and why. An entry for a number the document does not hold, a number twice, a risk with no entry, an address that names no check block that is not gone and that the caller may see, a blank reason or check, and an entry of any other shape or type are 400 ARTIFACT_INPUT, naming the entry by its position from 1 and its risk number, or the risk no entry names; an entry naming a check of another project, of a retired document or of the document {slug} itself, which the conversion retires, is 400 INVALID_POINTER, naming the entry, its risk and the check by its address, in a dry run as in a real one: the store's rule on prevented_by refuses the write, which is rolled back, and the document stays unretired; a body that is not JSON is 400 INVALID_JSON; no document {slug} of the issue is 404 ARTIFACT_NOT_FOUND, a deleted document 410 ARTIFACT_DELETED, naming who deleted it and when, in a dry run as in a real one, and a document that holds no verdict, risk or closing section, or that something other than a conversion retired, 400 ARTIFACT_INPUT; " + blockIndexOwedDescription("an entry naming a check", "the entry, its risk, the document and that version, in a dry run as in a real one") + ". Each writes nothing. With dry_run every write runs in a savepoint that is rolled back, and the answer is what the call would write, with no address. A document converted already, one whose address carries a moved_to tuple, answers 200, writes nothing and names its lens. The conversion appends one event, the document's document.retired, whose reason names the lens, published once the request commits. Answers 200 {document {address, id, version, moved_to}, dry_run, already_converted, lens {address, kind, on, verdict}, risks [{number, address, heading, early_warning, prevention, prevented_by, reason}], summary}. A caller that sent Dispatch-Trees: 1 is also given the lens's verdict_tree and heading_tree, early_warning_tree and prevention_tree on each risk, a dry run's as well: each text as the tree a reader is shown.",
	Handler:     (*server).convertPremortemRoute,
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: PremortemReport{}, Request: premortemConvertInput{},
		Refusals: []routeAnswer{{Status: http.StatusGone, Body: artifactDeletedBody{}}},
	},
})
