package textcheck

import "testing"

// The migration header is the way back the store tests run, and the rollback page is the one an
// operator runs. Keep their transactions identical and the migration entry linked to its section.
func TestTheClaimLaunchedDefinitionWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	const version = 20261211010000
	const section = "Rolling back the release that records the plan-role definition a claim's process launched with"
	const mark = "delete from schema_version where version = 20261211010000;"
	migration := migrationNames(t, version)[0]
	name := "the header of " + migration
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, version, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the rollback file's"}, section, mark)
	if err := entryLinkIn(shippedPages(t), migration, section); err != nil {
		t.Error(err)
	}
}
