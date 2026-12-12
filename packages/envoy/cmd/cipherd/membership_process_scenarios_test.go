//go:build hotreadsprocess

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

func (s *membershipSuite) run(t *testing.T) {
	for _, scale := range []int{1, 10} {
		if s.e.label != "head" {
			break
		}
		t.Run(fmt.Sprintf("scale_%d", scale), func(t *testing.T) { s.completeScale(t, scale) })
	}
	for _, stage := range []string{"seed", "backfill"} {
		row := "checkpoint/" + stage
		if s.selected(row) {
			t.Run(strings.ReplaceAll(row, "/", "_"), func(t *testing.T) { s.checkpoint(t, stage) })
		}
	}
	if s.selected("runner/size-one-owned-connection") {
		t.Run("size_one_pool", func(t *testing.T) { s.singleConnection(t) })
	}
	if s.e.label == "head" || s.e.label == "early-ready" {
		t.Run("reconciliation", func(t *testing.T) { s.reconciliation(t) })
	}
	if s.selected("cancellation/no-false-ready") {
		t.Run("cancellation", func(t *testing.T) { s.cancellation(t) })
	}
	for _, stage := range []string{"unfinished-seed", "continuous-cutover-contention", "unfinished-backfill", "unfinished-reconciliation"} {
		if s.selected("deadline/" + stage) {
			t.Run(stage, func(t *testing.T) { s.deadline(t, stage) })
		}
	}
	if s.e.label == "head" || s.e.label == "boot-backfill" {
		t.Run("serving_boot_no_backfill", func(t *testing.T) { s.bootNoBackfill(t) })
	}
	if s.e.label == "head" || s.e.label == "explicit-unready-page" || s.e.label == "silent-fallback" {
		t.Run("serving_activation", func(t *testing.T) { s.activation(t) })
	}
	if s.e.label == "head" || s.e.label == "early-seed-trigger" {
		t.Run("compatibility_insert_history", func(t *testing.T) { s.compatibilityHistory(t) })
	}
	if s.selected("history/migration_0026") {
		t.Run("history_migration_0026", func(t *testing.T) { s.migrationTwentySixHistory(t) })
	}
	if s.e.label == "head" || s.e.label == "missing-old-trigger" || s.e.label == "long-source-lock" {
		t.Run("old_head_backfill_writers", func(t *testing.T) { s.onlineWriters(t) })
	}
	for _, iso := range []string{"read_committed", "repeatable_read_by_default"} {
		if s.e.label == "head" || iso == "read_committed" && (s.e.label == "waiting-backfill" || s.e.label == "stale-backfill") {
			t.Run(iso, func(t *testing.T) { s.races(t, iso) })
		}
		if s.e.label == "head" {
			t.Run("rights_"+iso, func(t *testing.T) { s.rights(t, iso) })
		}
	}
}
func (s *membershipSuite) completeScale(t *testing.T, scale int) {
	dsn := s.clone(t, scale)
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-scale", proxy)
	a := r.finish(t, db)
	name := "one_times"
	if scale == 10 {
		name = "tenfold"
	}
	valid := a.Exit == 0 && a.ReadbackValid && a.DurationSeconds <= 1800 && a.Progress.complete() && membershipIndexValidity(t, db) && membershipLists(t, db)
	s.e.judge(t, "scale/"+name+"/complete", valid, a)
	var bytes int64
	err := db.QueryRow(t.Context(), `select pg_total_relation_size('pending_memberships')+pg_total_relation_size('pending_membership_entries')+pg_total_relation_size('pending_membership_generations')`).Scan(&bytes)
	s.e.judge(t, "initialization_duration_and_derived_bytes_per_scale/"+name, err == nil && bytes > 0, map[string]any{"initialization_seconds": a.DurationSeconds, "derived_bytes": bytes, "progress": a.Progress})
}
func (s *membershipSuite) checkpoint(t *testing.T, stage string) {
	dsn := s.clone(t, 1)
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	class := "seed_select"
	if stage == "backfill" {
		class = "backfill_select"
	}
	gate := proxy.arm(class, 2)
	defer gate.open()
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-checkpoint-"+stage, proxy)
	statement := membershipAwaitGate(t, gate, r)
	before := membershipRead(t, db)
	r.p.Terminate(t)
	gate.open()
	a := r.finish(t, db)
	var committed int64
	if stage == "seed" {
		_ = db.QueryRow(t.Context(), `select count(*) from pending_memberships where record_id<=$1`, before.Cursor).Scan(&committed)
	} else {
		_ = db.QueryRow(t.Context(), `select count(*) from pending_memberships where computed`).Scan(&committed)
	}
	progress := before.Seeded
	if stage == "backfill" {
		progress = before.Backfilled
	}
	ok := a.Exit != 0 && a.ReadbackValid && !a.Progress.Ready && progress == 1000 && committed >= progress
	rerun := membershipStartMigrate(t, s.inputs, dsn, "membership-resume-"+stage, nil).finish(t, db)
	ok = ok && rerun.Exit == 0 && rerun.Progress.complete() && membershipLists(t, db)
	s.e.judge(t, "checkpoint/"+stage, ok, map[string]any{"held_statement": statement, "before_interrupt": before, "committed_data_rows": committed, "interrupted_attempt": a, "resumed_attempt": rerun})
}
func (s *membershipSuite) singleConnection(t *testing.T) {
	dsn := s.clone(t, 1)
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	files := proxy.arm("migration_record", membershipPendingRecords(t, db, s.e.manifest.Source))
	defer files.open()
	gate := proxy.arm("seed_select", 1)
	defer gate.open()
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-size-one", proxy)
	// A second-pool-acquisition control runs every migration file on the runner's
	// connection, then cannot reach the seed gate. Observe its one live runner and
	// its lack of progress for five seconds from the last version record.
	recorded := membershipAwaitGate(t, files, r)
	files.open()
	reached := false
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-gate.entered:
		reached = true
	case <-timer.C:
	case <-r.p.Exited:
	}
	var count int
	var backend int32
	err := db.QueryRow(t.Context(), `select count(*),coalesce(min(pid),0) from pg_stat_activity where datname=current_database() and application_name=$1`, r.app).Scan(&count, &backend)
	if !reached {
		r.p.Terminate(t)
	}
	gate.open()
	a := r.finish(t, db)
	problems := membershipRunnerProblems(proxy.snapshot(), recorded.PID)
	ok := reached && err == nil && count == 1 && uint32(backend) == recorded.PID && len(problems) == 0 && a.Exit == 0
	s.e.judge(t, "runner/size-one-owned-connection", ok, map[string]any{"attempt": a, "connection_count": count, "activity_pid": backend, "runner_pid": recorded.PID, "last_migration_record": recorded, "seed_gate_reached": reached, "phase_problems": problems})
}

