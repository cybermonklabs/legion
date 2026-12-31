package record

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type copied struct {
	value any
	seq   int64
}

func copiedValue(t *testing.T, tx pgx.Tx, key, value string) copied {
	t.Helper()
	query := fmt.Sprintf(`select %[1]s, %[1]s_seq from dispatch_issues where key = $1`, value)
	var seq int64
	switch value {
	case "blockers", "labels":
		var list []string
		if err := tx.QueryRow(t.Context(), query, key).Scan(&list, &seq); err != nil {
			t.Fatalf("read the %s of %s: %v", value, key, err)
		}
		return copied{list, seq}
	default:
		var text *string
		if err := tx.QueryRow(t.Context(), query, key).Scan(&text, &seq); err != nil {
			t.Fatalf("read the %s of %s: %v", value, key, err)
		}
		if text == nil {
			return copied{"", seq}
		}
		return copied{*text, seq}
	}
}

func holdsValues(t *testing.T, tx pgx.Tx, key, after string, want map[string]copied) {
	t.Helper()
	for _, value := range slices.Sorted(maps.Keys(want)) {
		if got := copiedValue(t, tx, key, value); !reflect.DeepEqual(got, want[value]) {
			t.Errorf("after %s the %s of %s = %#v at %d, want %#v at %d", after, value, key, got.value, got.seq, want[value].value, want[value].seq)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

func TestTheCopyChangesOnlyOnANewerReading(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	for i, tc := range []struct {
		value        string
		carry        func(reading *DispatchReading, v any)
		v1, v2, none any
	}{
		{value: "parent", carry: func(r *DispatchReading, v any) { r.Parent = Carry(v.(string)) },
			v1: "LEGION-801", v2: "LEGION-802", none: ""},
		{value: "status", carry: func(r *DispatchReading, v any) { r.Status = Carry(v.(string)) },
			v1: "todo", v2: "in_progress", none: ""},
		{value: "blockers", carry: func(r *DispatchReading, v any) { r.Blockers = Carry(v.([]string)) },
			v1: []string{"LEGION-901"}, v2: []string{"LEGION-902", "LEGION-903"}, none: []string{}},
		{value: "labels", carry: func(r *DispatchReading, v any) { r.Labels = Carry(v.([]string)) },
			v1: []string{"legion"}, v2: []string{"legion", "urgent"}, none: []string{}},
		{value: "rank", carry: func(r *DispatchReading, v any) { r.Rank = Carry(v.(string)) },
			v1: "a0", v2: "b0", none: ""},
	} {
		t.Run(tc.value, func(t *testing.T) {
			key := fmt.Sprintf("LEGION-%d", 900+i)
			put := func(tx pgx.Tx, seq int64, v any, full bool) {
				t.Helper()
				reading := DispatchReading{Key: key, Project: "LEGION", Seq: seq}
				if full {
					reading = DispatchReading{Key: key, Project: "LEGION", Seq: seq, Status: Carry("backlog"), Parent: Carry("LEGION-800"),
						Blockers: Carry([]string{"LEGION-904"}), Labels: Carry([]string{"design"}), Rank: Carry("z0")}
				}
				tc.carry(&reading, v)
				must(t, records.PutDispatchIssue(t.Context(), tx, reading))
			}
			holds := func(tx pgx.Tx, after string, v any, seq int64) {
				t.Helper()
				holdsValues(t, tx, key, after, map[string]copied{tc.value: {v, seq}})
			}
			inTx(t, st, func(tx pgx.Tx) {
				put(tx, 100, tc.v1, true)
				holds(tx, "a reading at 100 carrying every value", tc.v1, 100)
				put(tx, 100, tc.v2, false)
				holds(tx, "a reading at 100 carrying another value", tc.v1, 100)
				put(tx, 100, tc.none, false)
				holds(tx, "a reading at 100 carrying none", tc.v1, 100)
				if tc.value == "parent" {
					children, err := records.DispatchChildren(t.Context(), tx, []string{"LEGION-801"})
					must(t, err)
					if got := children["LEGION-801"]; len(got) != 1 || got[0].Key != key {
						t.Fatalf("the children of LEGION-801 after the readings at 100 = %#v, want %s alone", got, key)
					}
				}
				put(tx, 99, tc.v2, false)
				holds(tx, "a reading at 99", tc.v1, 100)
				put(tx, 101, tc.v2, false)
				holds(tx, "a reading at 101", tc.v2, 101)
			})
		})
	}
}

func TestAnEqualReadingFillsOnlyAValueNoReadingWrote(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 100,
			Status: Carry("todo"), Parent: Carry("LEGION-800"), Blockers: Carry([]string{"LEGION-901"})}))
		holdsValues(t, tx, "LEGION-900", "a reading at 100 carrying the status, the parent and the blockers", map[string]copied{
			"labels": {[]string{}, 0}, "rank": {"", 0}})

		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 100,
			Status: Carry("in_progress"), Parent: Carry("LEGION-802"), Blockers: Carry([]string{"LEGION-902"}),
			Labels: Carry([]string{"legion"}), Rank: Carry("a0")}))
		holdsValues(t, tx, "LEGION-900", "a reading at 100 carrying every value", map[string]copied{
			"labels": {[]string{"legion"}, 100}, "rank": {"a0", 100},
			"status": {"todo", 100}, "parent": {"LEGION-800", 100}, "blockers": {[]string{"LEGION-901"}, 100}})

		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-910", Project: "LEGION", Seq: 50,
			Blockers: Carry([]string{"LEGION-901"})}))
		holdsValues(t, tx, "LEGION-910", "a reading at 50 carrying the blockers of a new key", map[string]copied{
			"status": {"", 0}, "blockers": {[]string{"LEGION-901"}, 50}})
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-910", Project: "LEGION", Seq: 50,
			Status: Carry("todo")}))
		holdsValues(t, tx, "LEGION-910", "a reading at 50 carrying the status", map[string]copied{
			"status": {"todo", 50}, "blockers": {[]string{"LEGION-901"}, 50}})
	})
}

