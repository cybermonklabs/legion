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
	case "eligible":
		var eligible *bool
		if err := tx.QueryRow(t.Context(), query, key).Scan(&eligible, &seq); err != nil {
			t.Fatalf("read the %s of %s: %v", value, key, err)
		}
		if eligible == nil {
			return copied{nil, seq}
		}
		return copied{*eligible, seq}
	case "labels":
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
		{value: "eligible", carry: func(r *DispatchReading, v any) { r.Eligible = Carry(v.(bool)) },
			v1: true, v2: false, none: false},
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
						Eligible: Carry(false), Labels: Carry([]string{"design"}), Rank: Carry("z0")}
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
			Status: Carry("todo"), Parent: Carry("LEGION-800"), Eligible: Carry(false)}))
		holdsValues(t, tx, "LEGION-900", "a reading at 100 carrying the status, the parent and the eligibility", map[string]copied{
			"labels": {[]string{}, 0}, "rank": {"", 0}})

		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 100,
			Status: Carry("in_progress"), Parent: Carry("LEGION-802"), Eligible: Carry(true),
			Labels: Carry([]string{"legion"}), Rank: Carry("a0")}))
		holdsValues(t, tx, "LEGION-900", "a reading at 100 carrying every value", map[string]copied{
			"labels": {[]string{"legion"}, 100}, "rank": {"a0", 100},
			"status": {"todo", 100}, "parent": {"LEGION-800", 100}, "eligible": {false, 100}})

		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-910", Project: "LEGION", Seq: 50,
			Eligible: Carry(false)}))
		holdsValues(t, tx, "LEGION-910", "a reading at 50 carrying the eligibility of a new key", map[string]copied{
			"status": {"", 0}, "eligible": {false, 50}})
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-910", Project: "LEGION", Seq: 50,
			Status: Carry("todo")}))
		holdsValues(t, tx, "LEGION-910", "a reading at 50 carrying the status", map[string]copied{
			"status": {"todo", 50}, "eligible": {false, 50}})

		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-920", Project: "LEGION", Seq: 50,
			Status: Carry("todo")}))
		holdsValues(t, tx, "LEGION-920", "a reading at 50 that does not report the eligibility", map[string]copied{
			"status": {"todo", 50}, "eligible": {nil, 0}})
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-920", Project: "LEGION", Seq: 50,
			Eligible: Carry(true)}))
		holdsValues(t, tx, "LEGION-920", "a reading at 50 reporting it eligible", map[string]copied{
			"status": {"todo", 50}, "eligible": {true, 50}})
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
			Status: Carry("in_progress"), Parent: Carry(""), Eligible: Carry(true)}))
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "OTHR-5", Project: "OTHR", Seq: 3,
			Status: Carry("in_progress"), Parent: Carry("LEGION-1"), Eligible: Carry(true)}))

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
				Eligible: Carry(true), Labels: Carry([]string{"legion"}), Rank: Carry("a0")},
			{Key: "LEGION-900", Project: "LEGION", Seq: 200, Status: Carry("in_progress"),
				Eligible: Carry(false), Labels: Carry([]string{"legion", "urgent"}), Rank: Carry("b0")},
			{Key: "LEGION-900", Project: "LEGION", Seq: 150, Status: Carry("done"), Parent: Carry("LEGION-802"),
				Eligible: Carry(true), Labels: Carry([]string{"design"}), Rank: Carry("c0")},
		} {
			must(t, records.PutDispatchIssue(t.Context(), tx, reading))
		}
		holdsValues(t, tx, "LEGION-900", "readings at 100, 200 without the parent, and 150", map[string]copied{
			"parent": {"LEGION-802", 150}, "status": {"in_progress", 200}, "eligible": {false, 200},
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
				Eligible: Carry(true), Labels: Carry([]string{"legion"}), Rank: Carry("a0"), Applied: applied}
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
			Status: Carry("todo"), Parent: Carry(""), Eligible: Carry(false)}))

		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 7,
			Status: Carry("in_progress"), Parent: Carry(""), Eligible: Carry(true)}))
		rows, err := records.DispatchIssues(t.Context(), tx, "LEGION")
		if err != nil {
			t.Fatalf("list the mirror: %v", err)
		}
		want := []DispatchIssueRow{{Key: "LEGION-900", Project: "LEGION", Status: "in_progress", Eligible: new(true), Seq: 7, Labels: []string{}}}
		if !reflect.DeepEqual(rows, want) {
			t.Fatalf("after the newer observation the mirror = %#v, want %#v", rows, want)
		}

		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 4,
			Status: Carry("backlog"), Parent: Carry(""), Eligible: Carry(false)}))
		rows, err = records.DispatchIssues(t.Context(), tx, "LEGION")
		if err != nil {
			t.Fatalf("list the mirror: %v", err)
		}
		if !reflect.DeepEqual(rows, want) {
			t.Fatalf("after the older observation the mirror = %#v, want the fresher row %#v", rows, want)
		}
	})
}

