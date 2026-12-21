//go:build leancopy

package plan

import (
	"cmp"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/plan/waitslean"
)

func TestPlanWaitsAgreeWithLean(t *testing.T) {
	if !leanlink.Available {
		t.Fatal("no Lean archive is linked; run the plan-waits entry with cgo")
	}
	for _, tc := range waitCases() {
		p := planOf(t, 1, tc.blocks...)
		needs := indexedNeeds(p.Tasks)
		if len(cycles(p.Tasks, needs)) != 0 {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			steps := fixtureWaitSteps(p)
			input := resolveWaits(p.Tasks, needs, steps)
			graph := newWaitGraph(p.Tasks, needs, input)
			encoded := encodeWaitInput(p.Tasks, needs, input)
			answer, err := waitslean.Copy.RoundTrip(0, encoded)
			if err != nil {
				t.Fatal(err)
			}
			r := leancodec.NewReader(answer)
			acyclic := r.Bool()
			rows := leancodec.ReadList(r, func(r *leancodec.Reader) waitRank {
				return waitRank{id: r.String(), kind: r.String(), place: r.Int64(), rank: r.Int64()}
			})
			if err := r.Done(); err != nil {
				t.Fatal(err)
			}
			wantAcyclic := len(SelectedWaitRefusals(p.Tasks, steps)) == 0
			if acyclic != wantAcyclic {
				t.Fatalf("Lean says acyclic=%t, Go admission says acyclic=%t", acyclic, wantAcyclic)
			}
			if !acyclic {
				if len(rows) != 0 {
					t.Fatalf("the cyclic graph got a rank certificate: %+v", rows)
				}
				return
			}
			if err := checkWaitRanks(graph, rows); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func encodeWaitInput(tasks []Task, needs [][]int, input []waitInputTask) []byte {
	var w leancodec.Writer
	order := make([]int, len(tasks))
	for i := range tasks {
		order[i] = i
	}
	slices.SortFunc(order, func(i, j int) int { return cmp.Compare(tasks[i].ID, tasks[j].ID) })
	putIDs := func(indices []int) {
		ids := make([]string, 0, len(indices))
		for _, i := range indices {
			ids = append(ids, tasks[i].ID)
		}
		slices.Sort(ids)
		w.Len(len(ids))
		for _, id := range ids {
			w.String(id)
		}
	}
	w.Len(len(order))
	for _, i := range order {
		in := input[i]
		w.String(tasks[i].ID)
		w.Bool(in.merges)
		w.String(tasks[i].PartOf)
		putIDs(needs[i])
		groups := 0
		for from := 0; from < len(in.line); from = in.groupEnd(from) {
			groups++
		}
		w.Len(groups)
		for from := 0; from < len(in.line); {
			to := in.groupEnd(from)
			w.Len(to - from)
			for p := from; p < to; p++ {
				w.Int64(int64(p + 1))
				putIDs(in.reportTargets(p))
			}
			from = to
		}
	}
	return w.Bytes()
}

type waitRank struct {
	id, kind    string
	place, rank int64
}

func checkWaitRanks(g waitGraph, rows []waitRank) error {
	kinds := [...]string{"start", "report", "last_pass", "finish", "merge"}
	visible := make([]int, 0, len(g.events))
	for v, event := range g.events {
		if event.kind < waitGroup {
			visible = append(visible, v)
		}
	}
	slices.SortFunc(visible, func(a, b int) int {
		if g.before(g.events[a], g.events[b]) {
			return -1
		}
		if g.before(g.events[b], g.events[a]) {
			return 1
		}
		return 0
	})
	if len(rows) != len(visible) {
		return fmt.Errorf("Lean gave %d ranks for %d visible Go wait events", len(rows), len(visible))
	}
	ranks := make([]int64, len(g.events))
	for i, v := range visible {
		e := g.events[v]
		r := rows[i]
		if r.id != g.tasks[e.task].ID || r.kind != kinds[e.kind] || r.place != int64(e.step) || r.rank < 0 {
			return fmt.Errorf("Lean rank row %d = %+v; want %s %s %d with a nonnegative rank", i, r, g.tasks[e.task].ID, kinds[e.kind], e.step)
		}
		ranks[v] = r.rank
	}
	// The Go graph factors some edges through group nodes. Compare the greatest visible
	// predecessor reached through those nodes, with no extra rank for a synthetic vertex.
	done := make([]bool, len(g.events))
	var prerequisite func(v int) int64
	prerequisite = func(v int) int64 {
		if g.events[v].kind < waitGroup || done[v] {
			return ranks[v]
		}
		rank := int64(-1)
		for _, from := range g.edges[v] {
			rank = max(rank, prerequisite(from))
		}
		done[v], ranks[v] = true, rank
		return rank
	}
	for i, v := range visible {
		for _, from := range g.edges[v] {
			if rank := prerequisite(from); rank >= ranks[v] {
				return fmt.Errorf("Lean rank %+v does not come after a Go prerequisite ranked %d", rows[i], rank)
			}
		}
	}
	return nil
}