func TestAnEqualReadingChangesNoValueItWrote(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	parent := func(tx pgx.Tx) (string, int64) {
		t.Helper()
		var parent string
		var seq int64
		if err := tx.QueryRow(t.Context(), `select coalesce(parent, 'null'), parent_seq from dispatch_issues where key = $1`, "LEGION-900").Scan(&parent, &seq); err != nil {
			t.Fatalf("read the parent of LEGION-900: %v", err)
		}
		return parent, seq
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 100, Parent: Carry("")}))
		if got, seq := parent(tx); got != "null" || seq != 100 {
			t.Fatalf("after a reading at 100 carrying no parent the parent = %s at %d, want null at 100", got, seq)
		}
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 100, Parent: Carry("LEGION-800")}))
		if got, seq := parent(tx); got != "null" || seq != 100 {
			t.Fatalf("after a reading at 100 carrying LEGION-800 the parent = %s at %d, want null at 100", got, seq)
		}
		children, err := records.DispatchChildren(t.Context(), tx, []string{"LEGION-800"})
		must(t, err)
		if len(children["LEGION-800"]) != 0 {
			t.Fatalf("the children of LEGION-800 = %#v, want none", children)
		}
	})
}

func TestDispatchChildrenReadsEveryProject(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-1", Project: "LEGION", Seq: 1,
			Status: Carry("in_progress"), Parent: Carry(""), Blockers: Carry[[]string](nil)}))
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "OTHR-5", Project: "OTHR", Seq: 3,
			Status: Carry("in_progress"), Parent: Carry("LEGION-1"), Blockers: Carry[[]string](nil)}))

		children, err := records.DispatchChildren(t.Context(), tx, []string{"LEGION-1"})
		must(t, err)
		if got := children["LEGION-1"]; len(got) != 1 || got[0].Key != "OTHR-5" || got[0].Project != "OTHR" {
			t.Fatalf("the children of LEGION-1 = %#v, want OTHR-5 of project OTHR alone", got)
		}
		has, err := records.HasDispatchChildren(t.Context(), tx, "LEGION-1")
		must(t, err)
		if !has {
			t.Fatal("HasDispatchChildren(LEGION-1) = false, want true: OTHR-5 is its child")
		}
	})
}