func TestAZeroSequenceReadingWritesOnlyAKeyWithNoRow(t *testing.T) {
	t.Parallel()
	records := NewStore()
	t.Run("a key with no row gets one that any reading replaces", func(t *testing.T) {
		inTx(t, migratedStore(t), func(tx pgx.Tx) {
			must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION",
				Status: Carry("todo"), Parent: Carry(""), Eligible: Carry(true)}))
			rows, err := records.DispatchIssues(t.Context(), tx, "LEGION")
			if err != nil {
				t.Fatalf("list the mirror: %v", err)
			}
			want := []DispatchIssueRow{{Key: "LEGION-900", Project: "LEGION", Status: "todo", Eligible: new(true), Labels: []string{}}}
			if !reflect.DeepEqual(rows, want) {
				t.Fatalf("a zero-sequence reading of an unmirrored key left %#v, want %#v: a key the copy holds no row of reads as "+
					"not reported, which holds it (R48), so a reading without a sequence must still give it Dispatch's answer", rows, want)
			}
			holdsValues(t, tx, "LEGION-900", "a zero-sequence reading", map[string]copied{"status": {"todo", 0}, "eligible": {true, 0}})
			must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 1,
				Eligible: Carry(false)}))
			holdsValues(t, tx, "LEGION-900", "a reading at 1", map[string]copied{"status": {"todo", 0}, "eligible": {false, 1}})
		})
	})
	t.Run("a row that exists keeps its values", func(t *testing.T) {
		inTx(t, migratedStore(t), func(tx pgx.Tx) {
			must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 6,
				Status: Carry("in_progress"), Parent: Carry(""), Eligible: Carry(false)}))
			must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION",
				Status: Carry("done"), Parent: Carry(""), Eligible: Carry(true)}))
			rows, err := records.DispatchIssues(t.Context(), tx, "LEGION")
			if err != nil {
				t.Fatalf("list the mirror: %v", err)
			}
			want := []DispatchIssueRow{{Key: "LEGION-900", Project: "LEGION", Status: "in_progress", Eligible: new(false), Seq: 6, Labels: []string{}}}
			if !reflect.DeepEqual(rows, want) {
				t.Fatalf("a zero-sequence write over a mirrored key left %#v, want it untouched as %#v", rows, want)
			}
		})
	})
	t.Run("a value no reading wrote stays unwritten", func(t *testing.T) {
		inTx(t, migratedStore(t), func(tx pgx.Tx) {
			must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 6,
				Status: Carry("in_progress"), Parent: Carry("LEGION-800"), Eligible: Carry(false)}))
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
			{Key: "LEGION-902", Project: "LEGION", Seq: 2, Status: Carry("todo"), Parent: Carry(""), Eligible: Carry(false)},
			{Key: "LEGION-901", Project: "LEGION", Seq: 1, Status: Carry("done"), Parent: Carry(""), Eligible: Carry(true)},
			{Key: "INFRA-7", Project: "INFRA", Seq: 3, Status: Carry("todo"), Parent: Carry(""), Eligible: Carry(true)},
		} {
			must(t, records.PutDispatchIssue(t.Context(), tx, reading))
		}
		rows, err := records.DispatchIssues(t.Context(), tx, "LEGION")
		if err != nil {
			t.Fatalf("list the mirror: %v", err)
		}
		want := []DispatchIssueRow{
			{Key: "LEGION-901", Project: "LEGION", Status: "done", Eligible: new(true), Seq: 1, Labels: []string{}},
			{Key: "LEGION-902", Project: "LEGION", Status: "todo", Eligible: new(false), Seq: 2, Labels: []string{}},
		}
		if !reflect.DeepEqual(rows, want) {
			t.Fatalf("the mirror of LEGION = %#v, want %#v", rows, want)
		}
	})
}

