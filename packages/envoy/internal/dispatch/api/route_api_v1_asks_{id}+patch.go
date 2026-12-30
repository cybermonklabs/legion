package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var routePatchV1AsksId = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPatch,
	Pattern: "/api/v1/asks/{id}",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightPathForAPI,
	Description: "Reword an open ask (its author, or a credential holding the person scope); a block ask's `:::ask` block is rewritten with it. A block ask whose block is in a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing; in an issue's decisions document once it is retired it is 409 DECISIONS_ARE_NODES instead: a decision is a `decision` block in the spec." +
		" Edit question, options, multiple or urgency on an open ask. A credential with the person scope can " +
		"edit another author’s open question, but not an approval ask. Dispatch records the person and any " +
		"acting agent. An asking session can edit its own question. Dispatch records that edit under the " +
		"session. The response contains edited_at. The ask.edited event contains the current ask, the prior " +
		"mutable fields and edited_by. This route cannot change the anchor selected at creation. For a block " +
		"ask, the block and ask row update in one transaction. The row uses the block’s parsed values if the " +
		"block is valid. Settlement does not restore the old wording. Settlement writes one version if the " +
		"edit leaves text that differs from the latest version. An urgency or multiple edit updates " +
		"attributes only. The body, formatting, links, marks and inner block IDs remain unchanged. A changed " +
		"question or option uses the Markdown parser. Only changed text is replaced. The normal document edit " +
		"rules apply to anchors inside that text. Resending unchanged values returns 200 and preserves " +
		"document text, block IDs and anchors. The ask row still records the edit. The retry creates no " +
		"document version. Text that the block would " +
		"not preserve returns 400 ASK_BLOCK_TEXT naming the field. For example, an option label cannot " +
		"contain a colon followed by a space. No edit is saved. Dispatch checks the submitted Markdown before " +
		"and after parsing. The pre-parse check counts each backslash, asterisk, underscore, tilde, backtick, " +
		"square bracket and less-than sign " + countAsFrequency(pmdoc.PlainTextEscapeWeight()) +
		". It counts each line feed " + countAsFrequency(pmdoc.PlainTextLineFeedWeight()) + ". Text above the weighted " +
		"element limit returns 413 CAP_EXCEEDED. A block edit returns 413 CAP_EXCEEDED if it makes the stored " +
		fmt.Sprintf("Markdown larger than before and larger than %d MiB, or heavier than before and heavier than %s ",
			pmdoc.MaxDocumentBytes>>20, core.RouteDescriptionNumbers.Sprintf("%d", pmdoc.MaxDocumentElements)) +
		"weighted elements. The ask text stays unchanged.",
	Handler:       askRoute((*askroutes.Routes).Edit),
	Successor:     core.SuccessorIs(http.MethodPatch, "/asks/{id}"),
	WriteClass:    core.ScopeProjectForAPI,
	WritesContent: true,
	ID:            &core.IdRoute{Kind: "ask", NotFound: apicode.NotFound},
	HidesRow:      core.MissingRowV1,
	Shape:         core.RouteShape{Status: http.StatusOK, Response: displaymodel.ShapedAsk{}, Request: askroutes.EditAskInput{}},
})

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPatch,
	Pattern:     "/api/v1/asks/{id}/reference",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Change an open ask's attached reference together with options, multiple or urgency. Supply ref and at least one of those fields. An empty ref clears the reference. Omit question and authored_question. Both changes are made by the same edit. A block ask is refused 400 ASK_BLOCK_TEXT: edit its `:::ask` block instead, so this route writes no document text.",
	Handler:     askRoute((*askroutes.Routes).EditReference),
	Successor:   core.SuccessorIs(http.MethodPatch, "/asks/{id}"),
	GoingExempt: "the edit-ask action uses the regular edit route on the server serving the catalogue",
	WriteClass:  core.ScopeProjectForAPI,
	ID:          &core.IdRoute{Kind: "ask", NotFound: apicode.NotFound},
	HidesRow:    core.MissingRowV1,
	Shape:       core.RouteShape{Status: http.StatusOK, Response: displaymodel.ShapedAsk{}, Request: askroutes.EditAskReferenceInput{}},
})
