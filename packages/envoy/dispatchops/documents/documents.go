// Package documents declares Dispatch's operations on documents and on the text that one stores.
package documents

import (
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	wire "github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Operations is the module's set.
var Operations = routing.NewSet("documents", routing.Policy{})

// MarkdownRoundTripLimit is the bytes that a round trip's body may hold: a document's largest text,
// each byte of it written as the six characters of a JSON escape, and the members around it.
const MarkdownRoundTripLimit = 6*pmdoc.MaxDocumentBytes + 1<<10

// TextRefusalMark is the value of the header contracts.TextRefusalHeader on a refusal of the text
// itself. A caller reads only that the header is there.
const TextRefusalMark = "text"

// ErrMarkdownRoundTripTooLarge refuses a round trip's body past MarkdownRoundTripLimit.
var ErrMarkdownRoundTripTooLarge = wirekit.Errorf(apicode.CapExceededTooLarge,
	"request body exceeds %d bytes", MarkdownRoundTripLimit)

var RoundTripMarkdown = routing.Declare(Operations, routing.Operation[RoundTripMarkdownInput, RoundTripMarkdownAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost,
		Path:   "/markdown-round-trips",
		Description: fmt.Sprintf("The markdown Dispatch would store for markdown, the text an inline upload sends "+
			"as its content, or for file, base64, the bytes of a file an upload sends as its file part: the checks, the "+
			"parse and the render an upload of a markdown document makes of the text "+
			"alone, answered 200 markdown. The route writes nothing and reads no row. A caller compares the answer "+
			"with the text it holds, and refuses its own write where the two differ. A body naming both, or "+
			"neither, is 400 INVALID_INPUT; markdown \"\" and an empty file ask about the empty text. Text every upload "+
			"of a markdown document refuses for the text alone, a replacement included, is refused as that upload "+
			"refuses it, with its status, code and words: 400 NUL_CHARACTER for "+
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
			"holding U+0000 and 400 INVALID_UTF8 for one holding a byte that is not UTF-8.",
			contracts.TextRefusalHeader, TextRefusalMark, MarkdownRoundTripLimit),
	},
	Policy: routing.Policy{
		Caller:         routing.Caller{Kind: routing.CallerSignedIn},
		Versions:       routing.OnlyV2,
		Sight:          routing.SightDeployment,
		Resource:       "markdown-round-trips",
		Kind:           routing.KindComputation,
		DelegationRead: true,
		Scope:          routing.ScopeNoWrite,
		BodyLimit:      wirekit.BodyLimitOf(MarkdownRoundTripLimit, ErrMarkdownRoundTripTooLarge),
		Refusals: wirekit.MarkdownWriteRefusals(
			apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			wirekit.ValueInvalidRefusal,
			apicode.Refusal{Condition: apicode.RoundTripTextHoldsNUL, Code: apicode.NULCharacter},
			apicode.Refusal{Condition: apicode.RoundTripFileNotUTF8, Code: apicode.InvalidUTF8}),
	},
	Body: routing.BodyForm{TextChecked: true},
})

type RoundTripMarkdownInput struct {
	routing.Chain
	Body MarkdownRoundTripV2Input
}

type RoundTripMarkdownAnswer struct {
	Body wire.MarkdownRoundTripResponse
}

type MarkdownRoundTripV2Input struct {
	Markdown    *string `json:"markdown" description:"The text that an inline upload sends as its content. The body names this or file."`
	File        *[]byte `json:"file" description:"The bytes of a file that an upload sends as its file part. The body names this or markdown."`
	NewDocument bool    `json:"new_document,omitempty"`
}

var _ routing.JSONBodyValidator = (*MarkdownRoundTripV2Input)(nil)

func (input *MarkdownRoundTripV2Input) ValidateJSONBody([]byte) error {
	switch {
	case input.Markdown == nil && input.File == nil:
		return apicode.RefuseInput("markdown", apicode.InvalidInput, "the body names neither markdown nor file: send one of the two, an empty one for an empty text")
	case input.Markdown != nil && input.File != nil:
		return apicode.RefuseInput("file", apicode.InvalidInput, "the body names both markdown and file: send only one of the two")
	}
	return nil
}
