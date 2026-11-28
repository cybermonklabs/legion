package api

import (
	"maps"
	"net/url"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// planNodeAt identifies a node across pages and documents. A block id alone does not.
type planNodeAt struct{ kind, id string }

// planTreeOf reads the plan blocks in Dispatch's order. A tree parent decides where its block
// stands, but the written parent is unchanged. Only plan blocks and the block nodes they stand
// under can satisfy a written parent.
func planTreeOf(answer dispatch.PlanTree) plan.Tree {
	tree := plan.Tree{Issue: answer.Issue, Held: map[plan.BlockAt]bool{}}
	if len(answer.Room) != 0 {
		room := dispatch.RoomRef(answer.Issue)
		tree.Room = make(map[string]string, len(answer.Room))
		for _, document := range answer.Room {
			tree.Room[document] = room
		}
	}
	index := make(map[planNodeAt]int)
	for _, node := range answer.Nodes {
		if node.Block == nil {
			continue
		}
		if node.Document != "" {
			tree.Held[plan.BlockAt{Document: node.Document, ID: node.BlockID}] = true
		}
		if parent := node.Parent; parent != nil && parent.Document != "" {
			tree.Held[plan.BlockAt{Document: parent.Document, ID: parent.BlockID}] = true
		}
		index[planNodeAt{node.Kind, node.ID}] = len(tree.Blocks)
		tree.Blocks = append(tree.Blocks, plan.TreeBlock{
			Block:    plan.Block(*node.Block),
			Document: node.Document,
		})
	}
	for _, node := range answer.Nodes {
		if node.Parent == nil {
			continue
		}
		if i, ok := index[planNodeAt{node.Kind, node.ID}]; ok {
			if parent, ok := index[planNodeAt{node.Parent.Kind, node.Parent.ID}]; ok {
				tree.Blocks[i].Under = tree.Blocks[parent].ID
			}
		}
	}
	addTreeNeeds(tree, index, answer.Tuples)
	return tree
}

// addTreeNeeds keeps the needs written at the given version and adds the needs its tuples show.
// A tuple that names no plan block still adds a word, so validation can refuse that need.
func addTreeNeeds(tree plan.Tree, index map[planNodeAt]int, tuples []dispatch.TreeTuple) {
	blocks := tree.Blocks
	// Group by source so each block's words are read once, even if it has many needs tuples.
	targets := make(map[int][]*dispatch.TreeEnd)
	for i := range tuples {
		tuple := &tuples[i]
		if from, ok := index[planNodeAt{tuple.From.Kind, tuple.From.ID}]; ok && tuple.Kind == "needs" {
			targets[from] = append(targets[from], &tuple.To)
		}
	}
	if len(targets) == 0 {
		return
	}
	documents := make(map[string]string, len(blocks))
	for _, block := range blocks {
		documents[block.ID] = block.Document
	}
	for from, ends := range targets {
		block := &blocks[from]
		words := strings.Fields(block.Attributes["needs"])
		seen := make(map[plan.BlockAt]bool, len(words))
		for _, word := range words {
			if at := tree.NeedAt(word, documents); at.ID != "" {
				seen[at] = true
			}
		}
		written := len(words)
		for _, end := range ends {
			if to, ok := index[planNodeAt{end.Kind, end.ID}]; ok {
				at := plan.BlockAt{Document: blocks[to].Document, ID: blocks[to].ID}
				if !seen[at] {
					// An unescaped @ would be read as the start of a version pin.
					id := strings.ReplaceAll(url.PathEscape(at.ID), "@", "%40")
					words = append(words, at.Document+"#b-"+id)
					seen[at] = true
				}
			} else {
				words = append(words, end.Kind+":"+end.ID)
			}
		}
		if len(words) != written {
			attrs := maps.Clone(block.Attributes)
			if attrs == nil {
				attrs = make(map[string]string, 1)
			}
			attrs["needs"] = strings.Join(words, " ")
			block.Attributes = attrs
		}
	}
}
