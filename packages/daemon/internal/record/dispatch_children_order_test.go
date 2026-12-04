package record

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/issuestatus"
)

// putChild writes one child of parent into the mirror, in project LEGION, with the rank Dispatch
// shows it at.
func putChild(t *testing.T, records *Postgres, tx pgx.Tx, seq int64, key, parent, status, rank string) {
	t.Helper()
	must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: key, Project: "LEGION", Seq: seq,
		Status: Carry(status), Parent: Carry(parent), Blockers: Carry[[]string](nil), Rank: Carry(rank)}))
}

// A parent's children come back in the order `dispatch issues --parent` lists them: by status, in
// the order of Dispatch's lifecycle (issuestatus.Order), then by rank, compared as bytes, then by
// key. The phase-ended message, the awaiting-children notice and the children-first notice name
// the open children in the order they come back in, so a person who reads Dispatch's list beside
// one of them finds the same order.
//
// Thirty children of one parent hold statuses from five places in the lifecycle and ranks that
// run out of key order, and two of them, of one status, hold one rank; a child of another project
// stands among them; a second parent's children are read in the same call, and each parent's own
// come back in that order.
func TestDispatchChildrenComeInDispatchsListingOrder(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()

	type child struct{ key, status, rank string }
	statuses := []string{"todo", "backlog", "in_progress", "icebox", "triage"}
	// Dispatch writes a rank in base-62 digits and compares it as bytes: the digits, then the
	// capitals, then the small letters. Each child's rank is one digit of that alphabet, seven
	// places on from the last child's, so the ranks run out of key order and take digits,
	// capitals and small letters in turn.
	const digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	var children []child
	for i := range 30 {
		children = append(children, child{
			key:    fmt.Sprintf("LEGION-%d", 901+i),
			status: statuses[i%5],
			rank:   string(digits[(i*7)%len(digits)]),
		})
	}
	// LEGION-911 and LEGION-926 are both in todo, and now both at one rank: only their keys tell
	// them apart.
	children[25].rank = children[10].rank
	other := []child{
		{"LEGION-951", "todo", "m"},
		{"LEGION-952", "backlog", "z"},
		{"LEGION-953", "backlog", "B"},
		{"LEGION-954", "triage", "z"},
	}
	// INFRA-1, a child of another project, holds the status and the rank of LEGION-901, so only
	// their keys tell them apart.
	foreign := child{"INFRA-1", "todo", "0"}

	inTx(t, st, func(tx pgx.Tx) {
		seq := int64(100)
		for _, c := range children {
			seq++
			putChild(t, records, tx, seq, c.key, "LEGION-800", c.status, c.rank)
		}
		for _, c := range other {
			seq++
			putChild(t, records, tx, seq, c.key, "LEGION-801", c.status, c.rank)
		}
		// A child of another project under LEGION-800 is a child of it as well, in the same order:
		// Dispatch takes a parent of any project.
		must(t, records.PutDispatchIssue(t.Context(), tx, DispatchReading{Key: foreign.key, Project: "INFRA", Seq: 200,
			Status: Carry(foreign.status), Parent: Carry("LEGION-800"), Blockers: Carry[[]string](nil), Rank: Carry(foreign.rank)}))

		got, err := records.DispatchChildren(t.Context(), tx, []string{"LEGION-800", "LEGION-801"})
		if err != nil {
			t.Fatalf("read the children of LEGION-800 and LEGION-801: %v", err)
		}
		describe := func(rows []DispatchIssueRow) []string {
			named := make([]string, len(rows))
			for i, row := range rows {
				named[i] = fmt.Sprintf("%s %s %s", row.Key, row.Status, row.Rank)
			}
			return named
		}

		order := func(a, b child) int {
			return cmp.Or(
				cmp.Compare(slices.Index(issuestatus.Order, a.status), slices.Index(issuestatus.Order, b.status)),
				strings.Compare(a.rank, b.rank),
				strings.Compare(a.key, b.key))
		}
		for parent, listed := range map[string][]child{"LEGION-800": append(slices.Clone(children), foreign), "LEGION-801": other} {
			want := slices.Clone(listed)
			slices.SortFunc(want, order)
			wantNamed := make([]string, len(want))
			for i, c := range want {
				wantNamed[i] = fmt.Sprintf("%s %s %s", c.key, c.status, c.rank)
			}
			if gotNamed := describe(got[parent]); !slices.Equal(gotNamed, wantNamed) {
				t.Errorf("the children of %s come back (key, status, rank)\n  %q\nwant, by status, rank and key,\n  %q", parent, gotNamed, wantNamed)
			}
		}

		// What the order above does not say by itself, each from the rows read: the statuses run
		// in the lifecycle's order, one group after the other,
		var groups []string
		for _, row := range got["LEGION-800"] {
			groups = append(groups, row.Status)
		}
		if groups = slices.Compact(groups); !slices.Equal(groups, []string{"triage", "icebox", "backlog", "todo", "in_progress"}) {
			t.Errorf("the statuses of LEGION-800's children run %q, want triage, icebox, backlog, todo, in_progress, each once", groups)
		}
		// the two children at one rank in todo stand next to each other, in key order,
		keys := make([]string, len(got["LEGION-800"]))
		for i, row := range got["LEGION-800"] {
			keys[i] = row.Key
		}
		first := slices.Index(keys, "LEGION-911")
		if first < 0 || first+1 >= len(keys) || keys[first+1] != "LEGION-926" {
			t.Errorf("LEGION-911 and LEGION-926 hold one rank in todo, and want to stand in that order, one after the other; the keys read %q", keys)
		}
		// and the fixture's keys are not in key order, or this test would pass on key order alone.
		if slices.IsSorted(keys) {
			t.Errorf("the children of LEGION-800 come back in key order %q, which this test's ranks and statuses are written to differ from", keys)
		}
	})
}

// A status the lifecycle does not list sorts after every status it does: the mirror holds the
// status text Dispatch showed, so one a later Dispatch adds is read before this daemon knows it,
// and its child keeps the last place whatever its rank and key.
func TestDispatchChildrenPutAStatusOutsideTheLifecycleLast(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		putChild(t, records, tx, 1, "LEGION-901", "LEGION-800", "in_review", "0")
		putChild(t, records, tx, 2, "LEGION-902", "LEGION-800", "done", "z")
		putChild(t, records, tx, 3, "LEGION-903", "LEGION-800", "todo", "z")
		got, err := records.DispatchChildren(t.Context(), tx, []string{"LEGION-800"})
		if err != nil {
			t.Fatalf("read the children of LEGION-800: %v", err)
		}
		var keys []string
		for _, row := range got["LEGION-800"] {
			keys = append(keys, row.Key)
		}
		if want := []string{"LEGION-903", "LEGION-902", "LEGION-901"}; !slices.Equal(keys, want) {
			t.Errorf("the children of LEGION-800 come back %q, want %q: todo, done, then in_review, which the lifecycle does not list", keys, want)
		}
	})
}
