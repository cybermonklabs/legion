// Package dispatchblocks reads the typed blocks of one version of a Dispatch document, for a
// caller outside this module: a reader that must know what a named version of a document held -
// which requirement blocks it marked, and which blocks each of its checks serves - where
// Dispatch's blocks route (GET /api/v1/artifacts/{id}/blocks) answers only the live document.
//
// The reading is the server's own. Read reads a version's markdown with the reader Dispatch shows
// a past version with: pmdoc.DisplayGrammar.ReadForDisplay in pmdoc.DisplayVersion, the mode the
// version route reads one in, in the grammar of the version's stamp (pmdoc.DisplayRenderingGrammar
// of pmdoc.StampReadsMath), as the server's version route reads it. It takes each typed block's
// references with the reader Dispatch's pointer check takes them with (pmdoc.BlockPointers, which
// parses each with text.CanonicalBlockRef), so a caller reads a version exactly as Dispatch reads
// it rather than approximating it with a parser of its own. Those readers are internal packages,
// unreachable from another module; this package is the one public door onto them, which is why
// it exists at all.
package dispatchblocks

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// MathRendererVersion is the first renderer_version of the math grammar (pmdoc.MathRendererVersion,
// the contract's boundary): Read reads a version stamped at or above it in the math grammar.
const MathRendererVersion = pmdoc.MathRendererVersion

// GrammarOf is the effective grammar of text cut from the rendering stamped stamp.
// It is false for an unstamped rendering and for text that reads alike in either grammar.
// Apply it to the compared block's body, not the document that holds it.
func GrammarOf(text string, stamp *int) bool {
	return pmdoc.GrammarOf(text, pmdoc.StampReadsMath(stamp))
}

// ReadsAlikeInEitherGrammar reports whether text reads the same in the base and math rendering
// grammars. Dollar-bearing text may read differently and needs its rendering's grammar.
func ReadsAlikeInEitherGrammar(text string) bool {
	return pmdoc.ReadsAlikeInEitherGrammar(text)
}

// Block is one typed block of a document version: its id as the markdown writes it ("" for a
// block whose markdown names none), its type as the block schema names it (`requirement`,
// `check`, `plan_task`, …) and every reference its `block[]` attributes hold, a block's
// attributes by name and each attribute's references in the order it holds them. A block of no
// such attribute, or of one holding no reference, has no Refs.
type Block struct {
	ID   string
	Type string
	Refs []Ref
}

// Ref is one reference a typed block's `block[]` attribute holds, as Dispatch reads it: the
// attribute holding it (a check's `serves`), the reference as written, and the block it names.
// The block is a block of a document of an issue (Issue), or of a project's document a project
// holds and no issue does (Project, Issue empty). Primary says the document is the issue's
// primary document, which a reference writes `dispatch://<ISSUE>/spec`; every other document is
// named by its slug (`dispatch://<ISSUE or PROJECT>/artifact/<slug>`), Slug being empty for the
// primary document. Block is the block's id as decoded from the reference's `#b-` fragment, and
// Pin the document version a pinned reference (`@v<N>`) names, 0 for an unpinned one.
type Ref struct {
	Attribute string
	Text      string
	Issue     string
	Project   string
	Primary   bool
	Slug      string
	Block     string
	Pin       int
}

// PinnedTo is the reference pinned to version of the document it names: Dispatch's canonical form
// of it (text.FormatBlockRef, the form Read takes every reference in) with `@v<version>` in place
// of the pin it was written with, if any.
func (r Ref) PinnedTo(version int) string {
	document := r.Slug
	if r.Primary {
		document = "spec"
	}
	unpinned, _ := text.FormatBlockRef(text.Ref{Kind: "block", IssueKey: r.Issue, Project: r.Project, ID: document, Block: r.Block})
	return unpinned + "@v" + strconv.Itoa(version)
}

// Read answers the typed blocks of markdown, one version's text of a Dispatch document, in
// document order, read in the grammar of stamp: that version's renderer_version, as the version
// route answers it, nil where no renderer stamped it. A stamp at or above MathRendererVersion
// reads the math grammar, where a display formula's source belongs to the formula and opens no
// block, whatever lines it holds; every other stamp, nil among them, reads the base grammar,
// where every dollar is text.
//
// It never refuses: a block the server's reader does not draw as a typed block reads as the
// literal text it is, and is no typed block here either. That is a directive of a name the block
// schema does not know, and a typed block the schema refuses, a `block[]` attribute holding
// anything but canonical block references (text.CanonicalBlockRef) among them, so every
// reference a listed block holds is one.
//
// A typed block repeating the id of a typed block before it is not listed, since the block index
// takes the first holder of an id for its node and lists no pointer of the repeat
// (pmdoc.BlockPointers): what a reader of the version finds under an id is the block listed
// under it here. A block whose markdown names no id repeats nothing and is always listed.
func Read(markdown string, stamp *int) []Block {
	var blocks []Block
	held := make(map[string]struct{})
	tree := pmdoc.DisplayRenderingGrammar(pmdoc.StampReadsMath(stamp)).ReadForDisplay(markdown, pmdoc.DisplayVersion)
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if !pmdoc.IsTypedBlock(node.Type) {
			return true
		}
		id := node.ID()
		if id != "" {
			if _, repeated := held[id]; repeated {
				return true
			}
			held[id] = struct{}{}
		}
		blocks = append(blocks, Block{ID: id, Type: node.Type, Refs: refsOf(node)})
		return true
	})
	return blocks
}

// RequirementIDs is the ids of the requirement blocks markdown, one version's text of a Dispatch
// document stamped stamp, marks, in document order (Read). A requirement block whose markdown
// names no id is no block a reference can name, so it is left out.
func RequirementIDs(markdown string, stamp *int) []string {
	var ids []string
	for _, block := range Read(markdown, stamp) {
		if block.Type == "requirement" && block.ID != "" {
			ids = append(ids, block.ID)
		}
	}
	return ids
}

// refsOf is every reference node's own `block[]` attributes hold, read by pmdoc.BlockPointers
// over node alone: its attributes without its content, so a typed block nested inside it is read
// as a block of its own and lends it none of its references.
func refsOf(node *pmdoc.Node) []Ref {
	pointers := pmdoc.BlockPointers(&pmdoc.Node{Type: node.Type, Attrs: node.Attrs})
	if len(pointers) == 0 {
		return nil
	}
	refs := make([]Ref, len(pointers))
	for index, pointer := range pointers {
		target := pointer.Target
		primary := target.IssueKey != "" && target.ID == "spec"
		slug := target.ID
		if primary {
			slug = ""
		}
		refs[index] = Ref{
			Attribute: pointer.Attribute, Text: pointer.Ref, Issue: target.IssueKey, Project: target.Project,
			Primary: primary, Slug: slug, Block: target.Block, Pin: target.Pin,
		}
	}
	return refs
}
