// Package dispatchbody holds the body facts a caller outside this module needs without reading
// Markdown: Dispatch's published bounds, its block-id rule, its U+0000 JSON walk, its line-ending
// normalization and the tree shape its serializer route takes. A caller asks Dispatch's
// body-check and markdown-write routes for every answer that needs the Markdown engine.
package dispatchbody

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/blockaddr"
	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
)

// NulInJSON is the first string of the JSON value data that holds U+0000 - a member name or a
// value, in the order data writes them, every copy of a repeated member among them - and its
// place in data: planReason, tasks[0].text, a member's name with each U+0000 written as the six
// characters \u0000, or "body" for a bare string. found is false when no string holds one, and
// when data stops being JSON before one. The caller refuses with its own wording, saying where in
// value the U+0000 stands in its own count, and never sends value back.
func NulInJSON(data []byte) (place, value string, found bool) {
	return nuljson.NulInJSON("", data)
}

// BlockUnits is the longest one block of a body may be, in UTF-16 code units as Dispatch counts
// them, and ItemBlocks the most blocks one body may hold. They are here for a caller that must
// build a text at the bound rather than ask about one it already holds. Nothing here checks a
// body against them: the server enforces both itself on every route that takes a body.
const (
	BlockUnits = contracts.DispatchBlockUnits
	ItemBlocks = contracts.DispatchItemBlocks
)

// MaxBlockIDBytes is the most bytes a typed block's id holds, Dispatch's own bound
// (internal/dispatch/blockaddr), whose twin is MAX_BLOCK_ID_BYTES in @legion/contracts. A caller that
// takes a block id of a document from an agent holds it to this and to BlockIDHoldsControl, and to
// nothing narrower: an id may hold any character that is not a control character, `q:1`,
// `décision` and `a b` among them.
const MaxBlockIDBytes = blockaddr.MaxBlockIDBytes

// BlockIDHoldsControl reports whether id holds a character Dispatch's parser would not keep in a
// typed block's id: a control character, which is every rune below U+0020, U+007F, and the C1
// range U+0080 to U+009F. It is the one shape of a block id a caller refuses, beside
// MaxBlockIDBytes.
func BlockIDHoldsControl(id string) bool {
	return strings.ContainsFunc(id, func(r rune) bool { return r < 0x20 || r >= 0x7f && r <= 0x9f })
}

// LineFeeds is body with each CRLF and each lone CR a line feed, the normalization Dispatch makes
// of caller text before it reads it (pmdoc.LineFeeds, which the package's test holds this to). A
// caller normalises an agent's text with this before it builds a document tree around its lines.
func LineFeeds(body string) string {
	if !strings.Contains(body, "\r") {
		return body
	}
	return lineEndings.Replace(body)
}

var lineEndings = strings.NewReplacer("\r\n", "\n", "\r", "\n")