func TestEachValueKeepsItsOwnSequence(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		for _, reading := range []DispatchReading{
			{Key: "LEGION-900", Project: "LEGION", Seq: 100, Status: Carry("todo"), Parent: Carry("LEGION-801"),
				Blockers: Carry([]string{"LEGION-901"}), Labels: Carry([]string{"legion"}), Rank: Carry("a0")},
			{Key: "LEGION-900", Project: "LEGION", Seq: 200, Status: Carry("in_progress"),
				Blockers: Carry([]string{"LEGION-902"}), Labels: Carry([]string{"legion", "urgent"}), Rank: Carry("b0")},
			{Key: "LEGION-900", Project: "LEGION", Seq: 150, Status: Carry("done"), Parent: Carry("LEGION-802"),
				Blockers: Carry([]string{"LEGION-903"}), Labels: Carry([]string{"design"}), Rank: Carry("c0")},
		} {
			must(t, records.PutDispatchIssue(t.Context(), tx, reading))
		}
		holdsValues(t, tx, "LEGION-900", "readings at 100, 200 without the parent, and 150", map[string]copied{
			"parent": {"LEGION-802", 150}, "status": {"in_progress", 200}, "blockers": {[]string{"LEGION-902"}, 200},
			"labels": {[]string{"legion", "urgent"}, 200}, "rank": {"b0", 200}})
		var seq int64
		if err := tx.QueryRow(t.Context(), `select dispatch_seq from dispatch_issues where key = 'LEGION-900'`).Scan(&seq); err != nil || seq != 200 {
			t.Fatalf("the row's sequence = %d, %v; want 200", seq, err)
		}
	})
}

func TestAReadingThatCarriesNoValueIsRefused(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		err := records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 5,
			ClaimedBy: "user:alice", ClaimSeq: 5})
		if err == nil || !strings.Contains(err.Error(), "LEGION-900") {
			t.Fatalf("a reading carrying no value = %v, want an error naming LEGION-900", err)
		}
		var rows int
		if err := tx.QueryRow(t.Context(), `select count(*) from dispatch_issues where key = 'LEGION-900'`).Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("the copy holds %d rows of LEGION-900 (%v), want none", rows, err)
		}
		if holder, err := records.DispatchClaim(t.Context(), tx, "LEGION-900"); err != nil || holder != "" {
			t.Fatalf("the claim of LEGION-900 = %q, %v; want none", holder, err)
		}
	})
}

func TestOnlyAnAppliedReadingRaisesTheAppliedSequence(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		reading := func(seq int64, applied bool) DispatchReading {
			return DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: seq, Status: Carry("todo"), Parent: Carry(""),
				Blockers: Carry([]string{}), Labels: Carry([]string{"legion"}), Rank: Carry("a0"), Applied: applied}
		}
		for _, step := range []struct {
			name    string
			reading DispatchReading
			want    int64
		}{
			{"a reading at 6 that is no issue fact", reading(6, false), 0},
			{"an issue fact at 5", reading(5, true), 5},
			{"an issue fact at 4", reading(4, true), 5},
			{"an issue fact at 7", reading(7, true), 7},
			{"a reading at 9 that is no issue fact", reading(9, false), 7},
		} {
			must(t, records.PutDispatchIssue(t.Context(), tx, step.reading))
			if got, err := records.DispatchIssueApplied(t.Context(), tx, "LEGION-900"); err != nil || got != step.want {
				t.Fatalf("after %s the applied sequence = %d, %v; want %d", step.name, got, err, step.want)
			}
		}
		holdsValues(t, tx, "LEGION-900", "the five readings", map[string]copied{"status": {"todo", 9}, "rank": {"a0", 9}})
		if got, err := records.DispatchIssueApplied(t.Context(), tx, "LEGION-901"); err != nil || got != 0 {
			t.Fatalf("the applied sequence of a key the copy holds no row of = %d, %v; want 0", got, err)
		}
	})
}

func TestPutDispatchIssueTakesOnlyAFresherObservation(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 5,
			Status: Carry("todo"), Parent: Carry(""), Blockers: Carry([]string{"LEGION-901"})}))

		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 7,
			Status: Carry("in_progress"), Parent: Carry(""), Blockers: Carry[[]string](nil)}))
		rows, err := records.DispatchIssues(t.Context(), tx, "LEGION")
		if err != nil {
			t.Fatalf("list the mirror: %v", err)
		}
		want := []DispatchIssueRow{{Key: "LEGION-900", Project: "LEGION", Status: "in_progress", Blockers: []string{}, Seq: 7, Labels: []string{}}}
		if !reflect.DeepEqual(rows, want) {
			t.Fatalf("after the newer observation the mirror = %#v, want %#v", rows, want)
		}

		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 4,
			Status: Carry("backlog"), Parent: Carry(""), Blockers: Carry([]string{"LEGION-902"})}))
		rows, err = records.DispatchIssues(t.Context(), tx, "LEGION")
		if err != nil {
			t.Fatalf("list the mirror: %v", err)
		}
		if !reflect.DeepEqual(rows, want) {
			t.Fatalf("after the older observation the mirror = %#v, want the fresher row %#v", rows, want)
		}
	})
}

