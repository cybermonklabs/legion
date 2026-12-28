package main

import (
	"cmp"
	"maps"
	"slices"
)

// rewritten is a row that one transaction wrote in other steps on the two sides, at a request where each
// row ends with the same values, the events are the same in the same order and the answers are the same.
// Base and Head are how often each side wrote it.
type rewritten struct {
	Request    int
	Table      string
	Base, Head int
}

// ends answers the changes with those that one transaction made to one row as one change, from the row as
// it was to the row as the transaction left it. Of each row that a transaction left as it was, it answers
// by table how often it was written instead.
func ends(shapes map[string]tableShape, changes []change) ([]change, map[string][]int) {
	type rowOf struct{ xact, table, key string }
	var ended []change
	last := map[rowOf]int{}
	for _, written := range changes {
		key := shapes[written.Table].Key
		if written.Op == "TRUNCATE" {
			clear(last)
		}
		if written.Op == "TRUNCATE" || written.Xact == "" || len(key) == 0 {
			ended = append(ended, written)
			continue
		}
		before := written.Old
		if written.Op == "INSERT" {
			before = written.New
		}
		from := rowOf{written.Xact, written.Table, identityOf(key, before)}
		at, again := last[from]
		if !again {
			at = len(ended)
			ended = append(ended, change{Table: written.Table, Xact: written.Xact, Old: written.Old})
		}
		delete(last, from)
		last[rowOf{written.Xact, written.Table, identityOf(key, image(written))}] = at
		row := &ended[at]
		row.steps, row.New = append(row.steps, written), written.New
		switch {
		case row.New == nil:
			row.Op = "DELETE"
		case row.Old == nil:
			row.Op = "INSERT"
		default:
			row.Op = "UPDATE"
		}
	}
	undone := map[string][]int{}
	return slices.DeleteFunc(ended, func(row change) bool {
		left := len(row.steps) > 1 && render(row.Old) == render(row.New)
		if _, out := leftOutTables[row.Table]; left && !out {
			undone[row.Table] = append(undone[row.Table], len(row.steps))
		}
		return left
	}), undone
}

// steppedOtherwise answers each row that the two sides' transactions wrote in other steps, of rows that pair
// by how they end.
func (c *comparer) steppedOtherwise(at int, pairings []*pairing, undone [2]map[string][]int) []rewritten {
	var found []rewritten
	for _, p := range pairings {
		for l, r := range p.pair {
			if r < 0 {
				continue
			}
			left, right := p.left[l].steps, p.right[r].steps
			if !slices.EqualFunc(left, right, func(l, r change) bool { return l.Op == r.Op && c.score(p.shape, l, r) == 0 }) {
				found = append(found, rewritten{Request: at, Table: p.table, Base: len(left), Head: len(right)})
			}
		}
	}
	tables := maps.Clone(undone[base])
	maps.Copy(tables, undone[head])
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		left, right := slices.Sorted(slices.Values(undone[base][table])), slices.Sorted(slices.Values(undone[head][table]))
		for k := range max(len(left), len(right)) {
			row := rewritten{Request: at, Table: table}
			if k < len(left) {
				row.Base = left[k]
			}
			if k < len(right) {
				row.Head = right[k]
			}
			if row.Base != row.Head {
				found = append(found, row)
			}
		}
	}
	return found
}

// rewriteCount is how many rows of a table, at how many requests of a route, the two sides wrote in other
// steps.
type rewriteCount struct {
	Route    string `json:"route"`
	Table    string `json:"table"`
	Base     int    `json:"base"`
	Head     int    `json:"head"`
	Rows     int    `json:"rows"`
	Requests int    `json:"requests"`
	First    int    `json:"first"`
}

func countRewritten(run *runLog) []rewriteCount {
	counts := map[rewriteCount]*rewriteCount{}
	seen := map[rewriteCount]int{}
	for _, row := range run.Rewritten {
		of := rewriteCount{Table: row.Table, Base: row.Base, Head: row.Head}
		if row.Request >= 0 && row.Request < len(run.Requests) {
			of.Route = run.Requests[row.Request].Mount
		}
		if counts[of] == nil {
			first := of
			first.First = row.Request
			counts[of], seen[of] = &first, -1
		}
		counts[of].Rows++
		if seen[of] != row.Request {
			counts[of].Requests++
			seen[of] = row.Request
		}
	}
	var listed []rewriteCount
	for _, count := range counts {
		listed = append(listed, *count)
	}
	slices.SortFunc(listed, func(a, b rewriteCount) int {
		return cmp.Or(cmp.Compare(a.Table, b.Table), cmp.Compare(a.First, b.First), cmp.Compare(a.Base, b.Base), cmp.Compare(a.Head, b.Head))
	})
	return listed
}
