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

func TestIncompleteSubtreeAgreesWithLean(t *testing.T) {
	copyIncomplete := func(t *testing.T, kind uint32, childDone bool, subtreeDone, subtreeTotal int) bool {
		t.Helper()
		var w leancodec.Writer
		w.Bool(childDone)
		w.Int64(int64(subtreeDone))
		w.Int64(int64(subtreeTotal))
		out, err := incompleteSubtreeCopy.RoundTrip(kind, w.Bytes())
		if err != nil {
			t.Fatalf("childDone=%t subtreeDone=%d subtreeTotal=%d: %v", childDone, subtreeDone, subtreeTotal, err)
		}
		r := leancodec.NewReader(out)
		got := r.Bool()
		if err := r.Done(); err != nil {
			t.Fatalf("childDone=%t subtreeDone=%d subtreeTotal=%d: %v", childDone, subtreeDone, subtreeTotal, err)
		}
		return got
	}
	t.Run("ignores unfinished subtree", func(t *testing.T) {
		got := copyIncomplete(t, 1, true, 1, 2)
		want := workflow.IncompleteSubtree(true, 1, 2)
		if got || !want {
			t.Fatalf("done child with 1 of 2 subtree issues done: plant=%t, Go=%t; want false, true", got, want)
		}
		t.Log("done child with 1 of 2 subtree issues done: plant=false, Go=true")
	})
	t.Run("copy", func(t *testing.T) {
		for _, childDone := range []bool{false, true} {
			for subtreeDone := range 4 {
				for subtreeTotal := range 4 {
					got := copyIncomplete(t, 0, childDone, subtreeDone, subtreeTotal)
					want := workflow.IncompleteSubtree(childDone, subtreeDone, subtreeTotal)
					if got != want {
						t.Errorf("childDone=%t subtreeDone=%d subtreeTotal=%d: Lean=%t, Go=%t", childDone, subtreeDone, subtreeTotal, got, want)
					}
				}
			}
		}
	})
}

func TestTreeCloseAgreesWithLean(t *testing.T) {
	for _, retroOpen := range []bool{false, true} {
		for _, checkOpen := range []bool{false, true} {
			var w leancodec.Writer
			w.Bool(retroOpen)
			w.Bool(checkOpen)
			out, err := treeCloseCopy.RoundTrip(0, w.Bytes())
			if err != nil {
				t.Fatalf("retro open=%t, check open=%t: %v", retroOpen, checkOpen, err)
			}
			r := leancodec.NewReader(out)
			got := workflow.TreeClose(r.String())
			if err := r.Done(); err != nil {
				t.Fatalf("retro open=%t, check open=%t: %v", retroOpen, checkOpen, err)
			}
			if want := workflow.TreeCloseOf(retroOpen, checkOpen); got != want {
				t.Errorf("retro open=%t, check open=%t: Lean %q, Go %q", retroOpen, checkOpen, got, want)
			}
		}
	}
}

func TestChildRequestAgreesWithLean(t *testing.T) {
	for _, treeLive := range []bool{false, true} {
		var w leancodec.Writer
		w.Bool(treeLive)
		out, err := treeCloseCopy.RoundTrip(1, w.Bytes())
		if err != nil {
			t.Fatalf("tree live=%t: %v", treeLive, err)
		}
		r := leancodec.NewReader(out)
		got := workflow.ChildRequest(r.String())
		if err := r.Done(); err != nil {
			t.Fatalf("tree live=%t: %v", treeLive, err)
		}
		if want := workflow.ChildRequestOf(treeLive); got != want {
			t.Errorf("tree live=%t: Lean %q, Go %q", treeLive, got, want)
		}
	}
}
