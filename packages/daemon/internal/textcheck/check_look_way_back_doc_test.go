package textcheck

import "testing"

func TestTheCheckLookWayBackExtractIsTheGuidesWayBackBlock(t *testing.T) {
	t.Parallel()
	assertTheExtractIsTheGuidesBlock(t, "../store/check_look_way_back_extract.txt",
		"Rolling back the release whose check report names its check",
		"UPDATE claims AS c")
}
