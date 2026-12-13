//go:build hotreadsprocess

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/migrationid"
)

func membershipFreshBootRows() []string {
	return []string{"fresh-boot/schema-before-concurrent", "fresh-boot/no-boot-initialization", "fresh-boot/unready-refused", "fresh-boot/unready-observability", "fresh-boot/unready-trace", "fresh-boot/explicit-migrate", "fresh-boot/same-process-activation"}
}

// These are assertion causes, not arbitrary failed row names. A control with another
// problem, an incomplete observation or a query failure cannot earn CAUGHT.
func membershipFreshBootCause(label string) (string, []string) {
	switch label {
	case "fresh-boot-delayed-marker":
		return "fresh-boot/schema-before-concurrent", []string{"current_marker_missing"}
	case "fresh-boot-extra-probe":
		return "fresh-boot/unready-trace", []string{"statement_inside_page_transaction"}
	case "fresh-boot-cached-fallback":
		// This build refuses an unready read, so a cached unready answer after readiness is a
		// 503 where a bounded page belongs: no load follows the candidates, and no page matches.
		return "fresh-boot/same-process-activation", []string{"bounded_loading", "pages_differ", "unready_after_ready"}
	default:
		return "", nil
	}
}

func membershipFreshBootControl(label string) bool {
	row, _ := membershipFreshBootCause(label)
	return row != ""
}

func membershipFreshBootProblems(problems []string) []string {
	problems = slices.Clone(problems)
	slices.Sort(problems)
	return slices.Compact(problems)
}

func (e *membershipEvidence) judgeFreshBoot(t testing.TB, row string, problems, queryErrors []string, observed map[string]any) {
	t.Helper()
	problems = membershipFreshBootProblems(problems)
	observed["problems"], observed["query_errors"] = problems, slices.Clone(queryErrors)
	causeRow, cause := membershipFreshBootCause(e.label)
	if len(queryErrors) != 0 || e.label != "head" && len(problems) != 0 && (row != causeRow || !slices.Equal(problems, cause)) {
		e.unknown(t, row, observed)
		return
	}
	e.judge(t, row, len(problems) == 0, observed)
}

type membershipBootSchema struct {
	FirstConcurrent                                string `json:"first_pending_concurrent_file"`
	PrefixFiles                                    int    `json:"transactional_prefix_files"`
	PrefixRecorded                                 bool   `json:"exact_prefix_recorded"`
	Anchors, Entries, Generations, VersionFunction bool
	Generation                                     int64 `json:"current_generation"`
	Marker, Ready                                  bool
}

func membershipBootMigrations(t *testing.T, module string) []pgmigrate.Migration {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(os.DirFS(filepath.Join(module, "internal/cipher/store")), "migrations")
	if err != nil {
		t.Fatal("UNKNOWN: cannot load retained fresh-boot migrations")
	}
	return migrations
}

func membershipBootClosing(t *testing.T, migrations []pgmigrate.Migration) int {
	t.Helper()
	versions := make(map[int]string, len(migrations))
	for _, migration := range migrations {
		versions[migration.Version] = migration.Name
	}
	closedAt, err := migrationid.ClosedAt(versions)
	if err != nil {
		t.Fatal("UNKNOWN: the retained migration set has no canonical numbered closing: ", err)
	}
	return closedAt
}

func membershipReadBootSchema(t *testing.T, q *membershipHistoryQueries, migrations []pgmigrate.Migration) membershipBootSchema {
	t.Helper()
	var b membershipBootSchema
	closedAt := membershipBootClosing(t, migrations)
	first := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.NonTransactional && m.Version > closedAt })
	if first < 0 {
		t.Fatal("UNKNOWN: the retained set has no pending concurrent-index boundary")
	}
	b.FirstConcurrent, b.PrefixFiles = migrations[first].Name, first
	b.PrefixRecorded = q.recorded(t.Context(), migrations[:first])
	_ = q.QueryRow(t.Context(), `select to_regclass('pending_memberships') is not null,
 to_regclass('pending_membership_entries') is not null,to_regclass('pending_membership_generations') is not null,
 to_regprocedure('pending_membership_version()') is not null`).Scan(&b.Anchors, &b.Entries, &b.Generations, &b.VersionFunction)
	if b.Generations && b.VersionFunction {
		_ = q.QueryRow(t.Context(), `select v.generation,g.generation is not null,coalesce(g.ready,false)
 from (select pending_membership_version() generation)v left join pending_membership_generations g using(generation)`).Scan(&b.Generation, &b.Marker, &b.Ready)
	}
	return b
}

