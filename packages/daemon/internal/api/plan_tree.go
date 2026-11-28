package api

import (
	"maps"
	"net/url"
	"regexp"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// planNodeAt identifies a node across pages and documents. A block id alone does not.
type planNodeAt struct{ kind, id string }

// planTreeOf reads the plan blocks in Dispatch's order. A tree parent decides where its block
// stands, but the written parent is unchanged. The nodes and their parents show which blocks
// the issue holds, even where those blocks are not part of its plan.
func planTreeOf(answer dispatch.PlanTree) plan.Tree {
	tree := plan.Tree{Issue: answer.Issue, Held: map[plan.BlockAt]bool{}}
	blocks := make(map[planNodeAt]int)
	for _, node := range answer.Nodes {
		if node.Document != "" {
			tree.Held[plan.BlockAt{Document: node.Document, ID: node.BlockID}] = true
		}
		if parent := node.Parent; parent != nil && parent.Document != "" {
			tree.Held[plan.BlockAt{Document: parent.Document, ID: parent.BlockID}] = true
		}
		if node.Block == nil || node.Role == "context" || (node.Issue != "" && node.Issue != answer.Issue) {
			continue
		}
		block := node.Block
		blocks[planNodeAt{node.Kind, node.ID}] = len(tree.Blocks)
		tree.Blocks = append(tree.Blocks, plan.TreeBlock{
			Block:    plan.Block{ID: block.ID, Type: block.Type, Attributes: block.Attributes, Text: block.Text},
			Document: node.Document,
		})
	}
	for _, node := range answer.Nodes {
		if node.Parent == nil {
			continue
		}
		if i, ok := blocks[planNodeAt{node.Kind, node.ID}]; ok {
			if parent, ok := blocks[planNodeAt{node.Parent.Kind, node.Parent.ID}]; ok {
				tree.Blocks[i].Under = tree.Blocks[parent].ID
			}
		}
	}
	addTreeNeeds(tree.Blocks, blocks, answer.Tuples)
	return tree
}

// addTreeNeeds keeps the needs written at the given version and adds the needs its tuples show.
// A tuple that names no plan block still adds a word, so validation can refuse that need.
func addTreeNeeds(blocks []plan.TreeBlock, nodes map[planNodeAt]int, tuples []dispatch.TreeTuple) {
	// Group by source so each block's words are read once, even if it has many needs tuples.
	targets := make(map[int][]*dispatch.TreeEnd)
	for i := range tuples {
		tuple := &tuples[i]
		if from, ok := nodes[planNodeAt{tuple.From.Kind, tuple.From.ID}]; ok && tuple.Kind == "needs" {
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
			if at := treeNeedBlock(word, documents); at.ID != "" {
				seen[at] = true
			}
		}
		written := len(words)
		for _, end := range ends {
			if to, ok := nodes[planNodeAt{end.Kind, end.ID}]; ok {
				at := plan.BlockAt{Document: blocks[to].Document, ID: blocks[to].ID}
				if !seen[at] {
					words = append(words, at.Document+"#b-"+url.PathEscape(at.ID))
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

// treeNeedPin is the suffix that names a version rather than a different block (plan.fragmentID).
var treeNeedPin = regexp.MustCompile(`^v[1-9][0-9]*$`)

// treeNeedBlock reads a needs word as plan.FromTree does, including escaped ids and version pins.
func treeNeedBlock(word string, documents map[string]string) plan.BlockAt {
	if !strings.HasPrefix(word, "dispatch://") {
		return plan.BlockAt{Document: documents[word], ID: word}
	}
	at := strings.LastIndex(word, "#b-")
	if at < 0 {
		return plan.BlockAt{}
	}
	encoded, pin, pinned := strings.Cut(word[at+len("#b-"):], "@")
	if pinned && !treeNeedPin.MatchString(pin) {
		return plan.BlockAt{}
	}
	id, _ := url.PathUnescape(encoded)
	return plan.BlockAt{Document: word[:at], ID: id}
}
