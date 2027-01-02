package dispatchbody

import (
	"strings"
	"testing"
)

const theDecisionBlock = ":::ask{urgency=\"med\"}\n" +
	"Which transport should we expose?\n\n- REST: the platform's own\n- gRPC: streaming\n:::"

func TestIsDecisionBlockAnswersTheDecisionBlockRefusalAlone(t *testing.T) {
	for _, tc := range []struct {
		name              string
		body              string
		refused, decision bool
	}{
		{"a body holding an ask block", "Lead text.\n\n" + theDecisionBlock + "\n", true, true},
		{"a body whose one block passes the unit bound", strings.Repeat("x", BlockUnits+1), true, false},
		{"a body of one block more than the count bound", strings.TrimSuffix(strings.Repeat("y\n\n", ItemBlocks+1), "\n\n"), true, false},
		{"a body Dispatch takes", "Lead text.\n\n- REST: the platform's own\n- gRPC: streaming\n", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Check(tc.body)
			if (err != nil) != tc.refused {
				t.Fatalf("Check = %v, want refused %t", err, tc.refused)
			}
			if got := IsDecisionBlock(err); got != tc.decision {
				t.Fatalf("IsDecisionBlock(%v) = %t, want %t", err, got, tc.decision)
			}
		})
	}
	if IsDecisionBlock(nil) {
		t.Fatal("IsDecisionBlock(nil) = true, want false: no error is no refusal")
	}
}