// membershipPendingRecords is how many version records migrate writes on db: one for
// each migration file of the source tree that the clone has not applied.
func membershipPendingRecords(t *testing.T, db *pgx.Conn, source string) int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(source, "internal/cipher/store/migrations/*.up.sql"))
	if err != nil || len(files) == 0 {
		t.Fatal("read migration files")
	}
	versions := make([]int64, 0, len(files))
	for _, file := range files {
		version, err := strconv.ParseInt(strings.SplitN(filepath.Base(file), "_", 2)[0], 10, 64)
		if err != nil {
			t.Fatal("read migration version")
		}
		versions = append(versions, version)
	}
	var pending int
	if db.QueryRow(t.Context(), `select count(*) from unnest($1::bigint[]) f(version) where not exists(select 1 from broker_schema_migrations m where m.version=f.version)`, versions).Scan(&pending) != nil || pending == 0 {
		t.Fatal("the size-one row needs migration files the clone has not applied")
	}
	return pending
}

// membershipRunnerOrder is the order initializePendingMembership and migrateAll give the
// runner's backend after its last migration file commits: active maintenance, the seed
// trigger and batches, the full-tracking cutover, backfill, the three reconciliation
// loops, the readiness commit and the runner's unlock.
var membershipRunnerOrder = []string{"active_exists", "active_lock", "active_install", "seed_lock", "seed_install", "seed_select",
	"cutover_lock", "tracking_install", "backfill_select", "reconcile_anchors", "reconcile_sources", "reconcile_entries", "ready_commit", "runner_unlock"}

