//go:build hotreadsprocess

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const membershipAfterGrantsRow = "compatibility/active-maintenance-after-grants"
const membershipAlreadyTrackingRow = "compatibility/already-tracking-active-maintenance"
const membershipPriorReadyRow = "compatibility/prior-ready-does-not-activate-incomplete"

// This is the package tracking-split history, reached through the retained native
// serving entrypoint rather than a second implementation of migration maintenance.
func (s *membershipSuite) trackingDatabase(t *testing.T, inputs string) (string, *pgx.Conn, *membershipHistoryQueries) {
	t.Helper()
	dsn := testdb.DatabaseOn(t, s.admin, "", "membership_tracking")
	db := membershipConnect(t, dsn)
	membershipSQL(t, db, `create table membership_process_roles(role_name name primary key)`)
	p := membershipStartBroker(t, s.fixture, filepath.Join(inputs, "bin/broker"), dsn, s.origin.URL)
	membershipStopBroker(t, p)
	q := &membershipHistoryQueries{Querier: db}
	schema := membershipReadBootSchema(t, q, membershipBootMigrations(t, filepath.Join(inputs, "source/packages/envoy")))
	if len(q.errors) != 0 || len(schema.problems()) != 0 {
		t.Fatal("UNKNOWN: native tracking history requires the exact serving prefix and incomplete marker")
	}
	membershipSQL(t, db, `insert into credential_requests(id,kind,approver,body,expires_at)
 values('tracking-prior','launcher_credential','ada@example.com','{}',now()+interval '1 day');
 insert into pending_memberships(record_id,approver,created_at,stored_pending,pending,expired,dismissed,computed,revision)
 select cr.id,cr.approver,cr.created_at,d.stored_pending,d.pending,d.expired,d.dismissed,true,1
 from credential_requests cr cross join lateral pending_membership_derive(array[cr.id]) d;
 insert into pending_membership_generations(generation,seed_trigger_installed,seed_complete,tracking_active,reconciled,ready,completed_at)
 values(1,true,true,true,true,true,now());
 update pending_membership_generations set seed_trigger_installed=true,tracking_active=true where generation=pending_membership_version();
 select pending_membership_install_tracking();
 insert into credential_request_events(record_id,event,actor)values('tracking-prior','expired','broker')`)
	s.e.write(t, map[string]any{"kind": "tracking-history-start", "serving_schema": schema, "serving_exit": p.Cmd.ProcessState.ExitCode(), "split_state": json.RawMessage(membershipUpgradeSnapshot(t, q))})
	return dsn, db, q
}

// Keep all progress, anchors and active data, not only the current marker. The
// history has only a few rows; source bodies and connection settings are excluded.
func membershipUpgradeSnapshot(t *testing.T, q *membershipHistoryQueries) string {
	t.Helper()
	var raw json.RawMessage
	_ = q.QueryRow(t.Context(), `select jsonb_build_object(
 'generations',(select jsonb_agg(to_jsonb(g) order by generation) from pending_membership_generations g),
 'anchors',(select jsonb_agg(to_jsonb(a) order by record_id) from pending_memberships a),
 'entries',(select jsonb_agg(to_jsonb(e) order by record_id) from pending_membership_entries e),
 'sources',(select jsonb_agg(jsonb_build_object('id',id,'created_at',created_at,'expires_at',expires_at) order by id) from credential_requests),
 'events',(select jsonb_agg(to_jsonb(e) order by record_id,event) from credential_request_events e))`).Scan(&raw)
	return string(raw)
}

type membershipUpgradeWrite struct {
	Interval            string `json:"interval"`
	Operation           string `json:"operation"`
	Exit                int    `json:"writer_exit"`
	SQLState            string `json:"sqlstate"`
	Authenticated       bool   `json:"authenticated_restricted_tcp"`
	AnchorRights        bool   `json:"anchor_rights"`
	EntryRights         bool   `json:"entry_rights"`
	EntryRightsComplete bool   `json:"all_entry_rights"`
	Trigger             bool   `json:"active_trigger_enabled"`
	Committed           bool   `json:"source_and_anchor_committed"`
	RolledBack          bool   `json:"sources_and_anchors_unchanged"`
}