func TestPutRankOrderTakesOnlyANewerRevision(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	const unplaced = -1
	places := func(rows []DispatchIssueRow) map[string]int {
		got := make(map[string]int, len(rows))
		for _, row := range rows {
			got[row.Key] = unplaced
			if row.Placed {
				got[row.Key] = row.Place
			}
		}
		return got
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, key := range []string{"LEGION-1", "LEGION-2", "LEGION-3", "OTHER-1"} {
			project, _, _ := strings.Cut(key, "-")
			must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: key, Project: project, Seq: 1,
				Status: Carry("todo"), Eligible: Carry(true)}))
		}
		must(t, records.PutRankOrder(t.Context(), tx, "OTHER", 4, []string{"OTHER-1"}))
		holds := func(after string, want map[string]int) {
			t.Helper()
			rows, err := records.DispatchIssues(t.Context(), tx, "LEGION")
			must(t, err)
			if got := places(rows); !reflect.DeepEqual(got, want) {
				t.Fatalf("after %s the places of LEGION = %v, want %v", after, got, want)
			}
		}
		committed := map[string]int{"LEGION-3": 0, "LEGION-1": 1, "LEGION-2": 2}
		must(t, records.PutRankOrder(t.Context(), tx, "LEGION", 5, []string{"LEGION-3", "LEGION-1", "LEGION-2"}))
		holds("the order at revision 5", committed)
		must(t, records.PutRankOrder(t.Context(), tx, "LEGION", 4, []string{"LEGION-2", "LEGION-1"}))
		holds("an older order at revision 4", committed)
		must(t, records.PutRankOrder(t.Context(), tx, "LEGION", 5, []string{"LEGION-1", "LEGION-2"}))
		holds("another order at the same revision 5", committed)
		newest := map[string]int{"LEGION-1": 0, "LEGION-4": 1, "LEGION-3": 2, "LEGION-2": unplaced}
		must(t, records.PutRankOrder(t.Context(), tx, "LEGION", 6, []string{"LEGION-1", "LEGION-4", "LEGION-3"}))
		holds("a newer order at revision 6 that drops LEGION-2 and names LEGION-4, which the mirror holds no row of", newest)
		must(t, records.PutRankOrder(t.Context(), tx, "LEGION", 5, []string{"LEGION-7", "LEGION-1", "LEGION-4", "LEGION-3"}))
		holds("an older order at revision 5 that names LEGION-7, which the mirror holds no row of: Dispatch commits the order "+
			"whole, so the newest order of the project fences every key, not only the keys that have rows", newest)
		other, err := records.DispatchIssuesOf(t.Context(), tx, []string{"OTHER-1"})
		must(t, err)
		if got := places(other); !reflect.DeepEqual(got, map[string]int{"OTHER-1": 0}) {
			t.Fatalf("after LEGION's orders the place of OTHER-1 = %v, want 0, the place OTHER's own order gave it", got)
		}
	})
}

