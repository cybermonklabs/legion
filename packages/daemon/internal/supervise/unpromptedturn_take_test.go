package supervise

import (
	"testing"
)

// The take's end report is the one record of the take's turn, so a refused turn of it counts once
// in the claim's run of provider-error turns and in its run of refused turns, and the same report
// sent again — the producer sends it until the daemon answers — is the same turn, and counts
// nothing more (recordTurnOutcome's repeat).
func TestAProviderErrorTakesEndReportCountsOnceHoweverOftenItIsSent(t *testing.T) {
	for name, sends := range map[string]int{
		"sent once":  1,
		"sent twice": 2,
	} {
		t.Run(name, func(t *testing.T) {
			h := workingTakeClaim(t)
			number := h.pending().Number
			report := RequestTurnOutcome{
				Claim: h.token, Generation: h.generation(), Sequence: 1, Refused: true, Task: number,
				Message: "529 overloaded_error: Overloaded", ProviderError: &ProviderError{Status: 529, Message: "overloaded_error"},
			}
			h.mustQuiet(StreamTurnEnd{Claim: h.token})

			for range sends {
				h.must(report)
			}

			if got := h.claim().ProviderErrorRun; got != 1 {
				t.Fatalf("the run of provider errors is %d after one refused turn, want 1", got)
			}
			h.wantRefusedRun(1)
		})
	}
}