func membershipUpgradeWrites(t *testing.T, q *membershipHistoryQueries, role membershipRestricted, interval string) []membershipUpgradeWrite {
	t.Helper()
	var writes []membershipUpgradeWrite
	for _, operation := range []string{"insert", "event_update"} {
		w := membershipUpgradeWrite{Interval: interval, Operation: operation}
		// All rights except active entries are present before the grant, and this is
		// an independent LOGIN, not an owner running SET ROLE.
		w.AnchorRights = q.holds(t.Context(), `select has_table_privilege($1,'pending_memberships','SELECT') and has_table_privilege($1,'pending_memberships','INSERT') and has_table_privilege($1,'pending_memberships','UPDATE')
 and has_table_privilege($1,'credential_requests','INSERT') and has_table_privilege($1,'credential_request_events','UPDATE')
 and has_table_privilege($1,'pending_membership_generations','SELECT')
 and has_function_privilege($1,'pending_membership_require_tracking()','EXECUTE') and has_function_privilege($1,'pending_membership_refresh(text)','EXECUTE') and has_function_privilege($1,'pending_membership_derive(text[])','EXECUTE')`, role.name)
		w.EntryRights = q.holds(t.Context(), `select has_table_privilege($1,'pending_membership_entries','SELECT') or has_table_privilege($1,'pending_membership_entries','INSERT') or has_table_privilege($1,'pending_membership_entries','UPDATE') or has_table_privilege($1,'pending_membership_entries','DELETE')`, role.name)
		w.EntryRightsComplete = q.holds(t.Context(), `select has_table_privilege($1,'pending_membership_entries','SELECT') and has_table_privilege($1,'pending_membership_entries','INSERT') and has_table_privilege($1,'pending_membership_entries','UPDATE') and has_table_privilege($1,'pending_membership_entries','DELETE')`, role.name)
		w.Trigger = membershipUpgradeTrigger(t, q)
		before := membershipUpgradeSnapshot(t, q)
		id := "tracking-" + interval
		statement := `insert into credential_requests(id,kind,approver,body,expires_at)values('` + id + `','launcher_credential','ada@example.com','{}',now()+interval '1 day');`
		if operation == "event_update" {
			statement = `update credential_request_events set detail='` + interval + `' where record_id='tracking-prior' and event='expired';`
		}
		sql := `begin; do $$ begin if current_user<>'` + role.name + `' or inet_client_addr() is null then raise exception 'wrong authenticated TCP writer'; end if; end $$;` + statement + `commit;`
		w.Exit, w.SQLState = membershipPSQL(t, role.dsn, sql)
		w.Authenticated = w.Exit == 0 || w.SQLState == "42501"
		after := membershipUpgradeSnapshot(t, q)
		w.RolledBack = before != "" && before == after
		if operation == "insert" {
			w.Committed = q.holds(t.Context(), `select exists(select 1 from credential_requests c join pending_memberships a on a.record_id=c.id where c.id=$1 and a.computed)`, id)
		} else {
			w.Committed = q.holds(t.Context(), `select exists(select 1 from credential_request_events where record_id='tracking-prior' and event='expired' and detail=$1)`, interval) && before != after
		}
		writes = append(writes, w)
	}
	return writes
}

func membershipUpgradeTrigger(t *testing.T, q *membershipHistoryQueries) bool {
	t.Helper()
	return q.holds(t.Context(), `select exists(select 1 from pg_trigger where tgrelid='pending_memberships'::regclass and tgname='pending_membership_entry' and not tgisinternal and tgenabled in('O','A') and tgfoid=to_regprocedure('pending_membership_sync_entry()'))`)
}

func membershipUpgradeEarlyCause(writes []membershipUpgradeWrite, completed bool) bool {
	if !completed || len(writes) != 6 {
		return false
	}
	for i, w := range writes {
		if !w.Authenticated || !w.AnchorRights {
			return false
		}
		if i < 4 {
			if w.EntryRights || !w.Trigger || w.Exit == 0 || w.Exit == 2 || w.SQLState != "42501" || w.Committed || !w.RolledBack {
				return false
			}
		} else if !w.EntryRightsComplete || w.Exit != 0 || w.SQLState != "" || !w.Committed {
			return false
		}
	}
	return true
}

