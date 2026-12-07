package textcheck

import "testing"

func TestTheProductionChecksWayBackMatchesTheGuide(t *testing.T) {
	const version = 20261207001429
	name := "the header of " + migrationNames(t, version)[0]
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, version, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator runs the guide's"},
		"Rolling back the release that keeps a production check for each merge",
		"delete from schema_version where version = 20261207001429;")
}
