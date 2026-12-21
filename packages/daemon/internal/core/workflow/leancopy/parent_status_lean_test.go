//go:build leancopy && cgo

package leancopy

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

func TestParentStatusAgreesWithLean(t *testing.T) {
	// Input bits, high to low: own tasks open, graph known, descendants open, checks pass, already done.
	for _, tc := range []struct {
		name      string
		kind      uint32
		different []uint8
	}{
		{"done with open descendant", 1, []uint8{0b01110}},
		{"done with unknown graph", 2, []uint8{0b00010}},
		{"copy", 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var different []uint8
			for mask := uint8(0); mask < 32; mask++ {
				own, graph, descendants, checks, done := mask&16 != 0, mask&8 != 0, mask&4 != 0, mask&2 != 0, mask&1 != 0
				var w leancodec.Writer
				w.Bool(own)
				w.Bool(graph)
				w.Bool(descendants)
				w.Bool(checks)
				w.Bool(done)
				out, err := parentStatusCopy.RoundTrip(tc.kind, w.Bytes())
				if err != nil {
					t.Fatalf("input %05b: %v", mask, err)
				}
				r := leancodec.NewReader(out)
				got := workflow.ParentStatusDecision(r.String())
				if err := r.Done(); err != nil {
					t.Fatalf("input %05b: %v", mask, err)
				}
				want := workflow.DecideParentStatus(own, graph, descendants, checks, done)
				if got != want {
					different = append(different, mask)
					t.Logf("input %05b: Lean %q, Go %q", mask, got, want)
					if tc.kind != 0 && got != workflow.ParentStatusWriteDone {
						t.Errorf("input %05b: plant returned %q, want %q", mask, got, workflow.ParentStatusWriteDone)
					}
				}
			}
			if !slices.Equal(different, tc.different) {
				t.Errorf("inputs that differ: got %v, want %v", different, tc.different)
			}
		})
	}
}
