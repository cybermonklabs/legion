// Package dispatchblocks decodes a Dispatch version's display tree and typed-block facts.
// The server reads Markdown and its installed block schema; clients decode that answer and
// never need a Markdown parser or a copy of the server's schema.
package dispatchblocks

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/blockaddr"
)

// Node is the part of a ProseMirror display tree a client reads. Attributes remain JSON so a
// node added by a newer server does not change a client's decoding of nodes it already knows.
type Node struct {
	Type    string                     `json:"type"`
	Attrs   map[string]json.RawMessage `json:"attrs,omitempty"`
	Text    string                     `json:"text,omitempty"`
	Content []Node                     `json:"content,omitempty"`
}

// Decode decodes the display tree returned beside a version's Markdown, which must be a
// document node.
func Decode(data json.RawMessage) (Node, error) {
	var node Node
	if err := json.Unmarshal(data, &node); err != nil {
		return node, fmt.Errorf("decode Dispatch markdown_tree: %w", err)
	}
	if node.Type != "doc" {
		return node, fmt.Errorf("Dispatch markdown_tree has type %q, not doc", node.Type)
	}
	return node, nil
}

// ErrNoBlockFacts is a version answer that carries no typed_blocks: a Dispatch of a build before
// them, one that could not read the version's tree, or a version part of which the server's strict
// read refuses, whose tree draws that part as literal text. It is no reading of the version, never
// an empty one: a caller reads no block of such a version.
var ErrNoBlockFacts = errors.New("Dispatch answered no typed_blocks for the version: its server predates them, could not read its tree, or its strict read refuses part of it")

// Read takes the typed-block facts of a version answer beside the tree they were read from. An
// empty text has no tree and answers an empty list; a tree that is present must decode as a
// document. Blocks absent is ErrNoBlockFacts.
func Read(tree json.RawMessage, blocks *[]Block) ([]Block, error) {
	if blocks == nil {
		return nil, ErrNoBlockFacts
	}
	if len(tree) > 0 && string(tree) != "null" {
		if _, err := Decode(tree); err != nil {
			return nil, err
		}
	}
	return *blocks, nil
}

// Block is one typed block in document order. The server takes the first typed holder of an id
// and keeps unnamed blocks. Refs lists each block[] attribute's references, attributes by name.
type Block struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Refs []Ref  `json:"refs,omitempty"`
}

// Ref is a reference decoded by the server from a block[] attribute. Primary names the issue's
// primary document; Slug names every other document. Block is the decoded block id, and Pin is
// zero for an unpinned reference.
type Ref struct {
	Attribute string `json:"attribute"`
	Text      string `json:"text"`
	Issue     string `json:"issue,omitempty"`
	Project   string `json:"project,omitempty"`
	Primary   bool   `json:"primary"`
	Slug      string `json:"slug,omitempty"`
	Block     string `json:"block"`
	Pin       int    `json:"pin"`
}

// PinnedTo is the reference in Dispatch's canonical spelling, pinned to version.
func (r Ref) PinnedTo(version int) string {
	document := r.Slug
	if r.Primary {
		document = "spec"
	}
	unpinned, _ := blockaddr.Format(r.Issue, r.Project, document, r.Block, 0)
	return unpinned + "@v" + strconv.Itoa(version)
}

// RequirementIDs lists the ids of the requirement blocks the server read, in document order.
// An unnamed requirement cannot be referenced and is left out.
func RequirementIDs(blocks []Block) []string {
	var ids []string
	for _, block := range blocks {
		if block.Type == "requirement" && block.ID != "" {
			ids = append(ids, block.ID)
		}
	}
	return ids
}
