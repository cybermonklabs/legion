package store

import (
	"context"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const phaseEntryAwaitingVersion = 20261118073048

func TestThePhaseEntryAwaitingMigrationKeepsAResumesEntryAndItsWayBackPutsTheMarkBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, phaseEntryAwaitingVersion-1)
	const resumed = "A person answered your ask ask-1 on LEGION-208; read it. Continue."
	for _, seed := range []string{
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'planning', 3, 'in_progress', 'A', 1)`,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-209', 'LEGION-209', 'LEGION', 'root', 'admitted', 1, 'in_progress', 'B', 1)`,
		`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry, entry_task, entry_verbatim)
			values ('LEGION-208', 'architect', '', '', 0, '', 2, '` + resumed + `', true)`,
		`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry, entry_task)
			values ('LEGION-208', 'planner', 'legion-LEGION-208-planner', '', 0, '', 1, 'Plan the change.')`,
		`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry, entry_task)
			values ('LEGION-209', 'architect', '', '', 0, '', 1, 'LEGION-209 is yours.')`,
	} {
		if _, err := store.Pool().Exec(ctx, seed); err != nil {
			t.Fatalf("record before the migration: %v", err)
		}
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the wait: %v", err)
	}
	if row := phaseRowOf(t, store, "LEGION-208", claim.RoleArchitect); row.Entry != 2 || row.EntryTask != resumed ||
		row.EntryAwaiting == nil || *row.EntryAwaiting != (record.Awaiting{}) {
		t.Fatalf("the resumed architect's row after the migration = entry %d, task %q, wait %+v; want entry 2 and its task holding the empty wait: "+
			"the release before kept no wait, and the entry is still the resume's", row.Entry, row.EntryTask, row.EntryAwaiting)
	}
	for _, other := range []struct {
		issue string
		role  claim.Role
	}{{"LEGION-208", claim.RolePlanner}, {"LEGION-209", claim.RoleArchitect}} {
		if row := phaseRowOf(t, store, other.issue, other.role); row.Entry != 1 || row.EntryAwaiting != nil {
			t.Fatalf("the %s's row of %s after the migration = entry %d, wait %+v; want entry 1 holding none: no resume raised it",
				other.role, other.issue, row.Entry, row.EntryAwaiting)
		}
	}
	entries := func(st *Store) map[string]record.PhaseEntry {
		t.Helper()
		var read map[string]record.PhaseEntry
		if err := TransactWith(ctx, st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			read, err = record.NewStore().ArchitectEntries(ctx, tx, []string{"LEGION-208", "LEGION-209"})
			return err
		}); err != nil {
			t.Fatalf("read the architects' entries: %v", err)
		}
		return read
	}
	if read := entries(store); !read["LEGION-208"].Resumed || read["LEGION-209"].Resumed {
		t.Fatalf("the architects' entries after the migration = %+v, want the resumed architect's alone read as a resume's", read)
	}
	if columnStands(t, store, "entry_verbatim") {
		t.Fatal("phases.entry_verbatim stands after the migration, want it dropped: nothing reads it, and the wait replaced it")
	}

	answeredAt := time.Date(2026, 11, 18, 7, 0, 0, 0, time.UTC)
	wait := record.Awaiting{GateVersion: 4, Artifact: "artifact-209", AnsweredAt: &answeredAt, AnsweredBy: record.AnsweredByChanges,
		AnsweredDetail: `version 4: "name the rollback path"`, AnsweredDocument: &record.AnsweredDocument{Version: 4},
		Since: record.EventMark{Seq: 10, At: answeredAt.Add(-time.Hour)}}
	want := phaseRowOf(t, store, "LEGION-209", claim.RoleArchitect)
	want.Entry, want.EntryTask, want.EntryAwaiting = 2, "A person requested changes to your spec on LEGION-209.", &wait
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, want)
	}); err != nil {
		t.Fatalf("put the architect's row of the resume's entry: %v", err)
	}
	for _, st := range []*Store{store, reopenStore(t, store)} {
		got := phaseRowOf(t, st, "LEGION-209", claim.RoleArchitect)
		if got.Entry != 2 || got.EntryAwaiting == nil || !sameWait(*got.EntryAwaiting, wait) {
			t.Fatalf("the architect's row = entry %d, wait %+v; want entry 2 holding %+v, as it was put", got.Entry, got.EntryAwaiting, wait)
		}
		if !entries(st)["LEGION-209"].Resumed {
			t.Fatal("the entry of the architect a resume raised is not read as a resume's, want it read so")
		}
	}

	restorePositionalStorage(t, store)
	wayBack := wayBackOf(t, phaseEntryAwaitingVersion, "the release whose resume keeps the wait it answers")
	for run := 1; run <= 2; run++ {
		if _, err := store.Pool().Exec(ctx, wayBack, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run the way back the header carries, run %d: %v", run, err)
		}
		if columnStands(t, store, "entry_awaiting") || !columnStands(t, store, "entry_verbatim") {
			t.Fatalf("after run %d of the way back entry_awaiting stands: %t, entry_verbatim stands: %t; want the release before's column alone",
				run, columnStands(t, store, "entry_awaiting"), columnStands(t, store, "entry_verbatim"))
		}
		marked := map[string]bool{}
		rows, err := store.Pool().Query(ctx, `select issue || '/' || role, entry_verbatim from phases`)
		if err != nil {
			t.Fatalf("read the phases rows as the release before reads them: %v", err)
		}
		for rows.Next() {
			var key string
			var verbatim bool
			if err := rows.Scan(&key, &verbatim); err != nil {
				t.Fatalf("read a phases row as the release before reads it: %v", err)
			}
			marked[key] = verbatim
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the phases rows as the release before reads them: %v", err)
		}
		if wantMarked := map[string]bool{"LEGION-208/architect": true, "LEGION-208/planner": false, "LEGION-209/architect": true}; !maps.Equal(marked, wantMarked) {
			t.Fatalf("after run %d of the way back the marks = %v, want %v: each entry that held a wait is a resume's, which that release sends as written",
				run, marked, wantMarked)
		}
		if recorded := timesRecorded(t, store, phaseEntryAwaitingVersion); recorded != 0 {
			t.Fatalf("schema_version holds %d rows of this migration after run %d of the way back, want none: the roll-forward has to run it again", recorded, run)
		}
	}

	applied, err := store.Migrate(ctx)
	if err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if applied != 2 {
		t.Fatalf("the roll-forward applied %d migrations, want the entry and retained task history migrations", applied)
	}
	for _, issue := range []string{"LEGION-208", "LEGION-209"} {
		if row := phaseRowOf(t, store, issue, claim.RoleArchitect); row.EntryAwaiting == nil || *row.EntryAwaiting != (record.Awaiting{}) {
			t.Fatalf("the architect's row of %s after the roll-forward holds the wait %+v, want the empty wait: the way back kept the mark and not the wait",
				issue, row.EntryAwaiting)
		}
	}
	if row := phaseRowOf(t, store, "LEGION-208", claim.RolePlanner); row.EntryAwaiting != nil {
		t.Fatalf("the planner's row after the roll-forward holds the wait %+v, want none", row.EntryAwaiting)
	}
}

func columnStands(t *testing.T, store *Store, column string) bool {
	t.Helper()
	var stands bool
	if err := store.Pool().QueryRow(context.Background(), `select exists (select 1 from information_schema.columns
		where table_schema = current_schema() and table_name = 'phases' and column_name = $1)`, column).Scan(&stands); err != nil {
		t.Fatalf("read whether phases.%s stands: %v", column, err)
	}
	return stands
}

func sameWait(got, want record.Awaiting) bool {
	if !sameInstant(got.AnsweredAt, want.AnsweredAt) || !sameInstant(&got.Since.At, &want.Since.At) {
		return false
	}
	got.AnsweredAt, got.Since.At, want.AnsweredAt, want.Since.At = nil, time.Time{}, nil, time.Time{}
	return reflect.DeepEqual(got, want)
}