func (b membershipBootSchema) problems() []string {
	var problems []string
	for _, check := range []struct {
		ok      bool
		problem string
	}{
		{b.PrefixRecorded, "boot_prefix_differs"}, {b.Anchors, "anchors_missing"}, {b.Entries, "entries_missing"},
		{b.Generations, "generations_missing"}, {b.VersionFunction && b.Generation > 0, "current_version_missing"},
		{b.Marker, "current_marker_missing"}, {!b.Ready, "ready_at_boot"},
	} {
		if !check.ok {
			problems = append(problems, check.problem)
		}
	}
	return problems
}

type membershipBootWork struct {
	Statements                                   map[string]int `json:"initialization_statements"`
	Triggers, SecondaryIndexes, Anchors, Entries int64
	Progress                                     bool `json:"generation_progress"`
}

var membershipBootForbidden = []string{"concurrent_index", "runner_lock", "active_lock", "active_install", "seed_lock", "seed_install", "seed_select", "seed_insert", "seed_checkpoint", "cutover_lock", "tracking_install", "backfill_select", "backfill_update", "backfill_checkpoint", "reconcile_anchors", "reconcile_sources", "reconcile_entries", "ready_commit"}

func membershipReadBootWork(t *testing.T, q *membershipHistoryQueries, b membershipBootSchema, migrations []pgmigrate.Migration, statements []membershipStatement) membershipBootWork {
	t.Helper()
	closedAt := membershipBootClosing(t, migrations)
	shared := make(map[string]bool)
	for _, migration := range migrations {
		if migration.NonTransactional && migration.Version <= closedAt {
			shared[membershipTextDigest(migration.SQL)] = true
		}
	}
	w := membershipBootWork{Statements: map[string]int{}}
	for _, stmt := range statements {
		if stmt.Class == "concurrent_index" && shared[stmt.SHA256] {
			continue
		}
		if slices.Contains(membershipBootForbidden, stmt.Class) {
			w.Statements[stmt.Class]++
		}
	}
	_ = q.QueryRow(t.Context(), `select count(*) from pg_trigger where not tgisinternal and tgname like 'pending_membership_%'
 and tgrelid in(to_regclass('credential_requests'),to_regclass('requests'),to_regclass('credential_request_events'),to_regclass('credential_request_dismissals'),to_regclass('pending_memberships'))`).Scan(&w.Triggers)
	_ = q.QueryRow(t.Context(), `select count(*) from pg_index where indrelid in(to_regclass('pending_memberships'),to_regclass('pending_membership_entries')) and not indisprimary`).Scan(&w.SecondaryIndexes)
	if b.Anchors {
		_ = q.QueryRow(t.Context(), `select count(*) from pending_memberships`).Scan(&w.Anchors)
	}
	if b.Entries {
		_ = q.QueryRow(t.Context(), `select count(*) from pending_membership_entries`).Scan(&w.Entries)
	}
	if b.Generations {
		_ = q.QueryRow(t.Context(), `select exists(select 1 from pending_membership_generations where seed_trigger_installed or seed_cursor<>'' or seeded_rows<>0 or seed_complete or tracking_active or backfilled_rows<>0 or reconciled or reconciled_anchors<>0 or reconciled_records<>0 or ready or completed_at is not null or failing_stage<>'')`).Scan(&w.Progress)
	}
	return w
}

func (w membershipBootWork) problems() []string {
	var problems []string
	if len(w.Statements) != 0 {
		problems = append(problems, "initialization_statement_at_boot")
	}
	if w.Triggers != 0 {
		problems = append(problems, "membership_trigger_at_boot")
	}
	if w.SecondaryIndexes != 0 {
		problems = append(problems, "concurrent_index_at_boot")
	}
	if w.Anchors != 0 || w.Entries != 0 {
		problems = append(problems, "membership_rows_at_boot")
	}
	if w.Progress {
		problems = append(problems, "generation_progress_at_boot")
	}
	return problems
}

