//go:build leancopy

package leancopy_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestChildTodoAgreesWithLean(t *testing.T) {
	requireLean(t)
	start := time.Now()
	planted := os.Getenv("LEANCOMPARE_PLANT") == "1"
	cases, differences := 0, 0
	phaseWitness, authorWitness := false, false
	for _, current := range append([]phase.Phase{""}, phase.All...) {
		p := workflow.Phase(current)
		for _, byArchitect := range []bool{false, true} {
			for _, inWorkflow := range []bool{false, true} {
				var w leancodec.Writer
				w.String(string(p))
				w.Bool(byArchitect)
				w.Bool(inWorkflow)
				b, err := leancopy.ChildTodo.RoundTrip(0, w.Bytes())
				if err != nil {
					t.Fatalf("Lean child todo (%q, architect=%t, inWorkflow=%t): %v", p, byArchitect, inWorkflow, err)
				}
				r := leancodec.NewReader(b)
				want := workflow.ChildTodo(r.String())
				if err := r.Done(); err != nil {
					t.Fatalf("decode Lean child todo (%q, architect=%t, inWorkflow=%t): %v", p, byArchitect, inWorkflow, err)
				}
				cases++
				compare := func(name string, got workflow.ChildTodo) {
					if got != want {
						differences++
						t.Errorf("%s (%q, architect=%t, inWorkflow=%t): Go %q, Lean %q", name, p, byArchitect, inWorkflow, got, want)
					}
				}
				compare("unchanged", workflow.ChildTodoOf(p, byArchitect, inWorkflow))

				ignorePhase := workflow.ChildTodoFirstStart
				architectAsPerson := workflow.ChildTodoOf(p, false, inWorkflow)
				if p == workflow.Planning && byArchitect && inWorkflow {
					phaseWitness = ignorePhase != want
					authorWitness = architectAsPerson == workflow.ChildTodoReenter && architectAsPerson != want
				}
				if planted {
					compare("ignore phase", ignorePhase)
					compare("treat architect as person", architectAsPerson)
				}
			}
		}
	}
	if !phaseWitness || !authorWitness {
		t.Errorf("missing plant witness: ignores phase=%t, treats architect as person=%t", phaseWitness, authorWitness)
	}
	if cases == 0 {
		t.Error("no child todo cases ran")
	}
	// The counted runner takes this line as its case count, independently of the test exit code.
	fmt.Printf("leancompare: target=child_todo_compare seeds=%d differences=%d first_seed=none last_seed=none seconds=%.3f\n",
		cases, differences, time.Since(start).Seconds())
}
