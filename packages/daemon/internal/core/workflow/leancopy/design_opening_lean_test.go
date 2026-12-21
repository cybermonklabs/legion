//go:build leancopy && cgo

package leancopy

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

func TestDesignOpeningAgreesWithLean(t *testing.T) {
	// Input bits, high to low: already open, work started, approval required, approved.
	for _, tc := range []struct {
		name      string
		kind      uint32
		different []uint8
	}{
		{"copy", 0, nil},
		{"draft closes", 1, []uint8{8, 9, 10, 11, 12, 13, 14, 15}},
		{"ignores approval", 2, []uint8{6}},
		{"ignores work start", 3, []uint8{0, 1, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var different []uint8
			for mask := uint8(0); mask < 16; mask++ {
				prior, started, required, approved := mask&8 != 0, mask&4 != 0, mask&2 != 0, mask&1 != 0
				var w leancodec.Writer
				w.Bool(prior)
				w.Bool(started)
				w.Bool(required)
				w.Bool(approved)
				out, err := designOpeningCopy.RoundTrip(tc.kind, w.Bytes())
				if err != nil {
					t.Fatalf("input %04b: %v", mask, err)
				}
				r := leancodec.NewReader(out)
				gotOpen, gotFirst := r.Bool(), r.Bool()
				if err := r.Done(); err != nil {
					t.Fatalf("input %04b: %v", mask, err)
				}
				wantOpen, wantFirst := workflow.DesignOpening(prior, started, required, approved)
				if gotOpen != wantOpen || gotFirst != wantFirst {
					different = append(different, mask)
					t.Logf("input %04b: Lean (%t, %t), Go (%t, %t)", mask, gotOpen, gotFirst, wantOpen, wantFirst)
				}
			}
			if !slices.Equal(different, tc.different) {
				t.Errorf("inputs that differ: got %v, want %v", different, tc.different)
			}
		})
	}
}
