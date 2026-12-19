package store

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// podNoticesToArchitectVersion is the version of the migration this file tests.
const podNoticesToArchitectVersion = 20261216061847

// podNoticesToArchitectRelease names the release whose way back the migration's header carries, as
// a failure to read that block names it.
const podNoticesToArchitectRelease = "the release that tells the architect of its pod's update rounds"

// The last error of a start that waits on its pod once its notice is queued: in this release's
// words, which name the issue's architect, and in the words of the release before, which name the
// controller. The way back writes the first as the second.
const (
	startWaitToldArchitect  = pods.StartWaitsForPodPrefix + "the issue's architect is told: "
	startWaitToldController = pods.StartWaitsForPodPrefix + "the controller is told: "
)

// The migration lets an observation of a pod no path can read name no controller row, and lets the
// issue's architect record a confirmation of its pod's release with its session, both of which the
// release before it refuses (23502, 23514). The way back, run as the migration's header carries it
// in one transaction on a connection of its own, leaves each row as the release before reads it:
//
//   - each unsent architect's update-stalled and pod-wait-held notice becomes a controller notice
//     of the same kind, which decodes (record.DecodeOutboxPayload, whose controller notice rules
//     are the release before's) as the controller notice that release writes itself: no role on an
//     update-stalled notice and no delivery record of the architect's. Every other row of the
//     outbox stays as it was. The marks that say such a notice was queued stay, so the controller
//     is told once;
//   - a start whose last error says the architect is told says the controller is told, which the
//     release before reads as its own mark, and a start that waits untold stays untold;
//   - an observation that names no controller row names a positive id that no outbox row has or
//     gets, with an outcome that says why, and an observation that names one stays as it was;
//   - an architect's confirmation is the controller's, with the architect's session.
//
// Then the store is the store the release before migrated, whose checks refuse both writes again.
// The way back runs a second time and leaves the store as the first run left it. The roll forward
// then applies this migration alone and takes both writes again.
//
// The negative control is the way back without its update of the observations: the restored not
// null refuses the observation with no controller row (23502), so the transaction ends and changes
// nothing, and the architect's notices are still queued after it.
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
	confirmation := func(pod, kind, session string) error {
		_, err := store.Pool().Exec(ctx, `insert into workspace_release_confirmations (project, issue, pod_uid, caller_kind,
			caller_session, confirmed_by, source, reason, confirmed_at, started_row)
			values ('legion', 'LEGION-208', $1, $2, $3, 'sami', 'dispatch://LEGION-208/comment/1', 'The work is on origin.', now(), 3)`,
			pod, kind, session)
		return err
	}
	refused := func(err error, code string) bool {
		var pgErr *pgconn.PgError
		return errors.As(err, &pgErr) && pgErr.Code == code
	}
	if err := observation("pod-a", 1, "null"); !refused(err, "23502") {
		t.Fatalf("an observation with no controller row before the migration = %v, want the not null to refuse it (23502)", err)
	}
	if err := confirmation("pod-a", "architect", "ses_architect"); !refused(err, "23514") {
		t.Fatalf("an architect's confirmation before the migration = %v, want the check to refuse it (23514)", err)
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
	if err := confirmation("pod-a", "architect", "ses_architect"); err != nil {
		t.Errorf("an architect's confirmation after the migration = %v, want it taken", err)
	}
	if err := confirmation("pod-b", "operator", ""); err != nil {
		t.Fatalf("the operator's confirmation after the migration = %v, want it taken", err)
	}

	stalled := record.UpdateStalled{Round: "pod:9d3f0c7a", Pod: "9d3f0c7a", Reasons: "the exchange identity changed",
		Waiting: []record.UpdateWaiting{{Claim: "legion-LEGION-208-implementer", Role: claim.RoleImplementer, State: "suspended"}}}
	const (
		stalledWords = "The bound of the update round is past. An operator suspended implementer (suspended)."
		heldWords    = "implementer of LEGION-208 cannot start. The pod pod-1 of LEGION-208 was made before the deployment defined implementer."
		resentWords  = "tester of LEGION-208 cannot start. The pod pod-1 of LEGION-208 was made before the deployment defined tester."
	)
	for _, payload := range []record.OutboxPayload{
		record.Notice{Kind: record.UpdateStalledNotice, Role: claim.RoleArchitect, Reason: stalledWords, Update: &stalled},
		record.Notice{Kind: record.PodWaitHeldNotice, Role: claim.RoleImplementer, Reason: heldWords},
		// A re-held copy of an architect's notice, which carries the architect's delivery records.
		record.Notice{Kind: record.PodWaitHeldNotice, Role: claim.RoleTester, Reason: resentWords, Resends: 1, ResendOf: 2},
		// Controller notices an earlier release queued, and an architect's notice of another kind.
		record.ControllerNotice{Kind: record.UpdateStalledNotice, Reason: stalledWords, Update: &stalled},
		record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: claim.RoleImplementer, Reason: heldWords},
		record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect, Reason: "The daemon keeps the pod."},
	} {
		row, err := record.NewOutboxRow("LEGION-208", payload, time.Now())
		if err != nil {
			t.Fatalf("encode the outbox row of %#v: %v", payload, err)
		}
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, 0, now(), '')`, string(row.Kind), row.Issue, row.Payload); err != nil {
			t.Fatalf("queue the %s row: %v", row.Kind, err)
		}
	}
	const waitText = " of LEGION-208, in the pod pod-1 built before the deployment defined the role: the start waits for the update round of its pod"
	for _, start := range []struct{ role, lastError string }{
		{"checker", startWaitToldArchitect + "checker" + waitText},
		{"critic", pods.StartWaitsForPodPrefix + "critic" + waitText},
	} {
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, awaits_pod_since)
			values ('supervise', 'LEGION-208', jsonb_build_object('op', 'start', 'tree', 'LEGION-208', 'role', $1::text), 1, now(), $2, now())`,
			start.role, start.lastError); err != nil {
			t.Fatalf("queue the waiting start of the %s: %v", start.role, err)
		}
	}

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
	if _, err := conn.run(t, strings.Join(withoutUpdate, "\n"), ""); !refused(err, "23502") {
		t.Fatalf("the way back without its update of the observations = %v, want the restored not null to refuse the observation with no controller row (23502)", err)
	}
	const architectNotices = `select count(*)::text from outbox where kind = 'notice' and payload->>'kind' in ('update-stalled', 'pod-wait-held')`
	if got := rowsAsText(t, store, architectNotices); !slices.Equal(got, []string{"3"}) {
		t.Fatalf("the outbox before the way back holds %v architect's update-stalled and pod-wait-held notices, want the three the release before fails on", got)
	}

	// The controller notices as the release before writes them, in the order of their rows: the
	// three the way back makes of the architect's notices, then the two an earlier release queued.
	wantControllerNotices := []record.OutboxPayload{
		record.ControllerNotice{Kind: record.UpdateStalledNotice, Reason: stalledWords, Update: &stalled},
		record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: claim.RoleImplementer, Reason: heldWords},
		record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: claim.RoleTester, Reason: resentWords},
		record.ControllerNotice{Kind: record.UpdateStalledNotice, Reason: stalledWords, Update: &stalled},
		record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: claim.RoleImplementer, Reason: heldWords},
	}
	var noReaderID string
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		const outbox = `select kind || ' ' || coalesce(payload->>'kind', '') from outbox where kind <> 'supervise' order by id`
		if got, want := rowsAsText(t, store, outbox), []string{
			"controller_notice update-stalled", "controller_notice pod-wait-held", "controller_notice pod-wait-held",
			"controller_notice update-stalled", "controller_notice pod-wait-held", "notice workspace-kept",
		}; !slices.Equal(got, want) {
			t.Errorf("the outbox after run %d of the way back = %q, want %q: the architect's update-stalled and pod-wait-held notices are the controller's, and every other row stays", run, got, want)
		}
		if got := controllerNoticesOf(t, store); !reflect.DeepEqual(got, wantControllerNotices) {
			t.Errorf("the controller notices after run %d of the way back decode as\n%#v\nwant the ones the release before writes\n%#v", run, got, wantControllerNotices)
		}
		const starts = `select last_error from outbox where kind = 'supervise' order by id`
		if got, want := rowsAsText(t, store, starts), []string{
			startWaitToldController + "checker" + waitText, pods.StartWaitsForPodPrefix + "critic" + waitText,
		}; !slices.Equal(got, want) {
			t.Errorf("the waiting starts after run %d of the way back = %q, want %q: the told wait in the words of the release before, and the untold wait as it was", run, got, want)
		}

		const noReader = `select controller_outbox_id::text from workspace_no_reader_observations where pod_uid = 'pod-a'`
		got := rowsAsText(t, store, noReader)
		if run == 1 && len(got) == 1 {
			noReaderID = got[0]
		}
		if !slices.Equal(got, []string{noReaderID}) {
			t.Errorf("the controller row of the observation with none after run %d of the way back = %q, want %q, the id the first run gave it", run, got, noReaderID)
		}
		const named = `select (w.controller_outbox_id > 0)::text || ' ' || (o.id is not null)::text from workspace_no_reader_observations w
			left join outbox o on o.id = w.controller_outbox_id where w.pod_uid = 'pod-a'`
		if got := rowsAsText(t, store, named); !slices.Equal(got, []string{"true false"}) {
			t.Errorf("the controller row of the observation with none after run %d of the way back is positive and an outbox row's id = %q, want %q: a positive id the plugins take, which names no row", run, got, "true false")
		}
		const observations = `select pod_uid || ' ' || coalesce(controller_outcome, '-') || case when pod_uid = 'pod-b' then ' ' || controller_outbox_id::text else '' end
			from workspace_no_reader_observations order by pod_uid`
		if got, want := rowsAsText(t, store, observations), []string{
			"pod-a not queued: the daemon told the architect alone", "pod-b - 4",
		}; !slices.Equal(got, want) {
			t.Errorf("the observations after run %d of the way back = %q, want %q", run, got, want)
		}
		const confirmations = `select pod_uid || ' ' || caller_kind || ' ' || caller_session from workspace_release_confirmations order by pod_uid`
		if got, want := rowsAsText(t, store, confirmations), []string{"pod-a controller ses_architect", "pod-b operator "}; !slices.Equal(got, want) {
			t.Errorf("the confirmations after run %d of the way back = %q, want %q: the architect's is the controller's, with the architect's session", run, got, want)
		}
		if got := schemaShape(t, store); !reflect.DeepEqual(got, released) {
			extra, missing := shapeDiff(got, released)
			t.Fatalf("the store after run %d of the way back is not the store the release before migrated:\nit holds besides: %q\nit lacks: %q", run, extra, missing)
		}
	}
	// A row queued after the way back takes the outbox's next id, which the observation's id is not.
	execAll(t, store, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('notice', 'LEGION-208', '{"kind": "workspace-kept", "role": "architect", "reason": "The daemon keeps the pod."}', 0, now(), '')`)
	const rowsNamed = `select count(*)::text from outbox o join workspace_no_reader_observations w on o.id = w.controller_outbox_id where w.pod_uid = 'pod-a'`
	if got := rowsAsText(t, store, rowsNamed); !slices.Equal(got, []string{"0"}) {
		t.Errorf("the outbox rows whose id the observation with no controller row names after a later row = %v, want none", got)
	}
	if err := observation("pod-c", 5, "null"); !refused(err, "23502") {
		t.Fatalf("an observation with no controller row after the way back = %v, want the not null to refuse it (23502)", err)
	}
	if err := confirmation("pod-c", "architect", "ses_architect"); !refused(err, "23514") {
		t.Fatalf("an architect's confirmation after the way back = %v, want the check to refuse it (23514)", err)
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
	if err := confirmation("pod-c", "architect", "ses_architect"); err != nil {
		t.Errorf("an architect's confirmation after the roll forward = %v, want it taken", err)
	}
}

// controllerNoticesOf is each controller notice row of store's outbox, in the order of its rows, as
// the daemon decodes it (record.DecodeOutboxPayload), which refuses a field it does not know.
func controllerNoticesOf(t *testing.T, store *Store) []record.OutboxPayload {
	t.Helper()
	rows, err := store.Pool().Query(t.Context(), `select id, kind, issue, payload from outbox where kind = 'controller_notice' order by id`)
	if err != nil {
		t.Fatalf("read the controller notices: %v", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var r record.OutboxRow
		var kind string
		err := row.Scan(&r.ID, &kind, &r.Issue, &r.Payload)
		r.Kind = record.OutboxKind(kind)
		return r, err
	})
	if err != nil {
		t.Fatalf("read the controller notices: %v", err)
	}
	var payloads []record.OutboxPayload
	for _, row := range read {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Errorf("decode controller notice row %d (%s): %v", row.ID, row.Payload, err)
			continue
		}
		payloads = append(payloads, payload)
	}
	return payloads
}
