//go:build hotreadsprocess && multiprocess

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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
	valid := a.Exit == 0 && a.DurationSeconds <= 1800 && a.Progress.complete() && membershipIndexValidity(t, db) && membershipLists(t, db)
	s.e.judge(t, "scale/"+name+"/complete", valid, a)
	var bytes int64
	err := db.QueryRow(t.Context(), `select pg_total_relation_size('pending_memberships')+pg_total_relation_size('pending_membership_generations')`).Scan(&bytes)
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
	ok := a.Exit != 0 && !a.Progress.Ready && progress == 1000 && committed >= progress
	rerun := membershipStartMigrate(t, s.inputs, dsn, "membership-resume-"+stage, nil).finish(t, db)
	ok = ok && rerun.Exit == 0 && rerun.Progress.complete() && membershipLists(t, db)
	s.e.judge(t, "checkpoint/"+stage, ok, map[string]any{"held_statement": statement, "before_interrupt": before, "committed_data_rows": committed, "interrupted_attempt": a, "resumed_attempt": rerun})
}
func (s *membershipSuite) singleConnection(t *testing.T) {
	dsn := s.clone(t, 1)
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	gate := proxy.arm("seed_select", 1)
	defer gate.open()
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-size-one", proxy)
	// A second-pool-acquisition control cannot reach this gate. Observe its one
	// live runner and its lack of progress for a bounded pool-acquire assertion.
	var entered membershipStatement
	reached := false
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case entered = <-gate.entered:
		reached = true
	case <-timer.C:
	case <-r.p.Exited:
	}
	var count int
	err := db.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname=current_database() and application_name=$1`, r.app).Scan(&count)
	if !reached {
		r.p.Terminate(t)
	}
	gate.open()
	a := r.finish(t, db)
	pids := map[uint32]bool{}
	isolationOK := true
	for _, stmt := range proxy.snapshot() {
		switch stmt.Class {
		case "seed_select", "backfill_select":
			pids[stmt.PID] = true
			isolationOK = isolationOK && stmt.Isolation == "read committed"
		case "reconcile_anchors", "reconcile_sources":
			pids[stmt.PID] = true
			isolationOK = isolationOK && stmt.Isolation == "repeatable read" && stmt.ReadOnly
		}
	}
	s.e.judge(t, "runner/size-one-owned-connection", reached && err == nil && count == 1 && len(pids) == 1 && pids[entered.PID] && isolationOK && a.Exit == 0, map[string]any{"attempt": a, "connection_count": count, "phase_pids": pids, "isolation_ok": isolationOK})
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
	if last.Exit != 0 || !last.Progress.complete() {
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
	dsn := s.clone(t, 1)
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	class := map[string]string{"unfinished-seed": "seed_select", "continuous-cutover-contention": "cutover_lock", "unfinished-backfill": "backfill_select", "unfinished-reconciliation": "reconcile_anchors"}[stage]
	gate := proxy.arm(class, 2)
	if stage == "continuous-cutover-contention" {
		gate.remaining = 1
	}
	defer gate.open()
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-deadline-"+stage, proxy)
	membershipAwaitGate(t, gate, r)
	// Spend the original command's allowance, never a new phase allowance. For
	// cutover, release the protocol gate with real contention in the final minute,
	// before the unchanged three-minute lock-retry budget can preempt the deadline.
	var holder pgx.Tx
	if stage == "continuous-cutover-contention" {
		holder = membershipBegin(t, membershipConnect(t, dsn), "read_committed")
		if _, err := holder.Exec(t.Context(), `lock table credential_request_dismissals in row exclusive mode`); err != nil {
			t.Fatal("hold real cutover writer")
		}
		defer holder.Rollback(t.Context())
		membershipSleepUntil(t, r.start.Add(1740*time.Second))
		gate.open()
	}
	membershipSleepUntil(t, r.start.Add(1800*time.Second))
	_ = r.p.Cmd.Process.Signal(syscall.SIGTERM)
	gate.open()
	a := r.finish(t, db)
	if holder != nil {
		_ = holder.Rollback(t.Context())
	}
	served := false
	if a.Exit == 0 && a.Progress.complete() {
		served = true
	}
	ok := a.Exit == 1 && !a.Progress.Ready && !served && a.DurationSeconds >= 1800 && a.DurationSeconds < 1810
	resumedProxy := membershipDatabaseProxy(t, dsn)
	resumed := membershipStartMigrate(t, s.inputs, dsn, "membership-deadline-resume", resumedProxy).finish(t, db)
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
	ok = ok && cursorOK && resumed.Exit == 0 && resumed.Progress.complete()
	s.e.judge(t, "deadline/"+stage, ok, map[string]any{"expired": a, "serving_mutation_permitted": served, "resume": resumed, "reconciliation_restarted": cursorOK, "job_result": "external deployment readback required"})
}
func membershipSleepUntil(t *testing.T, at time.Time) {
	t.Helper()
	timer := time.NewTimer(max(0, time.Until(at)))
	defer timer.Stop()
	select {
	case <-timer.C:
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
	status, body := membershipHTTP(t, public.URL, f.dispatchToken(t), http.MethodGet, "/v1/pending?approver="+ada+"&limit=100", nil)
	_, cursor := body["next_after"]
	var rows []json.RawMessage
	_ = json.Unmarshal(body["pending"], &rows)
	s.e.judge(t, "serving/unready-legacy-complete", status == 200 && !cursor && len(rows) > 100, map[string]any{"status": status, "next_after_present": cursor, "rows": len(rows)})
	warnings := recordsWith(p.Log(), "broker: pending membership generation is not ready; returning the legacy complete list", map[string]any{"generation": float64(before.Generation)})
	response, err := brokerHTTP.Get("http://" + p.MetricsAddr(t) + "/metrics")
	metric := ""
	if err == nil {
		raw, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		metric = string(raw)
	}
	s.e.judge(t, "serving/unready-observability", len(warnings) == 1 && strings.Contains(metric, `broker_pending_generation_unready_total{generation="1"} 1`), map[string]any{"warn_count": len(warnings), "generation": before.Generation, "metric_present": strings.Contains(metric, "broker_pending_generation_unready_total")})
	var anchorScans int64
	_ = db.QueryRow(t.Context(), `select coalesce(sum(idx_scan),0)from pg_stat_user_indexes where relname='pending_memberships'`).Scan(&anchorScans)
	// The relation's physical counters are reset after boot; no index access is
	// allowed for an unready page, even though its guarded SQL names the relation.
	membershipSQL(t, db, `select pg_stat_reset_single_table_counters('pending_memberships'::regclass)`)
	_, _ = membershipHTTP(t, public.URL, f.dispatchToken(t), http.MethodGet, "/v1/pending?approver="+ada+"&limit=100", nil)
	membershipSQL(t, db, `select pg_stat_clear_snapshot()`)
	var reads int64
	_ = db.QueryRow(t.Context(), `select seq_scan+idx_scan from pg_stat_user_tables where relname='pending_memberships'`).Scan(&reads)
	s.e.judge(t, "serving/no-unready-anchor-read", reads == 0, map[string]any{"unready_anchor_scans": reads, "prior_index_scans": anchorScans})
	complete := membershipStartMigrate(t, s.inputs, dsn, "membership-activation", nil).finish(t, db)
	equal := membershipComparePages(t, s.e, f, public.URL)
	s.e.judge(t, "serving/same-process-activation", complete.Exit == 0 && complete.Progress.complete() && equal && membershipIndexValidity(t, db), map[string]any{"same_pid": p.Cmd.Process.Pid, "attempt": complete, "list_equality": equal})
}
