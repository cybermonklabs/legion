package textcheck

//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads the guide for TestTheTaskNumbersWayBackIsOneTextInTheHeaderAndTheGuide (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestTheTaskNumbersWayBackIsOneTextInTheHeaderAndTheGuide (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

func TestTheTaskNumbersWayBackIsOneTextInTheHeaderAndTheGuide(t *testing.T) {
	const (
		version = 20261202105859
		section = "Rolling back the release that adds task numbers"
		mark    = "delete from schema_version where version = 20261202105859;"
	)
	name := "the header of " + migrationNames(t, version)[0]
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, version, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the guide's"},
		section, mark)
}
