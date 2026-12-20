//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// startSecondHistoryServer is the second PostgreSQL 18 history: the server AUDIT_SECOND_PG_DSN
// names, or one testpg.Server starts for this test alone. A second database on the source server
// cannot prove a lower transaction history, and pg_resetwal is never used. Each history's database
// is taken on that server with testdb.DatabaseOn. When the first answer is empty, the second says
// why there is no server.
func startSecondHistoryServer(t *testing.T) (string, string) {
	t.Helper()
	if raw := os.Getenv("AUDIT_SECOND_PG_DSN"); raw != "" {
		return raw, "supplied"
	}
	if ok, why := containerAvailable(); !ok {
		return "", why
	}
	server, err := testpg.ServerURL(t)
	if err != nil {
		return "", "could not start the owned second PostgreSQL server"
	}
	return server, "testpg"
}

// prepareExportHistoryDatabase prepares an empty database on the second cluster.
// It keeps administrator ownership and returns separate migration and serving LOGINs.
// The real migrate command validates existing fixed roles; this helper never repairs them.
func prepareExportHistoryDatabase(t *testing.T, adminDSN string) storetest.Fixture {
	t.Helper()
	ctx := testwait.Context(t)
	server, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatal("parse the second history's administrator URL")
	}
	f := storetest.Fixture{AdminURL: testdb.DatabaseURL(*server, strings.TrimPrefix(server.Path, "/"), "search_path=broker_test")}
	admin, err := pgx.Connect(ctx, f.AdminURL)
	if err != nil {
		t.Fatal("connect to prepare the second history's database")
	}
	defer admin.Close(context.Background())
	policy, err := store.DatabaseRightsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	control, err := pgx.Connect(ctx, testdb.DatabaseURL(*server, "postgres"))
	if err != nil {
		t.Fatal("connect to serialize second-history fixed-role preparation")
	}
	defer control.Close(context.Background())
	release, err := advisory.Hold(ctx, control, advisory.StoretestTemplate())
	if err != nil {
		t.Fatal("take the fixed-role preparation lock")
	}
	defer func() {
		if err := release(context.Background()); err != nil {
			t.Error("release the fixed-role preparation lock")
		}
	}()
	for _, role := range []string{policy.MigrationRole, policy.ServingRole} {
		var exists bool
		if err := control.QueryRow(ctx, `select exists(select from pg_catalog.pg_roles where rolname=$1)`, role).Scan(&exists); err != nil {
			t.Fatal("inspect second-history fixed roles")
		}
		if !exists {
			if _, err := control.Exec(ctx, "create role "+pgx.Identifier{role}.Sanitize()+" nologin"); err != nil {
				t.Fatal("create second-history fixed role")
			}
		}
	}
	database := admin.Config().Database
	db := pgx.Identifier{database}.Sanitize()
	for _, statement := range []string{
		"create schema broker_test",
		"revoke all on schema public from public",
		"revoke all on schema broker_test from public",
		"revoke all on database " + db + " from public",
		"grant " + strings.Join(policy.Schema.Migration, ",") + " on schema broker_test to " + pgx.Identifier{policy.MigrationRole}.Sanitize(),
		"grant " + strings.Join(policy.Schema.Serving, ",") + " on schema broker_test to " + pgx.Identifier{policy.ServingRole}.Sanitize(),
		"grant " + strings.Join(policy.Database.Migration, ",") + " on database " + db + " to " + pgx.Identifier{policy.MigrationRole}.Sanitize(),
		"grant " + strings.Join(policy.Database.Serving, ",") + " on database " + db + " to " + pgx.Identifier{policy.ServingRole}.Sanitize(),
	} {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatal("prepare the second history's administrator boundary")
		}
	}
	for _, migration := range []bool{true, false} {
		role, prefix, inherit := policy.ServingRole, "audit_export_serving", "true"
		if migration {
			role, prefix, inherit = policy.MigrationRole, "audit_export_migrate", "false"
		}
		login, err := testdb.NewDatabaseName(prefix)
		if err != nil {
			t.Fatal(err)
		}
		password := uuid.NewString()
		ident := pgx.Identifier{login}.Sanitize()
		if _, err := admin.Exec(ctx, "create role "+ident+" login password '"+password+"'"); err != nil {
			t.Fatal("create the second history's dedicated LOGIN")
		}
		t.Cleanup(func() {
			conn, err := pgx.Connect(context.Background(), f.AdminURL)
			if err != nil {
				t.Error("connect to remove the second history's dedicated LOGIN")
				return
			}
			defer conn.Close(context.Background())
			for _, statement := range []string{"revoke all on database " + db + " from " + ident, "drop role " + ident} {
				if _, err := conn.Exec(context.Background(), statement); err != nil {
					t.Error("remove the second history's dedicated LOGIN")
				}
			}
		})
		if _, err := admin.Exec(ctx, "grant "+pgx.Identifier{role}.Sanitize()+" to "+ident+" with inherit "+inherit+", set true, admin false"); err != nil {
			t.Fatal("grant the second history's LOGIN its fixed role")
		}
		loginURL, _ := url.Parse(f.AdminURL)
		loginURL.User = url.UserPassword(login, password)
		dsn := testdb.DatabaseURL(*loginURL, database, "user="+url.QueryEscape(login), "password="+url.QueryEscape(password))
		if migration {
			if _, err := admin.Exec(ctx, "grant "+strings.Join(policy.Database.Migration, ",")+" on database "+db+" to "+ident); err != nil {
				t.Fatal("grant the migration LOGIN its database connection")
			}
			f.MigrationURL = dsn
		} else {
			f.ServingURL = dsn
		}
	}
	return f
}

