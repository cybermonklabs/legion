//go:build leancopy

package plan_test

import (
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/plan/alignlean"
)

func TestAlignPlanStepsAgreesWithLean(t *testing.T) {
	if !leanlink.Available {
		t.Fatal("no Lean archive is linked; link Cores.PlanAlign.Link with cgo")
	}
	const seeds = 4096
	started := time.Now()
	seen, differences := 0, 0
	defer func() {
		last := "none"
		first := "none"
		if seen != 0 {
			first, last = "0", fmt.Sprint(seen-1)
		}
		fmt.Printf("leancompare: target=plan_align seeds=%d differences=%d first_seed=%s last_seed=%s seconds=%.3f\n",
			seen, differences, first, last, time.Since(started).Seconds())
	}()
	compare := func(name string, seed int, old []workflow.OldPlanStep, next []workflow.PlanStepKey, want []workflow.PlanStepPair, plant bool) {
		t.Helper()
		goPairs := workflow.AlignPlanSteps(old, next)
		if plant {
			goPairs = splitRunningRoleChanges(old, next, goPairs)
		}
		leanPairs, err := alignWithLean(old, next)
		if err != nil {
			t.Fatalf("%s (seed %d): Lean call: %v; old=%+v next=%+v", name, seed, err, old, next)
		}
		if !slices.Equal(leanPairs, goPairs) {
			differences++
			t.Fatalf("%s (seed %d): old=%+v next=%+v: Go=%+v Lean=%+v", name, seed, old, next, goPairs, leanPairs)
		}
		if want != nil && !slices.Equal(goPairs, want) {
			differences++
			t.Fatalf("%s (seed %d): old=%+v next=%+v: Go and Lean=%+v, want %+v", name, seed, old, next, goPairs, want)
		}
	}

	keys := [...]workflow.PlanStepKey{{Role: "worker", Key: "a"}, {Role: "worker", Key: "b"}, {Role: "reviewer", Key: "a"}}
	for seed := range seeds {
		r := rand.New(rand.NewPCG(uint64(seed), 0))
		alphabet := 2 + r.IntN(2)
		old := make([]workflow.OldPlanStep, r.IntN(7))
		next := make([]workflow.PlanStepKey, r.IntN(7))
		for i := range old {
			state := r.IntN(3)
			old[i] = workflow.OldPlanStep{PlanStepKey: keys[r.IntN(alphabet)], Running: state == 2, Started: state != 0}
		}
		for i := range next {
			next[i] = keys[r.IntN(alphabet)]
		}
		seen++
		compare("generated plan", seed, old, next, nil, false)
	}

	a, b, c, x := workflow.PlanStepKey{Role: "a"}, workflow.PlanStepKey{Role: "b"},
		workflow.PlanStepKey{Role: "c"}, workflow.PlanStepKey{Role: "x"}
	compare("running wins the crossed anchors", -1,
		[]workflow.OldPlanStep{{PlanStepKey: a, Started: true}, {PlanStepKey: b, Running: true, Started: true}},
		[]workflow.PlanStepKey{b, a}, []workflow.PlanStepPair{{Previous: 0, Next: -1}, {Previous: 1, Next: 0}, {Previous: -1, Next: 1}}, false)
	compare("a gap pairs its first steps even when a later old step is running", -1,
		[]workflow.OldPlanStep{{PlanStepKey: a}, {PlanStepKey: b, Running: true, Started: true}, {PlanStepKey: c}},
		[]workflow.PlanStepKey{x}, []workflow.PlanStepPair{{Previous: 0, Next: 0}, {Previous: 1, Next: -1}, {Previous: 2, Next: -1}}, false)

	implementer, tester, changed := workflow.PlanStepKey{Role: "implementer"}, workflow.PlanStepKey{Role: "tester"}, workflow.PlanStepKey{Role: "X"}
	compare("role change of a running step", -1,
		[]workflow.OldPlanStep{{PlanStepKey: implementer, Running: true, Started: true}, {PlanStepKey: tester}},
		[]workflow.PlanStepKey{changed, tester}, []workflow.PlanStepPair{{Previous: 0, Next: 0}, {Previous: 1, Next: 1}},
		os.Getenv("LEANCOMPARE_PLANT") == "1")
}

func alignWithLean(old []workflow.OldPlanStep, next []workflow.PlanStepKey) ([]workflow.PlanStepPair, error) {
	var w leancodec.Writer
	w.Len(len(old))
	for _, s := range old {
		w.String(s.Role)
		w.String(s.Key)
		w.Bool(s.Running)
		w.Bool(s.Started)
	}
	w.Len(len(next))
	for _, s := range next {
		w.String(s.Role)
		w.String(s.Key)
	}
	answer, err := alignlean.Copy.RoundTrip(0, w.Bytes())
	if err != nil {
		return nil, err
	}
	r := leancodec.NewReader(answer)
	pairs := leancodec.ReadList(r, func(r *leancodec.Reader) workflow.PlanStepPair {
		return workflow.PlanStepPair{Previous: int(r.Int64()), Next: int(r.Int64())}
	})
	return pairs, r.Done()
}

// The fault ends an existing attempt when the version only changes its next role.
func splitRunningRoleChanges(old []workflow.OldPlanStep, next []workflow.PlanStepKey, pairs []workflow.PlanStepPair) []workflow.PlanStepPair {
	var result []workflow.PlanStepPair
	for _, p := range pairs {
		if p.Previous >= 0 && p.Next >= 0 && old[p.Previous].Running && old[p.Previous].Role != next[p.Next].Role {
			result = append(result, workflow.PlanStepPair{Previous: p.Previous, Next: -1}, workflow.PlanStepPair{Previous: -1, Next: p.Next})
		} else {
			result = append(result, p)
		}
	}
	return result
}