// Reconciliation must refuse precisely the absent active projection, with intact
// computed anchors. Unrelated phase failures and malformed reports are not causes.
func membershipUpgradeMissingCause(a membershipAttempt, installed, anchorsEqual bool, activeMissing int64) bool {
	return !installed && anchorsEqual && activeMissing > 0 && a.DurationSeconds <= 1800 && a.ReadbackValid && membershipReadbackValid(a) &&
		a.Progress.Tracking && a.Progress.SeedComplete && a.Progress.Uncomputed == 0 && !a.Progress.Ready &&
		membershipPhaseFailure(a, "reconciliation") && a.NativeErrors[0] == fmt.Sprintf("migrate: pending membership reconciliation: active reconciliation found %d missing or stale entries", activeMissing)
}

func membershipUpgradeReadyResult(a membershipAttempt, before, after string, enabled, lists bool) (bool, bool) {
	coherent := membershipSucceeded(a) && before != "" && before == after && lists
	return coherent && enabled, coherent && !enabled
}

func membershipUpgradeAnchors(t *testing.T, q *membershipHistoryQueries) (bool, int64) {
	t.Helper()
	equal := q.holds(t.Context(), membershipAuthoritative+` select count(*)=0 from expected e full join pending_memberships a on a.record_id=e.id where
 e.id is null or a.record_id is null or not a.computed or (a.approver,a.created_at) is distinct from(e.approver,e.created_at)
 or coalesce(a.stored_pending @>now(),false)is distinct from coalesce(e.stored,false)
 or coalesce(a.pending @>now(),false)is distinct from coalesce(e.state='pending',false)
 or coalesce(a.expired @>now(),false)is distinct from coalesce(e.state='expired' and not e.dismissed,false)`)
	var missing int64
	_ = q.QueryRow(t.Context(), `select count(*) from pending_memberships a left join pending_membership_entries e using(record_id) where
 (coalesce(not isempty(a.stored_pending),false)or coalesce(not isempty(a.pending),false)or coalesce(not isempty(a.expired),false)) and e.record_id is null`).Scan(&missing)
	return equal, missing
}

