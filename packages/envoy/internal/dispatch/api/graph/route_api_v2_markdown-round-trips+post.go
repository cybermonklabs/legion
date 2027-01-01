package graph

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/markdown-round-trips", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightDeployment,
		Description: fmt.Sprintf("The markdown Dispatch would store for markdown, the text an inline upload sends "+
			"as its content, or for file, base64, the bytes of a file an upload sends as its file part: the checks, the "+
			"parse and the render an upload of a markdown document makes of the text "+
			"alone, answered 200 markdown. The route writes nothing and reads no row. A caller compares the answer "+
			"with the text it holds, and refuses its own write where the two differ. A body naming both, or "+
			"neither, is 400 INVALID_INPUT; markdown \"\" and an empty file ask about the empty text. Text every upload "+
			"of a markdown document "+
			"refuses for the text alone, a replacement "+
			"included, is refused as that upload refuses it, with its status, code and words: 400 NUL_CHARACTER for "+
			"text holding U+0000, in the words the upload refuses its content with, 413 REQUEST_TOO_LARGE for text "+
			"past the bytes one document holds or making more elements than one write may, 400 INVALID_MARKDOWN for "+
			"markdown the parser refuses or whose rendering no reader reads back, 400 INVALID_ASK_BLOCK for an ask "+
			"that breaks its content rule in a text whose rendering no reader reads back, which that refusal names "+
			"instead, and a render that fails at the status the upload answers it with. A body with new_document true "+
			"is answered as the upload of a new document: it asks too for the refusals only a new document's seed "+
			"makes, which a replacement, judged against the document it replaces, relaxes: 400 INVALID_MARKDOWN for a "+
			"block id named on two blocks or an element this build cannot create yet, 400 INVALID_ASK_BLOCK for an ask "+
			"that breaks its content rule, 413 REQUEST_TOO_LARGE for text whose rendering is past the bytes or the "+
			"elements one document holds, and 400 INVALID_CI_CHECK for a check proved by CI that names merge-bot or "+
			"merge-window, carries a run, takes a when other than before_merge, names no negative control or names "+
			"ci-ok (ci-ok, or ci-ok (<why>)) in its ci_check, or any "+
			"check whose ci_repo is not one "+
			"GitHub owner/repo. Valid ordinary applicability needs no ci_check. A text that breaks two of the rules is "+
			"refused with the first the seed makes. A body without new_document is answered as the most permissive "+
			"replacement, one over a document that already holds what the text holds, takes the text: with the "+
			"markdown that replacement stores, or with the first refusal every upload makes of the text. Each refusal "+
			"of the text, whatever its status, carries the response header %s, valued %s; a caller reads only that the "+
			"header is there. No other answer of the route carries it, its 413 REQUEST_TOO_LARGE for a body past %d "+
			"bytes, as much as a document's text written as a JSON string, included. Text of whitespace alone that "+
			"none of these refuses is answered with the empty markdown. All of this holds for a file too, except that its "+
			"bytes are checked as a file's, in the words the upload refuses its file with: 400 NUL_CHARACTER for a file "+
			"holding U+0000 and 400 INVALID_UTF8 for one holding a byte that is not UTF-8. A body with file may hold %d "+
			"bytes, the largest file one document holds as base64; past that it is 413 REQUEST_TOO_LARGE, which carries "+
			"no such header.",
			contracts.TextRefusalHeader, TextRefusalMark, MarkdownRoundTripLimit, FileRoundTripLimit),
		Handler:  (&Server{Server: s}).postMarkdownRoundTripV2,
		Resource: "markdown-round-trips", Kind: routing.KindComputation, DelegationRead: true,
		Body:      routing.RequestBody{Kind: routing.BodyJSON, Type: markdownRoundTripV2Input{}, TextChecked: true},
		Shape:     core.RouteShape{Status: http.StatusOK, Response: MarkdownRoundTripResponse{}},
		Scope:     routing.ScopeNoWrite,
		BodyLimit: MarkdownRoundTripBodyLimit,
		Refusals: core.MarkdownWriteRefusals(core.UndeclaredKeyRefusal, core.ValueInvalidRefusal,
			apicode.Refusal{Condition: apicode.RoundTripTextHoldsNUL, Code: apicode.NULCharacter},
			apicode.Refusal{Condition: apicode.RoundTripFileNotUTF8, Code: apicode.InvalidUTF8}),
	}
})
