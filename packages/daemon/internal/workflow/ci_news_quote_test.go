package workflow

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// Each sentence of what Legion does next that names a fix's check (nextSentence) quotes it as the
// fix's texts do (TestTheFixTextsQuoteEachCheckAndCase): the hold of a task's end for its fix, and
// the fix that runs. Its red is either sentence with the check written bare: it then holds the
// newline, and not the quoted name.
func TestWhatLegionDoesNextQuotesTheFixsCheck(t *testing.T) {
	t.Parallel()
	for _, next := range []record.CINext{record.CINextEndHoldFix, record.CINextFixRuns} {
		t.Run(string(next), func(t *testing.T) {
			text := nextSentence(ciNextOf{Next: next, Task: "a", Fix: 1, Check: hostileCheck, Head: "c0de000000000000000000000000000000000001"})
			if strings.Contains(text, "\n") || !strings.Contains(text, strconv.Quote(hostileCheck)) {
				t.Fatalf("the sentence = %q, want the check quoted as %s and no newline", text, strconv.Quote(hostileCheck))
			}
		})
	}
}
