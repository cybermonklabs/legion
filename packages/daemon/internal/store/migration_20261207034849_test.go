package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// workspaceNoReaderVersion is the version of the migration this file tests, so the test can name
// the store of the release before it whatever lands beside it.
const workspaceNoReaderVersion = 20261207034849

// workspaceNoReaderRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const workspaceNoReaderRelease = "the release that keeps a pod no path can read until a person confirms"

// The way back of the release that keeps a pod no path can read until a person confirms, run as
// the migration's header and its rollback file, docs/rollbacks/20261207034849_workspace_no_reader.md,
// carry it: one transaction, on a connection of its own. The store holds a decline of a pod no path
// can read and a decline for unpushed work beside it, a notice and a controller notice of kind
// workspace-no-reader, a notice and a controller notice of other kinds, an observation with a later
// read of its pod, and a confirmation. The way back deletes the two workspace-no-reader notices,
// which the release before does not decode, and keeps every other row of the outbox; it writes the
// no-reader decline as workspace_unread, which the release before reads again after an hour, and
// leaves the other decline as it was; and the store is then the one the release before migrated,
// the reason check, the two tables and the version row among it, whose check refuses the new reason
// again. It runs a second time and leaves the store as the first run left it, as the rollback file
// says each statement runs again with no error. The roll forward then applies this migration alone:
// the schema is the one this release migrated, both tables come back empty, and an observation's
// last read is its moment and its evidence together or neither.
//
// The negative control is the way back without its update, which the restored check refuses on the
// no-reader decline, so the transaction ends and changes nothing: the two notices the release
// before fails on are still queued after it.
func TestWorkspaceReleaseMigrationWayBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, workspaceNoReaderVersion)
	execAll(t, store,
		`insert into idle_release_declines (project, issue, declined_at, checked_at, role, reason, started_row, pod_uid)
			values ('legion', 'LEGION-208', now() - interval '1 hour', now(), 'architect', 'workspace_no_reader', 3, 'pod-a')`,
		`insert into idle_release_declines (project, issue, declined_at, checked_at, role, reason, head, commits, started_row, pod_uid)
			values ('legion', 'LEGION-209', now() - interval '1 hour', now(), 'implementer', 'unpushed_work', 'abc', 1, 2, 'pod-b')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('notice', 'LEGION-208', '{"kind": "workspace-no-reader", "role": "architect", "reason": "No path of pod pod-a can read the workspace."}', 0, now(), ''),
			('controller_notice', 'LEGION-208', '{"kind": "workspace-no-reader", "reason": "No path of pod pod-a can read the workspace."}', 0, now(), ''),
			('notice', 'LEGION-209', '{"kind": "workspace-kept", "role": "architect", "reason": "The daemon keeps pod-b."}', 0, now(), ''),
			('controller_notice', 'LEGION-209', '{"kind": "held"}', 0, now(), '')`,
		`insert into workspace_no_reader_observations (project, issue, pod_uid, operation, evidence, observed_at,
			last_read_at, last_evidence, architect_outbox_id, controller_outbox_id)
			values ('legion', 'LEGION-208', 'pod-a', 'idle_release', '{"architect: refused in a response frame"}', now() - interval '1 hour',
				now(), '{"launcher: it states no readsWorkspace"}', 1, 2)`,
		`insert into workspace_release_confirmations (project, issue, pod_uid, caller_kind, confirmed_by, reason, confirmed_at, started_row)
			values ('legion', 'LEGION-208', 'pod-a', 'operator', 'operator', 'The person lets the workspace go.', now(), 3)`,
	)
	migrated := schemaShape(t, store)
	released := emptyStore(t)
	migrateThrough(t, released, workspaceNoReaderVersion-1)
	releasedShape := schemaShape(t, released)

	block := wayBackOf(t, workspaceNoReaderVersion, workspaceNoReaderRelease)
	lines := strings.Split(strings.TrimSpace(block), "\n")
	if len(lines) < 3 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s is not one transaction:\n%s", workspaceNoReaderRelease, block)
	}
	conn := openWayBackConn(t, store)
	var withoutUpdate []string
	for _, line := range lines {
		if !strings.HasPrefix(line, "update idle_release_declines") {
			withoutUpdate = append(withoutUpdate, line)
		}
	}
	if _, err := conn.run(t, strings.Join(withoutUpdate, "\n"), ""); err == nil {
		t.Fatal("the way back without its update ran, want the restored check to refuse the no-reader decline")
	}
	if got := rowsAsText(t, store, `select count(*)::text from outbox where payload->>'kind' = 'workspace-no-reader'`); !slices.Equal(got, []string{"2"}) {
		t.Fatalf("the outbox before the way back holds %v workspace-no-reader notices, want the two the release before fails on", got)
	}

	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		const outbox = `select kind || ' ' || issue || ' ' || coalesce(payload->>'kind', '') from outbox order by id`
		if got, want := rowsAsText(t, store, outbox), []string{"notice LEGION-209 workspace-kept", "controller_notice LEGION-209 held"}; !slices.Equal(got, want) {
			t.Fatalf("the outbox after run %d of the way back = %q, want %q: the workspace-no-reader notices go, and every other row stays", run, got, want)
		}
		const declines = `select issue || ' ' || reason || ' ' || pod_uid || ' ' || commits::text from idle_release_declines order by issue`
		if got, want := rowsAsText(t, store, declines), []string{"LEGION-208 workspace_unread pod-a 0", "LEGION-209 unpushed_work pod-b 1"}; !slices.Equal(got, want) {
			t.Fatalf("the declines after run %d of the way back = %q, want %q: the no-reader decline read as a failed read, the other as it was", run, got, want)
		}
		if got := schemaShape(t, store); !reflect.DeepEqual(got, releasedShape) {
			extra, missing := shapeDiff(got, releasedShape)
			t.Fatalf("the store after run %d of the way back is not the store the release before migrated:\nit holds besides: %q\nit lacks: %q", run, extra, missing)
		}
	}
	if _, err := store.Pool().Exec(ctx, `update idle_release_declines set reason = 'workspace_no_reader' where issue = 'LEGION-208'`); err == nil {
		t.Fatal("the release before's reason check took workspace_no_reader after the way back, want it refused")
	}

	migrateThrough(t, store, workspaceNoReaderVersion)
	if got := timesRecorded(t, store, workspaceNoReaderVersion); got != 1 {
		t.Fatalf("the version rows of the migration after the roll forward = %d, want one", got)
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, migrated) {
		extra, missing := shapeDiff(got, migrated)
		t.Fatalf("the store after the roll forward is not the store this release migrated:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}
	if got := rowsAsText(t, store, `select (select count(*) from workspace_no_reader_observations)::text || ' ' ||
		(select count(*) from workspace_release_confirmations)::text`); !slices.Equal(got, []string{"0 0"}) {
		t.Fatalf("the observations and the confirmations after the roll forward = %v, want none of either: the way back dropped them", got)
	}
	observation := func(lastRead string) error {
		_, err := store.Pool().Exec(ctx, `insert into workspace_no_reader_observations (project, issue, pod_uid, operation, observed_at,
			last_read_at, last_evidence, architect_outbox_id, controller_outbox_id)
			values ('legion', 'LEGION-208', 'pod-a', 'idle_release', now(), `+lastRead+`, 1, 2)`)
		return err
	}
	for _, half := range []string{`now(), null`, `null, '{}'`} {
		var pgErr *pgconn.PgError
		if err := observation(half); !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("an observation whose last read is (%s) after the roll forward = %v, want its check to refuse a last read's moment or evidence alone (23514)", half, err)
		}
	}
	if err := observation(`now(), '{}'`); err != nil {
		t.Fatalf("control: an observation whose last read is its moment and its evidence after the roll forward = %v, want it taken", err)
	}
}