type exportHistorySnapshot struct {
	tables   map[string][]byte
	sequence int64
}

var exportHistoryTables = []struct{ name, columns string }{
	{"audit_generations", "id,predecessor,state,created_at,sealed_at"},
	{"audit_generation_registry", "singleton,active,rotation,rotated_at"},
	{"audit_export_cursor", "source_generation,phase,xact_id,last_id,confirmed_object,confirmed_object_generation"},
	{"audit", "id,at,kind,enrollment_id,request_id,grant_id,actor,detail,facts,xact_id,source_generation"},
}

func exportTakeHistory(t *testing.T, r *exportRig) exportHistorySnapshot {
	t.Helper()
	snapshot := exportHistorySnapshot{tables: map[string][]byte{}}
	// One snapshot makes the logical copy application-consistent. No serving
	// process runs while this fixture snapshot is captured.
	tx, err := r.db.BeginTx(r.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, table := range exportHistoryTables {
		var b bytes.Buffer
		sql := fmt.Sprintf("copy (select %s from %s) to stdout (format csv)", table.columns, table.name)
		if _, err := tx.Conn().PgConn().CopyTo(r.ctx, &b, sql); err != nil {
			t.Fatal("capture scenario-owned logical table: ", err)
		}
		snapshot.tables[table.name] = b.Bytes()
	}
	if err := tx.QueryRow(r.ctx, "select last_value from audit_id_seq").Scan(&snapshot.sequence); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(r.ctx); err != nil {
		t.Fatal(err)
	}
	return snapshot
}
func exportRestoreHistory(t *testing.T, r *exportRig, snapshot exportHistorySnapshot) {
	t.Helper()
	tx, err := r.db.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	// Destination is fresh and owns no audit rows. Registry/progress are mutable
	// state; immutable audit rows are copied, never deleted or trigger-disabled.
	var rows int
	if err := tx.QueryRow(r.ctx, "select count(*) from audit").Scan(&rows); err != nil || rows != 0 {
		t.Fatal("logical restore requires an empty owned destination audit table")
	}
	if _, err := tx.Exec(r.ctx, "delete from audit_generation_registry; delete from audit_export_cursor; delete from audit_generations"); err != nil {
		t.Fatal(err)
	}
	for _, table := range exportHistoryTables {
		sql := fmt.Sprintf("copy %s(%s) from stdin (format csv)", table.name, table.columns)
		if _, err := tx.Conn().PgConn().CopyFrom(r.ctx, bytes.NewReader(snapshot.tables[table.name]), sql); err != nil {
			t.Fatal("restore scenario logical table: ", err)
		}
	}
	if _, err := tx.Exec(r.ctx, "select setval('audit_id_seq',$1,true)", snapshot.sequence); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(r.ctx); err != nil {
		t.Fatal(err)
	}
}
func exportHorizon(t *testing.T, c *pgx.Conn) uint64 {
	t.Helper()
	var s string
	if err := c.QueryRow(context.Background(), "select pg_snapshot_xmax(pg_current_snapshot())::text").Scan(&s); err != nil {
		t.Fatal(err)
	}
	v, _ := strconv.ParseUint(s, 10, 64)
	return v
}
func exportBurnThrough(t *testing.T, c *pgx.Conn, target uint64) {
	t.Helper()
	for exportHorizon(t, c) <= target {
		if _, err := c.Exec(context.Background(), "select pg_current_xact_id()"); err != nil {
			t.Fatal("allocate a separately committed scenario transaction")
		}
	}
}
func exportXmin(t *testing.T, c *pgx.Conn) uint64 {
	t.Helper()
	var s string
	if err := c.QueryRow(context.Background(), "select pg_snapshot_xmin(pg_current_snapshot())::text").Scan(&s); err != nil {
		t.Fatal(err)
	}
	v, _ := strconv.ParseUint(s, 10, 64)
	return v
}

// exportStartRange is the row count of g's stored index that starts at g's start, or 0.
func exportStartRange(s *exportStorage, g audit.SourceGeneration) int {
	for _, object := range s.inventory() {
		if object.ContentType != "application/x-ndjson" || object.Metadata["source_generation"] != g.String() || object.Metadata["start_cursor"] != audit.GenerationStart(g).Position() {
			continue
		}
		rows, _ := strconv.Atoi(object.Metadata["rows"])
		return rows
	}
	return 0
}

// exportArchiveOnlyReported reports whether r's running broker logged a sealed generation's
// adopted index holding at least want rows the database does not.
func exportArchiveOnlyReported(r *exportRig, want int) bool {
	for _, line := range recordsWith(r.brokers[0].p.Log(), "audit export: a sealed generation's archive holds rows this database does not; they are kept in the archive and not claimed as local", nil) {
		if n, ok := line["archive_only_rows"].(float64); ok && n >= float64(want) {
			return true
		}
	}
	return false
}

func exportHistories(t *testing.T, x *exportRun) {
	server, why := startSecondHistoryServer(t)
	if server == "" {
		for _, p := range []string{"once-across-histories", "sealed-drain", "archive-only-rows", "skipped-rotation-diagnostic"} {
			x.unknown(p, "second-real-pg18-history", why)
		}
		return
	}
	// Migrate the destination before raising the source's counter. The two
	// postmaster identities and their horizons are both observed, never assumed.
	destinationDSN := testdb.DatabaseOn(t, server, "", "audit_export_move")
	dst := newExportRig(t, x, destinationDSN)
	src := newExportRig(t, x, "")
	var sourceSystem, destinationSystem string
	for _, item := range []struct {
		r   *exportRig
		out *string
	}{{src, &sourceSystem}, {dst, &destinationSystem}} {
		if err := item.r.db.QueryRow(item.r.ctx, "select system_identifier::text from pg_control_system()").Scan(item.out); err != nil {
			t.Fatal("read actual PostgreSQL history identity: ", err)
		}
	}
	if sourceSystem == destinationSystem {
		t.Fatal("AUDIT_SECOND_PG_DSN names the source history; a second database is not a second cluster")
	}
	exportBurnThrough(t, src.db, exportHorizon(t, dst.db)+128)
	old := src.append(4, 0, "copied-high-xid-")
	snapshot := exportTakeHistory(t, src)
	copiedGeneration := old[0].Generation
	// The logical move feeds sealed-drain and once-across-histories, and the rewind's
	// reconciliation archive-only-rows and once-across-histories. The skipped-rotation restores
	// also need the rewind's preparation: the second history burned through the source's later
	// rows, which puts the copied ids below its xmax, and those rows' archive.
	if x.wants("sealed-drain", "once-across-histories") {
		exportRestoreHistory(t, dst, snapshot)
		horizon := exportHorizon(t, dst.db)
		lower := horizon < old[0].XactID
		fresh := exportFresh()
		code, _ := dst.rotate(fresh)
		active := dst.append(2, 0, "new-low-xid-")
		lowIDs := active[0].XactID < old[0].XactID
		dst.storage = src.storage
		dst.start(0, true, false)
		drainedOld := dst.await(old[len(old)-1])
		drainedNew := dst.await(active[len(active)-1])
		rows := exportRecords(t, dst.storage)
		x.judge("sealed-drain", "copied-high-ids-lower-destination-horizon", lower && code == 0 && lowIDs && drainedOld && exportAllOnce(rows, old), "sealed predecessor rows drain without comparison to the destination's lower transaction horizon", map[string]any{"different_system_identifiers": sourceSystem != destinationSystem, "destination_xmax": horizon, "copied_min_xid": old[0].XactID, "destination_below_copied": lower, "rotation_exit": code, "new_xid_below_copied": lowIDs, "old_drained": drainedOld, "failed_round_classes": dst.failedRoundClasses()})
		allOnce := exportAllOnce(rows, append(old, active...))
		x.judge("once-across-histories", "logical-move-fresh-generation", drainedOld && drainedNew && allOnce && active[0].Generation != copiedGeneration, "old high-counter and new low-counter identities each appear once under their own UUID", map[string]any{"old_rows": len(old), "new_rows": len(active), "all_once": allOnce, "failed_round_classes": dst.failedRoundClasses(), "fresh_generation": active[0].Generation != copiedGeneration})
		dst.stop(0, false)
	}
	rewound := x.wants("archive-only-rows", "once-across-histories")
	if !rewound && !x.wants("skipped-rotation-diagnostic") {
		return
	}
	// Prepare the rewind destination on the second history before the longer source
	// history exists: restore the earlier snapshot, rotate, and restore row-sequence
	// progress. The second history then stays idle, so its next transaction id is the
	// horizon observed here, not an estimate.
	rewindDSN := testdb.DatabaseOn(t, server, "", "audit_export_rewind")
	rewind := newExportRig(t, x, rewindDSN)
	exportRestoreHistory(t, rewind, snapshot)
	fresh2 := exportFresh()
	rotated, _ := rewind.rotate(fresh2)
	if _, err := rewind.db.Exec(rewind.ctx, "select setval('audit_id_seq',$1,true)", snapshot.sequence); err != nil {
		t.Fatal(err)
	}
	prepared := exportHorizon(t, rewind.db)
	// The longer source history's counter is above every prepared second-history id.
	exportBurnThrough(t, src.db, prepared)
	more := src.append(2, 0, "archive-only-after-rewind-")
	// Separately committed second-history transactions reach exactly more's counter, and
	// the restored row sequence names more's first id: both counters repeat under fresh2.
	exportBurnThrough(t, rewind.db, more[0].XactID-1)
	repeated := rewind.append(1, 0, "fresh-uuid-repeated-counters-")[0]
	// The source archives old and more in its own bucket as one range from the copied
	// generation's start. dst's bucket already holds an index at that start, so sharing it
	// would split the range and leave the rewind's identical start batch unadopted.
	src.storage = newExportStorage(t)
	visible := auditWait(120*time.Second, func() bool { return exportXmin(t, src.db) > more[0].XactID })
	src.start(0, true, false)
	archived := src.await(more[len(more)-1])
	sourceFailed := src.failedRoundClasses()
	src.stop(0, false)
	if rewound {
		sourceRange := exportStartRange(src.storage, copiedGeneration)
		singleRange := sourceRange == len(old)+len(more)
		rewind.storage = src.storage
		rewind.start(0, true, false)
		reconciled := rewind.await(more[len(more)-1])
		reported := exportArchiveOnlyReported(rewind, len(more))
		var local int
		if err := rewind.db.QueryRow(rewind.ctx, "select count(*) from audit where source_generation=$1 and id=any($2::bigint[])", copiedGeneration.String(), []int64{more[0].AuditID, more[1].AuditID}).Scan(&local); err != nil {
			t.Fatal(err)
		}
		x.judge("archive-only-rows", "rewind-sealed-range", rotated == 0 && visible && archived && singleRange && reconciled && reported && local == 0, "the sealed chain covers all local rows and reports preserved archive-only rows without claiming them local", map[string]any{"source_visible": visible, "source_archived": archived, "source_failed_round_classes": sourceFailed, "source_start_range_rows": sourceRange, "reconciled": reconciled, "failed_round_classes": rewind.failedRoundClasses(), "reported_archive_only": reported, "archive_only_local_count": local})
		repeatedDone := rewind.await(repeated)
		rewindRows := exportRecords(t, rewind.storage)
		repeatedOnce, moreOnce := exportOccurrences(rewindRows, repeated) == 1, exportOccurrences(rewindRows, more[0]) == 1
		x.judge("once-across-histories", "restored-row-counter-fresh-uuid", repeatedDone && repeated.AuditID == more[0].AuditID && repeated.XactID == more[0].XactID && repeated.Generation.String() == fresh2 && repeatedOnce && moreOnce, "rewound row and actual transaction counters are distinct under a fresh UUID and export once", map[string]any{"prepared_second_history_xmax": prepared, "row_counter_repeated": repeated.AuditID == more[0].AuditID, "transaction_counter_repeated": repeated.XactID == more[0].XactID, "xid": repeated.XactID, "fresh_uuid": repeated.Generation.String() == fresh2, "exported": repeatedDone, "failed_round_classes": rewind.failedRoundClasses()})
		rewind.stop(0, false)
	}
	if !x.wants("skipped-rotation-diagnostic") {
		return
	}
	// Omitting rotation is deliberately a different, invalid restore. An active
	// cursor at/above xmax must stop while its unresolved backlog remains visible.
	skippedDSN := testdb.DatabaseOn(t, server, "", "audit_export_skipped")
	skipped := newExportRig(t, x, skippedDSN)
	exportRestoreHistory(t, skipped, snapshot)
	skipped.storage = src.storage
	currentHorizon := exportHorizon(t, skipped.db)
	ahead := audit.Cursor{Generation: copiedGeneration, Phase: audit.CursorXact, XactID: currentHorizon + 1_000_000, AuditID: old[len(old)-1].AuditID}
	skipped.restoreCursor(ahead)
	skippedBegan := time.Now()
	skipped.start(0, true, false)
	// Each wait below is a bound, not a verdict: the round and the refusal it logs are kept as
	// evidence, and what the log says is judged.
	round := skipped.awaitRound(0, skippedBegan)
	refused := auditWait(5*time.Second, func() bool {
		return len(recordsWith(skipped.brokers[0].p.Log(), "audit export: a round left work unexported", nil)) > 0
	})
	stopped := strings.Contains(skipped.brokers[0].p.Log(), "ahead of the database's transactions")
	lagKnown := auditWait(40*time.Second, func() bool {
		value, present := scrapeMetric(t, skipped.brokers[0].p.MetricsAddr(t), "cipher_audit_export_lag_seconds")[""]
		return present && value > 0
	})
	lag := scrapeMetric(t, skipped.brokers[0].p.MetricsAddr(t), "cipher_audit_export_lag_seconds")[""]
	unchanged := skipped.cursor(copiedGeneration) == ahead
	x.judge("skipped-rotation-diagnostic", "active-cursor-at-or-above-xmax", stopped && unchanged && lagKnown && lag > 0, "detectable missed rotation stops only that generation and preserves unresolved lag", map[string]any{"round_finished": round, "round_refused": refused, "failed_round_classes": skipped.failedRoundClasses(), "diagnostic": stopped, "cursor_unchanged": unchanged, "lag_present": lagKnown, "lag_seconds": lag})
	skipped.stop(0, false)
	// An active archive/source mismatch is not the sealed archive-only case.
	skipped.restoreCursor(audit.GenerationStart(copiedGeneration))
	skippedBegan = time.Now()
	skipped.start(0, true, false)
	round = skipped.awaitRound(0, skippedBegan)
	refused = auditWait(5*time.Second, func() bool {
		return len(recordsWith(skipped.brokers[0].p.Log(), "audit export: a round left work unexported", nil)) > 0
	})
	mismatch := strings.Contains(skipped.brokers[0].p.Log(), "coverage absent")
	unchanged = skipped.cursor(copiedGeneration) == audit.GenerationStart(copiedGeneration)
	x.judge("skipped-rotation-diagnostic", "active-archive-source-mismatch", mismatch && unchanged, "archive-only identities in an active generation stop progress instead of adopting a rewind as local truth", map[string]any{"round_finished": round, "round_refused": refused, "failed_round_classes": skipped.failedRoundClasses(), "active_mismatch": mismatch, "cursor_unchanged": unchanged})
	skipped.stop(0, false)
	missing := audit.Cursor{Generation: copiedGeneration, Phase: audit.CursorXact, XactID: old[0].XactID, AuditID: snapshot.sequence + 1}
	skipped.restoreCursor(missing)
	skippedBegan = time.Now()
	skipped.start(0, true, false)
	round = skipped.awaitRound(0, skippedBegan)
	anchorDiagnostic := auditWait(5*time.Second, func() bool {
		return len(recordsWith(skipped.brokers[0].p.Log(), "audit export: a generation's progress stopped", nil)) > 0
	})
	unchanged = skipped.cursor(copiedGeneration) == missing
	x.judge("skipped-rotation-diagnostic", "missing-active-cursor-anchor", anchorDiagnostic && unchanged, "a non-start active cursor with no local anchor stops even when it is below xmax and has no later local candidates", map[string]any{"round_finished": round, "missing_anchor_stopped": anchorDiagnostic, "cursor_unchanged": unchanged})
	skipped.stop(0, false)
	// A stopped active history must not prevent an independently valid sealed
	// generation from reconciling or a real request from releasing its value.
	nextGeneration := exportFresh()
	rotationExit, _ := skipped.rotate(nextGeneration)
	skipped.restoreCursor(audit.GenerationStart(copiedGeneration))
	validNew := skipped.append(1, 0, "other-valid-generation-")[0]
	badActive := audit.Cursor{Generation: validNew.Generation, Phase: audit.CursorXact, XactID: exportHorizon(t, skipped.db) + 1_000_000, AuditID: validNew.AuditID}
	skipped.restoreCursor(badActive)
	skipped.start(0, true, false)
	otherDrained := skipped.await(more[len(more)-1])
	sealedReported := exportArchiveOnlyReported(skipped, len(more))
	releaseContinues := skipped.release()
	activeUnchanged := skipped.cursor(validNew.Generation) == badActive
	x.judge("skipped-rotation-diagnostic", "other-valid-generation-and-release-continue", rotationExit == 0 && otherDrained && sealedReported && releaseContinues && activeUnchanged, "one stopped active generation stops neither a valid sealed archive chain nor actual CLI releases", map[string]any{"sealed_drained": otherDrained, "failed_round_classes": skipped.failedRoundClasses(), "sealed_archive_only_reported": sealedReported, "release": releaseContinues, "active_cursor_unchanged": activeUnchanged})
}
