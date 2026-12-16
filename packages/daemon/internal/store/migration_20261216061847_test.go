package store

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// podNoticesToArchitectVersion is the version of the migration this file tests.
const podNoticesToArchitectVersion = 20261216061847

// podNoticesToArchitectRelease names the release whose way back the migration's header carries, as
// a failure to read that block names it.
const podNoticesToArchitectRelease = "the release that tells the architect of its pod's update rounds"

// The migration lets an observation of a pod no path can read name no controller row, which the
// release before it refuses (23502). The way back, run as the migration's header carries it in one
// transaction on a connection of its own, deletes the architect's update-stalled and pod-wait-held
// notices, which the release before does not decode, and keeps every other row of the outbox, the
// controller rows of those kinds among them. It gives an observation that names no controller row
// the negative of its architect row's id and an outcome that says why, keeps an observation that
// names one as it was, and leaves the store as the release before migrated it, whose not null
// refuses an observation with no controller row again. It runs a second time and leaves the store
// as the first run left it. The roll forward then applies this migration alone and takes such an
// observation again.
//
// The negative control is the way back without its update, which the restored not null refuses on
// the observation with no controller row, so the transaction ends and changes nothing: the
// architect's notices the release before fails on are still queued after it.
func TestPodNoticesToArchitectMigrationWayBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := emptyStore(t)
	migrateThrough(t, store, podNoticesToArchitectVersion-1)
	observation := func(pod string, architect int, controller string) error {
		_, err := store.Pool().Exec(ctx, `insert into workspace_no_reader_observations (project, issue, pod_uid, operation, observed_at,
			architect_outbox_id, controller_outbox_id)
			values ('legion', 'LEGION-208', $1, 'idle_release', now(), $2, `+controller+`)`, pod, architect)
		return err
	}
	var pgErr *pgconn.PgError
	if err := observation("pod-a", 1, "null"); !errors.As(err, &pgErr) || pgErr.Code != "23502" {
		t.Fatalf("an observation with no controller row before the migration = %v, want the not null to refuse it (23502)", err)
	}
	released := schemaShape(t, store)
	migrateThrough(t, store, podNoticesToArchitectVersion)
	migrated := schemaShape(t, store)
	if err := observation("pod-a", 1, "null"); err != nil {
		t.Fatalf("an observation with no controller row after the migration = %v, want it taken", err)
	}
	if err := observation("pod-b", 3, "4"); err != nil {
		t.Fatalf("an observation that names a controller row after the migration = %v, want it taken", err)
	}
	execAll(t, store,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('notice', 'LEGION-208', '{"kind": "update-stalled", "role": "architect", "reason": "A suspension holds the round."}', 0, now(), ''),
			('notice', 'LEGION-208', '{"kind": "pod-wait-held", "role": "implementer", "reason": "A decline holds the round back."}', 0, now(), ''),
			('controller_notice', 'LEGION-208', '{"kind": "update-stalled", "reason": "A suspension holds the round."}', 0, now(), ''),
			('controller_notice', 'LEGION-208', '{"kind": "pod-wait-held", "role": "implementer", "reason": "A suspension holds the pod."}', 0, now(), ''),
			('notice', 'LEGION-208', '{"kind": "workspace-kept", "role": "architect", "reason": "The daemon keeps the pod."}', 0, now(), '')`,
	)

	block := wayBackOf(t, podNoticesToArchitectVersion, podNoticesToArchitectRelease)
	lines := strings.Split(strings.TrimSpace(block), "\n")
	if len(lines) < 3 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s is not one transaction:\n%s", podNoticesToArchitectRelease, block)
	}
	conn := openWayBackConn(t, store)
	var withoutUpdate []string
	for _, line := range lines {
		if !strings.HasPrefix(line, "update workspace_no_reader_observations") {
			withoutUpdate = append(withoutUpdate, line)
		}
	}
	if _, err := conn.run(t, strings.Join(withoutUpdate, "\n"), ""); err == nil {
		t.Fatal("the way back without its update ran, want the restored not null to refuse the observation with no controller row")
	}
	const architectNotices = `select count(*)::text from outbox where kind = 'notice' and payload->>'kind' in ('update-stalled', 'pod-wait-held')`
	if got := rowsAsText(t, store, architectNotices); !slices.Equal(got, []string{"2"}) {
		t.Fatalf("the outbox before the way back holds %v architect's update-stalled and pod-wait-held notices, want the two the release before fails on", got)
	}

	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		const outbox = `select kind || ' ' || coalesce(payload->>'kind', '') from outbox order by id`
		if got, want := rowsAsText(t, store, outbox), []string{
			"controller_notice update-stalled", "controller_notice pod-wait-held", "notice workspace-kept",
		}; !slices.Equal(got, want) {
			t.Fatalf("the outbox after run %d of the way back = %q, want %q: the architect's update-stalled and pod-wait-held notices go, and every other row stays", run, got, want)
		}
		const observations = `select pod_uid || ' ' || controller_outbox_id::text || ' ' || coalesce(controller_outcome, '-')
			from workspace_no_reader_observations order by pod_uid`
		if got, want := rowsAsText(t, store, observations), []string{
			"pod-a -1 not queued: the daemon told the architect alone", "pod-b 4 -",
		}; !slices.Equal(got, want) {
			t.Fatalf("the observations after run %d of the way back = %q, want %q", run, got, want)
		}
		if got := schemaShape(t, store); !reflect.DeepEqual(got, released) {
			extra, missing := shapeDiff(got, released)
			t.Fatalf("the store after run %d of the way back is not the store the release before migrated:\nit holds besides: %q\nit lacks: %q", run, extra, missing)
		}
	}
	if err := observation("pod-c", 5, "null"); !errors.As(err, &pgErr) || pgErr.Code != "23502" {
		t.Fatalf("an observation with no controller row after the way back = %v, want the not null to refuse it (23502)", err)
	}

	migrateThrough(t, store, podNoticesToArchitectVersion)
	if got := timesRecorded(t, store, podNoticesToArchitectVersion); got != 1 {
		t.Fatalf("the version rows of the migration after the roll forward = %d, want one", got)
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, migrated) {
		extra, missing := shapeDiff(got, migrated)
		t.Fatalf("the store after the roll forward is not the store this release migrated:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}
	if err := observation("pod-c", 5, "null"); err != nil {
		t.Fatalf("an observation with no controller row after the roll forward = %v, want it taken", err)
	}
}