func TestPutDispatchIssueWritesNothingWithoutASequence(t *testing.T) {
	t.Parallel()
	records := NewStore()
	t.Run("a key with no row gets none", func(t *testing.T) {
		inTx(t, migratedStore(t), func(tx pgx.Tx) {
			must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION",
				Status: Carry("todo"), Parent: Carry(""), Blockers: Carry([]string{"LEGION-901"})}))
			rows, err := records.DispatchIssues(t.Context(), tx, "LEGION")
			if err != nil {
				t.Fatalf("list the mirror: %v", err)
			}
			if len(rows) != 0 {
				t.Fatalf("a zero-sequence write on an unmirrored key left %#v, want nothing", rows)
			}
		})
	})
	t.Run("a row that exists keeps its values", func(t *testing.T) {
		inTx(t, migratedStore(t), func(tx pgx.Tx) {
			must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 6,
				Status: Carry("in_progress"), Parent: Carry(""), Blockers: Carry([]string{"LEGION-901"})}))
			must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION",
				Status: Carry("done"), Parent: Carry(""), Blockers: Carry[[]string](nil)}))
			rows, err := records.DispatchIssues(t.Context(), tx, "LEGION")
			if err != nil {
				t.Fatalf("list the mirror: %v", err)
			}
			want := []DispatchIssueRow{{Key: "LEGION-900", Project: "LEGION", Status: "in_progress", Blockers: []string{"LEGION-901"}, Seq: 6, Labels: []string{}}}
			if !reflect.DeepEqual(rows, want) {
				t.Fatalf("a zero-sequence write over a mirrored key left %#v, want it untouched as %#v", rows, want)
			}
		})
	})
	t.Run("a value no reading wrote stays unwritten", func(t *testing.T) {
		inTx(t, migratedStore(t), func(tx pgx.Tx) {
			must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 6,
				Status: Carry("in_progress"), Parent: Carry("LEGION-800"), Blockers: Carry([]string{"LEGION-901"})}))
			holdsValues(t, tx, "LEGION-900", "a reading at 6 carrying no labels", map[string]copied{"labels": {[]string{}, 0}})
			must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION",
				Labels: Carry([]string{"legion"})}))
			holdsValues(t, tx, "LEGION-900", "a zero-sequence write carrying labels", map[string]copied{"labels": {[]string{}, 0}})
		})
	})
}

func TestDispatchIssuesListsOneProject(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		for _, reading := range []DispatchReading{
			{Key: "LEGION-902", Project: "LEGION", Seq: 2, Status: Carry("todo"), Parent: Carry(""), Blockers: Carry([]string{"LEGION-901"})},
			{Key: "LEGION-901", Project: "LEGION", Seq: 1, Status: Carry("done"), Parent: Carry(""), Blockers: Carry[[]string](nil)},
			{Key: "INFRA-7", Project: "INFRA", Seq: 3, Status: Carry("todo"), Parent: Carry(""), Blockers: Carry[[]string](nil)},
		} {
			must(t, records.PutDispatchIssue(t.Context(), tx, reading))
		}
		rows, err := records.DispatchIssues(t.Context(), tx, "LEGION")
		if err != nil {
			t.Fatalf("list the mirror: %v", err)
		}
		want := []DispatchIssueRow{
			{Key: "LEGION-901", Project: "LEGION", Status: "done", Blockers: []string{}, Seq: 1, Labels: []string{}},
			{Key: "LEGION-902", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-901"}, Seq: 2, Labels: []string{}},
		}
		if !reflect.DeepEqual(rows, want) {
			t.Fatalf("the mirror of LEGION = %#v, want %#v", rows, want)
		}
	})
}

