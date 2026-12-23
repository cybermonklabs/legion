package launcher

import (
	"math"
	"testing"
)

const (
	measuredBlockSize = 4096
	measuredBlocks    = 12_822_648
	measuredFree      = 11_635_892
	measuredAvailable = 11_631_796
)

const (
	measuredPercent          = 9.258112
	measuredPercentOverTotal = 9.255151
)

// Percent is used over used plus available, the fraction df computes, and the negative control
// is the same reading over the volume's total blocks: on a filesystem with a reserve the two
// read different marks, so a trimmer written with the wrong denominator would sweep at a
// fraction no operator reading df could predict. Both fractions here come from one measured
// statfs of this pod's volume, so what the case shows is the wrong formula giving a different
// answer rather than one number asserted against itself.
func TestTheVolumesPercentageIsUsedOverUsedPlusAvailable(t *testing.T) {
	t.Parallel()
	used := uint64(measuredBlocks-measuredFree) * measuredBlockSize
	available := uint64(measuredAvailable) * measuredBlockSize
	total := uint64(measuredBlocks) * measuredBlockSize

	got := volumeUsage{UsedBytes: used, AvailableBytes: available}.Percent()
	if math.Abs(got-measuredPercent) > 1e-5 {
		t.Errorf("Percent of the measured reading (used %d B, available %d B) = %.6f, want %.6f, the fraction df computes",
			used, available, got, measuredPercent)
	}
	overTotal := 100 * float64(used) / float64(total)
	if math.Abs(overTotal-measuredPercentOverTotal) > 1e-5 {
		t.Fatalf("the control reads %.6f over the volume's %d total blocks, want %.6f: the measured counts in this file no longer say what they did",
			overTotal, uint64(measuredBlocks), measuredPercentOverTotal)
	}
	if got == overTotal {
		t.Errorf("the control over total blocks reads the same mark %.6f as Percent, so this case proves nothing: the reserve between f_bfree %d and f_bavail %d is what makes the two differ",
			got, uint64(measuredFree), uint64(measuredAvailable))
	}
	if ceil := math.Ceil(got); ceil != 10 {
		t.Errorf("Percent %.6f rounds up to %.0f%%, want the 10%% df printed for this reading", got, ceil)
	}

	for _, tc := range []struct {
		name    string
		reading volumeUsage
		want    float64
	}{
		{"a volume nothing is mounted at", volumeUsage{}, 0},
		{"a volume with no available bytes left", volumeUsage{UsedBytes: total}, 100},
	} {
		if got := tc.reading.Percent(); got != tc.want {
			t.Errorf("Percent of %s = %.6f, want %.6f", tc.name, got, tc.want)
		}
	}
}
