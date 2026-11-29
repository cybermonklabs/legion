package api

import (
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// planNodeAt identifies a node across pages and documents. A block id alone does not.
type planNodeAt struct{ kind, id string }

// planTreeOf reads the plan blocks in Dispatch's order. A tree parent decides where its block
// stands, but the written parent is unchanged. Held lets FromTree check written parents that
// name blocks of the given plan document.
func planTreeOf(answer dispatch.PlanTree) plan.Tree {
	tree := plan.Tree{Held: map[plan.BlockAt]bool{}}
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
	for _, tuple := range answer.Tuples {
		if tuple.Kind != "needs" {
			continue
		}
		from, ok := index[planNodeAt{tuple.From.Kind, tuple.From.ID}]
		if !ok {
			continue
		}
		end := tuple.To
		block := &tree.Blocks[from]
		block.TupleNeeds = append(block.TupleNeeds, plan.TreeNeed{
			At:      plan.BlockAt{Document: end.Document, ID: end.BlockID},
			Kind:    end.Kind,
			StoreID: end.ID,
		})
	}
	return tree
}
