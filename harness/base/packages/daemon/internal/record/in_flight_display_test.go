package record

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestCloseWaitDocumentNamesAHeadStillInFlight is the reader's half of the hold: when a head an open
// pull request still holds is the only thing the close waits for, close-wait.md says so. Without the
// section the document names nothing and a reader sees a close that waits for no reason it can read.
func TestCloseWaitDocumentNamesAHeadStillInFlight(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 25, 17, 20, 8, 0, time.UTC)
	wait, err := json.Marshal(StoredWait{Entered: since,
		InFlight: []WaitHead{{Task: "default", Head: "8f0ecfb8a1ee42b3e6378561532842befd2946a3", Since: since}}})
	if err != nil {
		t.Fatal(err)
	}
	document, err := CloseWaitDocument(Issue{Key: "LEGION-9633", CloseWait: wait})
	if err != nil {
		t.Fatalf("render close-wait.md: %v", err)
	}
	for _, want := range []string{
		"## Heads still in flight",
		"`8f0ecfb8a1ee42b3e6378561532842befd2946a3`",
		"which an open pull request of this issue still holds",
		"passed by task default",
	} {
		if !strings.Contains(document, want) {
			t.Errorf("close-wait.md holds no %q:\n%s", want, document)
		}
	}
	if _, err := ParseCloseWaitDocument(document); err != nil {
		t.Fatalf("read back close-wait.md: %v", err)
	}
}
