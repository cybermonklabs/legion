//go:build testhooks

package testserver

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (rig *RewriteRig) StoppedDefinition() string {
	rig.T.Helper()
	askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
	defined := rig.Define("alice", map[string]any{"ask_id": askID, "words": []string{"store"}})
	testwait.Returns(rig.T, "the first run to end", api.ServerDetachedForTest(rig.Served).Wait)
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update definitions set started_at = now() - $2::interval, heartbeat_at = now() - $2::interval,
			finished_at = null, definitions = '[]' where id = $1::uuid`,
		defined.ID, core.IntervalOfForTest(askrows.RewriteHeartbeatLapse+time.Second)); err != nil {
		rig.T.Fatalf("stop definition %s's run: %v", defined.ID, err)
	}
	return defined.ID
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