func TestTheMirrorsClaimHasAFenceOfItsOwn(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	read := func(tx pgx.Tx) DispatchIssueRow {
		t.Helper()
		rows, err := records.DispatchIssues(t.Context(), tx, "LEGION")
		if err != nil || len(rows) != 1 {
			t.Fatalf("the mirror = %#v, %v; want one row", rows, err)
		}
		return rows[0]
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 5,
			Status: Carry("todo"), Parent: Carry(""), Blockers: Carry[[]string](nil), ClaimedBy: "user:alice", ClaimSeq: 5}))
		if got, want := read(tx), (DispatchIssueRow{Key: "LEGION-900", Project: "LEGION", Status: "todo", Blockers: []string{}, Seq: 5, ClaimedBy: "user:alice", ClaimSeq: 5, Labels: []string{}}); !reflect.DeepEqual(got, want) {
			t.Fatalf("first observation = %#v, want %#v", got, want)
		}

		must(t, records.PutDispatchClaim(t.Context(), tx, "LEGION-900", "session:architect", 9))
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 7,
			Status: Carry("in_progress"), Parent: Carry(""), Blockers: Carry[[]string](nil), ClaimedBy: "user:alice", ClaimSeq: 7}))
		if got, want := read(tx), (DispatchIssueRow{Key: "LEGION-900", Project: "LEGION", Status: "in_progress", Blockers: []string{}, Seq: 7, ClaimedBy: "session:architect", ClaimSeq: 9, Labels: []string{}}); !reflect.DeepEqual(got, want) {
			t.Fatalf("after a newer claim and an older issue event = %#v, want %#v", got, want)
		}

		must(t, records.PutDispatchClaim(t.Context(), tx, "LEGION-900", "", 8))
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 10,
			Status: Carry("testing"), Parent: Carry(""), Blockers: Carry[[]string](nil)}))
		if got := read(tx); got.ClaimedBy != "session:architect" || got.ClaimSeq != 9 || got.Status != "testing" || got.Seq != 10 {
			t.Fatalf("after an older release and a view without the claim = %#v, want the claim kept and the status moved", got)
		}

		must(t, records.PutDispatchClaim(t.Context(), tx, "LEGION-900", "", 11))
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 12,
			Status: Carry("testing"), Parent: Carry(""), Blockers: Carry[[]string](nil), ClaimSeq: 12}))
		if got := read(tx); got.ClaimedBy != "" || got.ClaimSeq != 12 {
			t.Fatalf("after a release = %#v, want nobody at 12", got)
		}
	})
}

func TestAClaimDeliveredBeforeItsIssuesFirstEventIsKept(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutDispatchClaim(t.Context(), tx, "LEGION-901", "session:s-1", 2))
		rows, err := records.DispatchIssues(t.Context(), tx, "LEGION")
		if err != nil || len(rows) != 0 {
			t.Fatalf("the mirror after a claim of an unmirrored key = %#v, %v; want no row", rows, err)
		}
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-901", Project: "LEGION", Seq: 1,
			Status: Carry("todo"), Parent: Carry(""), Blockers: Carry[[]string](nil), ClaimSeq: 1}))
		rows, err = records.DispatchIssues(t.Context(), tx, "LEGION")
		if want := []DispatchIssueRow{{Key: "LEGION-901", Project: "LEGION", Status: "todo", Blockers: []string{}, Seq: 1, ClaimedBy: "session:s-1", ClaimSeq: 2, Labels: []string{}}}; err != nil || !reflect.DeepEqual(rows, want) {
			t.Fatalf("the mirror after the issue's older first event = %#v, %v; want %#v", rows, err, want)
		}
		must(t, records.PutDispatchClaim(t.Context(), tx, "LEGION-901", "user:alice", 0))
		if rows, err = records.DispatchIssues(t.Context(), tx, "LEGION"); err != nil || rows[0].ClaimSeq != 2 || rows[0].ClaimedBy != "session:s-1" {
			t.Fatalf("the mirror after a claim with no sequence = %#v, %v; want the claim at 2 kept", rows, err)
		}
	})
}