// Judge only one ordinary call's wire window. Other backends may do unrelated broker
// work, but no extra list or membership probe may hide beside the page transaction.
// Before readiness this build refuses both route paths after their one guarded selection:
// its page transaction holds that selection and its empty row alone, and no legacy
// complete statement, candidate or load follows it.
func membershipUnreadyCallProblems(sent []membershipStatement) []string {
	var problems []string
	counts := map[string]int{}
	selection := -1
	for i, stmt := range sent {
		counts[stmt.Class]++
		if stmt.Class == "page_selection" {
			selection = i
		}
	}
	if counts["legacy_list"] != 0 {
		problems = append(problems, "legacy_statement")
	}
	if counts["page_selection"] != 1 {
		return membershipFreshBootProblems(append(problems, "guarded_selection_count"))
	}
	pid := sent[selection].PID
	begin, commit := -1, -1
	for i := selection - 1; i >= 0; i-- {
		if sent[i].PID != pid {
			continue
		}
		if sent[i].Class == "begin" {
			begin = i
			break
		}
		if sent[i].Class == "commit" || sent[i].Class == "rollback" {
			break
		}
	}
	for i := selection + 1; i < len(sent); i++ {
		if sent[i].PID != pid {
			continue
		}
		if sent[i].Class == "commit" {
			commit = i
			break
		}
		if sent[i].Class == "begin" || sent[i].Class == "rollback" {
			break
		}
	}
	if begin < 0 || commit < 0 {
		problems = append(problems, "page_transaction_missing")
	} else {
		if sent[begin].Isolation != "repeatable read" || !sent[begin].ReadOnly {
			problems = append(problems, "page_transaction_isolation")
		}
		for i := begin + 1; i < commit; i++ {
			if sent[i].PID == pid && i != selection && sent[i].Class != "page_empty" && sent[i].Class != "page_candidate" {
				problems = append(problems, "statement_inside_page_transaction")
			}
		}
	}
	if counts["page_empty"] != 1 || counts["page_candidate"] != 0 {
		problems = append(problems, "unready_candidates")
	}
	for i, stmt := range sent {
		if begin >= 0 && commit >= 0 && i > begin && i < commit && stmt.PID == pid {
			continue
		}
		if slices.Contains([]string{"page_load", "anchor_read", "membership_probe"}, stmt.Class) {
			problems = append(problems, "extra_list_statement")
		}
	}
	return membershipFreshBootProblems(problems)
}

func membershipReadyCallProblems(sent []membershipStatement) []string {
	counts := map[string]int{}
	for _, stmt := range sent {
		counts[stmt.Class]++
	}
	var problems []string
	if counts["page_selection"] != 1 {
		problems = append(problems, "guarded_selection_count")
	}
	if counts["legacy_list"] != 0 {
		problems = append(problems, "legacy_after_ready")
	}
	loads := 0
	if counts["page_candidate"] > 0 {
		loads = 1
	}
	if counts["page_load"] != loads || counts["page_candidate"] > 101 {
		problems = append(problems, "bounded_loading")
	}
	return problems
}

// membershipRefusalProblems judges one pre-readiness answer: this build refuses it 503
// PENDING_GENERATION_NOT_READY with Retry-After and neither a list nor a cursor, on the
// unmarked and the explicit path alike.
func membershipRefusalProblems(status int, header http.Header, answer map[string]json.RawMessage) []string {
	var problems []string
	if status != http.StatusServiceUnavailable {
		problems = append(problems, "refusal_status")
	}
	var code string
	if json.Unmarshal(answer["code"], &code) != nil || code != "PENDING_GENERATION_NOT_READY" {
		problems = append(problems, "refusal_code")
	}
	if strings.TrimSpace(header.Get("Retry-After")) == "" {
		problems = append(problems, "refusal_retry_after")
	}
	_, pending := answer["pending"]
	_, cursor := answer["next_after"]
	if pending || cursor {
		problems = append(problems, "refusal_has_list")
	}
	return problems
}

// membershipRefusedUnready reports whether a ready-phase answer is still the unready refusal.
func membershipRefusedUnready(status int, answer map[string]json.RawMessage) bool {
	var code string
	return status == http.StatusServiceUnavailable && json.Unmarshal(answer["code"], &code) == nil && code == "PENDING_GENERATION_NOT_READY"
}

func (s *membershipSuite) freshBootCall(t *testing.T, proxy *membershipProxy, q url.Values) (int, http.Header, map[string]json.RawMessage, []membershipStatement) {
	t.Helper()
	proxy.mu.Lock()
	start := len(proxy.statements)
	proxy.mu.Unlock()
	broker := &liveBroker{base: s.origin.URL}
	status, header, raw := broker.sendWithHeader(t, brokerHTTP, brokerCall{method: http.MethodGet, path: "/v1/pending?" + q.Encode(), bearer: s.fixture.dispatchToken(t)})
	var answer map[string]json.RawMessage
	if len(raw) > 0 && json.Unmarshal(raw, &answer) != nil {
		t.Fatal("UNKNOWN: broker returned an undecodable answer")
	}
	proxy.mu.Lock()
	sent := slices.Clone(proxy.statements[start:])
	proxy.mu.Unlock()
	for _, stmt := range sent {
		if stmt.Class == "error" {
			s.e.write(t, map[string]any{"kind": "fresh-boot-statement-error", "status": status, "statement": stmt})
			t.Fatal("UNKNOWN: a fresh-boot list window contained a database error")
		}
	}
	return status, header, answer, sent
}

