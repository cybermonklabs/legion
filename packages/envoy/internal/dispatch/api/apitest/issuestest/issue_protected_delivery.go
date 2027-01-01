//go:build testhooks

package issuestest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// RecordCloseDisposition stamps the close mark on the issue's newest issue.closed event, where
// the fact reads it at the issue's current close sequence. Dispatch's close writes that mark
// itself — verified for a close whose checks it ran, cancelled for a reasoned close short of
// delivery, and ordinary for a status change that no close request made — and this tree closes an
// issue without it, so the test writes the mark the close leaves.
func RecordCloseDisposition(t *testing.T, database *store.Store, issue, disposition string) {
	t.Helper()
	apitest.SeedExec(t, database, "the close of "+issue+" recorded "+disposition, `
		update events set payload = jsonb_set(payload, '{close}', jsonb_build_object('disposition', $2::text))
		where issue_key = $1 and type = 'issue.closed'
		  and seq = (select max(e.seq) from events e where e.issue_key = $1 and e.type = 'issue.closed')`,
		issue, disposition)
}

// CloseTestIssue closes the issue through the status write every caller uses.
func CloseTestIssue(t *testing.T, handler http.Handler, issue string) {
	t.Helper()
	closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", issue, closed.Code, closed.Body.String())
	}
}
