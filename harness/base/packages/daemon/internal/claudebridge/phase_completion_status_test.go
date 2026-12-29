package claudebridge

import "testing"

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
