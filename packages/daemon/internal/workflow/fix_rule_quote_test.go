package workflow

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// Each text of the fix rule that names a check, or the case its CI job ended in, quotes it as the
// fix's texts do (TestTheFixTextsQuoteEachCheckAndCase): the ci-failed notice to the owner, the
// implementer's repair sentence, the notice of a claim that failed while it ran a fix, and the
// reason of the way's move. Its red is any of these texts with the check or the case written
// bare: the text then holds the newline, and not the quoted name.
func TestTheFixRuleTextsQuoteEachCheckAndCase(t *testing.T) {
	t.Parallel()
	const head = "c0de000000000000000000000000000000000001"
	issue := record.Issue{Key: "LEGION-208", Phase: "reviewing"}
	fix := record.TaskFix{Fix: 1, Task: "a", Place: 1, Check: hostileCheck, Head: head, EndHead: head}
	for _, tc := range []struct {
		name, text string
		// quotesCase is whether the text names the case the check's CI job ended in.
		quotesCase bool
	}{
		{"the ci-failed notice", ciFailedNotice(issue, Walk{Task: "a"}, hostileCheck, head, "no fix takes it", ciActs{}).Reason, false},
		{"the repair sentence", ciFailureSentence(record.HeldCheckState{Check: hostileCheck, CICase: hostileCase}, head), true},
		{"the notice of a claim that failed while it ran the fix", fixClaimFailedReason(fix, "the pod did not start", "", "Each step keeps its result."), false},
		{"the reason of the way's move", wayMoveReason(fix), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if strings.Contains(tc.text, "\n") || !strings.Contains(tc.text, strconv.Quote(hostileCheck)) {
				t.Fatalf("the text = %q, want the check quoted as %s and no newline", tc.text, strconv.Quote(hostileCheck))
			}
			if tc.quotesCase && !strings.Contains(tc.text, strconv.Quote(hostileCase)) {
				t.Fatalf("the text = %q, want the case quoted as %s", tc.text, strconv.Quote(hostileCase))
			}
		})
	}
}