// membershipRunnerProblem is one failure of the size-one row's judgment. Reason and Class
// identify it. Reason is one of other_backend, missing, out_of_order, isolation,
// reconciliation_split, reconciliation_uncommitted and cursor. Class is the statement
// class the failure concerns, empty when it concerns the reconciliation transaction as a
// whole. Detail describes the failure for a person, holds no SQL or payload, and no check
// compares it.
type membershipRunnerProblem struct {
	Reason string `json:"reason"`
	Class  string `json:"class,omitempty"`
	Detail string `json:"detail"`
}

// membershipRunnerProblems judges one migrate run's observed statements for the size-one
// row and returns each failure; none means the phase proof holds. The runner lock, every
// version record and every membershipRunnerOrder class run on backend pid alone. The
// lock precedes the first version record, the last version record's commit precedes the
// active install, and the classes keep membershipRunnerOrder. Seed and backfill batches
// run at an explicit READ COMMITTED. Every reconciliation page runs in one REPEATABLE
// READ, read-only BEGIN that commits, each loop from the empty cursor.
func membershipRunnerProblems(statements []membershipStatement, pid uint32) []membershipRunnerProblem {
	var own []membershipStatement
	foreign := map[string]int{}
	for _, stmt := range statements {
		if stmt.PID == pid {
			own = append(own, stmt)
		} else {
			foreign[stmt.Class]++
		}
	}
	first, last := map[string]int{}, map[string]int{}
	for i, stmt := range own {
		if _, seen := first[stmt.Class]; !seen {
			first[stmt.Class] = i
		}
		last[stmt.Class] = i
	}
	var problems []membershipRunnerProblem
	fail := func(reason, class, detail string) {
		problems = append(problems, membershipRunnerProblem{Reason: reason, Class: class, Detail: detail})
	}
	for _, class := range append([]string{"runner_lock", "migration_record"}, membershipRunnerOrder...) {
		if n := foreign[class]; n != 0 {
			fail("other_backend", class, fmt.Sprintf("%d %s statements ran on a backend other than %d", n, class, pid))
		}
		if _, seen := first[class]; !seen {
			fail("missing", class, fmt.Sprintf("no %s statement ran on backend %d", class, pid))
		}
	}
	if len(problems) != 0 {
		return problems
	}
	if last["runner_lock"] > first["migration_record"] {
		fail("out_of_order", "runner_lock", "the runner lock followed a version record")
	}
	committed := slices.IndexFunc(own[last["migration_record"]:], func(s membershipStatement) bool { return s.Class == "commit" })
	if committed < 0 || last["migration_record"]+committed > first["active_exists"] {
		fail("out_of_order", "migration_record", "the active install began before the last migration file committed")
	}
	for i := 1; i < len(membershipRunnerOrder); i++ {
		if before, after := membershipRunnerOrder[i-1], membershipRunnerOrder[i]; last[before] > first[after] {
			fail("out_of_order", before, before+" ran after "+after+" began")
		}
	}
	if len(problems) != 0 {
		return problems
	}
	for _, class := range []string{"seed_select", "backfill_select"} {
		if slices.ContainsFunc(own, func(s membershipStatement) bool { return s.Class == class && s.Isolation != "read committed" }) {
			fail("isolation", class, class+" ran outside an explicit READ COMMITTED transaction")
		}
	}
	boundary := func(s membershipStatement) bool {
		return s.Class == "begin" || s.Class == "commit" || s.Class == "rollback"
	}
	pagesFrom, pagesTo := first["reconcile_anchors"], last["reconcile_entries"]
	begin := pagesFrom - 1
	for begin >= 0 && !boundary(own[begin]) {
		begin--
	}
	if begin < 0 || own[begin].Class != "begin" || own[begin].Isolation != "repeatable read" || !own[begin].ReadOnly {
		fail("isolation", "reconcile_anchors", "the first reconciliation page is not inside a REPEATABLE READ, read-only BEGIN")
	}
	if slices.ContainsFunc(own[pagesFrom:pagesTo+1], boundary) {
		fail("reconciliation_split", "", "the reconciliation pages span more than one transaction")
	}
	if end := slices.IndexFunc(own[pagesTo+1:], boundary); end < 0 || own[pagesTo+1+end].Class != "commit" {
		fail("reconciliation_uncommitted", "", "the reconciliation transaction did not commit")
	}
	for _, class := range []string{"reconcile_anchors", "reconcile_sources", "reconcile_entries"} {
		if own[first[class]].Cursor != "" {
			fail("cursor", class, class+" did not start from the empty cursor")
		}
	}
	return problems
}
func (s *membershipSuite) reconciliation(t *testing.T) {
	dsn := s.clone(t, 1)
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	gate := proxy.arm("reconcile_anchors", 2)
	defer gate.open()
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-reconcile-interrupt", proxy)
	first := membershipAwaitGate(t, gate, r)
	r.p.Terminate(t)
	gate.open()
	interrupted := r.finish(t, db)
	var id string
	if db.QueryRow(t.Context(), `select min(record_id)from pending_memberships`).Scan(&id) != nil {
		t.Fatal("read early anchor identity")
	}
	membershipSQL(t, db, `update pending_memberships set stored_pending=tstzrange('1900-01-01','1900-01-02','[)')where record_id=$1`, id)
	nextProxy := membershipDatabaseProxy(t, dsn)
	next := membershipStartMigrate(t, s.inputs, dsn, "membership-reconcile-restart", nextProxy).finish(t, db)
	var startCursor string
	seen := false
	for _, stmt := range nextProxy.snapshot() {
		if stmt.Class == "reconcile_anchors" {
			startCursor = stmt.Cursor
			seen = true
			break
		}
	}
	s.e.judge(t, "reconciliation/restarts-from-beginning", first.Cursor != "" && interrupted.Exit != 0 && !interrupted.Progress.Ready && seen && startCursor == "" && next.Exit != 0 && !next.Progress.Ready, map[string]any{"interrupted": interrupted, "first_run_cursor": first.Cursor, "restart_cursor": startCursor, "restart": next})
	s.e.judge(t, "reconciliation/refuses-corruption", next.Exit != 0 && !next.Progress.Ready && strings.Contains(strings.Join(next.Readback, "\n"), "failing_stage=reconciliation"), next)
	membershipSQL(t, db, `select pending_membership_refresh($1)`, id)
	var record string
	if db.QueryRow(t.Context(), `select record_id from requests where state='pending'limit 1`).Scan(&record) != nil {
		t.Fatal("read multiplicity record")
	}
	membershipSQL(t, db, `insert into requests(id,enrollment_id,record_id,reason,state,rules_version)select gen_random_uuid(),enrollment_id,record_id,'membership-duplicate','pending',rules_version from requests where record_id=$1 limit 1`, record)
	duplicate := membershipStartMigrate(t, s.inputs, dsn, "membership-multiplicity", nil).finish(t, db)
	s.e.judge(t, "reconciliation/refuses-multiplicity", duplicate.Exit != 0 && !duplicate.Progress.Ready, duplicate)
	membershipSQL(t, db, `delete from requests where reason='membership-duplicate'`)
	last := membershipStartMigrate(t, s.inputs, dsn, "membership-reconcile-complete", nil).finish(t, db)
	if s.e.label != "early-ready" && (last.Exit != 0 || !last.Progress.complete() || !last.ReadbackValid) {
		t.Fatal("repaired reconciliation did not complete")
	}
}
func (s *membershipSuite) cancellation(t *testing.T) {
	dsn := s.clone(t, 1)
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	gate := proxy.arm("backfill_select", 2)
	defer gate.open()
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-cancellation", proxy)
	membershipAwaitGate(t, gate, r)
	r.p.Terminate(t)
	gate.open()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	exited := false
	select {
	case <-r.p.Exited:
		exited = true
	case <-timer.C:
	}
	if !exited {
		_ = r.p.Cmd.Process.Kill()
	}
	a := r.finish(t, db)
	s.e.judge(t, "cancellation/no-false-ready", exited && a.Exit == 1 && !a.Progress.Ready && a.Progress.Backfilled >= 1000 && strings.Contains(strings.Join(a.Readback, "\n"), "failing_stage=backfill"), a)
}
func (s *membershipSuite) deadline(t *testing.T, stage string) {
	// A protocol gate can idle inside a transaction for this entire obligation.
	// Disable only that idle timeout, never the actual whole-command deadline.
	dsn := membershipDSN(t, s.clone(t, 1), "idle_in_transaction_session_timeout", "0")
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	// Each unfinished-phase case holds its phase's second batch. The contention case
	// holds the cutover stage marker, whose transaction then commits: an attempt that
	// succeeds spends none of the run's shared lock-retry budget, however long it waited.
	held := map[string]struct {
		class, failing string
		n              int
	}{
		"unfinished-seed":               {"seed_select", "seed", 2},
		"continuous-cutover-contention": {"cutover_stage", "cutover", 1},
		"unfinished-backfill":           {"backfill_select", "backfill", 2},
		"unfinished-reconciliation":     {"reconcile_anchors", "reconciliation", 2},
	}[stage]
	gate := proxy.arm(held.class, held.n)
	defer gate.open()
	var files *membershipGate
	if s.e.label == "phase-local-deadline-reset" {
		files = proxy.arm("migration_record", 1)
		defer files.open()
	}
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-deadline-"+stage, proxy)
	if files != nil {
		membershipAwaitGate(t, files, r)
		// Spend a minute before the phase starts. A fresh phase-local context
		// then outlives the original command end by a measurable minute.
		membershipSleepUntil(t, r, r.start.Add(time.Minute))
		files.open()
	}
	marker := membershipAwaitGate(t, gate, r)
	var holder pgx.Tx
	var released time.Time
	if stage == "continuous-cutover-contention" {
		holder = membershipBegin(t, membershipConnect(t, dsn), "read_committed")
		if _, err := holder.Exec(t.Context(), `lock table credential_request_dismissals in row exclusive mode`); err != nil {
			t.Fatal("hold real cutover writer")
		}
		defer holder.Rollback(t.Context())
		// Keep the real writer open throughout. Release the marker 150 s before the
		// original end: the NOWAIT refusals and pauses after it would spend the shared
		// 180-second budget in about 174 s, so only the original timer ends the command.
		membershipSleepUntil(t, r, r.start.Add(1650*time.Second))
		released = time.Now()
		gate.open()
	}
	membershipSleepUntil(t, r, r.start.Add(1800*time.Second))
	_ = r.p.Cmd.Process.Signal(syscall.SIGTERM)
	gate.open()
	grace := time.NewTimer(10 * time.Second)
	defer grace.Stop()
	select {
	case <-r.p.Exited:
	case <-grace.C:
		_ = r.p.Cmd.Process.Kill()
	}
	a := r.finish(t, db)
	if holder != nil {
		_ = holder.Rollback(t.Context())
	}
	var refusals []membershipStatement
	for _, stmt := range proxy.snapshot() {
		if stmt.SQLState == "55P03" {
			refusals = append(refusals, stmt)
		}
	}
	served := a.Exit == 0 && a.Progress.complete()
	ok := a.Exit == 1 && a.ReadbackValid && !a.Progress.Ready && !served && a.DurationSeconds >= 1800 && a.DurationSeconds < 1810 &&
		a.Progress.Stage == held.failing && slices.Contains(a.Readback, "migrate: pending membership failing_stage="+held.failing)
	evidence := map[string]any{"expired": a, "expected_failing_stage": held.failing, "held_statement": marker, "serving_mutation_permitted": served, "nowait_refusals": len(refusals), "job_result": "external deployment readback required"}
	if stage == "continuous-cutover-contention" {
		// Contention starts at the runner's first refusal, at most 150 s before the original end.
		contended := len(refusals) >= 2 && !refusals[0].At.Before(r.start.Add(1650*time.Second))
		for _, refusal := range refusals {
			contended = contended && refusal.PID == marker.PID
		}
		ok = ok && contended
		since := func(at time.Time) float64 { return at.Sub(r.start).Seconds() }
		contention := map[string]any{"marker_held_at_seconds": since(marker.At), "marker_released_at_seconds": since(released), "runner_pid": marker.PID, "contended": contended}
		if len(refusals) > 0 {
			contention["first_refusal_at_seconds"] = since(refusals[0].At)
			contention["last_refusal_at_seconds"] = since(refusals[len(refusals)-1].At)
		}
		evidence["contention"] = contention
	}
	resumedProxy := membershipDatabaseProxy(t, dsn)
	resumed := membershipStartMigrate(t, s.headInputs(), dsn, "membership-deadline-resume", resumedProxy).finish(t, db)
	cursorOK := true
	if stage == "unfinished-reconciliation" {
		cursorOK = false
		for _, stmt := range resumedProxy.snapshot() {
			if stmt.Class == "reconcile_anchors" {
				cursorOK = stmt.Cursor == ""
				break
			}
		}
	}
	ok = ok && cursorOK && resumed.Exit == 0 && resumed.ReadbackValid && resumed.Progress.complete()
	evidence["resume"] = resumed
	evidence["reconciliation_restarted"] = cursorOK
	s.e.judge(t, "deadline/"+stage, ok, evidence)
}
func membershipSleepUntil(t *testing.T, r *membershipRunning, at time.Time) {
	t.Helper()
	timer := time.NewTimer(max(0, time.Until(at)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-r.p.Exited:
		if r.exit.Before(at) {
			t.Fatal("UNKNOWN: migrate exited before the original command deadline")
		}
	case <-t.Context().Done():
		t.Fatal("UNKNOWN: driver ended before the original command deadline")
	}
}

func (s *membershipSuite) bootNoBackfill(t *testing.T) {
	dsn := s.clone(t, 1)
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	gate := proxy.arm("backfill_select", 2)
	defer gate.open()
	r := membershipStartMigrate(t, s.headInputs(), dsn, "membership-before-boot", proxy)
	membershipAwaitGate(t, gate, r)
	r.p.Terminate(t)
	gate.open()
	a := r.finish(t, db)
	before := membershipRead(t, db)
	p := membershipStartBroker(t, s.fixture, filepath.Join(s.inputs, "bin/broker"), dsn, s.origin.URL)
	after := membershipRead(t, db)
	membershipStopBroker(t, p)
	s.e.judge(t, "serving/boot-no-backfill", a.Exit != 0 && !after.Ready && before == after, map[string]any{"before": before, "after": after, "pid": p.Cmd.Process.Pid})
}

func (s *membershipSuite) activation(t *testing.T) {
	dsn := s.clone(t, 1)
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	gate := proxy.arm("backfill_select", 2)
	defer gate.open()
	r := membershipStartMigrate(t, s.headInputs(), dsn, "membership-before-activation", proxy)
	membershipAwaitGate(t, gate, r)
	r.p.Terminate(t)
	gate.open()
	_ = r.finish(t, db)
	before := membershipRead(t, db)
	f := s.fixture
	public := s.origin
	pageProxy := membershipDatabaseProxy(t, dsn)
	p := membershipStartBroker(t, f, filepath.Join(s.inputs, "bin/broker"), pageProxy.url(t, dsn), public.URL)
	public.route(t, p)
	broker := &liveBroker{base: public.URL}
	status, header, raw := broker.sendWithHeader(t, brokerHTTP, brokerCall{
		method: http.MethodGet,
		path:   "/v1/pending?approver=" + ada + "&limit=100",
		bearer: f.dispatchToken(t),
	})
	var body map[string]json.RawMessage
	if len(raw) > 0 && json.Unmarshal(raw, &body) != nil {
		t.Fatal("UNKNOWN: broker returned an undecodable answer")
	}
	var code string
	codeErr := json.Unmarshal(body["code"], &code)
	retryAfter := strings.TrimSpace(header.Get("Retry-After"))
	_, hasPending := body["pending"]
	_, hasCursor := body["next_after"]
	s.e.judge(t, "serving/unready-refused",
		status == http.StatusServiceUnavailable && codeErr == nil && code == "PENDING_GENERATION_NOT_READY" && retryAfter != "" && !hasPending && !hasCursor,
		map[string]any{"status": status, "code": code, "retry_after": retryAfter, "pending_present": hasPending, "next_after_present": hasCursor})
	warnings := recordsWith(p.Log(), requests.PendingGenerationUnreadyMessage, map[string]any{"generation": float64(before.Generation)})
	response, err := brokerHTTP.Get("http://" + p.MetricsAddr(t) + "/metrics")
	metric := ""
	if err == nil {
		raw, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		metric = string(raw)
	}
	wantMetric := fmt.Sprintf(`broker_pending_generation_unready_total{generation="%d"} 1`, before.Generation)
	s.e.judge(t, "serving/unready-observability", before.Generation == store.PendingMembershipGeneration && len(warnings) == 1 && strings.Contains(metric, wantMetric), map[string]any{"warn_count": len(warnings), "generation": before.Generation, "metric_present": strings.Contains(metric, "broker_pending_generation_unready_total")})
	observed := pageProxy.snapshot()
	selection, empty, candidates, loads, legacy := 0, 0, 0, 0, 0
	for _, stmt := range observed {
		switch stmt.Class {
		case "page_selection":
			selection++
		case "page_empty":
			empty++
		case "page_candidate":
			candidates++
		case "page_load":
			loads++
		case "legacy_list":
			legacy++
		}
	}
	pageProxy.mu.Lock()
	selector, args := pageProxy.selector, pageProxy.selectorArgs
	pageProxy.mu.Unlock()
	noScans, plan := membershipUnreadyPlan(t, db, selector, args)
	s.e.judge(t, "serving/no-unready-anchor-read", selection == 1 && empty == 1 && candidates == 0 && loads == 0 && legacy == 0 && noScans,
		map[string]any{"guarded_selectors": selection, "empty_candidate_rows": empty, "candidate_ids": candidates, "loading_statements": loads, "legacy_statements": legacy, "selector_sha256": membershipTextDigest(selector), "explain": plan})
	complete := membershipStartMigrate(t, s.inputs, dsn, "membership-activation", nil).finish(t, db)
	oracle := membershipOracleMachine(t, f, dsn, public.URL)
	equal := membershipComparePages(t, s.e, db, oracle.PendingForApprover, func(q url.Values) (int, map[string]json.RawMessage) {
		return membershipHTTP(t, public.URL, f.dispatchToken(t), http.MethodGet, "/v1/pending?"+q.Encode(), nil)
	})
	s.e.judge(t, "serving/same-process-activation", complete.Exit == 0 && complete.Progress.complete() && equal && membershipIndexValidity(t, db), map[string]any{"same_pid": p.Cmd.Process.Pid, "attempt": complete, "list_equality": equal})
}

type membershipPlanNode struct {
	Relation string               `json:"Relation Name"`
	Loops    float64              `json:"Actual Loops"`
	Plans    []membershipPlanNode `json:"Plans"`
}

func membershipUnreadyPlan(t *testing.T, db *pgx.Conn, sql string, args []any) (bool, json.RawMessage) {
	t.Helper()
	if sql == "" || len(args) != 3 {
		return false, nil
	}
	var raw json.RawMessage
	if db.QueryRow(t.Context(), "explain (analyze,format json) "+sql, args...).Scan(&raw) != nil {
		return false, nil
	}
	var envelope []struct {
		Plan membershipPlanNode `json:"Plan"`
	}
	if json.Unmarshal(raw, &envelope) != nil || len(envelope) != 1 {
		return false, raw
	}
	nodes, zero := 0, true
	var visit func(membershipPlanNode)
	visit = func(node membershipPlanNode) {
		if node.Relation == "pending_membership_entries" {
			nodes++
			zero = zero && node.Loops == 0
		}
		for _, child := range node.Plans {
			visit(child)
		}
	}
	visit(envelope[0].Plan)
	return nodes > 0 && zero, raw
}