func TestRankOrderRevisionIsTheNewestOrderTheMirrorTookForTheProject(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		revision := func(project string, want int64, after string) {
			t.Helper()
			got, err := records.RankOrderRevision(t.Context(), tx, project)
			must(t, err)
			if got != want {
				t.Fatalf("after %s the committed order revision of %s = %d, want %d", after, project, got, want)
			}
		}
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-1", Project: "LEGION", Seq: 1,
			Status: Carry("todo"), Eligible: Carry(true)}))
		revision("LEGION", 0, "a report and no order")
		must(t, records.PutRankOrder(t.Context(), tx, "OTHER", 9, []string{"OTHER-1"}))
		revision("LEGION", 0, "another project's order at revision 9")
		must(t, records.PutRankOrder(t.Context(), tx, "LEGION", 5, []string{"LEGION-1"}))
		revision("LEGION", 5, "the order at revision 5")
		must(t, records.PutRankOrder(t.Context(), tx, "LEGION", 4, []string{"LEGION-1"}))
		revision("LEGION", 5, "an older order at revision 4")
		must(t, records.PutRankOrder(t.Context(), tx, "LEGION", 6, []string{}))
		revision("LEGION", 6, "an empty order at revision 6, which unplaces LEGION-1")
		revision("OTHER", 9, "LEGION's orders")
		must(t, records.PutRankOrder(t.Context(), tx, "EMPTY", 3, []string{}))
		revision("EMPTY", 3, "an empty order at revision 3 of a project the mirror holds no row of: the revision fences "+
			"older orders of the project even where no key is placed")
		must(t, records.PutRankOrder(t.Context(), tx, "EMPTY", 2, []string{"EMPTY-1"}))
		revision("EMPTY", 3, "an older order at revision 2 that places a key")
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
			Status: Carry("todo"), Parent: Carry(""), Eligible: Carry(true), ClaimedBy: "user:alice", ClaimSeq: 5}))
		if got, want := read(tx), (DispatchIssueRow{Key: "LEGION-900", Project: "LEGION", Status: "todo", Eligible: new(true), Seq: 5, ClaimedBy: "user:alice", ClaimSeq: 5, Labels: []string{}}); !reflect.DeepEqual(got, want) {
			t.Fatalf("first observation = %#v, want %#v", got, want)
		}

		must(t, records.PutDispatchClaim(t.Context(), tx, "LEGION-900", "session:architect", 9))
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 7,
			Status: Carry("in_progress"), Parent: Carry(""), Eligible: Carry(true), ClaimedBy: "user:alice", ClaimSeq: 7}))
		if got, want := read(tx), (DispatchIssueRow{Key: "LEGION-900", Project: "LEGION", Status: "in_progress", Eligible: new(true), Seq: 7, ClaimedBy: "session:architect", ClaimSeq: 9, Labels: []string{}}); !reflect.DeepEqual(got, want) {
			t.Fatalf("after a newer claim and an older issue event = %#v, want %#v", got, want)
		}

		must(t, records.PutDispatchClaim(t.Context(), tx, "LEGION-900", "", 8))
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 10,
			Status: Carry("testing"), Parent: Carry(""), Eligible: Carry(true)}))
		if got := read(tx); got.ClaimedBy != "session:architect" || got.ClaimSeq != 9 || got.Status != "testing" || got.Seq != 10 {
			t.Fatalf("after an older release and a view without the claim = %#v, want the claim kept and the status moved", got)
		}

		must(t, records.PutDispatchClaim(t.Context(), tx, "LEGION-900", "", 11))
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: "LEGION-900", Project: "LEGION", Seq: 12,
			Status: Carry("testing"), Parent: Carry(""), Eligible: Carry(true), ClaimSeq: 12}))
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
			Status: Carry("todo"), Parent: Carry(""), Eligible: Carry(true), ClaimSeq: 1}))
		rows, err = records.DispatchIssues(t.Context(), tx, "LEGION")
		if want := []DispatchIssueRow{{Key: "LEGION-901", Project: "LEGION", Status: "todo", Eligible: new(true), Seq: 1, ClaimedBy: "session:s-1", ClaimSeq: 2, Labels: []string{}}}; err != nil || !reflect.DeepEqual(rows, want) {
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
		removed, refilled, err := records.TakeDispatchRefill(t.Context(), tx, "LEGION")
		must(t, err)
		if refilled || len(removed) != 0 {
			t.Fatalf("a refill of LEGION with no mark = %v, %v; want nothing removed and false", removed, refilled)
		}
		if got, want := held(tx), []string{"LEGION-1", "LEGION-2", "OTHER-1"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the copy after a refill with no mark = %v, want %v", got, want)
		}

		_, err = tx.Exec(t.Context(), `insert into dispatch_issue_refills (project) values ('LEGION'), ('OTHER')`)
		must(t, err)
		removed, refilled, err = records.TakeDispatchRefill(t.Context(), tx, "LEGION")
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
		removed, refilled, err = records.TakeDispatchRefill(t.Context(), tx, "LEGION")
		must(t, err)
		if refilled || len(removed) != 0 {
			t.Fatalf("a second refill of LEGION = %v, %v; want nothing removed and false", removed, refilled)
		}
		if got, want := held(tx), []string{"LEGION-3", "OTHER-1"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the copy after a second refill = %v, want %v", got, want)
		}

		must(t, records.PutRankOrder(t.Context(), tx, "OTHER", 4, []string{"OTHER-1"}))
		must(t, records.PutRankOrder(t.Context(), tx, "LEGION", 7, []string{"LEGION-3"}))
		_, err = tx.Exec(t.Context(), `update dispatch_issue_refills set refilled_at = null where project = 'LEGION'`)
		must(t, err)
		removed, refilled, err = records.TakeDispatchRefill(t.Context(), tx, "LEGION")
		must(t, err)
		if want := []string{"LEGION-3"}; !refilled || !reflect.DeepEqual(removed, want) {
			t.Fatalf("a refill of LEGION marked again = %v, %v; want %v and true", removed, refilled, want)
		}
		for project, want := range map[string]int64{"LEGION": 0, "OTHER": 4} {
			if got, err := records.RankOrderRevision(t.Context(), tx, project); err != nil || got != want {
				t.Fatalf("after LEGION's refill the order revision of %s = %d, %v; want %d: the refill empties the project's copy, "+
					"the revision of its places with it", project, got, err, want)
			}
		}
		must(t, records.PutRankOrder(t.Context(), tx, "LEGION", 7, []string{"LEGION-3"}))
		rows, err = tx.Query(t.Context(), `select key from dispatch_issues where order_place = 0 and project = 'LEGION'`)
		must(t, err)
		if placed, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !reflect.DeepEqual(placed, []string{"LEGION-3"}) {
			t.Fatalf("after the refill the order at revision 7 placed %v, %v; want LEGION-3 first: the boot that refills takes "+
				"the order at the revision it held before", placed, err)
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
