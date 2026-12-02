package textcheck

//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads the guide for TestTheTaskNumbersWayBackIsOneTextInTheHeaderAndTheGuide (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestTheTaskNumbersWayBackIsOneTextInTheHeaderAndTheGuide (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads packages/daemon/internal/textcheck/task_numbers_way_back_extract.txt `packages/daemon/internal/textcheck/waiting_line_texts_test.go#readExtract` reads the committed extract (through `packages/daemon/internal/textcheck/waiting_line_texts_test.go#quotedBody`)

import "testing"

func TestTheTaskNumbersWayBackIsOneTextInTheHeaderAndTheGuide(t *testing.T) {
	const (
		version = 20261202105859
		section = "Rolling back the release that adds task numbers"
		mark    = "delete from schema_version where version = 20261202105859;"
		extract = "task_numbers_way_back_extract.txt"
	)
	name := "the header of 20261202105859_task_numbers.up.sql"
	header := headersWayBack(t, version, name)
	if copied := quotedBody(t, extract); header != copied {
		t.Errorf("%s differs from %s:\n%s", name, extract, wayBackBlockDifference("the header", header, copied))
	}
	assertTheExtractIsTheGuidesBlock(t, extract, section, mark)
}
