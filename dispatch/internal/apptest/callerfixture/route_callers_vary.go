//go:build testhooks

package callerfixture

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
)

// CallerSessionAnswersMounts are the reads of a session's answers, which carry the direct messages
// written to it, so a credential without the person scope reads them only for a session of its own
// person (refuseAnswersOfAnotherPerson).
var CallerSessionAnswersMounts = []string{"GET /api/v1/agents/{session_id}/answers", "GET /api/v2/agents/{session_id}/answers"}

const CallerAgentMark = "PUT /api/v1/me/agents/{session_id}/state"

func takeBackFilledPairs(t *testing.T, w *CallerWorld) {
	t.Helper()
	testcleanup.Add(t, func() {
		apitest.SeedExec(t, w.Database, "take back the mark that the session pairs are filled", `delete from session_projects_filled`)
	})
}
