//go:build testhooks

package projects_test

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func fillNewestEventPairs(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "fill each issue's newest event pair", `
		update issues set (last_event_at, last_event_at_seq) = (
			select e.created_at, e.seq from events e where e.issue_key = issues.key and e.seq = issues.last_seq)
		where last_seq > 0 and last_event_at_seq is distinct from last_seq`)
}
