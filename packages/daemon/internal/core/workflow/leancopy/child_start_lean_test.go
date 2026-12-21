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

func TestChildFirstStartAgreesWithLean(t *testing.T) {
	requireLean(t)
	start := time.Now()
	planted := os.Getenv("LEANCOMPARE_PLANT") == "1"
	cases, differences := 0, 0
	statusWitness, phaseWitness := false, false
	for _, current := range phase.All {
		p := workflow.Phase(current)
		for _, status := range []string{"todo", "backlog", "in_progress", "icebox", "done", "", "TODO"} {
			var w leancodec.Writer
			w.String(string(p))
			w.String(status)
			b, err := leancopy.ChildFirstStart.RoundTrip(0, w.Bytes())
			if err != nil {
				t.Fatalf("Lean child first start (%q, %q): %v", p, status, err)
			}
			r := leancodec.NewReader(b)
			want := r.Bool()
			if err := r.Done(); err != nil {
				t.Fatalf("decode Lean child first start (%q, %q): %v", p, status, err)
			}
			cases++
			compare := func(name string, got bool) {
				if got != want {
					differences++
					t.Errorf("%s (%q, %q): Go %t, Lean %t", name, p, status, got, want)
				}
			}
			compare("unchanged", workflow.ChildFirstStartPending(p, status))

			ignoreStatus := p == workflow.Admitted
			ignorePhase := status == "todo"
			if p == workflow.Admitted && status == "backlog" {
				statusWitness = ignoreStatus && !want
			}
			if p == workflow.Planning && status == "todo" {
				phaseWitness = ignorePhase && !want
			}
			if planted {
				compare("ignore dispatch status", ignoreStatus)
				compare("ignore phase", ignorePhase)
			}
		}
	}
	if !statusWitness || !phaseWitness {
		t.Errorf("missing plant witness: ignores status=%t, ignores phase=%t", statusWitness, phaseWitness)
	}
	if cases == 0 {
		t.Error("no child first-start cases ran")
	}
	// The counted runner takes this line as its case count, independently of the test exit code.
	fmt.Printf("leancompare: target=child_first_start_compare seeds=%d differences=%d first_seed=none last_seed=none seconds=%.3f\n",
		cases, differences, time.Since(start).Seconds())
}
