package claudebridge

import "testing"

// A late interrupt can arrive after the stop request timed out. The recorded successful result
// still names aborted_streaming and must not certify a completed phase assignment.
func TestInterruptedResultNeverReportsCompleted(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", "replay interrupt-race-success.jsonl")
	r.open()
	for {
		frame := r.nextRaw()
		if frame["type"] == "prompt_result" {
			if frame["status"] != "aborted" {
				t.Fatalf("interrupted result status = %v, want aborted", frame["status"])
			}
			return
		}
	}
}
