package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// dropAuditTable is a table with an index, the index the drop audit's migration drops.
const dropAuditTable = "create table control_drop (id bigint primary key, note text);\ncreate index control_drop_note on control_drop (note);\ninsert into control_drop (id, note) select n, 'note ' || n from generate_series(1, 10) n;\n"

// The drop audit on a real server: a marked DROP INDEX CONCURRENTLY of an existing index, run by
// the real runner under the check's observer, fires sql_drop inside its last transaction, where the
// audit records the drop's own backend holding ACCESS EXCLUSIVE on that exact index, granted, by its
// pid and virtual transaction, as a drop-hold row that records no version. The runner then records
// the version on that same backend in a later transaction of its own, whose commit audit rows hold
// the version and no lock on the index. Where the observations saw the drop's last transaction, it
// is no version commit, its hold is on the index and the audit read it before its observed end.
// Beside a reading of that hold with the index live, as a statement whose snapshot preceded the
// dead state's commit reads it, the server's own rows confirm that hold alone: the same reading in
// another virtual transaction stays on the table. Nothing in the migration or the audit waits or
// sleeps; the hold lasts as long as the drop makes it.
func TestTheDropAuditRecordsTheCompletedDropsOwnHold(t *testing.T) {
	// Not parallel: its run starts a real runner process on the shared server, as the package's
	// timed runs do.
	ctx := testwait.Context(t)
	var out bytes.Buffer
	c := testChecker(t, "", &out)
	base := fstest.MapFS{"migrations/1_control_drop.up.sql": {Data: []byte(dropAuditTable)}}
	migrations, err := pgmigrate.LoadBuilt(base, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	template, err := c.buildBase(ctx, "the drop audit's table", base, migrations)
	if err != nil {
		t.Fatalf("build the drop audit's base: %v\n%s", err, out.String())
	}
	m, set := addedSet(t, c, "drop-audit", base, "20261208010000_control_drop_note.up.sql",
		"-- pgmigrate:non-transactional\ndrop index concurrently if exists control_drop_note;\n")
	conn, err := c.server.connect(ctx, template)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := pgmigrate.StatementLocks(ctx, conn, m.SQL, staticTimeout(m, c.runnerTimeout))
	if err != nil {
		conn.Close(ctx)
		t.Fatalf("the typed reader cannot read %s: %v", m.Name, err)
	}
	cat, err := readCatalog(ctx, conn)
	conn.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tg := &target{Migration: m, Set: set, Template: template, Statements: statements, Catalog: cat, VersionModes: map[string]bool{}}
	// As runAll resolves it: the drop's exact existing target in the template's catalog.
	drop := tg.concurrentDrop()
	index, ok := cat.byName[drop.Name]
	if drop.Name == "" || drop.Absent || !ok || index.Kind != "i" {
		t.Fatalf("the typed reader reads the concurrent drop %+v, the catalog %+v; want the existing index control_drop_note", drop, index)
	}
	tg.Dropped = index
	table, ok := cat.owner(index.OID)
	if !ok || table.Name == index.Name {
		t.Fatalf("the catalog gives %s no table: %+v", index.Name, table)
	}

	run := c.run(ctx, tg, runOptions{Kind: "discovery"})
	t.Logf("run:\n%s", strings.Join(runLines(run), "\n"))
	if len(run.Failures) > 0 || len(run.Children) != 1 || run.Children[0].Exit != 0 {
		t.Fatalf("the drop's run failed %v with children %+v; want one child that completed", run.Failures, run.Children)
	}
	var holds, commits []auditRow
	for _, a := range run.Audit {
		switch {
		case a.LockType == dropHoldAudit:
			holds = append(holds, a)
		case a.Version != 0:
			commits = append(commits, a)
		}
	}
	final := slices.DeleteFunc(slices.Clone(holds), func(a auditRow) bool {
		return a.Relation != index.OID || a.Mode != "AccessExclusiveLock" || !a.Granted
	})
	if len(final) != 1 || final[0].PID == 0 || final[0].Transaction == "" {
		t.Fatalf("the drop audit recorded %+v; want the drop's own granted ACCESS EXCLUSIVE on %s (oid %d) once, by its pid and virtual transaction", holds, index.Name, index.OID)
	}
	hold := final[0]
	for _, a := range holds {
		if a.Relation != index.OID || a.Version != 0 || a.PID != hold.PID || a.Transaction != hold.Transaction {
			t.Errorf("drop audit row %+v; want only the drop's own locks on %s, in its transaction %s, recording no version", a, index.Name, hold.Transaction)
		}
	}
	if len(commits) == 0 {
		t.Fatalf("the commit audit recorded no version: %+v", run.Audit)
	}
	for _, a := range commits {
		if a.LockType != "relation" || a.Version != int64(m.Version) || a.PID != hold.PID || a.Transaction == hold.Transaction || a.Relation == index.OID {
			t.Errorf("commit audit row %+v; want version %d's own relation locks, on the drop's backend %d in a transaction after the drop's %s, none on %s",
				a, m.Version, hold.PID, hold.Transaction, index.Name)
		}
	}
	for _, tx := range run.Transactions {
		if tx.PID != hold.PID || tx.Transaction != hold.Transaction {
			continue
		}
		if tx.Committed {
			t.Errorf("the drop's last transaction %s reads as a version commit: %+v", tx.Transaction, tx)
		}
		if !hold.At.Before(tx.End) {
			t.Errorf("the drop audit read the hold at %v, not before its transaction's observed end %v", hold.At, tx.End)
		}
		for _, lock := range tx.Locks {
			if lock.Mode == "AccessExclusiveLock" && lock.Object == index.Name {
				t.Errorf("the audited hold stays on its table %s: %+v", lock.Relation, lock)
			}
		}
	}

	other := "elsewhere/" + hold.Transaction
	live := func(tx string) []lockRow {
		lock := relationRow(hold.PID, tx, index.OID, "AccessExclusiveLock", true)
		lock.DropTargetState = dropTargetLive
		return []lockRow{open(hold.PID, tx), lock}
	}
	polls := []observation{syntheticPoll(0, 1, live(other)...), syntheticPoll(10, 11), syntheticPoll(20, 21, live(hold.Transaction)...), syntheticPoll(30, 31)}
	named := nameTransactions("the server's audit", reduceTimeline(polls, run.Audit, ""), cat, nil, nil, index.OID)
	for tx, want := range map[string]string{hold.Transaction: index.Name, other: table.Name} {
		var got []string
		for _, n := range named {
			if n.PID != hold.PID || n.Transaction != tx {
				continue
			}
			for _, lock := range n.Locks {
				if lock.Mode == "AccessExclusiveLock" {
					got = append(got, lock.Relation)
				}
			}
		}
		if !slices.Equal(got, []string{want}) {
			t.Errorf("a live reading of the target's ACCESS EXCLUSIVE in transaction %s is read on %v beside the server's audit %+v; want %s", tx, got, run.Audit, want)
		}
	}
}