// The counts keep the native signed 251-record fixture non-vacuous. All records stay
// pending here; expired-only and the other approver must have empty terminal answers.
func membershipFreshBootWant(t *testing.T, db *pgx.Conn, approver string, states []string, populated bool) []string {
	t.Helper()
	keys := membershipExpectedPages(t, db, approver, states)
	want := make([]string, len(keys))
	for i, key := range keys {
		want[i] = key.ID
	}
	n := 0
	if populated && approver == ada && (len(states) == 0 || slices.Contains(states, "pending")) {
		n = 251
	}
	if len(want) != n {
		t.Fatalf("UNKNOWN: fresh-boot authoritative fixture rows=%d, want %d (approver=%s states=%v)", len(want), n, approver, states)
	}
	slices.Sort(want)
	return want
}

type membershipUnreadyChecks struct {
	Answers, Trace, QueryErrors []string
	Calls                       int
}

// freshBootUnready sends each approver's four filters unmarked and explicit before readiness.
// Every call is refused, and every one logs one WARN and counts one metric (Calls).
func (s *membershipSuite) freshBootUnready(t *testing.T, db *pgx.Conn, proxy *membershipProxy, phase string, populated bool, checks *membershipUnreadyChecks) {
	t.Helper()
	for _, approver := range []string{ada, carol} {
		for _, states := range [][]string{nil, {"pending"}, {"expired"}, {"pending", "expired"}} {
			want := membershipFreshBootWant(t, db, approver, states, populated)
			for _, explicit := range []bool{false, true} {
				q := url.Values{"approver": {approver}, "state": states}
				if explicit {
					q.Set("limit", "100")
				}
				status, header, answer, sent := s.freshBootCall(t, proxy, q)
				checks.Calls++
				answers := membershipRefusalProblems(status, header, answer)
				trace := membershipUnreadyCallProblems(sent)
				proxy.mu.Lock()
				selector, args := proxy.selector, slices.Clone(proxy.selectorArgs)
				proxy.mu.Unlock()
				matched := slices.ContainsFunc(sent, func(stmt membershipStatement) bool {
					return stmt.Class == "page_selection" && stmt.SHA256 == membershipTextDigest(selector)
				})
				var plan json.RawMessage
				if !matched || len(args) != 3 {
					trace = append(trace, "selector_capture_missing")
				} else {
					zero, raw := membershipUnreadyPlan(t, db, selector, args)
					plan = raw
					if raw == nil {
						checks.QueryErrors = append(checks.QueryErrors, "selector_explain_failed")
					} else if !zero {
						trace = append(trace, "active_entry_scan_executed")
					}
				}
				s.e.write(t, map[string]any{"kind": "fresh-boot-list", "phase": phase, "approver": approver, "states": states, "explicit": explicit, "status": status, "retry_after": header.Get("Retry-After"), "authoritative_ids": want, "answer_problems": answers, "trace_problems": trace, "statements": sent, "selector_sha256": membershipTextDigest(selector), "explain": plan})
				checks.Answers, checks.Trace = append(checks.Answers, answers...), append(checks.Trace, trace...)
			}
		}
	}
}

