package store

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// seedGapTaskEnd queues a fresh task end of issue's task, held by the pause heldBy where it names
// one, and gives its row's id.
func seedGapTaskEnd(t *testing.T, st *Store, issue, task string, heldBy *int64) int64 {
	t.Helper()
	payload := fmt.Sprintf(`{"kind":"task-finished","role":"architect","reason":"Task %[2]s of %[1]s is done.",`+
		`"taskFinished":{"task":"%[2]s","generation":1,"ended":"done","mark":"%[1]s/done/%[2]s/run-%[2]s"}}`, issue, task)
	got := rowsAsText(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, held_by_pause)
		values ('notice', $1, $2::jsonb, 0, now(), '', $3) returning id::text`, issue, payload, heldBy)
	id, err := strconv.ParseInt(got[0], 10, 64)
	if err != nil {
		t.Fatalf("read the id of the task end of %s: %v", issue, err)
	}
	return id
}

// gapRowWhole reads the outbox row id as one JSON object of every column it stores, its generated
// project and the columns drop aside, or "" where the outbox holds no such row.
func gapRowWhole(t *testing.T, st *Store, id int64, drop ...string) string {
	t.Helper()
	rows := rowsAsText(t, st, `select (to_jsonb(o) - 'project' - $2::text[])::text from outbox o where id = $1`, id, append([]string{}, drop...))
	if len(rows) == 0 {
		return ""
	}
	return rows[0]
}

// parkGapTaskEnds runs the way back of the first-attempt column over st and wants it to park n task
// ends; then it rolls forward by the first-attempt migration alone, as a daemon's boot does before
// its boot step puts the parked rows back.
func parkGapTaskEnds(t *testing.T, st *Store, n int, between func()) {
	t.Helper()
	warned, err := openWayBackConn(t, st).run(t, wayBackOf(t, outboxFirstAttemptVersion, outboxFirstAttemptRelease), "")
	parked := slices.DeleteFunc(warned, func(line string) bool { return !strings.HasPrefix(line, "parked task-finished notice row ") })
	if err != nil || len(parked) != n {
		t.Fatalf("the way back warned %q (%v), want %d task ends parked: the case's premise", parked, err, n)
	}
	if between != nil {
		between()
	}
	applyVersion(t, st, outboxFirstAttemptVersion)
}

// TestAParkedTaskEndKeepsAPauseThatIsStillRecordedAndComesBackUnheldWhereItsPauseIsGone parks a
// task end that a pause of its project held. Where the pause is still recorded at the roll-forward,
// the boot puts the row back held by it, as it was parked. Where the release before deleted the
// pause, which no outbox row then named, the boot puts the row back unheld and boots: the outbox's
// foreign key to project_pauses would refuse the pause's id. Every other column comes back as it
// was parked in both cases.
func TestAParkedTaskEndKeepsAPauseThatIsStillRecordedAndComesBackUnheldWhereItsPauseIsGone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		gone bool
	}{
		{name: "its pause is still recorded"},
		{name: "its pause is gone", gone: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := emptyStore(t)
			st.Pool().UseProject("LEGION")
			migrateThrough(t, st, outboxFirstAttemptVersion)
			pauseText := rowsAsText(t, st, `insert into project_pauses (project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
				values ('LEGION', now() - interval '2 hours', 'operator', 'a pause that held the task end', now() - interval '1 hour', 'operator', '')
				returning id::text`)[0]
			pause, err := strconv.ParseInt(pauseText, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			id := seedGapTaskEnd(t, st, "LEGION-1", "work", &pause)
			if held := rowsAsText(t, st, `select coalesce(held_by_pause::text, 'none') from outbox where id = $1`, id); !slices.Equal(held, []string{pauseText}) {
				t.Fatalf("the seeded task end is held by %v, want the pause %s: the case's premise", held, pauseText)
			}
			before := gapRowWhole(t, st, id, "held_by_pause")
			parkGapTaskEnds(t, st, 1, func() {
				if tc.gone {
					execAll(t, st, `delete from project_pauses where id = `+pauseText)
				}
			})

			restored, err := RestoreParkedTaskEndsAtBoot(t.Context(), st.Pool())
			if err != nil || len(restored) != 1 || restored[0].ID != id {
				t.Fatalf("the boot put back %+v (%v), want the row %d back and the boot going on", restored, err, id)
			}
			want := pauseText
			if tc.gone {
				want = "none"
			}
			if held := rowsAsText(t, st, `select coalesce(held_by_pause::text, 'none') from outbox where id = $1`, id); !slices.Equal(held, []string{want}) {
				t.Fatalf("the row %d put back is held by %v, want %s", id, held, want)
			}
			if after := gapRowWhole(t, st, id, "held_by_pause"); after != before {
				t.Fatalf("the row %d came back as %s, want every other column as it was parked: %s", id, after, before)
			}
		})
	}
}

// TestABootThatFindsAnEmptyParkingTableDropsItAndPutsNothingBack rolls forward over a parking table
// that holds no row. The boot step puts nothing back, boots, drops the table and leaves the outbox
// as it was, so the next boot finds no parking table.
func TestABootThatFindsAnEmptyParkingTableDropsItAndPutsNothingBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	st.Pool().UseProject("LEGION")
	migrateThrough(t, st, outboxFirstAttemptVersion)
	seedGapTaskEnd(t, st, "LEGION-1", "work", nil)
	parkGapTaskEnds(t, st, 1, func() { execAll(t, st, `delete from `+parkedTaskEndsTable) })
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('notice', 'LEGION-1', '{"kind":"phase-finished","role":"architect","reason":"Planning of LEGION-1 is done."}', 0, now(), '')`)
	outbox := func() []string {
		return rowsAsText(t, st, `select id::text || ' ' || (to_jsonb(o) - 'project')::text from outbox o order by id`)
	}
	held := outbox()
	if table := rowsAsText(t, st, `select coalesce(to_regclass($1)::text, '') || ' ' || (select count(*) from `+parkedTaskEndsTable+`)::text`,
		parkedTaskEndsTable); !slices.Equal(table, []string{parkedTaskEndsTable + " 0"}) {
		t.Fatalf("before the boot the parking table reads %v, want it present and empty: the case's premise", table)
	}
	restored, err := RestoreParkedTaskEndsAtBoot(t.Context(), st.Pool())
	if err != nil || len(restored) != 0 {
		t.Fatalf("the boot over an empty parking table put back %+v (%v), want nothing and the boot going on", restored, err)
	}
	if table := rowsAsText(t, st, `select coalesce(to_regclass($1)::text, '')`, parkedTaskEndsTable); !slices.Equal(table, []string{""}) {
		t.Fatalf("after the boot the parking table is %v, want it dropped", table)
	}
	if after := outbox(); !slices.Equal(after, held) {
		t.Fatalf("after the boot the outbox holds %v, want it as it was, %v", after, held)
	}
}

