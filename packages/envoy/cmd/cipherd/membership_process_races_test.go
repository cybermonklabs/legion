//go:build hotreadsprocess

package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func membershipBegin(t *testing.T, db *pgx.Conn, iso string) pgx.Tx {
	t.Helper()
	if iso == "repeatable_read_by_default" {
		membershipSQL(t, db, `set default_transaction_isolation='repeatable read'`)
	}
	tx, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal("begin real source transaction")
	}
	t.Cleanup(func() { ctx, cancel := testdb.DropContext(t); defer cancel(); _ = tx.Rollback(ctx) })
	return tx
}
func membershipDefault(t *testing.T, dsn, iso string) string {
	t.Helper()
	if iso != "repeatable_read_by_default" {
		return dsn
	}
	// Use the existing helper to verify the same database-URL default that the
	// actual source writer and migration processes receive, not only BEGIN's level.
	st, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal("open isolation fixture")
	}
	defer st.Close()
	pool := storetest.RepeatableReadByDefault(t, st)
	var level string
	if pool.QueryRow(t.Context(), `show default_transaction_isolation`).Scan(&level) != nil || level != "repeatable read" {
		t.Fatal("REPEATABLE READ default fixture is unavailable")
	}
	return membershipDSN(t, dsn, "default_transaction_isolation", "repeatable read")
}
func membershipRaceRecord(t *testing.T, db *pgx.Conn, kind string) (string, string) {
	t.Helper()
	id := strings.ReplaceAll(uuid.NewString(), "-", "") + strings.ReplaceAll(uuid.NewString(), "-", "")
	request := uuid.NewString()
	membershipSQL(t, db, `insert into credential_requests(id,kind,approver,body,expires_at)values($1,$2,'ada@example.com','{}',now()+interval '1 hour')`, id, kind)
	if kind == "agent_secret" {
		membershipSQL(t, db, `insert into requests(id,enrollment_id,record_id,reason,state,rules_version,pending_expires_at)select $1,id,$2,'synthetic race','pending','v1',now()-interval '1 hour'from enrollments limit 1`, request, id)
	}
	return id, request
}
func membershipBehind(t *testing.T, db *pgx.Conn, pid uint32, waiter uint32) bool {
	t.Helper()
	return testwait.Until(t, "the attributed writer to wait on the anchor", func() (bool, bool) {
		var blocked bool
		err := db.QueryRow(t.Context(), `select $1::int=any(pg_blocking_pids($2::int))`, int32(pid), int32(waiter)).Scan(&blocked)
		return blocked, err == nil && blocked
	})
}
func membershipAsyncSQL(ctx context.Context, tx pgx.Tx, sql string, args ...any) <-chan error {
	done := make(chan error, 1)
	go func() { _, err := tx.Exec(ctx, sql, args...); done <- err }()
	return done
}
func membershipRevision(t *testing.T, db *pgx.Conn, id string) int64 {
	t.Helper()
	var n int64
	if db.QueryRow(t.Context(), `select revision from pending_memberships where record_id=$1`, id).Scan(&n) != nil {
		t.Fatal("read committed anchor revision")
	}
	return n
}

