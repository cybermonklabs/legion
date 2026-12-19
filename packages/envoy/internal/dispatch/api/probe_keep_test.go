package api

// PROBE (scratch ref only, never for the pull request): the decision Keep test's xmin read, made
// after the outbox beside the server has recorded the event published, when one runs.

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// probeAwaitOutboxRecord waits, when an outbox runs beside a server on database's database, until
// that outbox has recorded event id published (events.published_at set), and logs that it did;
// with no outbox beside the server it waits for nothing and logs that.
func probeAwaitOutboxRecord(t *testing.T, database *store.Store, id int64) {
	t.Helper()
	name := database.Pool.Config().ConnConfig.Database
	if !slices.ContainsFunc(quietServersOn(name), func(quiet *quietServer) bool { return quiet.relaying }) {
		t.Logf("PROBE-KEEP %s: no outbox beside the server; event %d read as it stands", t.Name(), id)
		return
	}
	testwait.Until(t, "PROBE: the outbox to record the decision.kept event published", func() (bool, bool) {
		var published bool
		if err := database.Pool.QueryRow(context.Background(), `select published_at is not null from events where id = $1`, id).Scan(&published); err != nil {
			t.Fatalf("probe: read event %d: %v", id, err)
		}
		return published, published
	})
	t.Logf("PROBE-KEEP %s: the outbox recorded event %d published before the xmin read", t.Name(), id)
}
