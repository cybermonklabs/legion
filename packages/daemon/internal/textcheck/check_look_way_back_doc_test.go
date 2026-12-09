package textcheck

// internal/store's check_look_way_back_test.go runs the committed copy beside it and reads no
// text outside its package; these lines hold the copy to its rollback procedure page in the
// text-check job.

import "testing"

func TestTheCheckLookWayBackExtractIsTheGuidesWayBackBlock(t *testing.T) {
	t.Parallel()
	assertTheExtractIsTheGuidesBlock(t, "../store/check_look_way_back_extract.txt",
		"Rolling back the release whose check report names its check",
		"UPDATE claims AS c")
}
