package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// history-floor-drain refuses while a server process is live, and with none deletes every row
// below a floor in batches, goes on from what an interrupted run left, and keeps every row at or
// above a floor and every row of a document that has none.
func TestHistoryFloorDrainDeletesTheRowsBelowEachFloorOnceNoProcessServes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const rebuilt, plain = "5a660655-04ad-4ce0-8a9b-93dd03c41301", "5a660655-04ad-4ce0-8a9b-93dd03c41302"
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('DRAIN', 'Drain', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('DRAIN-1', 'DRAIN', 1, 'Drain', '{"kind":"session","id":"s"}', 'U')`,
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ('` + rebuilt + `', 'DRAIN-1', 'DRAIN', 'rebuilt', 'rebuilt.md', 'doc', '{"kind":"session","id":"s"}')`,
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ('` + plain + `', 'DRAIN-1', 'DRAIN', 'plain', 'plain.md', 'doc', '{"kind":"session","id":"s"}')`,
		// 2,500 superseded rows, the seed at the floor and one row after it.
		`insert into doc_updates (artifact_id, version, update)
			select '` + rebuilt + `', v, '\x00'::bytea from generate_series(1, 2502) v`,
		`insert into doc_history_floors (artifact_id, floor) values ('` + rebuilt + `', 2501)`,
		`insert into doc_updates (artifact_id, version, update)
			select '` + plain + `', v, '\x00'::bytea from generate_series(1, 3) v`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the documents: %v", err)
		}
	}
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	drain := func() (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := runSubcommand(ctx, []string{"history-floor-drain"}, env, &stdout, &stderr)
		if stderr.Len() != 0 {
			t.Fatalf("history-floor-drain wrote %q to stderr", stderr.String())
		}
		return code, stdout.String()
	}

	var live string
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), array['a-key'], now(), $1)
		returning instance::text`, store.OwnerLockProtocol).Scan(&live); err != nil {
		t.Fatalf("register a live process: %v", err)
	}
	if code, out := drain(); code != 1 || !strings.Contains(out, "refused: 1 live server processes are registered") {
		t.Fatalf("history-floor-drain beside a live process = %d %q, want exit 1 and its refusal", code, out)
	}
	requireStoredRows(t, database, rebuilt, 2502)
	if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1`, live); err != nil {
		t.Fatalf("stop the live process: %v", err)
	}

	// What a run that stopped after its first batch leaves.
	if _, err := database.Pool.Exec(ctx, `delete from doc_updates where artifact_id = $1 and version <= 1000`, rebuilt); err != nil {
		t.Fatalf("delete the first batch: %v", err)
	}
	if code, out := drain(); code != 0 || out != "history-floor-drain: deleted_rows=1500 deleted_bytes=1500\n" {
		t.Fatalf("history-floor-drain = %d %q, want exit 0 and the 1,500 rows left below the floor", code, out)
	}
	requireStoredRows(t, database, rebuilt, 2)
	var low int64
	if err := database.Pool.QueryRow(ctx, `select min(version) from doc_updates where artifact_id = $1`, rebuilt).Scan(&low); err != nil || low != 2501 {
		t.Fatalf("the rebuilt document's lowest row = %d (%v), want its seed's version 2501", low, err)
	}
	requireStoredRows(t, database, plain, 3)
	if code, out := drain(); code != 0 || out != "history-floor-drain: deleted_rows=0 deleted_bytes=0\n" {
		t.Fatalf("history-floor-drain again = %d %q, want exit 0 and nothing deleted", code, out)
	}
}

func requireStoredRows(t *testing.T, database *store.Store, artifactID string, want int) {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&rows); err != nil || rows != want {
		t.Fatalf("document %s holds %d stored rows (%v), want %d", artifactID, rows, err, want)
	}
}

// history-floor-drain takes no argument.
func TestHistoryFloorDrainRefusesAnArgument(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runSubcommand(context.Background(), []string{"history-floor-drain", "now"}, envGetter(map[string]string{"DATABASE_URL": "postgres://unused"}), &stdout, &stderr)
	if code != 2 || stdout.String() != "history-floor-drain: unexpected argument \"now\"; it takes none\n" {
		t.Fatalf("history-floor-drain now = %d %q, want exit 2 and the refusal", code, stdout.String())
	}
}
