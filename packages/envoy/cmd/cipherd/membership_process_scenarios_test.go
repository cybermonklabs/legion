//go:build hotreadsprocess

package main

import (
	"encoding/json"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	if s.selected(membershipAfterGrantsRow) || s.selected(membershipAlreadyTrackingRow) {
		t.Run("already_tracking_later_grants", func(t *testing.T) { s.trackingUpgrade(t) })
	}
	if s.selected(membershipPriorReadyRow) {
		t.Run("prior_ready_reader", func(t *testing.T) { s.priorReadyReader(t) })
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
	snapshots := 0
	attempts := membershipRunScale(func() membershipScaleSnapshot {
		snapshots++
		before := membershipScaleRead(t, db)
		s.e.write(t, map[string]any{"kind": "scale-before-invocation", "scale": scale, "invocation": snapshots, "committed": before})
		return before
	}, func(invocation int, before membershipScaleSnapshot) membershipScaleAttempt {
		started := time.Now()
		r := membershipStartMigrate(t, s.inputs, dsn, "membership-scale", proxy)
		a := r.finish(t, db)
		after := membershipScaleRead(t, db)
		indexes, lists := membershipIndexValidity(t, db), membershipLists(t, db)
		attempt := membershipScaleAttempt{Attempt: a, Before: before, After: after, Indexes: indexes, Lists: lists, ChecksSeconds: time.Since(started).Seconds()}
		s.e.write(t, map[string]any{"kind": "scale-attempt", "scale": scale, "invocation": invocation, "observed": attempt})
		return attempt
	})
	a := attempts[len(attempts)-1]
	name := "one_times"
	if scale == 10 {
		name = "tenfold"
	}
	valid := membershipScaleComplete(attempts)
	s.e.judge(t, "scale/"+name+"/complete", valid, map[string]any{"attempts": attempts, "invocation_cap": 2, "complete": valid})
	relations, bytes, err := membershipDerivedStorage(t, db)
	anchors, entries := membershipRelationStorage{}, membershipRelationStorage{}
	for _, relation := range relations {
		switch relation.Relation {
		case "pending_memberships":
			anchors = relation
		case "pending_membership_entries":
			entries = relation
		}
	}
	storageOK := err == nil && bytes > 0 && len(relations) == 3 &&
		anchors.TotalBytes > 0 && anchors.IndexBytes > 0 && anchors.ExactRows > 0 &&
		entries.TotalBytes > 0 && entries.IndexBytes > 0 && entries.ExactRows > 0 && entries.ExactRows <= anchors.ExactRows
	s.e.judge(t, "initialization_duration_and_derived_bytes_per_scale/"+name, storageOK, map[string]any{"initialization_seconds": a.Attempt.DurationSeconds, "derived_bytes": bytes, "relations": relations, "query_errors": membershipQueryErrors(err), "progress": a.After, "attempts": attempts})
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
	var countErr error
	if stage == "seed" {
		countErr = db.QueryRow(t.Context(), `select count(*) from pending_memberships where record_id<=$1`, before.Cursor).Scan(&committed)
	} else {
		countErr = db.QueryRow(t.Context(), `select count(*) from pending_memberships where computed`).Scan(&committed)
	}
	progress := before.Seeded
	if stage == "backfill" {
		progress = before.Backfilled
	}
	ok := countErr == nil && a.Exit != 0 && a.ReadbackValid && !a.Progress.Ready && progress == 1000 && committed >= progress
	rerun := membershipStartMigrate(t, s.inputs, dsn, "membership-resume-"+stage, nil).finish(t, db)
	queries := &membershipHistoryQueries{Querier: db}
	equal := membershipLists(t, queries)
	ok = ok && rerun.Exit == 0 && rerun.Progress.complete() && equal
	recoveryMonotone := membershipRecoveryMonotone(a.Progress, rerun.Progress)
	if s.e.label == "head" {
		ok = ok && recoveryMonotone
	}
	var resumedRows int64
	resumeErr := db.QueryRow(t.Context(), `select count(*) from pending_memberships`).Scan(&resumedRows)
	cause := stage == "seed" && statement.Class == "seed_select" && before.Cursor != "" && before.Seeded == 1000 &&
		committed < before.Seeded && !before.Ready && membershipPhaseFailure(a, "seed") &&
		a.Progress.Cursor == before.Cursor && a.Progress.Seeded == before.Seeded &&
		rerun.Progress.Generation == before.Generation &&
		(membershipSucceeded(rerun) || membershipPhaseFailure(rerun, "reconciliation") && !rerun.Progress.Ready && resumedRows < rerun.Progress.Seeded)
	errors := append(membershipQueryErrors(countErr, resumeErr), queries.errors...)
	s.e.judgeLegacy(t, "checkpoint/"+stage, ok, cause, errors, map[string]any{"held_statement": statement, "before_interrupt": before, "committed_data_rows": committed, "resumed_data_rows": resumedRows, "interrupted_attempt": a, "resumed_attempt": rerun, "recovery_monotone": recoveryMonotone, "lists_equal": equal})
}
func (s *membershipSuite) singleConnection(t *testing.T) {
	dsn := s.clone(t, 1)
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	migrations := membershipBootMigrations(t, s.e.manifest.Source)
	queries := &membershipHistoryQueries{Querier: db}
	finalPending, pending := membershipLastPendingMigration(t.Context(), queries, migrations)
	if !pending || len(queries.errors) != 0 {
		t.Fatal("UNKNOWN: cannot identify the final pending migration file")
	}
	files := proxy.arm("migration_record", membershipPendingRecords(t, db, s.e.manifest.Source))
	defer files.open()
	gate := proxy.arm("seed_select", 1)
	defer gate.open()
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-size-one", proxy)
	recorded := membershipAwaitGate(t, files, r)
	before := membershipRead(t, db)
	files.open()
	testwait.Until(t, "the final migration file to commit", func() (bool, bool) {
		committed := membershipMigrationCommitted(t.Context(), queries, finalPending)
		if len(queries.errors) != 0 {
			t.Fatal("UNKNOWN: cannot read committed migration identities")
		}
		select {
		case <-r.p.Exited:
			t.Fatal("UNKNOWN: migrate exited before committed-file ownership observation")
		default:
		}
		return committed, committed
	})
	reached, fullWindow, liveOwned := false, false, true
	start := time.Now()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	var count int
	var backend int32
	var queryErrors []string
	samples := 0
observe:
	for {
		var idle bool
		err := db.QueryRow(t.Context(), `select count(*),coalesce(min(pid),0),coalesce(bool_and(state='idle' and xact_start is null),false) from pg_stat_activity where datname=current_database() and application_name=$1`, r.app).Scan(&count, &backend, &idle)
		queryErrors = append(queryErrors, membershipQueryErrors(err)...)
		liveOwned = liveOwned && err == nil && count == 1 && uint32(backend) == recorded.PID && idle
		samples++
		select {
		case <-gate.entered:
			reached = true
			break observe
		case <-timer.C:
			fullWindow = true
			break observe
		case <-r.p.Exited:
			liveOwned = false
			break observe
		case <-ticker.C:
		case <-t.Context().Done():
			t.Fatal("UNKNOWN: size-one observation cancelled")
		}
	}
	window := time.Since(start).Seconds()
	after := membershipRead(t, db)
	select {
	case <-r.p.Exited:
		liveOwned = false
	default:
	}
	statements := proxy.snapshot()
	if !reached {
		r.p.Terminate(t)
	}
	gate.open()
	a := r.finish(t, db)
	problems := membershipRunnerProblems(proxy.snapshot(), recorded.PID)
	ok := reached && len(queryErrors) == 0 && count == 1 && uint32(backend) == recorded.PID && len(problems) == 0 && a.Exit == 0
	cause := membershipSecondAcquisition(recorded.PID, statements, before, after, fullWindow && window >= 5, liveOwned, reached) &&
		a.Exit == 1 && len(a.Readback) == 0 && len(a.NativeErrors) == 1 && strings.HasPrefix(a.NativeErrors[0], "migrate: ") && !membershipPhaseError.MatchString(a.NativeErrors[0]) && samples > 1
	s.e.judgeLegacy(t, "runner/size-one-owned-connection", ok, cause, queryErrors, map[string]any{"attempt": a, "connection_count": count, "activity_pid": backend, "runner_pid": recorded.PID, "last_migration_record": recorded, "final_pending_file": map[string]any{"version": finalPending.Version, "identity": finalPending.RecordedIdentity(), "applied_checksum": finalPending.Checksum}, "seed_gate_reached": reached, "phase_problems": problems, "window_seconds": window, "full_window": fullWindow, "live_owned_throughout": liveOwned, "samples": samples, "before": before, "after": after, "statements": statements})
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
	queries := &membershipHistoryQueries{Querier: db}
	corrupt := queries.holds(t.Context(), `select stored_pending=tstzrange('1900-01-01','1900-01-02','[)') from pending_memberships where record_id=$1`, id)
	nextProxy := membershipDatabaseProxy(t, dsn)
	next := membershipStartMigrate(t, s.inputs, dsn, "membership-reconcile-restart", nextProxy).finish(t, db)
	var startCursor string
	seen := false
	for _, stmt := range nextProxy.snapshot() {
		if stmt.Class == "reconcile_anchors" {
			startCursor, seen = stmt.Cursor, true
			break
		}
	}
	retained := queries.holds(t.Context(), `select stored_pending=tstzrange('1900-01-01','1900-01-02','[)') from pending_memberships where record_id=$1`, id)
	fast := membershipPrematureReady(interrupted) && membershipPhaseFailure(interrupted, "reconciliation") &&
		corrupt && retained && membershipReadyFastPath(next, nextProxy.snapshot()) && next.Progress.Generation == interrupted.Progress.Generation
	observation := map[string]any{"interrupted": interrupted, "first_run_cursor": first.Cursor, "restart_cursor": startCursor, "restart_page_seen": seen, "restart": next, "corrupt_record": id, "corruption_staged": corrupt, "corruption_retained": retained, "restart_statements": nextProxy.snapshot()}
	restartOK := first.Cursor != "" && interrupted.Exit != 0 && !interrupted.Progress.Ready && seen && startCursor == "" && next.Exit != 0 && !next.Progress.Ready
	s.e.judgeLegacy(t, "reconciliation/refuses-corruption", next.Exit != 0 && !next.Progress.Ready && strings.Contains(strings.Join(next.Readback, "\n"), "failing_stage=reconciliation"), fast, queries.errors, map[string]any{"attempt": next, "corrupt_record": id, "corruption_staged": corrupt, "corruption_retained": retained})
	membershipSQL(t, db, `select pending_membership_refresh($1)`, id)
	var record string
	if db.QueryRow(t.Context(), `select record_id from requests where state='pending'limit 1`).Scan(&record) != nil {
		t.Fatal("read multiplicity record")
	}
	membershipSQL(t, db, `insert into requests(id,enrollment_id,record_id,reason,state,rules_version)select gen_random_uuid(),enrollment_id,record_id,'membership-duplicate','pending',rules_version from requests where record_id=$1 limit 1`, record)
	var duplicates, retainedDuplicates int64
	_ = queries.QueryRow(t.Context(), `select count(*) from requests where record_id=$1`, record).Scan(&duplicates)
	duplicateProxy := membershipDatabaseProxy(t, dsn)
	duplicate := membershipStartMigrate(t, s.inputs, dsn, "membership-multiplicity", duplicateProxy).finish(t, db)
	_ = queries.QueryRow(t.Context(), `select count(*) from requests where record_id=$1`, record).Scan(&retainedDuplicates)
	s.e.judgeLegacy(t, "reconciliation/refuses-multiplicity", duplicate.Exit != 0 && !duplicate.Progress.Ready,
		fast && duplicates > 1 && retainedDuplicates == duplicates && membershipReadyFastPath(duplicate, duplicateProxy.snapshot()),
		queries.errors, map[string]any{"attempt": duplicate, "record_id": record, "source_requests_before": duplicates, "source_requests_after": retainedDuplicates, "statements": duplicateProxy.snapshot()})
	membershipSQL(t, db, `delete from requests where reason='membership-duplicate'`)
	lastProxy := membershipDatabaseProxy(t, dsn)
	last := membershipStartMigrate(t, s.inputs, dsn, "membership-reconcile-complete", lastProxy).finish(t, db)
	lastStatements := lastProxy.snapshot()
	s.e.write(t, map[string]any{"kind": "reconciliation-recovery", "attempt": last, "statements": lastStatements})
	if s.e.label == "early-ready" && !membershipReadyFastPath(last, lastStatements) {
		t.Fatal("UNKNOWN: premature-ready recovery has unrelated native output or work")
	}
	if s.e.label != "early-ready" && (last.Exit != 0 || !last.Progress.complete() || !last.ReadbackValid) {
		t.Fatal("repaired reconciliation did not complete")
	}
	classes := map[string]int{}
	cleanStart := false
	for _, stmt := range lastStatements {
		if stmt.Class == "reconcile_anchors" && classes[stmt.Class] == 0 {
			cleanStart = stmt.Cursor == ""
		}
		classes[stmt.Class]++
	}
	for _, class := range []string{"reconcile_anchors", "reconcile_sources", "reconcile_entries"} {
		observation[class+"_count"] = classes[class]
		if s.e.label == "head" {
			restartOK = restartOK && classes[class] > 0
		}
	}
	observation["clean_restart_from_beginning"] = cleanStart
	observation["repaired_attempt"], observation["repaired_statements"] = last, lastStatements
	if s.e.label == "head" {
		restartOK = restartOK && cleanStart && membershipSucceeded(last)
	}
	s.e.judgeLegacy(t, "reconciliation/restarts-from-beginning", restartOK, first.Cursor != "" && !seen && fast, queries.errors, observation)
	for _, control := range membershipActiveCorruptions {
		if !s.selected(control.row) {
			continue
		}
		t.Run(control.kind, func(t *testing.T) {
			dsn := s.clone(t, 1)
			db := membershipConnect(t, dsn)
			initialized := membershipStartMigrate(t, s.headInputs(), dsn, "membership-active-initialize", nil).finish(t, db)
			if !membershipSucceeded(initialized) {
				t.Fatal("active corruption fixture initialization failed")
			}
			// Give this disposable control a fresh live request regardless of how
			// much wall time earlier scenarios spent on the retained population.
			_, request := membershipRaceRecord(t, db, "agent_secret")
			membershipSQL(t, db, `update requests set pending_expires_at=now()+interval '1 day' where id=$1`, request)
			refused, repaired, evidence := membershipRunActiveCorruptionControl(t, db, control.kind, func(t *testing.T) membershipAttempt {
				return membershipStartMigrate(t, s.headInputs(), dsn, "membership-active-"+control.kind, nil).finish(t, db)
			})
			evidence["initialization"] = initialized
			s.e.judge(t, control.row, refused && repaired, evidence)
		})
	}
}
func (s *membershipSuite) cancellation(t *testing.T) {
	dsn := s.clone(t, 1)
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	gate := proxy.arm("backfill_select", 2)
	defer gate.open()
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-cancellation", proxy)
	marker := membershipAwaitGate(t, gate, r)
	before := membershipRead(t, db)
	signalErr := r.p.Cmd.Process.Signal(syscall.SIGTERM)
	released := time.Now()
	gate.open()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	exited := false
	select {
	case <-r.p.Exited:
		exited = true
	case <-timer.C:
	}
	window := time.Since(released).Seconds()
	after := membershipRead(t, db)
	var killErr error
	if !exited {
		killErr = r.p.Cmd.Process.Kill()
	}
	a := r.finish(t, db)
	continuation := membershipContinuation{Marker: marker, Before: before, After: after, Attempt: a, Statements: proxy.snapshot(), ReleasedAt: released,
		SignalSent: signalErr == nil, ExitedInWindow: exited, ForcedStop: !exited && killErr == nil, WindowSeconds: window}
	s.e.judgeLegacy(t, "cancellation/no-false-ready", membershipCancellationHeadRow(a, exited, signalErr), continuation.ignoredCancellation(), membershipQueryErrors(signalErr, killErr),
		map[string]any{"attempt": a, "held_statement": marker, "before": before, "after_window": after, "continuation": continuation})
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
	var preparedAt, phaseReleased time.Time
	if files != nil {
		membershipAwaitGate(t, files, r)
		preparedAt = time.Now()
		// Spend a minute before the phase starts. A fresh phase-local context
		// then outlives the original command end by a measurable minute.
		membershipSleepUntil(t, r, r.start.Add(time.Minute))
		phaseReleased = time.Now()
		files.open()
	}
	marker := membershipAwaitGate(t, gate, r)
	beforeEnd := membershipRead(t, db)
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
	signalErr := r.p.Cmd.Process.Signal(syscall.SIGTERM)
	signalAt := time.Now()
	gate.open()
	grace := time.NewTimer(10 * time.Second)
	defer grace.Stop()
	exitedInGrace := false
	var killErr error
	select {
	case <-r.p.Exited:
		exitedInGrace = true
	case <-grace.C:
		killErr = r.p.Cmd.Process.Kill()
	}
	graceSeconds := time.Since(signalAt).Seconds()
	a := r.finish(t, db)
	afterEnd := membershipRead(t, db)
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
	recoveryMonotone := membershipRecoveryMonotone(a.Progress, resumed.Progress)
	if s.e.label == "head" {
		ok = ok && recoveryMonotone
	}
	evidence["recovery_monotone"] = recoveryMonotone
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
	evidence["before_original_end"], evidence["after_original_end"] = beforeEnd, afterEnd
	evidence["signal_sent"], evidence["exited_in_grace"] = signalErr == nil, exitedInGrace
	evidence["pre_phase_gate_at_seconds"] = preparedAt.Sub(r.start).Seconds()
	evidence["phase_released_at_seconds"] = phaseReleased.Sub(r.start).Seconds()
	evidence["continued_runner_work"] = membershipRunnerAdvanced(proxy.snapshot(), marker.PID, r.start.Add(1800*time.Second))
	continuation := membershipContinuation{Marker: marker, Before: beforeEnd, After: afterEnd, Attempt: a, Statements: proxy.snapshot(), ReleasedAt: signalAt,
		SignalSent: signalErr == nil, ExitedInWindow: exitedInGrace, ForcedStop: !exitedInGrace && killErr == nil, WindowSeconds: graceSeconds}
	evidence["continuation"] = continuation
	cause := false
	if stage == "unfinished-seed" && cursorOK && membershipSucceeded(resumed) {
		switch s.e.label {
		case "false-success":
			cause = membershipFalseSuccess(a, marker, beforeEnd)
		case "phase-local-deadline-reset":
			cause = continuation.deadlineReset(r.start, preparedAt, phaseReleased)
		}
	}
	s.e.judgeLegacy(t, "deadline/"+stage, ok, cause, membershipQueryErrors(killErr), evidence)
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
	bootProxy := membershipDatabaseProxy(t, dsn)
	p := membershipStartBroker(t, s.fixture, filepath.Join(s.inputs, "bin/broker"), bootProxy.url(t, dsn), s.origin.URL)
	after := membershipRead(t, db)
	membershipStopBroker(t, p)
	classes := map[string]int{}
	cleanBoot := true
	for _, stmt := range bootProxy.snapshot() {
		classes[stmt.Class]++
		cleanBoot = cleanBoot && stmt.SQLState == ""
	}
	cause := membershipPhaseFailure(a, "backfill") && before.Generation > 0 && before.SeedComplete && before.Tracking && !before.Ready && !before.Reconciled && before.Uncomputed > 0 &&
		after.Generation == before.Generation && after.Backfilled > before.Backfilled && after.complete() &&
		cleanBoot && classes["backfill_select"] > 0 && classes["reconcile_anchors"] > 0 && classes["reconcile_sources"] > 0 && classes["reconcile_entries"] > 0 && classes["ready_commit"] > 0
	s.e.judgeLegacy(t, "serving/boot-no-backfill", a.Exit != 0 && !after.Ready && before == after, cause, nil, map[string]any{"preparation": a, "before": before, "after": after, "pid": p.Cmd.Process.Pid, "boot_statement_classes": classes})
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
	prepared := r.finish(t, db)
	before := membershipRead(t, db)
	f, public := s.fixture, s.origin
	pageProxy := membershipDatabaseProxy(t, dsn)
	p := membershipStartBroker(t, f, filepath.Join(s.inputs, "bin/broker"), pageProxy.url(t, dsn), public.URL)
	public.route(t, p)
	const metricName = "broker_pending_generation_unready_total"
	baselineMetric, baselineErr := readMetric(t.Context(), p.MetricsAddr(t), metricName)
	keys := membershipExpectedPages(t, db, ada, nil)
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
	_ = json.Unmarshal(body["code"], &code)
	retryAfter := strings.TrimSpace(header.Get("Retry-After"))
	pendingRaw, pendingPresent := body["pending"]
	cursorRaw, cursor := body["next_after"]
	var next string
	cursorErr := error(nil)
	if cursor {
		cursorErr = json.Unmarshal(cursorRaw, &next)
	}
	var rows []json.RawMessage
	pageErr := json.Unmarshal(pendingRaw, &rows)
	warnings := recordsWith(p.Log(), requests.PendingGenerationUnreadyMessage, map[string]any{"generation": float64(before.Generation)})
	metric, metricErr := readMetric(t.Context(), p.MetricsAddr(t), metricName)
	generationLabel := fmt.Sprintf(`generation="%d"`, before.Generation)
	metricValid := baselineErr == nil && metricErr == nil && baselineMetric.EstablishedCounter && metric.EstablishedCounter &&
		len(baselineMetric.Samples) <= 1 && len(metric.Samples) <= 1
	for label := range baselineMetric.Samples {
		metricValid = metricValid && label == generationLabel
	}
	for label := range metric.Samples {
		metricValid = metricValid && label == generationLabel
	}
	observed := pageProxy.snapshot()
	selection, empty, candidates, loads, legacy := 0, 0, 0, 0, 0
	traceValid := true
	for _, stmt := range observed {
		traceValid = traceValid && stmt.SQLState == ""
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
	queries := &membershipHistoryQueries{Querier: db}
	noScans, plan := membershipUnreadyPlan(t, queries, selector, args)
	after := membershipRead(t, db)
	observation := membershipUnreadyObservation{
		Prepared: membershipPhaseFailure(prepared, "backfill") && !before.Ready && before.Uncomputed > 0,
		Unready:  before.Generation > 0 && before.Generation == after.Generation && !before.Ready && !after.Ready,
		Status:   status, Rows: len(rows), ExpectedRows: len(keys), Code: code, RetryAfter: retryAfter,
		Decoded: pendingPresent && pageErr == nil && cursorErr == nil, PendingPresent: pendingPresent, CursorPresent: cursor, Cursor: next,
		Warnings: len(warnings), MetricValid: metricValid,
		MetricBefore: baselineMetric.Samples[generationLabel], MetricAfter: metric.Samples[generationLabel],
		Selection: selection, Empty: empty, Candidates: candidates, Loads: loads, Legacy: legacy, NoScans: noScans, TraceValid: traceValid,
	}
	bypass := observation.bypass()
	silent := observation.silent()
	errors := append(membershipQueryErrors(baselineErr, metricErr), queries.errors...)
	evidence := func() map[string]any {
		return map[string]any{"page": observation, "before": before, "after": after, "preparation": prepared, "metric_before": baselineMetric, "metric_after": metric,
			"metric_fetch_succeeded": baselineErr == nil && metricErr == nil, "selector_sha256": membershipTextDigest(selector), "explain": plan}
	}
	s.e.judgeLegacy(t, "serving/unready-refused", observation.refused(), bypass, errors, evidence())
	s.e.judgeLegacy(t, "serving/unready-observability",
		before.Generation == store.PendingMembershipGeneration && len(warnings) == 1 && metricValid && observation.MetricAfter == observation.MetricBefore+1,
		bypass && s.e.label == "explicit-unready-page" || silent && s.e.label == "silent-fallback", errors, evidence())
	s.e.judgeLegacy(t, "serving/no-unready-anchor-read", selection == 1 && empty == 1 && candidates == 0 && loads == 0 && legacy == 0 && noScans, bypass, errors, evidence())
	complete := membershipStartMigrate(t, s.inputs, dsn, "membership-activation", nil).finish(t, db)
	oracle := membershipOracleMachine(t, f, dsn, public.URL)
	equal := membershipComparePages(t, s.e, db, oracle.PendingForApprover, func(q url.Values) (int, map[string]json.RawMessage) {
		return membershipHTTP(t, public.URL, f.dispatchToken(t), http.MethodGet, "/v1/pending?"+q.Encode(), nil)
	})
	if s.e.label != "head" && !membershipSucceeded(complete) {
		s.e.unknown(t, "serving/same-process-activation", map[string]any{"attempt": complete, "invalid_native_completion": true})
	} else {
		s.e.judgeLegacy(t, "serving/same-process-activation", complete.Exit == 0 && complete.Progress.complete() && equal && membershipIndexValidity(t, db), false, nil, map[string]any{"same_pid": p.Cmd.Process.Pid, "attempt": complete, "list_equality": equal})
	}
}

type membershipPlanNode struct {
	Relation string               `json:"Relation Name"`
	Loops    float64              `json:"Actual Loops"`
	Plans    []membershipPlanNode `json:"Plans"`
}

func membershipUnreadyPlan(t *testing.T, db membershipQueryer, sql string, args []any) (bool, json.RawMessage) {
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

func membershipRecoveryMonotone(before, after membershipProgress) bool {
	return before.Generation > 0 && after.Generation == before.Generation &&
		after.Seeded >= before.Seeded && after.Backfilled >= before.Backfilled && (!before.SeedComplete || after.SeedComplete)
}

type membershipRelationStorage struct {
	Relation       string `json:"relation"`
	HeapBytes      int64  `json:"heap_bytes"`
	IndexBytes     int64  `json:"index_bytes"`
	TotalBytes     int64  `json:"total_bytes"`
	ExactRows      int64  `json:"exact_rows"`
	StatLiveTuples int64  `json:"stat_live_tuples"`
	StatDeadTuples int64  `json:"stat_dead_tuples"`
	Relpages       int64  `json:"relpages"`
	Relallvisible  int64  `json:"relallvisible"`
}

func membershipDerivedStorage(t testing.TB, db *pgx.Conn) ([]membershipRelationStorage, int64, error) {
	t.Helper()
	rows, err := db.Query(t.Context(), `with counts(relation,exact_rows) as (
 select 'pending_memberships',count(*) from pending_memberships union all
 select 'pending_membership_entries',count(*) from pending_membership_entries union all
 select 'pending_membership_generations',count(*) from pending_membership_generations
 ) select c.relname,pg_relation_size(c.oid),pg_indexes_size(c.oid),pg_total_relation_size(c.oid),
 x.exact_rows,coalesce(s.n_live_tup,0),coalesce(s.n_dead_tup,0),c.relpages::bigint,c.relallvisible::bigint
 from counts x join pg_class c on c.oid=to_regclass(x.relation)
 left join pg_stat_user_tables s on s.relid=c.oid order by c.relname`)
	if err != nil {
		return nil, 0, err
	}
	relations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (membershipRelationStorage, error) {
		var r membershipRelationStorage
		err := row.Scan(&r.Relation, &r.HeapBytes, &r.IndexBytes, &r.TotalBytes, &r.ExactRows, &r.StatLiveTuples, &r.StatDeadTuples, &r.Relpages, &r.Relallvisible)
		return r, err
	})
	var bytes int64
	for _, relation := range relations {
		bytes += relation.TotalBytes
	}
	return relations, bytes, err
}

var membershipActiveCorruptions = []struct{ kind, row string }{
	{"missing_active_row", "reconciliation/refuses-active-missing"},
	{"extra_all_empty_active_row", "reconciliation/refuses-active-extra-empty"},
	{"stale_active_intervals", "reconciliation/refuses-active-stale-intervals"},
}

// The caller supplies the real runner: the retained native command in M4, or
// Store.MigrateAll in the focused PostgreSQL test. Both use this corruption and repair.
// Each control clears the current ready flag before rerunning, enabling reconciliation
// without backfilling away the violation: every anchor is computed and maintenance installed.
// This does not test whether an already-ready fast path revalidates active entries.
func membershipRunActiveCorruptionControl(t *testing.T, db *pgx.Conn, kind string, execMigrate func(*testing.T) membershipAttempt) (refused, repaired bool, evidence map[string]any) {
	t.Helper()
	q := &membershipHistoryQueries{Querier: db}
	if !membershipRead(t, db).complete() || !membershipUpgradeTrigger(t, q) {
		t.Fatal("active corruption control requires completed initialization and installed active maintenance")
	}
	query := `select a.record_id from pending_memberships a
 join pending_membership_entries e using(record_id) join credential_requests c on c.id=a.record_id
 join requests r on r.record_id=a.record_id
 where c.kind='agent_secret' and r.state='pending' and a.computed and a.pending @> now()
 and e.pending is not null order by a.record_id limit 1`
	if kind == "extra_all_empty_active_row" {
		query = `select a.record_id from pending_memberships a where a.computed
 and a.stored_pending is null and a.pending is null and a.expired is null
 and not exists(select 1 from pending_membership_entries e where e.record_id=a.record_id) order by a.record_id limit 1`
	} else if kind != "missing_active_row" && kind != "stale_active_intervals" {
		t.Fatalf("unknown active corruption kind %q", kind)
	}
	var id string
	if err := db.QueryRow(t.Context(), query).Scan(&id); err != nil {
		t.Fatalf("active corruption fixture has no eligible %s record (SQLSTATE=%s)", kind, membershipSQLState(err))
	}
	anchor := func() string {
		var raw string
		if err := db.QueryRow(t.Context(), `select to_jsonb(a)::text from pending_memberships a where record_id=$1`, id).Scan(&raw); err != nil {
			t.Fatal("read active corruption control anchor")
		}
		return raw
	}
	before := anchor()
	var violation string
	switch kind {
	case "missing_active_row":
		membershipSQL(t, db, `delete from pending_membership_entries where record_id=$1`, id)
		violation = `select not exists(select 1 from pending_membership_entries where record_id=$1)`
	case "extra_all_empty_active_row":
		membershipSQL(t, db, `insert into pending_membership_entries(record_id,approver,created_at)
 select record_id,approver,created_at from pending_memberships where record_id=$1`, id)
		violation = `select exists(select 1 from pending_membership_entries where record_id=$1 and stored_pending is null and pending is null and expired is null)`
	case "stale_active_intervals":
		membershipSQL(t, db, `update pending_membership_entries set pending=null where record_id=$1`, id)
		violation = `select exists(select 1 from pending_membership_entries e join pending_memberships a using(record_id)
 where e.record_id=$1 and e.pending is null and a.pending is not null)`
	}
	staged := q.holds(t.Context(), violation, id) && anchor() == before
	membershipSQL(t, db, `update pending_membership_generations set ready=false where generation=pending_membership_version()`)
	failed := execMigrate(t)
	retained := q.holds(t.Context(), violation, id) && anchor() == before
	refused = staged && retained && failed.Exit != 0 && !failed.Progress.Ready && failed.ReadbackValid &&
		strings.Contains(strings.Join(failed.Readback, "\n"), "failing_stage=reconciliation")
	if kind == "extra_all_empty_active_row" {
		membershipSQL(t, db, `delete from pending_membership_entries where record_id=$1`, id)
	} else {
		membershipSQL(t, db, `select pending_membership_refresh($1)`, id)
	}
	completed := execMigrate(t)
	lists := membershipLists(t, q)
	repaired = membershipSucceeded(completed) && lists && len(q.errors) == 0
	evidence = map[string]any{"kind": kind, "record_id": id, "corruption_staged": staged, "corruption_retained": retained,
		"refused": refused, "repaired": repaired, "refusal_attempt": failed, "repaired_attempt": completed, "lists_equal": lists, "query_errors": q.errors}
	return refused, repaired, evidence
}

func TestMembershipActiveCorruptionControls(t *testing.T) {
	t.Parallel()
	for _, control := range membershipActiveCorruptions {
		t.Run(control.kind, func(t *testing.T) {
			dsn := storetest.URL(t)
			db := membershipConnect(t, dsn)
			ciphertest.InsertSession(t, db, ada)
			_, pending := membershipRaceRecord(t, db, "agent_secret")
			membershipSQL(t, db, `update requests set pending_expires_at=now()+interval '1 day' where id=$1`, pending)
			_, decided := membershipRaceRecord(t, db, "agent_secret")
			membershipSQL(t, db, `update requests set state='denied',decided_at=now() where id=$1`, decided)
			st, err := store.Open(t.Context(), dsn)
			if err != nil {
				t.Fatal("open active corruption runner")
			}
			defer st.Close()
			refused, repaired, evidence := membershipRunActiveCorruptionControl(t, db, control.kind, func(t *testing.T) membershipAttempt {
				started := time.Now()
				report, err := st.MigrateAll(t.Context())
				a := membershipAttempt{DurationSeconds: time.Since(started).Seconds(), Progress: membershipRead(t, db)}
				var output strings.Builder
				if err != nil {
					a.Exit = 1
					report.Write(&output)
					fmt.Fprintf(&output, "migrate: %v\n", err)
				} else {
					fmt.Fprintln(&output, "migrate: all migrations applied")
					report.Write(&output)
				}
				a.Readback, a.NativeErrors = membershipCollectReadback(output.String())
				a.ReadbackValid = membershipReadbackValid(a)
				return a
			})
			t.Logf("active corruption control: %+v", evidence)
			if !refused || !repaired {
				t.Fatalf("%s did not refuse at reconciliation and complete after repair", control.kind)
			}
		})
	}
}

func TestMembershipDerivedStorageEvidence(t *testing.T) {
	t.Parallel()
	db := membershipConnect(t, storetest.URL(t))
	// Four anchors, two active entries and two generations give the anchor and
	// active counts different values. Check each count under its relation name.
	for i := range 4 {
		id, _ := membershipRaceRecord(t, db, "launcher_credential")
		if i < 2 {
			membershipSQL(t, db, `insert into credential_request_events(record_id,event,actor)values($1,'denied','broker')`, id)
		}
	}
	membershipSQL(t, db, `insert into pending_membership_generations(generation,seed_trigger_installed,seed_complete,tracking_active,reconciled,ready,completed_at)
 values(1,true,true,true,true,true,now())`)
	want := map[string]int64{"pending_memberships": 4, "pending_membership_entries": 2, "pending_membership_generations": 2}
	relations, bytes, err := membershipDerivedStorage(t, db)
	if err != nil || bytes <= 0 || len(relations) != len(want) {
		t.Fatalf("derived storage: relations=%+v bytes=%d error=%v", relations, bytes, err)
	}
	seen := map[string]bool{}
	for _, relation := range relations {
		rows, named := want[relation.Relation]
		if !named || seen[relation.Relation] || relation.ExactRows != rows {
			t.Fatalf("derived relation %q exact_rows=%d, want one reading of each named relation with %v", relation.Relation, relation.ExactRows, want)
		}
		seen[relation.Relation] = true
		if relation.HeapBytes <= 0 || relation.IndexBytes <= 0 || relation.TotalBytes < relation.HeapBytes+relation.IndexBytes {
			t.Fatalf("derived relation has incomplete physical evidence: %+v", relation)
		}
	}
	churn, err := membershipChurnSnapshot(t, db)
	if err != nil || len(churn) != 2 || churn["pending_memberships"].ExactRows != want["pending_memberships"] ||
		churn["pending_membership_entries"].ExactRows != want["pending_membership_entries"] {
		t.Fatalf("churn snapshot exact counts: %+v error=%v", churn, err)
	}
	t.Logf("derived_bytes=%d relations=%+v", bytes, relations)
}
