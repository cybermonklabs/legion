//go:build testhooks

package issuestest

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// RecordCloseDisposition replaces the mark of the issue's newest close, since a status write alone
// records the disposition ordinary.
func RecordCloseDisposition(t *testing.T, database *store.Store, issue, disposition string) {
	t.Helper()
	apitest.SeedExec(t, database, "the close of "+issue+" recorded "+disposition, `
		update events set payload = jsonb_set(payload, '{close}', jsonb_build_object('disposition', $2::text))
		where issue_key = $1 and type = 'issue.closed'
		  and seq = (select max(e.seq) from events e where e.issue_key = $1 and e.type = 'issue.closed')`,
		issue, disposition)
}
