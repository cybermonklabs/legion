//go:build testhooks

package testserver

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"

	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (rig *RewriteRig) StoppedDefinition() string {
	rig.T.Helper()
	askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
	defined := rig.Define("alice", map[string]any{"ask_id": askID, "words": []string{"store"}})
	testwait.Returns(rig.T, "the first run to end", api.ServerDetachedForTest(rig.Served).Wait)
	StopDefinition(rig.T, rig.Database, defined.ID)
	return defined.ID
}

// StopDefinition leaves the run of definition id as a process that stopped leaves it: with no
// answer, and past the lapse of its heartbeat.
func StopDefinition(t testing.TB, database *store.Store, id string) {
	t.Helper()
	apitest.SeedExec(t, database, "a stopped run of definition "+id, `
		update definitions set started_at = now() - $2::interval, heartbeat_at = now() - $2::interval,
			finished_at = null, definitions = '[]' where id = $1::uuid`,
		id, conversationkit.IntervalOfForTest(askrows.RewriteHeartbeatLapse+time.Second))
}

func (rig *RewriteRig) HeldDefinition(id string) pgx.Tx {
	rig.T.Helper()
	holder, err := rig.Database.Pool.Begin(rig.T.Context())
	if err != nil {
		rig.T.Fatal(err)
	}
	testcleanup.Add(rig.T, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(rig.T.Context(), `select 1 from definitions where id = $1::uuid for update`, id); err != nil {
		rig.T.Fatalf("hold definition %s: %v", id, err)
	}
	return holder
}

func (rig *RewriteRig) DefinitionAttempts(id string) int64 {
	rig.T.Helper()
	return apitest.CountRows(rig.T, rig.Database, `select attempts from definitions where id = $1::uuid`, id)
}
