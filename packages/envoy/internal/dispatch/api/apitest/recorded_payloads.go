//go:build testhooks

package apitest

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model/payloadcases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// RecordedPayloads is the folder of the event payload recordings, read from a package of api/tests.
const RecordedPayloads = "../../../model/testdata/event_payloads/"

// RecordedProject is what payloadcases takes for an event that carries project's row: the row's own
// values, and the members given in with.
func RecordedProject(t *testing.T, database *store.Store, project string, with map[string]any) map[string]any {
	t.Helper()
	var name string
	var gatedSteps []string
	var defaultRepo *string
	var provenSessions bool
	var createdAt time.Time
	var rankRevision int64
	if err := database.Pool.QueryRow(context.Background(), `
		select name, gated_steps, default_repo, proven_sessions, created_at, `+store.ProjectRankRevisionOf("$1")+`
		from projects where key = $1
	`, project).Scan(&name, &gatedSteps, &defaultRepo, &provenSessions, &createdAt, &rankRevision); err != nil {
		t.Fatalf("read the row of %s: %v", project, err)
	}
	own := map[string]any{
		"key": project, "name": name, "gated_steps": gatedSteps, "default_repo": payloadcases.Absent,
		"proven_sessions": provenSessions, "created_at": createdAt, "rank_revision": rankRevision,
	}
	if defaultRepo != nil {
		own["default_repo"] = *defaultRepo
	}
	maps.Copy(own, with)
	return own
}

// RequireProjectUpdateRecorded holds the newest project.updated, which a write of project's settings
// appended, to its recording: the project alone, with no change named and no rank order.
func RequireProjectUpdateRecorded(t *testing.T, database *store.Store, project string) {
	t.Helper()
	payloadcases.RequireNewest(t, database.Pool, RecordedPayloads+"project.updated-writer.json", RecordedProject(t, database, project,
		map[string]any{"changed": payloadcases.Absent, "rank_order": payloadcases.Absent}))
}
