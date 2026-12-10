package textcheck

import "testing"

// The way back of the release that names the variant on each step record stands on its procedure
// page, under "Rolling back the release that names the variant on each step record", which is
// where an operator reads it at a rollback and its one source. internal/store's
// TestTheStepVariantWayBackLeavesWhatTheReleaseBeforeReads runs the copy beside it,
// step_variant_way_back_extract.txt, over queued rows and kept starts; this test holds that copy
// to the procedure page's block, so the block an operator runs is the block that test proves.
const (
	// stepVariantWayBackExtract is the copy, read from the package whose test runs it.
	stepVariantWayBackExtract = "../store/step_variant_way_back_extract.txt"
	// stepVariantWayBackSection is the heading of the procedure page's section that gives the way back.
	stepVariantWayBackSection = "Rolling back the release that names the variant on each step record"
	// stepVariantWayBackMark is the line that strips the two members, which no other rollback's
	// block carries.
	stepVariantWayBackMark = "update outbox set payload = payload - 'experiment' - 'variant'"
)

// The copy internal/store runs is the procedure page's block, line for line. An edit to either
// side alone fails here: a line changed in the page and not in the copy would otherwise never
// reach the test that runs the copy.
func TestTheStepVariantWayBackExtractIsTheGuidesBlock(t *testing.T) {
	copied := quotedBody(t, stepVariantWayBackExtract)
	if copied == "" {
		t.Fatalf("%s carries nothing under its `#` header: internal/store's test of the way back has no "+
			"copy of the procedure page's block to run", stepVariantWayBackExtract)
	}
	guide, page := wayBackBlockOfTheGuide(t, stepVariantWayBackSection, stepVariantWayBackMark, stepVariantWayBackExtract)
	if copied == guide {
		return
	}
	t.Errorf("%s and %s's way back disagree:\n%s"+
		"internal/store's test runs the copy and an operator the procedure page's block; change them in one commit",
		stepVariantWayBackExtract, page, wayBackBlockDifference("the extract", copied, guide))
}
