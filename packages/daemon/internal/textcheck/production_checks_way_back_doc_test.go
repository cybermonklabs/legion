package textcheck

import "testing"

//ci:reads docs/kubernetes.md docs/rollbacks/20261205161145_production_check_of_each_merge.md TestTheProductionChecksWayBackMatchesTheGuide reads the operator's rollback block.

func TestTheProductionChecksWayBackMatchesTheGuide(t *testing.T) {
	const version = 20261205161145
	name := "the header of " + migrationNames(t, version)[0]
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, version, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator runs the guide's"},
		"Rolling back the release that keeps a production check for each merge",
		"delete from schema_version where version = 20261205161145;")
}