func (s *membershipSuite) trackingUpgrade(t *testing.T) {
	dsn, db, q := s.trackingDatabase(t, s.inputs)
	role := membershipRestrictedRole(t, db, dsn)
	quoted := pgx.Identifier{role.name}.Sanitize()
	membershipSQL(t, db, "grant update on credential_request_events to "+quoted+"; grant select,insert,update on pending_memberships to "+quoted+"; grant select on pending_membership_generations to "+quoted+"; grant execute on function pending_membership_version(),pending_membership_require_tracking(),pending_membership_refresh(text),pending_membership_derive(text[]) to "+quoted)
	inherited := q.holds(t.Context(), `select (select ready and tracking_active from pending_membership_generations where generation=1) and seed_trigger_installed and tracking_active and not seed_complete and not ready from pending_membership_generations where generation=pending_membership_version()`)
	writes := membershipUpgradeWrites(t, q, role, "before-files")
	proxy := membershipDatabaseProxy(t, dsn)
	// Hold the grant transaction's last version record: its per-object grants
	// have executed but no other connection can yet use them.
	grant := proxy.arm("migration_record", membershipPendingRecords(t, db, s.e.manifest.Source))
	seed := proxy.arm("seed_select", 1)
	defer grant.open()
	defer seed.open()
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-tracking-upgrade", proxy)
	grantStatement := membershipAwaitGate(t, grant, r)
	writes = append(writes, membershipUpgradeWrites(t, q, role, "grant-uncommitted")...)
	grant.open()
	seedStatement := membershipAwaitGate(t, seed, r)
	writes = append(writes, membershipUpgradeWrites(t, q, role, "after-grant")...)
	seed.open()
	a := r.finish(t, db)
	recorded := q.recorded(t.Context(), membershipBootMigrations(t, s.e.manifest.Source))
	anchorsEqual, activeMissing := membershipUpgradeAnchors(t, q)
	installed := membershipUpgradeTrigger(t, q)
	indexes := membershipIndexValidity(t, q)
	lists := membershipLists(t, q)
	completed := inherited && recorded && indexes && membershipSucceeded(a) && lists
	if s.selected(membershipAfterGrantsRow) {
		ok := completed
		for i, w := range writes {
			ok = ok && w.Authenticated && w.AnchorRights && w.Exit == 0 && w.SQLState == "" && w.Committed && (i < 4 && !w.Trigger && !w.EntryRights || i >= 4 && w.EntryRightsComplete)
		}
		s.e.judgeLegacy(t, membershipAfterGrantsRow, ok, membershipUpgradeEarlyCause(writes, completed), q.errors, map[string]any{"inherited_tracking": inherited, "writes": writes, "grant_statement": grantStatement, "seed_statement": seedStatement, "attempt": a, "lists_equal": lists})
	}
	if !s.selected(membershipAlreadyTrackingRow) {
		return
	}
	firstCause := inherited && recorded && indexes && membershipUpgradeMissingCause(a, installed, anchorsEqual, activeMissing)
	initialOK := completed && installed
	// A separate head-initialized database gives the ready fast path real data.
	// A defective initial attempt is never patched into an invented ready state.
	readyDSN, readyDB, readyQ := s.trackingDatabase(t, s.headInputs())
	readyRole := membershipRestrictedRole(t, readyDB, readyDSN)
	membershipSQL(t, readyDB, "grant update on credential_request_events to "+pgx.Identifier{readyRole.name}.Sanitize())
	ready := membershipStartMigrate(t, s.headInputs(), readyDSN, "membership-tracking-ready", nil).finish(t, readyDB)
	readyOK := membershipSucceeded(ready) && membershipLists(t, readyQ)
	var restores []map[string]any
	restoreOK, restoreCause := readyOK, readyOK
	for _, state := range []string{"missing", "disabled"} {
		if state == "missing" {
			membershipSQL(t, readyDB, `drop trigger pending_membership_entry on pending_memberships`)
		} else {
			membershipSQL(t, readyDB, `alter table pending_memberships disable trigger pending_membership_entry`)
		}
		before := membershipUpgradeSnapshot(t, readyQ)
		attempt := membershipStartMigrate(t, s.inputs, readyDSN, "membership-tracking-ready-"+state, nil).finish(t, readyDB)
		after := membershipUpgradeSnapshot(t, readyQ)
		enabled := membershipUpgradeTrigger(t, readyQ)
		equal := membershipLists(t, readyQ)
		restored, skipped := membershipUpgradeReadyResult(attempt, before, after, enabled, equal)
		restoreOK = restoreOK && restored
		recovery := membershipStartMigrate(t, s.headInputs(), readyDSN, "membership-tracking-repair-"+state, nil).finish(t, readyDB)
		recovered := membershipSucceeded(recovery) && membershipUpgradeTrigger(t, readyQ) && membershipUpgradeSnapshot(t, readyQ) == before && membershipLists(t, readyQ)
		restoredWrites := membershipUpgradeWrites(t, readyQ, readyRole, "ready-"+state)
		for _, w := range restoredWrites {
			recovered = recovered && w.Exit == 0 && w.SQLState == "" && w.Authenticated && w.AnchorRights && w.EntryRightsComplete && w.Trigger && w.Committed
		}
		recovered = recovered && membershipLists(t, readyQ)
		restoreOK = restoreOK && recovered
		restoreCause = restoreCause && skipped && recovered
		restores = append(restores, map[string]any{"state": state, "before": json.RawMessage(before), "after": json.RawMessage(after), "attempt": attempt, "enabled": enabled, "recovery": recovery, "recovered": recovered, "restored_writes": restoredWrites})
	}
	errors := append(slices.Clone(q.errors), readyQ.errors...)
	s.e.judgeLegacy(t, membershipAlreadyTrackingRow, initialOK && restoreOK, firstCause && restoreCause, errors, map[string]any{"inherited_tracking": inherited, "writes": writes, "files_recorded": recorded, "indexes_valid": indexes, "grant_statement": grantStatement, "seed_statement": seedStatement, "initial_attempt": a, "active_installed": installed, "anchors_equal": anchorsEqual, "missing_active_entries": activeMissing, "ready_preparation": ready, "restorations": restores})
}