func (s *membershipSuite) freshBoot(t *testing.T) {
	dsn := testdb.DatabaseOn(t, s.admin, "", "membership_fresh_boot")
	db := membershipConnect(t, dsn)
	var fresh bool
	if db.QueryRow(t.Context(), `select to_regclass('broker_schema_migrations') is null and to_regclass('credential_requests') is null and to_regclass('pending_memberships') is null`).Scan(&fresh) != nil || !fresh {
		t.Fatal("UNKNOWN: fresh-boot database was not empty before starting the retained serving binary")
	}
	s.e.write(t, map[string]any{"kind": "fresh-boot-database", "fresh_before_serving": fresh, "explicit_migrate_before_serving": false, "template_clone": false})
	migrations := membershipBootMigrations(t, s.e.manifest.Source)
	proxy := membershipDatabaseProxy(t, dsn)
	p := membershipStartBroker(t, s.fixture, filepath.Join(s.inputs, "bin/broker"), proxy.url(t, dsn), s.origin.URL)
	pid := p.Cmd.Process.Pid
	s.origin.route(t, p)
	queries := &membershipHistoryQueries{Querier: db}
	schema := membershipReadBootSchema(t, queries, migrations)
	s.e.judgeFreshBoot(t, "fresh-boot/schema-before-concurrent", schema.problems(), queries.errors, map[string]any{"schema": schema, "serving_pid": pid})
	atBoot := membershipReadBootWork(t, queries, schema, migrations, proxy.snapshot())
	// Only this fixture table is needed by the retained stand-in later grant migration.
	// It is created after the actual serving boot, never by an explicit migrate or template.
	membershipSQL(t, db, `create table membership_process_roles(role_name name primary key)`)
	var checks membershipUnreadyChecks
	s.freshBootUnready(t, db, proxy, "empty", false, &checks)
	pods := s.fixture.pods(t, s.origin.URL)
	launch := pods.LogIn(approvalLauncherService, approvalLauncherAccount)
	pod := pods.Enroll(launch, "membership-fresh-boot", approvalPodAccount)
	reply := pods.Ask(pod, approvalSecretName)
	if reply.RecordID == nil || reply.State != "pending" {
		t.Fatal("UNKNOWN: fresh serving process did not create the native pending record")
	}
	st, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal("UNKNOWN: cannot open fresh-boot canonical fixture store")
	}
	storetest.ClonePendingRecords(t, st, *reply.RecordID, 251)
	st.Close()
	s.freshBootUnready(t, db, proxy, "canonical_251", true, &checks)
	beforeMigrate := membershipReadBootWork(t, queries, schema, migrations, proxy.snapshot())
	s.e.judgeFreshBoot(t, "fresh-boot/no-boot-initialization", append(atBoot.problems(), beforeMigrate.problems()...), queries.errors, map[string]any{"at_boot": atBoot, "before_explicit_migrate": beforeMigrate})
	s.e.judgeFreshBoot(t, "fresh-boot/unready-refused", checks.Answers, nil, map[string]any{"refused_calls": checks.Calls, "populations": []int{0, 251}})
	s.e.judgeFreshBoot(t, "fresh-boot/unready-trace", checks.Trace, checks.QueryErrors, map[string]any{"refused_calls": checks.Calls, "plan_requirement": "zero executed active-entry scans on each captured selector"})
	awaitLogCaughtUp(t, p)
	warnings := recordsWith(p.Log(), requests.PendingGenerationUnreadyMessage, nil)
	generationLabel := fmt.Sprintf("generation=\"%d\"", schema.Generation)
	metric := scrapeMetric(t, p.MetricsAddr(t), "broker_pending_generation_unready_total")
	var problems []string
	if len(warnings) != checks.Calls {
		problems = append(problems, "unready_warning_count")
	}
	for _, warning := range warnings {
		if warning["generation"] != float64(schema.Generation) || warning["severity"] != "WARNING" {
			problems = append(problems, "unready_warning_generation_or_level")
		}
	}
	if len(metric) != 1 || metric[generationLabel] != float64(checks.Calls) {
		problems = append(problems, "unready_generation_metric")
	}
	s.e.judgeFreshBoot(t, "fresh-boot/unready-observability", problems, nil, map[string]any{"generation": schema.Generation, "warn_count": len(warnings), "refused_calls": checks.Calls, "metric": metric})
	migrateProxy := membershipDatabaseProxy(t, dsn)
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-fresh-boot-migrate", migrateProxy)
	a := r.finish(t, db)
	// A structured report cannot hide extra native output or substitute for it.
	// Retain only the count here: unrelated output can contain private inputs.
	var migrateErrors []string
	unexpected := 0
	for _, line := range strings.Split(r.p.Output.String(), "\n") {
		if line != "" && line != "migrate: all migrations applied" && !strings.HasPrefix(line, "migrate: pending membership ") {
			unexpected++
		}
	}
	if !a.ReadbackValid || unexpected != 0 {
		migrateErrors = append(migrateErrors, "incomplete_or_unrelated_migrate_output")
	}
	sent := migrateProxy.snapshot()
	for _, stmt := range sent {
		if stmt.Class == "error" {
			migrateErrors = append(migrateErrors, stmt.SQLState)
		}
	}
	var runner uint32
	for _, stmt := range sent {
		if stmt.Class == "runner_lock" {
			runner = stmt.PID
			break
		}
	}
	runnerProblems := membershipRunnerProblems(sent, runner)
	problems = nil
	for _, check := range []struct {
		ok      bool
		problem string
	}{
		{a.Exit == 0, "migrate_exit"}, {a.ReadbackValid, "migrate_readback"}, {a.DurationSeconds <= 1800, "migrate_deadline"},
		{a.Progress.complete(), "migrate_incomplete"}, {a.Progress.Generation == schema.Generation, "migrate_generation_changed"}, {len(runnerProblems) == 0, "runner_phase"},
		{queries.recorded(t.Context(), migrations), "migration_files_differ"}, {membershipIndexValidity(t, queries), "indexes_invalid"}, {membershipLists(t, queries), "membership_differs"},
	} {
		if !check.ok {
			problems = append(problems, check.problem)
		}
	}
	migrateErrors = append(migrateErrors, queries.errors...)
	initialized := len(problems) == 0 && len(migrateErrors) == 0
	s.e.judgeFreshBoot(t, "fresh-boot/explicit-migrate", problems, migrateErrors, map[string]any{"attempt": a, "runner_pid": runner, "phase_problems": runnerProblems, "statements": sent, "unexpected_output_lines": unexpected})
	problems = nil
	var activationErrors []string
	if !initialized {
		problems = append(problems, "initialization_incomplete")
	}
	alive := func() bool {
		select {
		case <-p.Exited:
			return false
		default:
			return p.Cmd.Process.Pid == pid
		}
	}
	if !alive() {
		t.Fatal("UNKNOWN: the original serving process exited before activation")
	}
	oracle := membershipOracleMachine(t, s.fixture, dsn, s.origin.URL)
	for _, approver := range []string{ada, carol} {
		for _, states := range [][]string{nil, {"pending"}, {"expired"}, {"pending", "expired"}} {
			_ = membershipFreshBootWant(t, db, approver, states, true)
		}
		fetch := func(q url.Values) (int, map[string]json.RawMessage) {
			status, _, answer, observed := s.freshBootCall(t, proxy, q)
			var entries []json.RawMessage
			switch {
			case membershipRefusedUnready(status, answer):
				problems = append(problems, "unready_after_ready")
			case status != http.StatusOK || json.Unmarshal(answer["pending"], &entries) != nil:
				activationErrors = append(activationErrors, "post_ready_list_failed")
			}
			problems = append(problems, membershipReadyCallProblems(observed)...)
			s.e.write(t, map[string]any{"kind": "fresh-boot-ready-call", "approver": approver, "states": q["state"], "explicit": q.Get("limit") != "", "status": status, "statements": observed})
			return status, answer
		}
		if !membershipCompareApproverPages(t, s.e, db, approver, true, oracle.PendingForApprover, fetch) {
			problems = append(problems, "pages_differ")
		}
	}
	// An unmarked call over 100 visible records is refused 409 after its one bounded batch,
	// before any load, and is never answered as a shorter list.
	status, _, answer, observed := s.freshBootCall(t, proxy, url.Values{"approver": {ada}})
	var code string
	switch {
	case membershipRefusedUnready(status, answer):
		problems = append(problems, "unready_after_ready")
	case status != http.StatusConflict || json.Unmarshal(answer["code"], &code) != nil || code != "PENDING_PAGING_REQUIRED":
		problems = append(problems, "unmarked_overflow_not_refused")
	}
	counts := map[string]int{}
	for _, stmt := range observed {
		counts[stmt.Class]++
	}
	if counts["page_selection"] != 1 || counts["page_candidate"] != 101 || counts["page_load"] != 0 || counts["legacy_list"] != 0 {
		problems = append(problems, "unmarked_overflow_trace")
	}
	s.e.write(t, map[string]any{"kind": "fresh-boot-ready-call", "approver": ada, "states": nil, "explicit": false, "status": status, "code": code, "statements": observed})
	awaitLogCaughtUp(t, p)
	afterWarnings := len(recordsWith(p.Log(), requests.PendingGenerationUnreadyMessage, nil))
	afterMetric := scrapeMetric(t, p.MetricsAddr(t), "broker_pending_generation_unready_total")
	if afterWarnings != len(warnings) || len(afterMetric) != 1 || afterMetric[generationLabel] != metric[generationLabel] {
		problems = append(problems, "unready_after_ready")
	}
	if !alive() {
		problems = append(problems, "serving_process_changed")
	}
	s.e.judgeFreshBoot(t, "fresh-boot/same-process-activation", problems, activationErrors, map[string]any{"serving_pid_before": pid, "serving_pid_after": p.Cmd.Process.Pid, "still_running": alive(), "initialized": initialized, "warn_count_before": len(warnings), "warn_count_after": afterWarnings, "metric_after": afterMetric})
	membershipStopBroker(t, p)
	s.e.write(t, map[string]any{"kind": "fresh-boot-serving-exit", "serving_pid": pid, "exit_code": p.Cmd.ProcessState.ExitCode()})
}

