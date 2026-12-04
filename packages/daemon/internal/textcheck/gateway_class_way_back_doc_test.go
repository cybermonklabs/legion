package textcheck

//ci:reads docs/kubernetes.md The rollback entry lookup uses shippedPages, which reads the guide and its migration list.
//ci:reads docs/rollbacks/*.md TestTheGatewayClassWayBackIsTheDocsBlock compares the operator's rollback block with the migration header.

import "testing"

// The way back of the release that marks controller and P0 issue pods for the model gateway stands
// in two files, the header of store migration 20261204093820_gateway_class and a fenced block of
// docs/rollbacks/20261204093820_gateway_class.md, and internal/store's
// TestTheGatewayClassKindRollsForwardAndItsWayBackRunsAgain runs the header's block over a store.
// This test holds the rollback file's block to that one, so the block an operator runs is the block
// that test proves, and the migration's entry in the rollback file links to its section.
func TestTheGatewayClassWayBackIsTheDocsBlock(t *testing.T) {
	const version = 20261204093820
	const section = "Rolling back the release that marks controller and P0 issue pods for the model gateway"
	const mark = "delete from schema_version where version = 20261204093820;"
	migration := migrationNames(t, version)[0]
	name := "the header of " + migration
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, version, name), Name: name, Label: "the header",
		Why: "the store test runs the header's block and an operator runs the rollback file's"}, section, mark)
	if err := entryLinkIn(shippedPages(t), migration, section); err != nil {
		t.Error(err)
	}
}