// TestABootWhoseParkedTaskEndsIDAnOutboxRowHoldsStopsAndLeavesItParked parks a task end and then
// queues another row under the parked row's id, as a sequence set back would draw it. The boot step
// refuses: it stops with the error of the outbox's key and puts nothing back. The parking table
// still holds the end whole, and the row that holds the id is as it was, so the end is neither lost
// nor doubled and a later boot can put it back once the id is free.
func TestABootWhoseParkedTaskEndsIDAnOutboxRowHoldsStopsAndLeavesItParked(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	st.Pool().UseProject("LEGION")
	migrateThrough(t, st, outboxFirstAttemptVersion)
	id := seedGapTaskEnd(t, st, "LEGION-1", "work", nil)
	parkGapTaskEnds(t, st, 1, nil)
	parked := rowsAsText(t, st, `select to_jsonb(p)::text from `+parkedTaskEndsTable+` p where id = $1`, id)
	if len(parked) != 1 {
		t.Fatalf("the parking table holds %v for the row %d, want it parked: the case's premise", parked, id)
	}
	execAll(t, st, fmt.Sprintf(`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
		values (%d, 'linger_close', 'LEGION-1', '{"generation":2}', 0, now(), '')`, id))
	holder := gapRowWhole(t, st, id)

	restored, err := RestoreParkedTaskEndsAtBoot(t.Context(), st.Pool())
	if err == nil || !strings.Contains(err.Error(), "outbox_pkey") || len(restored) != 0 {
		t.Fatalf("the boot over a parked end whose id an outbox row holds put back %+v (%v), want it stopped on the outbox's key with nothing put back", restored, err)
	}
	if still := rowsAsText(t, st, `select to_jsonb(p)::text from `+parkedTaskEndsTable+` p where id = $1`, id); !slices.Equal(still, parked) {
		t.Fatalf("after the refused boot the parking table holds %v for the row %d, want it parked whole: %v", still, id, parked)
	}
	if after := gapRowWhole(t, st, id); after != holder {
		t.Fatalf("after the refused boot the outbox row %d reads %s, want the row that held the id as it was: %s", id, after, holder)
	}
}

