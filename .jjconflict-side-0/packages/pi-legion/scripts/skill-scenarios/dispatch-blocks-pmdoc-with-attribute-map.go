// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the block-id glue
// through which dispatch-blocks.go and dispatch-blocks-docs.go read and write a node's block id,
// the form for a commit whose pmdoc package declares type Attrs map[string]any, whose nodes hold
// their block id as the string their attributes map BlockIDAttr to. dispatch-blocks-glue.ts
// blockIdGlue selects this form from that declaration, and dispatch-blocks.ts buildDispatchBlocks
// adds it to the pmdoc package (`go build -overlay`); dispatch-blocks-pmdoc-with-attribute-struct.go
// is the other form. It reads and writes that one entry of the map alone.

package pmdoc

// SkillScenariosBlockID is node's block id: the string its attributes map BlockIDAttr to, "" where
// they map it to nothing or to a value that is no string.
func SkillScenariosBlockID(node *Node) string {
	id, _ := node.Attrs[BlockIDAttr].(string)
	return id
}

// SkillScenariosSetBlockID gives node the block id id, in place of any value its attributes map
// BlockIDAttr to.
func SkillScenariosSetBlockID(node *Node, id string) {
	node.Attrs[BlockIDAttr] = id
}