func TestMembershipLegacyUpgradeRequiresNativeCause(t *testing.T) {
	t.Parallel()
	writes := make([]membershipUpgradeWrite, 6)
	for i := range writes {
		writes[i] = membershipUpgradeWrite{Authenticated: true, AnchorRights: true, Trigger: true, Exit: 3, SQLState: "42501", RolledBack: true}
		if i >= 4 {
			writes[i].EntryRights = true
			writes[i].EntryRightsComplete = true
			writes[i].Exit = 0
			writes[i].SQLState = ""
			writes[i].Committed = true
			writes[i].RolledBack = false
		}
	}
	for _, tc := range []struct {
		name      string
		change    func([]membershipUpgradeWrite)
		completed bool
		want      string
	}{
		{"exact", func([]membershipUpgradeWrite) {}, true, "CAUGHT"},
		{"wrong_sqlstate", func(w []membershipUpgradeWrite) { w[0].SQLState = "23514" }, true, "UNJUDGED"},
		{"source_committed", func(w []membershipUpgradeWrite) { w[0].Committed = true }, true, "UNJUDGED"},
		{"anchor_changed", func(w []membershipUpgradeWrite) { w[1].RolledBack = false }, true, "UNJUDGED"},
		{"owner", func(w []membershipUpgradeWrite) { w[0].Authenticated = false }, true, "UNJUDGED"},
		{"missing_anchor_right", func(w []membershipUpgradeWrite) { w[0].AnchorRights = false }, true, "UNJUDGED"},
		{"entry_granted", func(w []membershipUpgradeWrite) { w[0].EntryRights = true }, true, "UNJUDGED"},
		{"no_trigger", func(w []membershipUpgradeWrite) { w[0].Trigger = false }, true, "UNJUDGED"},
		{"partial_entry_grant", func(w []membershipUpgradeWrite) { w[4].EntryRightsComplete = false }, true, "UNJUDGED"},
		{"bad_readback", func([]membershipUpgradeWrite) {}, false, "UNJUDGED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := slices.Clone(writes)
			tc.change(w)
			membershipAssertLegacyResult(t, "early-active-trigger", func(e *membershipEvidence) {
				e.judgeLegacy(t, membershipAfterGrantsRow, false, membershipUpgradeEarlyCause(w, tc.completed), nil, map[string]any{})
			}, tc.want)
		})
	}
	p := membershipProgress{Generation: 2, SeedInstalled: true, SeedComplete: true, Tracking: true, Seeded: 3, Backfilled: 3, Stage: "reconciliation"}
	a := membershipControlReport(p, 1, 1, "migrate: pending membership reconciliation: active reconciliation found 3 missing or stale entries\n", false)
	for _, tc := range []struct {
		name             string
		change           func(*membershipAttempt)
		installed, equal bool
		missing          int64
		errors           []string
		want             string
	}{
		{name: "exact", equal: true, missing: 3, want: "CAUGHT"},
		{name: "installed", installed: true, equal: true, missing: 3, want: "UNJUDGED"},
		{name: "stale_anchor", missing: 3, want: "UNJUDGED"},
		{name: "no_missing", equal: true, want: "UNJUDGED"},
		{name: "query_failure", equal: true, missing: 3, errors: []string{"42501"}, want: "UNJUDGED"},
		{name: "readback_failure", equal: true, missing: 3, change: func(a *membershipAttempt) { a.Readback = nil }, want: "UNJUDGED"},
		{name: "unrelated_error", equal: true, missing: 3, change: func(a *membershipAttempt) {
			a.NativeErrors = []string{"migrate: pending membership reconciliation: unrelated error"}
		}, want: "UNJUDGED"},
	} {
		t.Run("first_cutover_"+tc.name, func(t *testing.T) {
			attempt := a
			if tc.change != nil {
				tc.change(&attempt)
			}
			membershipAssertLegacyResult(t, "first-cutover-only", func(e *membershipEvidence) {
				e.judgeLegacy(t, membershipAlreadyTrackingRow, false, membershipUpgradeMissingCause(attempt, tc.installed, tc.equal, tc.missing), tc.errors, map[string]any{})
			}, tc.want)
		})
	}
	readyProgress := p
	readyProgress.Reconciled = true
	readyProgress.Ready = true
	readyProgress.Stage = ""
	readyProgress.Anchors = 3
	readyProgress.Records = 3
	readyAttempt := membershipControlReport(readyProgress, 0, 1, "", true)
	for _, tc := range []struct {
		name           string
		change         func(*membershipAttempt)
		before, after  string
		enabled, lists bool
		want           string
	}{
		{name: "ready_skipped", before: "snapshot", after: "snapshot", lists: true, want: "CAUGHT"},
		{name: "ready_restored", before: "snapshot", after: "snapshot", enabled: true, lists: true, want: "UNJUDGED"},
		{name: "ready_changed_data", before: "snapshot", after: "changed", lists: true, want: "UNJUDGED"},
		{name: "ready_failed_read", lists: true, want: "UNJUDGED"},
		{name: "ready_bad_lists", before: "snapshot", after: "snapshot", want: "UNJUDGED"},
		{name: "ready_bad_report", before: "snapshot", after: "snapshot", lists: true, change: func(a *membershipAttempt) { a.Readback = nil }, want: "UNJUDGED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt := readyAttempt
			if tc.change != nil {
				tc.change(&attempt)
			}
			_, cause := membershipUpgradeReadyResult(attempt, tc.before, tc.after, tc.enabled, tc.lists)
			membershipAssertLegacyResult(t, "first-cutover-only", func(e *membershipEvidence) {
				e.judgeLegacy(t, membershipAlreadyTrackingRow, false, cause, nil, map[string]any{})
			}, tc.want)
		})
	}
}

