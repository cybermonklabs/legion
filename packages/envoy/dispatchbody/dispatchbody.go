// Package dispatchbody answers whether Dispatch would refuse a body, for a caller outside this
// module. A caller that must know before it writes anything — one whose post is recorded first
// and sent later, where a refusal costs the text rather than the call — asks here and refuses
// its own caller with Dispatch's own answer, which that caller can act on: by sending a shorter
// text, or by taking out the ask block the text holds.
//
// The answer is the server's own. Check splits the body with the splitter behind every Dispatch
// route that takes one (internal/dispatch/itemblocks) and returns its refusal unchanged, so a
// caller refuses exactly what Dispatch refuses rather than approximating it with a reader of its
// own. Blocks reads a body's blocks, and the rows and items they hold, with Dispatch's own parse
// (internal/dispatch/pmdoc), so a caller that cuts a text too large for one write cuts it where
// Dispatch reads its blocks and items to stand. NulInJSON is the walk Dispatch's input layer reads
// every JSON request body with for a U+0000, so a caller that stores a body's strings in
// PostgreSQL finds the string Dispatch would refuse, by the same reading. That splitter, that parse
// and that walk are internal packages, unreachable from another module; this package is the one
// public door onto them, which is why it exists at all.
package dispatchbody

import (
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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

// Check answers the first rule Dispatch holds body to that it breaks, or nil when it breaks
// none: an *itemblocks.CountExceeded for a body of more blocks than ItemBlocks, else an
// *itemblocks.CapExceeded naming the first block over BlockUnits, else an
// *itemblocks.DecisionBlock naming the first block that holds an ask block, which
// IsDecisionBlock reads the answer apart by. The refusal is the server's, wording and all, over
// the field name "body", which is what the server's own body routes pass, so a caller's refusal
// of a text reads exactly as Dispatch's refusal of it would.
func Check(body string) error {
	return itemblocks.Check("body", body)
}

// IsDecisionBlock says whether err, an error Check answered, is the refusal of a body for the
// ask block it holds — an `:::ask` block, which the reader draws a decision card for and
// nobody can answer where it stands — rather than the refusal of one for a bound it passes. A
// caller outside this module cannot name that refusal's type, since it belongs to an internal
// package (*itemblocks.DecisionBlock), so it asks here instead; the answer is errors.As over
// Check's own error, so a refusal another error wraps is still read for what it is. A nil error
// is no refusal at all, and reads false.
func IsDecisionBlock(err error) bool {
	var decision *itemblocks.DecisionBlock
	return errors.As(err, &decision)
}

// Block is one top-level block of a body as Blocks answers it. Type is its node type. From and To
// are where it stands in the body as itemblocks.Split cuts a body it parses: from the start of the
// line it starts on to the start of the next block's line, less the spaces, tabs and line endings
// that end it. Items is the start of the line of each row of a table and of each item of a list
// the block holds, at any depth, in the body's order; a table's header row is no row here.
type Block struct {
	Type     string
	From, To int
	Items    []int
}

// Blocks answers body's top-level blocks as Dispatch's parse reads them (pmdoc.ItemStarts), with no
// bound on the elements body makes, for a caller that must cut a text too large for one write and
// cut it where Dispatch reads it, not where a reader of its own would: at a block's start, and
// within a table or a list at a row's or an item's line. The parse is the server's own, its block
// parsers included, so a list whose first item is empty stays one list over the items under it,
// and a typed block or a footnote definition stays one block across its empty lines, as Dispatch
// reads them. Blocks refuses a body the parse refuses, and one whose block starts it cannot place,
// for which itemblocks.Split cuts at blank lines instead.
func Blocks(body string) ([]Block, error) {
	// The parse answers one empty paragraph for a body of only whitespace, which holds none of the
	// body; Split answers no block for it.
	if strings.TrimSpace(body) == "" {
		return nil, nil
	}
	read, err := pmdoc.ItemStarts(body)
	if err != nil {
		return nil, err
	}
	blocks := make([]Block, len(read))
	for i, block := range read {
		if block.Start < 0 || block.Start > len(body) {
			return nil, errors.New("the parse places no start for one of the body's blocks")
		}
		from := strings.LastIndexAny(body[:block.Start], "\r\n") + 1
		if i > 0 && from <= blocks[i-1].From {
			return nil, errors.New("the parse places two of the body's blocks on one line")
		}
		blocks[i] = Block{Type: block.Type, From: from, Items: block.Items}
	}
	for i := range blocks {
		end := len(body)
		if i+1 < len(blocks) {
			end = blocks[i+1].From
		}
		blocks[i].To = blocks[i].From + len(strings.TrimRight(body[blocks[i].From:end], " \t\r\n"))
		if blocks[i].To == blocks[i].From {
			return nil, errors.New("the parse reads a block that holds no text")
		}
	}
	return blocks, nil
}

// BlockUnits is the longest one block of a body may be, in UTF-16 code units as Dispatch counts
// them, and ItemBlocks the most blocks one body may hold. They are here for a caller that must
// build a text at the bound rather than ask about one it already holds. Nothing here checks a
// body against them: the server enforces both itself on every route that takes a body, and Check
// reads them through the server's own splitter.
const (
	BlockUnits = contracts.DispatchBlockUnits
	ItemBlocks = contracts.DispatchItemBlocks
)

// MaxBlockIDBytes is the most bytes a typed block's id holds, Dispatch's own bound
// (internal/dispatch/text), whose twin is MAX_BLOCK_ID_BYTES in @legion/contracts. A caller that
// takes a block id of a document from an agent holds it to this and to BlockIDHoldsControl, and to
// nothing narrower: an id may hold any character that is not a control character, `q:1`,
// `décision` and `a b` among them.
const MaxBlockIDBytes = text.MaxBlockIDBytes

// BlockIDHoldsControl reports whether id holds a character Dispatch's parser would not keep in a
// typed block's id: a control character, which is every rune below U+0020, U+007F, and the C1
// range U+0080 to U+009F. It is the one shape of a block id a caller refuses, beside
// MaxBlockIDBytes.
func BlockIDHoldsControl(id string) bool {
	return strings.ContainsFunc(id, func(r rune) bool { return r < 0x20 || r >= 0x7f && r <= 0x9f })
}

// LineFeeds is body with each CRLF and each lone CR a line feed, the normalisation Dispatch's
// parser makes of every upload (internal/dispatch/pmdoc). A caller that writes an agent's text
// into a markdown document normalises it with this before it indents or quotes the lines, since
// Dispatch would otherwise turn a CR inside a line into a line break of its own and set that part
// of the text at the start of a line.
func LineFeeds(body string) string {
	return pmdoc.LineFeeds(body)
}
