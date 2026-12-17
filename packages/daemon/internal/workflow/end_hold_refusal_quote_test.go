package workflow

import (
	"strconv"
	"strings"
	"testing"
)

// The refusals of a release of a hold for a fix or for CI (endHoldRefusal) quote each check they
// name as the fix's texts do (TestTheFixTextsQuoteEachCheckAndCase): FIX_RUNNING the fix's check,
// CI_PENDING each check of the head's CI that has not passed. Its red is either reason with the
// check written bare: it then holds the newline, and not the quoted name.
func TestTheEndHoldRefusalsQuoteEachCheck(t *testing.T) {
	t.Parallel()
	const head = "c0de000000000000000000000000000000000001"
	for _, tc := range []struct{ name, text string }{
		{"FIX_RUNNING", fixRunningReason("LEGION-208", "a", hostileCheck, head)},
		{"CI_PENDING", ciPendingReason("LEGION-208", head, []string{"lint", hostileCheck}, ciFailureClause(Walk{}), ciActs{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if strings.Contains(tc.text, "\n") || !strings.Contains(tc.text, strconv.Quote(hostileCheck)) {
				t.Fatalf("the reason = %q, want the check quoted as %s and no newline", tc.text, strconv.Quote(hostileCheck))
			}
		})
	}
}
