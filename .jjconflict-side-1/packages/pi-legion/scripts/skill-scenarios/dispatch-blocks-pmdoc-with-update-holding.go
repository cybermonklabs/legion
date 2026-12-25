package pmdoc

import "github.com/reearth/ygo/crdt"

func SkillScenariosForkCopy(txn *crdt.Transaction, fragment *crdt.YXmlFragment, live *Node) error {
	return UpdateHolding(txn, fragment, live, live)
}