// Personal machine logins need no secret-visibility fixture. Their valid signed
// bodies let both the real serving broker and the focused request machine read
// the same nonempty legacy population, larger than an explicit page.
func membershipPriorReadyRecords(t *testing.T, db *pgx.Conn, audience string) []string {
	t.Helper()
	var at time.Time
	if err := db.QueryRow(t.Context(), `select date_trunc('second',clock_timestamp())`).Scan(&at); err != nil {
		t.Fatal("read prior-ready fixture clock")
	}
	key := proofKey(t)
	batch := &pgx.Batch{}
	ids := make([]string, 0, 125)
	for i := range 125 {
		signed, err := record.Sign(key, audience, []record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: fmt.Sprintf("membership-prior-ready-%03d", i)}}, "", ada, nil, at)
		if err != nil {
			t.Fatal("sign prior-ready fixture record")
		}
		body := record.Body{Request: signed, Approver: ada, Enrollment: record.Enrollment{Kind: "-", RuntimeID: "-"},
			RulesVersion: "membership-prior-ready", ExpiresAt: at.Add(24 * time.Hour)}
		id := body.ID()
		ids = append(ids, id)
		batch.Queue(`insert into credential_requests(id,kind,approver,body,created_at,expires_at)
 values($1,'launcher_credential',$2,$3,$4,$5)`, id, ada, body.Canonical(), at, body.ExpiresAt)
	}
	if err := db.SendBatch(t.Context(), batch).Close(); err != nil {
		t.Fatalf("write prior-ready fixture records (SQLSTATE=%s)", membershipSQLState(err))
	}
	return ids
}

func (s *membershipSuite) priorReadyReader(t *testing.T) {
	dsn, db, q := s.trackingDatabase(t, s.headInputs())
	ids := membershipPriorReadyRecords(t, db, s.origin.URL)
	inherited := q.holds(t.Context(), `select (select ready and tracking_active from pending_membership_generations where generation=1) and seed_trigger_installed and tracking_active and not seed_complete and not ready from pending_membership_generations where generation=pending_membership_version()`)
	before := membershipRead(t, db)
	expectedKeys := membershipExpectedPages(t, db, ada, nil)
	expected, fixture := make([]string, len(expectedKeys)), slices.Clone(ids)
	for i, key := range expectedKeys {
		expected[i] = key.ID
	}
	slices.Sort(expected)
	slices.Sort(fixture)
	population := len(fixture) > 100 && slices.Equal(expected, fixture)
	p := membershipStartBroker(t, s.fixture, filepath.Join(s.headInputs(), "bin/broker"), dsn, s.origin.URL)
	s.origin.route(t, p)
	const metricName = "broker_pending_generation_unready_total"
	baseline, baselineErr := readMetric(t.Context(), p.MetricsAddr(t), metricName)
	broker := &liveBroker{base: s.origin.URL}
	status, header, raw := broker.sendWithHeader(t, brokerHTTP, brokerCall{
		method: http.MethodGet,
		path:   "/v1/pending?approver=" + ada + "&limit=100",
		bearer: s.fixture.dispatchToken(t),
	})
	var body map[string]json.RawMessage
	var decodeErr error
	if len(raw) > 0 {
		decodeErr = json.Unmarshal(raw, &body)
	}
	var code string
	_ = json.Unmarshal(body["code"], &code)
	_, pendingPresent := body["pending"]
	_, cursorPresent := body["next_after"]
	retryAfter := strings.TrimSpace(header.Get("Retry-After"))
	refused := decodeErr == nil && status == http.StatusServiceUnavailable && code == "PENDING_GENERATION_NOT_READY" &&
		retryAfter != "" && !pendingPresent && !cursorPresent
	metric, metricErr := readMetric(t.Context(), p.MetricsAddr(t), metricName)
	label := fmt.Sprintf(`generation="%d"`, before.Generation)
	metricOK := baselineErr == nil && metricErr == nil && baseline.EstablishedCounter && metric.EstablishedCounter &&
		metric.Samples[label] == baseline.Samples[label]+1
	after := membershipRead(t, db)
	membershipStopBroker(t, p)
	warnings := recordsWith(p.Log(), requests.PendingGenerationUnreadyMessage, map[string]any{"generation": float64(before.Generation), "severity": "WARNING"})
	s.e.judge(t, membershipPriorReadyRow, inherited && before.Generation == store.PendingMembershipGeneration && !before.Ready && !before.SeedComplete && before == after &&
		population && refused && len(warnings) == 1 && metricOK,
		map[string]any{"prior_ready_current_incomplete": inherited, "before": before, "after": after, "status": status, "code": code,
			"retry_after": retryAfter, "pending_present": pendingPresent, "next_after_present": cursorPresent,
			"population_rows": len(fixture), "expected_rows": len(expected), "population_matches": population,
			"warnings": len(warnings), "metric_before": baseline, "metric_after": metric, "query_errors": append(q.errors, membershipQueryErrors(decodeErr, baselineErr, metricErr)...)})
}

