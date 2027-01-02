//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
	"testing"
)

func ApproveVersion(t *testing.T, handler http.Handler, artifactID, login string, number int) {
	t.Helper()
	review := ReviewDocument(t, handler, artifactID, login, "approved", "")
	if review.Version != number {
		t.Fatalf("%s approved version %d, want version %d: settlement wrote the block back before the approval landed", login, review.Version, number)
	}
}

// AnswerSentence is the reason of an approval that an answer carried from the version it names.
func AnswerSentence(from int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: the approver's answers to its ask blocks, given after the approval, were the whole change since it.", from)
}

// ReadingCarrySentence is the reason of an approval that a change of readings alone carried from the version it names.
func ReadingCarrySentence(from int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: the readings of its decisions and of its answered asks, which change no decision, were the whole change since it.", from)
}