func TestTakingARefillMarkEmptiesOnlyThatProjectsRowsOnce(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	put := func(tx pgx.Tx, key string) {
		t.Helper()
		project, _, _ := strings.Cut(key, "-")
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: key, Project: project, Seq: 1, Status: Carry("todo")}))
	}
	held := func(tx pgx.Tx) []string {
		t.Helper()
		rows, err := tx.Query(t.Context(), `select key from dispatch_issues order by key`)
		must(t, err)
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		must(t, err)
		return keys
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, key := range []string{"LEGION-1", "LEGION-2", "OTHER-1"} {
			put(tx, key)
		}
		removed, refilled, err := records.TakeDispatchRefill(t.Context(), tx, "LEGION", nil)
		must(t, err)
		if refilled || len(removed) != 0 {
			t.Fatalf("a refill of LEGION with no mark = %v, %v; want nothing removed and false", removed, refilled)
		}
		if got, want := held(tx), []string{"LEGION-1", "LEGION-2", "OTHER-1"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the copy after a refill with no mark = %v, want %v", got, want)
		}

		_, err = tx.Exec(t.Context(), `insert into dispatch_issue_refills (project) values ('LEGION'), ('OTHER')`)
		must(t, err)
		removed, refilled, err = records.TakeDispatchRefill(t.Context(), tx, "LEGION", map[string]int64{"LEGION-1": 1, "LEGION-2": 1})
		must(t, err)
		if want := []string{"LEGION-1", "LEGION-2"}; !refilled || !reflect.DeepEqual(removed, want) {
			t.Fatalf("a refill of LEGION with its mark = %v, %v; want %v and true", removed, refilled, want)
		}
		if got, want := held(tx), []string{"OTHER-1"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the copy after LEGION's refill = %v, want %v", got, want)
		}
		rows, err := tx.Query(t.Context(), `select project || ' ' || (refilled_at is not null)::text from dispatch_issue_refills order by project`)
		must(t, err)
		marks, err := pgx.CollectRows(rows, pgx.RowTo[string])
		must(t, err)
		if want := []string{"LEGION true", "OTHER false"}; !reflect.DeepEqual(marks, want) {
			t.Fatalf("the marks, each with whether it is stamped = %q, want %q", marks, want)
		}

		put(tx, "LEGION-3")
		removed, refilled, err = records.TakeDispatchRefill(t.Context(), tx, "LEGION", nil)
		must(t, err)
		if refilled || len(removed) != 0 {
			t.Fatalf("a second refill of LEGION = %v, %v; want nothing removed and false", removed, refilled)
		}
		if got, want := held(tx), []string{"LEGION-3", "OTHER-1"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the copy after a second refill = %v, want %v", got, want)
		}
	})
}

func TestARefillKeepsEachRowANewerReadingWroteAboveTheListedSequence(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	ctx := t.Context()
	inTx(t, st, func(tx pgx.Tx) {
		for key, seq := range map[string]int64{"LEGION-1": 4, "LEGION-2": 2, "LEGION-3": 1, "LEGION-4": 9} {
			must(t, records.PutDispatchIssue(ctx, tx, DispatchReading{Key: key, Project: "LEGION", Seq: seq,
				Status: Carry("done"), CancelledCloseSeq: 3, Applied: true}))
		}
		generation, err := records.BeginDispatchRecovery(ctx, tx, "LEGION", "listing")
		must(t, err)
		must(t, records.StageDispatchRecovery(ctx, tx, generation, []DispatchReading{{Key: "LEGION-1", Seq: 3, Status: Carry("todo")}}))
		must(t, records.PublishDispatchRecovery(ctx, tx, generation))
		_, err = tx.Exec(ctx, `insert into dispatch_issue_refills (project) values ('LEGION')`)
		must(t, err)

		// The listing shows LEGION-1 and LEGION-2 at 2 and LEGION-3 at 1, and does not show LEGION-4.
		removed, refilled, err := records.TakeDispatchRefill(ctx, tx, "LEGION", map[string]int64{"LEGION-1": 2, "LEGION-2": 2, "LEGION-3": 1})
		must(t, err)
		if want := []string{"LEGION-2", "LEGION-3", "LEGION-4"}; !refilled || !reflect.DeepEqual(removed, want) {
			t.Fatalf("LEGION's refill = %v, %v; want %v and true: a row at or below its listed sequence leaves, and so does a row the listing does not show",
				removed, refilled, want)
		}
		kept := func(when string) {
			t.Helper()
			rows, err := records.DispatchIssues(ctx, tx, "LEGION")
			must(t, err)
			var applied int64
			must(t, tx.QueryRow(ctx, `select applied_seq from dispatch_issues where key = 'LEGION-1'`).Scan(&applied))
			if len(rows) != 1 || rows[0].Key != "LEGION-1" || rows[0].Seq != 4 || rows[0].Status != "done" || rows[0].CancelledCloseSeq != 3 || applied != 4 {
				t.Fatalf("LEGION's copy %s = %+v, LEGION-1 applied at %d; want only LEGION-1, done at 4, cancelled at 3 and applied at 4: a reading newer than the listing wrote it",
					when, rows, applied)
			}
		}
		kept("after its refill")
		must(t, records.PutDispatchIssues(ctx, tx, []DispatchReading{{Key: "LEGION-1", Project: "LEGION", Seq: 2, Status: Carry("done")}}))
		kept("after the listing's older reading")
	})
}

