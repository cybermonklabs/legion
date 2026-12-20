package projection

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// LEGION-811's merge finished with nothing merged, so its stored wait records its after_merge
// check c-after not run, for no merge to check, and its open child LEGION-812 holds its close. The
// state, which read_record hands on, lists c-after with the answer not_run and that reason, after
// the checks that hold the close, and `why` names the child, not c-after, since a check not run
// holds the close no longer. The faults it catches: a state that drops the checks not run, under
// which read_record shows no trace of them, and a `why` that names one as what the close waits for.
func TestTheStateListsAChecksNotRunWithoutWaitingForIt(t *testing.T) {
	since := projectedAt.Add(-time.Hour)
	verifying := lineIssue("LEGION-811", "LEGION-811", "testing", phase.Verifying, "A")
	verifying = withStoredWait(t, verifying, record.StoredWait{
		Entered:      since.Add(-time.Hour),
		NotRun:       []record.WaitCheck{{ID: "c-after", When: "after_merge", Answer: "not_run", Reason: "no merge to check", Since: since}},
		OpenChildren: []record.WaitIssue{{Key: "LEGION-812", Status: "in_progress", Since: since}},
	})
	view, err := closeWaitView(verifying)
	if err != nil {
		t.Fatal(err)
	}
	want := []api.CloseWaitCheckView{{ID: "c-after", When: "after_merge", Answer: "not_run", Reason: "no merge to check", Since: since}}
	if view == nil || !slices.Equal(view.Checks, want) {
		t.Fatalf("the close wait of %s = %+v, want the checks %+v", verifying.Key, view, want)
	}
	const sentence = "It waits in verifying, and its close waits for its open child LEGION-812, which is in_progress."
	if got := closeWaitReason(view); got != sentence {
		t.Fatalf("why of %s = %q, want %q", verifying.Key, got, sentence)
	}
}
