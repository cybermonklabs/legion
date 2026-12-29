package projection

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// TestTheStateNamesAHeadStillInFlight is the reader's half of the hold: when a head an open pull
// request of the issue still holds is the only thing the close waits for, the state says so and
// names it. Without the term the state holds nothing and the sentence falls through to the next
// read, which tells a reader the close waits for a read that will answer nothing.
func TestTheStateNamesAHeadStillInFlight(t *testing.T) {
	held := projectedAt.Add(-time.Hour)
	verifying := lineIssue("LEGION-9633", "LEGION-9633", "testing", phase.Verifying, "A")
	verifying = withStoredWait(t, verifying, record.StoredWait{
		Entered:  held.Add(-time.Hour),
		InFlight: []record.WaitHead{{Task: "default", Head: "8f0ecfb8a1ee42b3e6378561532842befd2946a3", Since: held}},
	})
	view, err := closeWaitView(verifying)
	if err != nil {
		t.Fatal(err)
	}
	want := []api.CloseWaitHeadView{{Task: "default", Head: "8f0ecfb8a1ee42b3e6378561532842befd2946a3", Since: held}}
	if view == nil || !slices.Equal(view.InFlight, want) {
		t.Fatalf("the close wait of %s = %+v, want the head still in flight %+v", verifying.Key, view, want)
	}
	const sentence = "It waits in verifying, and its close waits for head 8f0ecfb8a1ee42b3e6378561532842befd2946a3, " +
		"which an open pull request of this issue still holds."
	if got := closeWaitReason(view); got != sentence {
		t.Fatalf("the state says %q, want %q", got, sentence)
	}
}