func TestARefillDiscardsItsProjectsRecoveryGenerationsAndNoOtherProjects(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	ctx := t.Context()
	publish := func(tx pgx.Tx, project, key string) int64 {
		t.Helper()
		generation, err := records.BeginDispatchRecovery(ctx, tx, project, "listing")
		must(t, err)
		must(t, records.StageDispatchRecovery(ctx, tx, generation, []DispatchReading{{Key: key, Seq: 7, Status: Carry("todo"), Parent: Carry(project + "-OLD")}}))
		must(t, records.PublishDispatchRecovery(ctx, tx, generation))
		return generation
	}
	mirrored := func(tx pgx.Tx, project string) []string {
		t.Helper()
		rows, err := records.DispatchIssues(ctx, tx, project)
		must(t, err)
		keys := []string{}
		for _, row := range rows {
			keys = append(keys, row.Key)
		}
		return keys
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutDispatchIssue(ctx, tx, DispatchReading{Key: "LEGION-1", Project: "LEGION", Seq: 5, Status: Carry("todo")}))
		publish(tx, "LEGION", "LEGION-9")
		other := publish(tx, "OTHER", "OTHER-9")
		if got, want := mirrored(tx, "LEGION"), []string{"LEGION-1", "LEGION-9"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("LEGION's copy before its refill = %v, want %v: the published generation shows its reading", got, want)
		}
		_, err := tx.Exec(ctx, `insert into dispatch_issue_refills (project) values ('LEGION')`)
		must(t, err)
		removed, refilled, err := records.TakeDispatchRefill(ctx, tx, "LEGION", map[string]int64{"LEGION-1": 5, "LEGION-9": 7})
		must(t, err)
		if want := []string{"LEGION-1", "LEGION-9"}; !refilled || !reflect.DeepEqual(removed, want) {
			t.Fatalf("LEGION's refill = %v, %v; want %v and true: the base row and the published reading both leave", removed, refilled, want)
		}
		if got := mirrored(tx, "LEGION"); len(got) != 0 {
			t.Fatalf("LEGION's copy after its refill = %v, want it empty until the listing writes it", got)
		}
		for {
			reclaimed, err := records.ReclaimDispatchRecovery(ctx, tx, "LEGION", 1)
			must(t, err)
			if !reclaimed {
				break
			}
		}
		if got := mirrored(tx, "LEGION"); len(got) != 0 {
			t.Fatalf("LEGION's copy after the reclaim of its recovery = %v, want it empty: no fold writes back a reading the refill replaced", got)
		}
		if got, want := mirrored(tx, "OTHER"), []string{"OTHER-9"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("OTHER's copy after LEGION's refill = %v, want %v", got, want)
		}
		var state string
		must(t, tx.QueryRow(ctx, `select state from dispatch_recovery_generations where id = $1`, other).Scan(&state))
		if state != "published" {
			t.Fatalf("OTHER's recovery generation after LEGION's refill is %q, want published", state)
		}
	})
}

func TestTheCopyIndexesItsParentColumn(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		type index struct {
			Definition string
			OnParent   bool
		}
		rows, err := tx.Query(t.Context(), `select pg_get_indexdef(i.indexrelid), coalesce(a.attname = 'parent', false)
			from pg_index i left join pg_attribute a on a.attrelid = i.indrelid and a.attnum = i.indkey[0]
			where i.indrelid = 'dispatch_issues'::regclass order by 1`)
		must(t, err)
		indexes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[index])
		must(t, err)
		var onParent []string
		for _, found := range indexes {
			if found.OnParent {
				onParent = append(onParent, found.Definition)
			}
		}
		if len(onParent) != 1 {
			t.Fatalf("indexes of dispatch_issues whose first key column is parent = %q, want one; the table's indexes are %+v", onParent, indexes)
		}
		t.Logf("the copy's index on its parent column: %s", onParent[0])
	})
}
