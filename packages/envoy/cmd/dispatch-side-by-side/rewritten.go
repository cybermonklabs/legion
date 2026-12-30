package main

import (
	"cmp"
	"slices"
)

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