// TestABootPutsBackOnlyTheParkedTaskEndsOfItsOwnProject parks the task ends of two projects whose
// daemons share the database. LEGION's daemon rolls forward and boots first, while OTHER's may
// still run the release before, which fails a task end at each attempt (the header of
// 20270101215502). LEGION's boot puts back its own end alone and keeps OTHER's parked, with the
// parking table, and a second boot of LEGION puts back nothing more. OTHER's boot, once its daemon
// rolls forward too, puts back its own end and drops the table. Each end comes back once, as it was
// parked.
func TestABootPutsBackOnlyTheParkedTaskEndsOfItsOwnProject(t *testing.T) {
	t.Parallel()
	dsn := emptyDatabase(t)
	open := func(project string) *Store {
		t.Helper()
		st, err := Open(t.Context(), dsn)
		if err != nil {
			t.Fatalf("open the store of %s's daemon: %v", project, err)
		}
		st.Pool().UseProject(project)
		t.Cleanup(st.Close)
		return st
	}
	legion, other := open("LEGION"), open("OTHER")
	migrateThrough(t, legion, outboxFirstAttemptVersion)
	ours := seedGapTaskEnd(t, legion, "LEGION-1", "work", nil)
	theirs := seedGapTaskEnd(t, legion, "OTHER-1", "work", nil)
	oursBefore, theirsBefore := gapRowWhole(t, legion, ours), gapRowWhole(t, legion, theirs)
	parkGapTaskEnds(t, legion, 2, nil)
	// parked lists the ids the parking table holds, and "dropped" alone where the table is gone, so
	// an empty table that was kept never reads as one that was dropped.
	parked := func() []string {
		t.Helper()
		if present := rowsAsText(t, legion, `select (to_regclass($1) is not null)::text`, parkedTaskEndsTable); !slices.Equal(present, []string{"true"}) {
			return []string{"dropped"}
		}
		return append([]string{}, rowsAsText(t, legion, `select id::text from `+parkedTaskEndsTable+` order by id`)...)
	}

	for _, boot := range []string{"the first boot of LEGION", "a later boot of LEGION"} {
		restored, err := RestoreParkedTaskEndsAtBoot(t.Context(), legion.Pool())
		want := 1
		if boot != "the first boot of LEGION" {
			want = 0
		}
		if err != nil || len(restored) != want || want == 1 && (restored[0].ID != ours || restored[0].Issue != "LEGION-1") {
			t.Fatalf("%s put back %+v (%v), want %d rows: LEGION's end %d alone, once", boot, restored, err, want, ours)
		}
		if back := gapRowWhole(t, legion, theirs); back != "" {
			t.Fatalf("%s put OTHER's task end %d back as %s, want it still parked: OTHER's daemon may still run the release before", boot, theirs, back)
		}
		if still := parked(); !slices.Equal(still, []string{strconv.FormatInt(theirs, 10)}) {
			t.Fatalf("after %s the parking table holds %v, want OTHER's end %d alone, and the table kept for OTHER's boot", boot, still, theirs)
		}
	}
	if back := gapRowWhole(t, legion, ours); back != oursBefore {
		t.Fatalf("LEGION's end %d came back as %s, want it as it was parked: %s", ours, back, oursBefore)
	}

	restored, err := RestoreParkedTaskEndsAtBoot(t.Context(), other.Pool())
	if err != nil || len(restored) != 1 || restored[0].ID != theirs || restored[0].Issue != "OTHER-1" {
		t.Fatalf("OTHER's boot put back %+v (%v), want its end %d alone", restored, err, theirs)
	}
	if back := gapRowWhole(t, legion, theirs); back != theirsBefore {
		t.Fatalf("OTHER's end %d came back as %s, want it as it was parked: %s", theirs, back, theirsBefore)
	}
	if still := parked(); !slices.Equal(still, []string{"dropped"}) {
		t.Fatalf("after OTHER's boot the parking table holds %v, want it dropped once it holds no end", still)
	}
}