func TestMembershipPriorReadyDoesNotActivateIncomplete(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	db := membershipConnect(t, dsn)
	const audience = "https://broker.example"
	ids := membershipPriorReadyRecords(t, db, audience)
	membershipSQL(t, db, `insert into pending_membership_generations(generation,seed_trigger_installed,seed_complete,tracking_active,reconciled,ready,completed_at)
 values(1,true,true,true,true,true,now());
 update pending_membership_generations set seed_trigger_installed=true,seed_complete=false,seed_cursor='',seeded_rows=0,
 tracking_active=true,backfilled_rows=0,reconciled=false,reconciled_anchors=0,reconciled_records=0,ready=false,completed_at=null
 where generation=pending_membership_version()`)
	membershipSQL(t, db, `delete from pending_membership_entries where record_id=any($1::text[])`, ids)
	q := &membershipHistoryQueries{Querier: db}
	if !q.holds(t.Context(), `select (select ready from pending_membership_generations where generation=1)
 and generation=2 and seed_trigger_installed and tracking_active and not seed_complete and not ready
 from pending_membership_generations where generation=pending_membership_version()`) {
		t.Fatal("prior-ready fixture did not preserve a ready prior and incomplete current generation")
	}
	st, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal("open prior-ready reader store")
	}
	defer st.Close()
	logged := &logtest.Recorder{}
	registry := metrics.New()
	m := &requests.Machine{Store: st, Audience: audience, Skew: time.Minute, Log: slog.New(logged), PendingGenerationUnready: requests.NewPendingGenerationUnready(registry)}
	page, next, err := m.PendingPageForApprover(t.Context(), ada, requests.PendingStates{}, 100, "")
	var unready requests.PendingGenerationNotReady
	if !errors.As(err, &unready) || unready.Generation != store.PendingMembershipGeneration || page != nil || next != "" {
		t.Fatalf("prior-ready read: rows=%d next=%q error=%v; want the typed refusal for generation %d with no rows or continuation", len(page), next, err, store.PendingMembershipGeneration)
	}
	// Other valid log records may be present; exactly one must be the current
	// generation's refusal WARN.
	refusals := 0
	for _, entry := range logged.Records() {
		if entry.Level != slog.LevelWarn || entry.Message != requests.PendingGenerationUnreadyMessage {
			continue
		}
		entry.Attrs(func(a slog.Attr) bool {
			if a.Key == "generation" && a.Value.Kind() == slog.KindInt64 && a.Value.Int64() == 2 {
				refusals++
			}
			return true
		})
	}
	if refusals != 1 || !strings.Contains(string(registry.Text("broker_pending_generation_unready_total")), `broker_pending_generation_unready_total{generation="2"} 1`+"\n") {
		t.Fatalf("prior-ready refusal did not log and count the current generation once: generation-2 WARN records=%d", refusals)
	}
	if membershipRead(t, db).Ready {
		t.Fatal("prior generation activated the incomplete current generation")
	}
	t.Logf("generation 1 ready, generation 2 incomplete: refused %d fixture records with PendingGenerationNotReady and no continuation", len(ids))
}