func (s *membershipSuite) races(t *testing.T, iso string) {
	dsn := membershipDefault(t, s.clone(t, 1), iso)
	db := membershipConnect(t, dsn)
	a := membershipStartMigrate(t, s.headInputs(), dsn, "membership-race-initialize", nil).finish(t, db)
	if a.Exit != 0 || !a.Progress.complete() {
		t.Fatal("race fixture initialization failed")
	}
	prefix := "race/" + iso + "/"
	if s.e.label == "stale-backfill" || s.e.label == "waiting-backfill" {
		s.backfillRaces(t, dsn, db, iso, prefix)
		return
	}
	for _, first := range []bool{true, false} {
		name := "expiry-first"
		if first {
			name = "dismiss-first"
		}
		t.Run("dismiss_"+name, func(t *testing.T) {
			id, request := membershipRaceRecord(t, db, "agent_secret")
			one := membershipBegin(t, membershipConnect(t, dsn), iso)
			two := membershipBegin(t, membershipConnect(t, dsn), iso)
			// The second transaction fixes its own default-level snapshot before the
			// first writer commits, while both source tables remain independently writable.
			var level string
			if two.QueryRow(t.Context(), `show transaction_isolation`).Scan(&level) != nil {
				t.Fatal("read writer isolation")
			}
			if _, err := two.Exec(t.Context(), `select count(*)from pending_memberships where record_id=$1`, id); err != nil {
				t.Fatal("fix writer snapshot")
			}
			dismiss := `insert into credential_request_dismissals(record_id,dismissed_by)values($1,'ada@example.com')`
			expire := `update requests set state='expired',decided_at=now()where id=$1`
			firstSQL, firstArg, secondSQL, secondArg := expire, request, dismiss, id
			if first {
				firstSQL, firstArg, secondSQL, secondArg = dismiss, id, expire, request
			}
			if _, err := one.Exec(t.Context(), firstSQL, firstArg); err != nil {
				t.Fatal("first race writer failed")
			}
			done := membershipAsyncSQL(t.Context(), two, secondSQL, secondArg)
			waited := membershipBehind(t, db, one.Conn().PgConn().PID(), two.Conn().PgConn().PID())
			if one.Commit(t.Context()) != nil {
				t.Fatal("commit first race writer")
			}
			err := testwait.Receive(t, "second race writer", done)
			state := membershipSQLState(err)
			if err == nil {
				err = two.Commit(t.Context())
				state = membershipSQLState(err)
			} else {
				_ = two.Rollback(t.Context())
			}
			ok := waited && membershipLists(t, db)
			if iso == "repeatable_read_by_default" {
				ok = ok && state == "40001"
			} else {
				ok = ok && state == ""
			}
			s.e.judge(t, prefix+"dismiss-expiry/"+name, ok, map[string]any{"default_isolation": level, "second_sqlstate": state, "waited_on_anchor": waited, "record_id": id})
		})
	}
	for _, reverse := range []bool{false, true} {
		name := "first"
		if reverse {
			name = "reverse"
		}
		t.Run("rollback_"+name, func(t *testing.T) {
			id, request := membershipRaceRecord(t, db, "agent_secret")
			one := membershipBegin(t, membershipConnect(t, dsn), iso)
			two := membershipBegin(t, membershipConnect(t, dsn), iso)
			first, second := `update requests set state='expired'where id=$1`, `insert into credential_request_dismissals(record_id,dismissed_by)values($1,'broker')`
			oneArg, twoArg := request, id
			if reverse {
				first, second = second, first
				oneArg, twoArg = id, request
			}
			if _, err := one.Exec(t.Context(), first, oneArg); err != nil {
				t.Fatal("rollback holder failed")
			}
			done := membershipAsyncSQL(t.Context(), two, second, twoArg)
			waited := membershipBehind(t, db, one.Conn().PgConn().PID(), two.Conn().PgConn().PID())
			if one.Rollback(t.Context()) != nil {
				t.Fatal("rollback source writer")
			}
			err := testwait.Receive(t, "writer after holder rollback", done)
			if err == nil {
				err = two.Commit(t.Context())
			}
			s.e.judge(t, prefix+"rollback-waiter/"+name, waited && err == nil && membershipLists(t, db), map[string]any{"sqlstate": membershipSQLState(err), "record_id": id, "waited": waited})
		})
	}
	s.backfillRaces(t, dsn, db, iso, prefix)
	for _, table := range []string{"credential_requests", "requests", "credential_request_events", "credential_request_dismissals"} {
		t.Run("cutover_"+table, func(t *testing.T) { s.cutoverContention(t, iso, table, false) })
	}
	t.Run("seed_contention", func(t *testing.T) { s.cutoverContention(t, iso, "credential_requests", true) })
	t.Run("snapshot_before_cutover", func(t *testing.T) { s.snapshotBeforeCutover(t, iso) })
	t.Run("machine_clock", func(t *testing.T) {
		id, _ := membershipRaceRecord(t, db, "launcher_credential")
		exit, state := membershipNative(t, filepath.Join(s.inputs, "bin/driver"), dsn, "machine_expire_ahead", id, "", s.origin.URL)
		var unconditional bool
		err := db.QueryRow(t.Context(), `select lower_inf(expired)and expired @>now()and cr.expires_at>now()from pending_memberships a join credential_requests cr on cr.id=a.record_id where a.record_id=$1`, id).Scan(&unconditional)
		s.e.judge(t, prefix+"machine-go-clock-ahead", exit == 0 && err == nil && unconditional && membershipLists(t, db), map[string]any{"record_id": id, "expired_without_database_deadline": unconditional, "native_exit": exit, "sqlstate": state})
	})
	t.Run("event_conflict", func(t *testing.T) {
		id, _ := membershipRaceRecord(t, db, "launcher_credential")
		membershipSQL(t, db, `insert into credential_request_events(record_id,event,actor)values($1,'denied','broker')`, id)
		before := membershipRevision(t, db, id)
		exit, state := membershipNative(t, filepath.Join(s.inputs, "bin/driver"), dsn, "machine_expire_ahead", id, "", s.origin.URL)
		after := membershipRevision(t, db, id)
		s.e.judge(t, prefix+"expire-on-conflict-loser", exit == 0 && before == after && membershipLists(t, db), map[string]any{"record_id": id, "revision_before": before, "revision_after": after, "native_exit": exit, "sqlstate": state})
	})
	for _, kind := range []string{"corrupt-intervals", "multiple-source-requests"} {
		t.Run(kind, func(t *testing.T) { s.reconciliationRace(t, iso, kind) })
	}
}
func membershipNewGeneration(t *testing.T, db *pgx.Conn, ids ...string) {
	t.Helper()
	membershipSQL(t, db, `update pending_membership_generations set ready=false,reconciled=false,backfilled_rows=0`)
	if len(ids) == 0 {
		t.Fatal("a race must name its bounded uncomputed anchors")
	}
	membershipSQL(t, db, `update pending_memberships set computed=false where record_id=any($1::text[])`, ids)
}
func (s *membershipSuite) backfillRaces(t *testing.T, dsn string, db *pgx.Conn, iso, prefix string) {
	if s.e.label == "head" || s.e.label == "stale-backfill" {
		t.Run("backfill_then_writer", func(t *testing.T) {
			id, request := membershipRaceRecord(t, db, "agent_secret")
			membershipNewGeneration(t, db, id)
			proxy := membershipDatabaseProxy(t, dsn)
			gate := proxy.arm("backfill_update", 1)
			defer gate.open()
			r := membershipStartMigrate(t, s.inputs, dsn, "membership-backfill-holder", proxy)
			held := membershipAwaitGate(t, gate, r)
			writer := membershipBegin(t, membershipConnect(t, dsn), iso)
			done := membershipAsyncSQL(t.Context(), writer, `update requests set state='expired',decided_at=now()where id=$1`, request)
			waited := false
			writerCommittedBeforeReplay := false
			if s.e.label == "stale-backfill" {
				// The control derives before taking the anchor lock. Commit the
				// newer source version before releasing its stale update.
				err := testwait.Receive(t, "unlocked stale-backfill writer", done)
				if err != nil || writer.Commit(t.Context()) != nil {
					t.Fatal("stale replay's newer source writer failed")
				}
				writerCommittedBeforeReplay = true
			} else {
				waited = membershipBehind(t, db, held.PID, writer.Conn().PgConn().PID())
			}
			gate.open()
			var err error
			if s.e.label != "stale-backfill" {
				err = testwait.Receive(t, "writer behind committed backfill", done)
				if err == nil {
					err = writer.Commit(t.Context())
				} else {
					_ = writer.Rollback(t.Context())
				}
			}
			a := r.finish(t, db)
			state := membershipSQLState(err)
			queries := &membershipHistoryQueries{Querier: db}
			equal := membershipLists(t, queries)
			target, targetErr := membershipReadTarget(t.Context(), db, id)
			ok := waited && a.Exit == 0 && equal
			if iso == "repeatable_read_by_default" {
				ok = ok && state == "40001"
			} else {
				ok = ok && state == ""
			}
			cause := writerCommittedBeforeReplay && state == "" && held.Class == "backfill_update" &&
				target.stale() && target.SourceState == "expired" && !target.SourceStored && target.Active &&
				membershipPhaseFailure(a, "reconciliation") && !a.Progress.Ready && a.Progress.Uncomputed == 0
			s.e.judgeLegacy(t, prefix+"backfill-then-writer", ok, cause, append(membershipQueryErrors(targetErr), queries.errors...),
				map[string]any{"attempt": a, "writer_sqlstate": state, "record_id": id, "waited": waited, "writer_committed_before_replay": writerCommittedBeforeReplay, "held_statement": held, "target": target, "lists_equal": equal})
		})
	}
	if s.e.label == "head" {
		t.Run("writer_held", func(t *testing.T) {
			id, request := membershipRaceRecord(t, db, "agent_secret")
			membershipNewGeneration(t, db, id)
			writer := membershipBegin(t, membershipConnect(t, dsn), iso)
			if _, err := writer.Exec(t.Context(), `update requests set reason=reason where id=$1`, request); err != nil {
				t.Fatal("hold source writer anchor")
			}
			r := membershipStartMigrate(t, s.inputs, dsn, "membership-skip-locked", nil)
			a := r.finish(t, db)
			_ = writer.Rollback(t.Context())
			ok := a.Exit != 0 && !a.Progress.Ready && a.Progress.Uncomputed == 1
			s.e.judge(t, prefix+"writer-held-skip-locked", ok, map[string]any{"attempt": a, "locked_record": id})
			resume := membershipStartMigrate(t, s.inputs, dsn, "membership-skip-resume", nil).finish(t, db)
			if resume.Exit != 0 {
				t.Fatal("resume after skipped writer failed")
			}
		})
	}
	if s.e.label == "head" || s.e.label == "waiting-backfill" {
		t.Run("opposite_order", func(t *testing.T) {
			id1, req1 := membershipRaceRecord(t, db, "agent_secret")
			id2, req2 := membershipRaceRecord(t, db, "agent_secret")
			ids := []string{id1, id2}
			membershipNewGeneration(t, db, ids...)
			holder := membershipBegin(t, membershipConnect(t, dsn), iso)
			// A real source sweep owns both source rows and their anchors. The
			// backfill's opposite record-id ordering must skip, never wait.
			for _, request := range []string{req2, req1} {
				if _, err := holder.Exec(t.Context(), `update requests set reason='opposite-order source sweep'where id=$1`, request); err != nil {
					t.Fatal("hold opposite-order source writer")
				}
			}
			proxy := membershipDatabaseProxy(t, dsn)
			r := membershipStartMigrate(t, s.inputs, dsn, "membership-opposite-order", proxy)
			waiting, samples := false, 0
			var runnerPID int32
			holderPID := holder.Conn().PgConn().PID()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
		observe:
			for {
				var blockers int
				err := db.QueryRow(t.Context(), `select count(*),coalesce(min(pid),0) from pg_stat_activity where datname=current_database() and application_name=$1 and $2::int=any(pg_blocking_pids(pid))`, r.app, int32(holderPID)).Scan(&blockers, &runnerPID)
				if err != nil {
					t.Fatal("observe attributed backfill blocker")
				}
				samples++
				if blockers > 0 && runnerPID > 0 {
					waiting = true
					r.p.Terminate(t)
					break
				}
				select {
				case <-r.p.Exited:
					break observe
				case <-ticker.C:
				case <-t.Context().Done():
					t.Fatal("UNKNOWN: opposite-order observation cancelled")
				}
			}
			a := r.finish(t, db)
			_ = holder.Rollback(t.Context())
			deadlock := false
			unrelatedError := false
			for _, stmt := range proxy.snapshot() {
				deadlock = deadlock || stmt.SQLState == "40P01"
				unrelatedError = unrelatedError || stmt.SQLState != "" && stmt.SQLState != "57014"
			}
			ok := !waiting && !deadlock && samples > 0 && a.Exit != 0 && !a.Progress.Ready && a.Progress.Uncomputed == 2
			attributed := slices.ContainsFunc(proxy.snapshot(), func(stmt membershipStatement) bool {
				return stmt.PID == uint32(runnerPID) && stmt.Class == "backfill_select"
			})
			cause := waiting && attributed && holderPID != 0 && runnerPID != 0 && samples > 0 && !deadlock && !unrelatedError &&
				membershipPhaseFailure(a, "backfill") && !a.Progress.Ready && a.Progress.Uncomputed == 2
			s.e.judgeLegacy(t, prefix+"opposite-order-sweep-backfill", ok, cause, nil, map[string]any{"attempt": a, "backfill_waited_on_writer": waiting, "runner_pid": runnerPID, "holder_pid": holderPID, "deadlock": deadlock, "unrelated_error": unrelatedError, "blocking_samples": samples, "opposite_ids": ids})
			if s.e.label == "head" {
				resume := membershipStartMigrate(t, s.inputs, dsn, "membership-opposite-order-resume", nil).finish(t, db)
				if resume.Exit != 0 || !resume.Progress.complete() {
					t.Fatal("resume after opposite-order source writer failed")
				}
			}
		})
	}
}
func (s *membershipSuite) cutoverContention(t *testing.T, iso, table string, seed bool) {
	dsn := membershipDefault(t, s.clone(t, 1), iso)
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	class := "cutover_lock"
	if seed {
		class = "seed_lock"
	}
	gate := proxy.arm(class, 1)
	defer gate.open()
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-contention", proxy)
	stmt := membershipAwaitGate(t, gate, r)
	holder := membershipBegin(t, membershipConnect(t, dsn), iso)
	if _, err := holder.Exec(t.Context(), "lock table "+table+" in row exclusive mode"); err != nil {
		t.Fatal("hold source writer")
	}
	gate.open()
	testwait.Until(t, "NOWAIT's attributed 55P03", func() (bool, bool) {
		for _, s := range proxy.snapshot() {
			if s.PID == stmt.PID && s.SQLState == "55P03" {
				return true, true
			}
		}
		return false, false
	})
	var locks int
	if db.QueryRow(t.Context(), `select count(*)from pg_locks where pid=$1 and granted and mode='ShareRowExclusiveLock'and relation=any(array['credential_requests'::regclass,'requests'::regclass,'credential_request_events'::regclass,'credential_request_dismissals'::regclass])`, int32(stmt.PID)).Scan(&locks) != nil {
		t.Fatal("observe partial cutover lock set")
	}
	p := membershipRead(t, db)
	_, writerErr := holder.Exec(t.Context(), `insert into credential_requests(id,kind,approver,body,expires_at)values($1,'launcher_credential','ada@example.com','{}',now()+interval '1 hour')`, uuid.NewString())
	commitErr := holder.Commit(t.Context())
	a := r.finish(t, db)
	row := "cutover/" + iso + "/" + table
	if seed {
		row = "seed-trigger-contention/" + iso
	}
	s.e.judge(t, row, locks == 0 && writerErr == nil && commitErr == nil && !p.Tracking && (!seed || p.Seeded == 0) && a.Exit == 0, map[string]any{"attempt": a, "refused_progress": p, "remaining_source_locks": locks, "writer_sqlstate": membershipSQLState(writerErr)})
}
func (s *membershipSuite) snapshotBeforeCutover(t *testing.T, iso string) {
	dsn := membershipDefault(t, s.clone(t, 1), iso)
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	gate := proxy.arm("cutover_lock", 1)
	defer gate.open()
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-old-snapshot", proxy)
	membershipAwaitGate(t, gate, r)
	old := membershipBegin(t, membershipConnect(t, dsn), "repeatable_read_by_default")
	var id string
	if old.QueryRow(t.Context(), `select record_id from pending_memberships order by record_id limit 1`).Scan(&id) != nil {
		t.Fatal("old snapshot cannot see seed anchor")
	}
	gate.open()
	a := r.finish(t, db)
	_, err := old.Exec(t.Context(), `insert into credential_request_dismissals(record_id,dismissed_by)values($1,'broker')`, id)
	state := membershipSQLState(err)
	_ = old.Rollback(t.Context())
	s.e.judge(t, "race/"+iso+"/snapshot-before-cutover", a.Exit == 0 && state == "40001" && membershipLists(t, db), map[string]any{"record_id": id, "sqlstate": state, "attempt": a})
}
func (s *membershipSuite) reconciliationRace(t *testing.T, iso, kind string) {
	dsn := membershipDefault(t, s.clone(t, 1), iso)
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	// beginStage writes this marker before reconciliation's RR BEGIN and Pin.
	// Gating reconcile_anchors would already be too late to change its snapshot.
	gate := proxy.arm("reconcile_stage", 1)
	defer gate.open()
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-reconcile-race", proxy)
	membershipAwaitGate(t, gate, r)
	if kind == "corrupt-intervals" {
		membershipSQL(t, db, `update pending_memberships set expired=tstzrange(null,null,'[)')where record_id=(select min(record_id)from pending_memberships)`)
	} else {
		membershipSQL(t, db, `insert into requests(id,enrollment_id,record_id,reason,state,rules_version)select gen_random_uuid(),enrollment_id,record_id,'duplicate','pending',rules_version from requests where state='pending'limit 1`)
	}
	gate.open()
	a := r.finish(t, db)
	s.e.judge(t, "race/"+iso+"/"+kind, a.Exit != 0 && !a.Progress.Ready, map[string]any{"attempt": a})
}