func TestMembershipFreshBootTraceJudgment(t *testing.T) {
	t.Parallel()
	legacy := membershipStatement{Class: "legacy_list", SHA256: "legacy", PID: 1}
	begin := membershipStatement{Class: "begin", PID: 1, Isolation: "repeatable read", ReadOnly: true}
	selection := membershipStatement{Class: "page_selection", PID: 1}
	empty := membershipStatement{Class: "page_empty", PID: 1}
	commit := membershipStatement{Class: "commit", PID: 1}
	// Before readiness both route paths send the same guarded selection and are refused.
	for _, tc := range []struct {
		name string
		sent []membershipStatement
		want []string
	}{
		{"unready", []membershipStatement{begin, selection, empty, commit}, nil},
		{"other_backend_work", []membershipStatement{begin, {Class: "other", PID: 2}, selection, empty, commit}, nil},
		{"extra_readiness_probe", []membershipStatement{begin, {Class: "membership_probe", PID: 1}, selection, empty, commit}, []string{"statement_inside_page_transaction"}},
		{"savepoint_envelope", []membershipStatement{begin, {Class: "other", PID: 1}, selection, empty, commit}, []string{"statement_inside_page_transaction"}},
		{"probe_outside_transaction", []membershipStatement{{Class: "membership_probe", PID: 2}, begin, selection, empty, commit}, []string{"extra_list_statement"}},
		{"legacy_complete_fallback", []membershipStatement{begin, selection, empty, commit, legacy}, []string{"legacy_statement"}},
		{"no_guarded_selection", []membershipStatement{legacy}, []string{"guarded_selection_count", "legacy_statement"}},
		{"loaded_before_ready", []membershipStatement{begin, selection, empty, {Class: "page_load", PID: 1}, commit}, []string{"statement_inside_page_transaction"}},
		{"unready_candidate", []membershipStatement{begin, selection, {Class: "page_candidate", PID: 1}, commit}, []string{"unready_candidates"}},
		{"missing_commit", []membershipStatement{begin, selection, empty}, []string{"page_transaction_missing"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := membershipUnreadyCallProblems(tc.sent); !slices.Equal(got, tc.want) {
				t.Fatalf("problems=%v, want %v", got, tc.want)
			}
		})
	}
	retry := http.Header{"Retry-After": {"60"}}
	refused := map[string]json.RawMessage{"code": json.RawMessage(`"PENDING_GENERATION_NOT_READY"`), "error": json.RawMessage(`"not ready"`)}
	for _, tc := range []struct {
		name   string
		status int
		header http.Header
		answer map[string]json.RawMessage
		want   []string
	}{
		{"refused", http.StatusServiceUnavailable, retry, refused, nil},
		{"complete_list", http.StatusOK, http.Header{}, map[string]json.RawMessage{"pending": json.RawMessage(`[]`)}, []string{"refusal_code", "refusal_has_list", "refusal_retry_after", "refusal_status"}},
		{"no_retry_after", http.StatusServiceUnavailable, http.Header{}, refused, []string{"refusal_retry_after"}},
		{"other_code", http.StatusServiceUnavailable, retry, map[string]json.RawMessage{"code": json.RawMessage(`"INTERNAL"`)}, []string{"refusal_code"}},
		{"page_beside_refusal", http.StatusServiceUnavailable, retry, map[string]json.RawMessage{"code": refused["code"], "next_after": json.RawMessage(`""`)}, []string{"refusal_has_list"}},
	} {
		t.Run("answer_"+tc.name, func(t *testing.T) {
			if got := membershipFreshBootProblems(membershipRefusalProblems(tc.status, tc.header, tc.answer)); !slices.Equal(got, tc.want) {
				t.Fatalf("problems=%v, want %v", got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name string
		sent []membershipStatement
		want []string
	}{
		{"ready_empty", []membershipStatement{begin, selection, empty, commit}, nil},
		{"ready_candidates", []membershipStatement{begin, selection, {Class: "page_candidate", PID: 1}, {Class: "page_load", PID: 1}, commit}, nil},
		{"cached_unready_refusal", []membershipStatement{begin, selection, {Class: "page_candidate", PID: 1}, commit}, []string{"bounded_loading"}},
		{"legacy_after_ready", []membershipStatement{begin, selection, {Class: "page_candidate", PID: 1}, {Class: "page_load", PID: 1}, commit, legacy}, []string{"legacy_after_ready"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := membershipFreshBootProblems(membershipReadyCallProblems(tc.sent)); !slices.Equal(got, tc.want) {
				t.Fatalf("problems=%v, want %v", got, tc.want)
			}
		})
	}
	if got := membershipClass(`select exists(select 1 from pending_membership_generations where generation=pending_membership_version() and ready)`); got != "membership_probe" {
		t.Fatalf("readiness probe class=%s", got)
	}
}

func TestMembershipFreshBootRequiresItsCause(t *testing.T) {
	t.Parallel()
	for _, mutation := range membershipMutations() {
		if !membershipFreshBootControl(mutation.label) {
			continue
		}
		row, cause := membershipFreshBootCause(mutation.label)
		if !slices.Equal(mutation.rows, []string{row}) || !slices.Contains(membershipRows(), row) {
			t.Fatalf("control not bound to its required row: %s", mutation.label)
		}
		for _, tc := range []struct {
			name                  string
			problems, queryErrors []string
			completed             bool
			verdict, control      string
		}{
			{"intended_cause", append(slices.Clone(cause), cause...), nil, true, "FAIL", "CAUGHT"},
			{"unrelated_failure", append(slices.Clone(cause), "unrelated"), nil, true, "UNKNOWN", "UNJUDGED"},
			{"query_error", cause, []string{"42501"}, true, "UNKNOWN", "UNJUDGED"},
			{"invalid_readback_elsewhere", cause, nil, true, "UNKNOWN", "UNJUDGED"},
			{"incomplete_run", cause, nil, false, "UNKNOWN", "UNJUDGED"},
			{"survives", nil, nil, true, "UNKNOWN", "UNJUDGED"},
		} {
			t.Run(mutation.label+"/"+tc.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "evidence.jsonl")
				file, err := os.Create(path)
				if err != nil {
					t.Fatal(err)
				}
				e := &membershipEvidence{file: file, label: mutation.label, seen: map[string]string{}, required: []string{row}, manifest: membershipInputs{MustFail: []string{row}}, completed: tc.completed, started: time.Now()}
				e.judgeFreshBoot(t, row, tc.problems, tc.queryErrors, map[string]any{})
				if tc.name == "invalid_readback_elsewhere" {
					e.judgeFreshBoot(t, "fresh-boot/explicit-migrate", []string{"migrate_readback"}, []string{"incomplete_or_unrelated_migrate_output"}, map[string]any{"attempt": membershipAttempt{ReadbackValid: false}})
				}
				result := &membershipHistoryResult{TB: t}
				e.finish(result)
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
				wantRows := 2
				if tc.name == "invalid_readback_elsewhere" {
					wantRows++
				}
				if len(lines) != wantRows {
					t.Fatalf("evidence rows=%d, want %d", len(lines), wantRows)
				}
				summary := membershipEvidenceRow(t, lines[len(lines)-1])
				if summary["verdict"] != tc.verdict || summary["control"] != tc.control {
					t.Fatalf("summary=%v", summary)
				}
			})
		}
	}
	// A passing component has no whole-M4 summary for either canonical consumer.
	path := filepath.Join(t.TempDir(), "component.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	e := &membershipEvidence{file: file, label: "head", seen: map[string]string{}, completed: true, component: true, started: time.Now()}
	e.finish(&membershipHistoryResult{TB: t})
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	row := membershipEvidenceRow(t, bytes.TrimSpace(raw))
	if row["row"] != "component-summary" || row["scope"] != membershipFreshBootScope {
		t.Fatalf("component supplied M4 summary: %s", raw)
	}
}

func TestMembershipFreshBootWitnessReadsServingPrefix(t *testing.T) {
	t.Parallel()
	dsn := storetest.DatabaseURL(t)
	proxy := membershipDatabaseProxy(t, dsn)
	st, err := store.Open(t.Context(), proxy.url(t, dsn))
	if err != nil {
		t.Fatal("open fresh witness store")
	}
	if err := st.Migrate(t.Context()); err != nil {
		st.Close()
		t.Fatal(err)
	}
	st.Close()
	db := membershipConnect(t, dsn)
	migrations := membershipBootMigrations(t, membershipCheckoutModule(t))
	read := func() (membershipBootSchema, membershipBootWork) {
		t.Helper()
		q := &membershipHistoryQueries{Querier: db}
		b := membershipReadBootSchema(t, q, migrations)
		w := membershipReadBootWork(t, q, b, migrations, proxy.snapshot())
		if len(q.errors) != 0 {
			t.Fatalf("witness query errors=%v", q.errors)
		}
		return b, w
	}
	b, w := read()
	if len(b.problems()) != 0 || len(w.problems()) != 0 {
		t.Fatalf("fresh prefix schema=%+v work=%+v", b, w)
	}
	membershipSQL(t, db, `delete from pending_membership_generations where generation=pending_membership_version()`)
	b, w = read()
	if !slices.Equal(b.problems(), []string{"current_marker_missing"}) || len(w.problems()) != 0 {
		t.Fatalf("missing-marker witness schema=%+v work=%+v", b, w)
	}
	membershipSQL(t, db, membershipCurrentMarker)
	membershipSQL(t, db, `select pending_membership_install_seed(); create index membership_boot_probe on pending_memberships(approver);
 insert into pending_memberships(record_id,approver,created_at)values('boot-probe','ada@example.com',now())`)
	_, w = read()
	want := []string{"concurrent_index_at_boot", "membership_rows_at_boot", "membership_trigger_at_boot"}
	if got := membershipFreshBootProblems(w.problems()); !slices.Equal(got, want) {
		t.Fatalf("boot work problems=%v want=%v", got, want)
	}
	probe := membershipConnect(t, proxy.url(t, dsn))
	membershipSQL(t, probe, `create index concurrently membership_boot_unrelated on credential_requests(created_at)`)
	_, w = read()
	if w.Statements["concurrent_index"] != 1 || !slices.Contains(w.problems(), "initialization_statement_at_boot") {
		t.Fatalf("unrelated concurrent statement passed the boot witness: %+v", w)
	}
}
