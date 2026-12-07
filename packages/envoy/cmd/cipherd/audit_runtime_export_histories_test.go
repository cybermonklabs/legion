//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testport"
)

// A second database on the source server cannot prove a lower transaction
// history. This helper starts an independent PG18 server, never pg_resetwal.
func startSecondHistoryServer(t *testing.T) (string, string) {
	t.Helper()
	if raw := os.Getenv("AUDIT_SECOND_PG_DSN"); raw != "" {
		return raw, "supplied"
	}
	if ok, why := containerAvailable(); !ok {
		return "", why
	}
	address := testport.LoopbackIP().String()
	// The server is the test's own, published on a loopback address alone, so it trusts each
	// connection: no password is made, passed or held.
	cmd := exec.Command("docker", "run", "--detach", "--cpus=2", "--memory=2g", "--memory-swap=2g", "--tmpfs", "/var/lib/postgresql:rw", "--publish", address+"::5432", "--env", "POSTGRES_HOST_AUTH_METHOD=trust", pinnedTestpgImage(t))
	out, err := cmd.Output()
	if err != nil {
		return "", "could not start the owned second PostgreSQL container"
	}
	id := strings.TrimSpace(string(out))
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", id).Run() })
	out, err = exec.Command("docker", "port", id, "5432/tcp").Output()
	if err != nil {
		t.Fatal("read the second history's published port")
	}
	hostPort := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	if _, _, err := net.SplitHostPort(hostPort); err != nil {
		t.Fatal("second history port is not host:port")
	}
	dsn := "postgres://postgres@" + hostPort + "/postgres?sslmode=disable"
	ready := auditWait(60*time.Second, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		c, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return false
		}
		defer c.Close(ctx)
		return c.Ping(ctx) == nil
	})
	if !ready {
		return "", "second PostgreSQL did not become ready"
	}
	return dsn, id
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
	x.judge("sealed-drain", "copied-high-ids-lower-destination-horizon", lower && code == 0 && lowIDs && drainedOld && exportAllOnce(rows, old), "sealed predecessor rows drain without comparison to the destination's lower transaction horizon", map[string]any{"different_system_identifiers": sourceSystem != destinationSystem, "destination_xmax": horizon, "copied_min_xid": old[0].XactID, "destination_below_copied": lower, "rotation_exit": code, "new_xid_below_copied": lowIDs, "old_drained": drainedOld})
	x.judge("once-across-histories", "logical-move-fresh-generation", drainedOld && drainedNew && exportAllOnce(rows, append(old, active...)) && active[0].Generation != copiedGeneration, "old high-counter and new low-counter identities each appear once under their own UUID", map[string]any{"old_rows": len(old), "new_rows": len(active), "all_once": exportAllOnce(rows, append(old, active...)), "fresh_generation": active[0].Generation != copiedGeneration})
	dst.stop(0, false)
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
	src.stop(0, false)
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
	x.judge("archive-only-rows", "rewind-sealed-range", rotated == 0 && visible && archived && singleRange && reconciled && reported && local == 0, "the sealed chain covers all local rows and reports preserved archive-only rows without claiming them local", map[string]any{"source_visible": visible, "source_archived": archived, "source_start_range_rows": sourceRange, "reconciled": reconciled, "reported_archive_only": reported, "archive_only_local_count": local})
	repeatedDone := rewind.await(repeated)
	x.judge("once-across-histories", "restored-row-counter-fresh-uuid", repeatedDone && repeated.AuditID == more[0].AuditID && repeated.XactID == more[0].XactID && repeated.Generation.String() == fresh2 && exportOccurrences(exportRecords(t, rewind.storage), repeated) == 1 && exportOccurrences(exportRecords(t, rewind.storage), more[0]) == 1, "rewound row and actual transaction counters are distinct under a fresh UUID and export once", map[string]any{"prepared_second_history_xmax": prepared, "row_counter_repeated": repeated.AuditID == more[0].AuditID, "transaction_counter_repeated": repeated.XactID == more[0].XactID, "xid": repeated.XactID, "fresh_uuid": repeated.Generation.String() == fresh2, "exported": repeatedDone})
	rewind.stop(0, false)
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
	skipped.awaitRound(0, skippedBegan)
	auditWait(5*time.Second, func() bool {
		return len(recordsWith(skipped.brokers[0].p.Log(), "audit export: a round left work unexported", nil)) > 0
	})
	stopped := strings.Contains(skipped.brokers[0].p.Log(), "ahead of the database's transactions")
	lagKnown := auditWait(40*time.Second, func() bool {
		value, present := scrapeMetric(t, skipped.brokers[0].p.MetricsAddr(t), "cipher_audit_export_lag_seconds")[""]
		return present && value > 0
	})
	lag := scrapeMetric(t, skipped.brokers[0].p.MetricsAddr(t), "cipher_audit_export_lag_seconds")[""]
	x.judge("skipped-rotation-diagnostic", "active-cursor-at-or-above-xmax", stopped && skipped.cursor(copiedGeneration) == ahead && lagKnown && lag > 0, "detectable missed rotation stops only that generation and preserves unresolved lag", map[string]any{"diagnostic": stopped, "cursor_unchanged": skipped.cursor(copiedGeneration) == ahead, "lag_present": lagKnown, "lag_seconds": lag})
	skipped.stop(0, false)
	// An active archive/source mismatch is not the sealed archive-only case.
	skipped.restoreCursor(audit.GenerationStart(copiedGeneration))
	skippedBegan = time.Now()
	skipped.start(0, true, false)
	skipped.awaitRound(0, skippedBegan)
	auditWait(5*time.Second, func() bool {
		return len(recordsWith(skipped.brokers[0].p.Log(), "audit export: a round left work unexported", nil)) > 0
	})
	mismatch := strings.Contains(skipped.brokers[0].p.Log(), "coverage absent")
	x.judge("skipped-rotation-diagnostic", "active-archive-source-mismatch", mismatch && skipped.cursor(copiedGeneration) == audit.GenerationStart(copiedGeneration), "archive-only identities in an active generation stop progress instead of adopting a rewind as local truth", map[string]any{"active_mismatch": mismatch, "cursor_unchanged": skipped.cursor(copiedGeneration) == audit.GenerationStart(copiedGeneration)})
	skipped.stop(0, false)
	missing := audit.Cursor{Generation: copiedGeneration, Phase: audit.CursorXact, XactID: old[0].XactID, AuditID: snapshot.sequence + 1}
	skipped.restoreCursor(missing)
	skippedBegan = time.Now()
	skipped.start(0, true, false)
	skipped.awaitRound(0, skippedBegan)
	anchorDiagnostic := auditWait(5*time.Second, func() bool {
		return len(recordsWith(skipped.brokers[0].p.Log(), "audit export: a generation's progress stopped", nil)) > 0
	})
	x.judge("skipped-rotation-diagnostic", "missing-active-cursor-anchor", anchorDiagnostic && skipped.cursor(copiedGeneration) == missing, "a non-start active cursor with no local anchor stops even when it is below xmax and has no later local candidates", map[string]any{"missing_anchor_stopped": anchorDiagnostic, "cursor_unchanged": skipped.cursor(copiedGeneration) == missing})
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
	x.judge("skipped-rotation-diagnostic", "other-valid-generation-and-release-continue", rotationExit == 0 && otherDrained && sealedReported && releaseContinues && skipped.cursor(validNew.Generation) == badActive, "one stopped active generation stops neither a valid sealed archive chain nor actual CLI releases", map[string]any{"sealed_drained": otherDrained, "sealed_archive_only_reported": sealedReported, "release": releaseContinues, "active_cursor_unchanged": skipped.cursor(validNew.Generation) == badActive})
}
