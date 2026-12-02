package textcheck

// internal/sim's page_doc_test.go reads no page and has no row: simulator_page_extract.txt, the
// copy of the simulator page's two regions it reads, stands in its own directory, and this row is
// what holds that copy to the page, in the text-check job.
//ci:reads docs/site/src/content/docs/legion/simulator.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheSimulatorPageExtractIsThePagesOwnLines
//ci:reads packages/daemon/internal/sim/simulator_page_extract.txt `packages/daemon/internal/textcheck/waiting_line_texts_test.go#readExtract` reads it as ../sim/simulator_page_extract.txt for TestTheSimulatorPageExtractIsThePagesOwnLines, the committed copy it holds the page's regions to (testdoc.ExtractRegions)

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testdoc"
)

// The simulator's page is held to the simulator by internal/sim's
// TestThePageGivesEachAssumptionAndEachMeasure, which fails for each assumption of sim.Assumptions
// and each measure of sim.MeasureGroups whose words the page's own region lacks. That comparison
// is in two halves, because a test that reads the page puts the page in its job's filter — a
// declared read applies to every compiled source file of a run — and a documentation-only edit
// would then start the whole daemon Go lane. The product half reads
// internal/sim/simulator_page_extract.txt, a copy of the page's two regions committed beside it;
// this half holds that copy to the page. Neither half alone is the guarantee: together they hold
// each region to the page and to the simulator.
//
// What it proves: each region of the copy is the run of the page's lines, byte for byte, that the
// region's own two markers bound, and those are the markers the product half reads it by, since
// internal/testdoc fails a test whose markers name no region of its copy. What it does not: that
// a region states an assumption or a measure, which is the product half's, and anything of the
// page no region covers.
const (
	// The committed copy, read from the package whose test reads it, and the page, read under
	// ../../../.. by shippedText.
	simulatorPageExtract = "../sim/simulator_page_extract.txt"
	simulatorPage        = "docs/site/src/content/docs/legion/simulator.md"
)

// Each region of the committed copy is the page's own lines between the region's two markers. An
// edit to either side alone fails here: a sentence reworded in the page and not in the copy would
// otherwise never reach the product test, which reads the copy and not the page; and a region
// copied from another place, or a marker the page no longer bounds that region by, would hold that
// test's facts to lines the page does not carry where a reader meets them. The failure prints the
// page's lines, so the fix is a paste.
func TestTheSimulatorPageExtractIsThePagesOwnLines(t *testing.T) {
	page := strings.Split(shippedText(t, simulatorPage), "\n")
	flat, lineOf := testdoc.FlattenKeepingLines(page)
	regions := testdoc.ExtractRegions(t, simulatorPageExtract, readExtract(t, simulatorPageExtract))
	if len(regions) == 0 {
		t.Fatalf("%s holds no region: its copy of the page is gone, and the doc test beside it is held to "+
			"nothing", simulatorPageExtract)
	}
	for _, region := range regions {
		first, last, _, err := testdoc.MarkedRun(flat, lineOf, region.Start, region.End)
		if err != nil {
			t.Errorf("%s's region from %q to %q is no run of %s: %v. The doc test beside the copy reads the "+
				"region by those two markers, so a marker the page does not bound that region by holds its "+
				"facts to lines nobody chose",
				simulatorPageExtract, region.Start, region.End, simulatorPage, err)
			continue
		}
		bounded := page[first : last+1]
		if slices.Equal(region.Lines, bounded) {
			continue
		}
		t.Errorf("%s's region from %q to %q is not %s's own lines %d-%d; %s. The doc test beside the copy "+
			"reads the region and not the page, so the two answer for the page only while they are equal. "+
			"Repaste the region from those lines, in the same commit as the edit that changed them:\n\n%s",
			simulatorPageExtract, region.Start, region.End, simulatorPage, first+1, last+1,
			simulatorFirstDifference(region.Lines, bounded), strings.Join(bounded, "\n"))
	}
}

// simulatorFirstDifference names the first line a region and the page's run disagree on, so a
// failing run points at the edit rather than at two blocks to compare by eye.
func simulatorFirstDifference(region, page []string) string {
	for at := range max(len(region), len(page)) {
		switch {
		case at >= len(region):
			return "the copy ends where the page carries " + strconv.Quote(page[at])
		case at >= len(page):
			return "the page ends where the copy carries " + strconv.Quote(region[at])
		case region[at] != page[at]:
			return "the copy's line " + strconv.Itoa(at+1) + " is " + strconv.Quote(region[at]) +
				" and the page's is " + strconv.Quote(page[at])
		}
	}
	return "they differ in no line"
}
