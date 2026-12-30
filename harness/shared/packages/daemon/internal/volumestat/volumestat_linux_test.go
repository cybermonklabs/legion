//go:build linux

package volumestat

import (
	"testing"

	"golang.org/x/sys/unix"
)

const (
	measuredBlockSize = 4096
	measuredBlocks    = 12_822_648
	measuredFree      = 11_635_892
	measuredAvailable = 11_631_796
)

func TestTheVolumesBytesAreCountedInFragments(t *testing.T) {
	const fragment = measuredBlockSize / 8
	size := uint64(measuredBlocks) * fragment
	used := uint64(measuredBlocks-measuredFree) * fragment
	available := uint64(measuredAvailable) * fragment
	for _, tc := range []struct {
		name string
		fs   unix.Statfs_t
		want Reading
	}{
		{"a fragment smaller than the block", unix.Statfs_t{Bsize: measuredBlockSize, Frsize: fragment,
			Blocks: measuredBlocks, Bfree: measuredFree, Bavail: measuredAvailable}, Reading{SizeBytes: size, UsedBytes: used, AvailableBytes: available}},
		{"no fragment size", unix.Statfs_t{Bsize: measuredBlockSize,
			Blocks: measuredBlocks, Bfree: measuredFree, Bavail: measuredAvailable}, Reading{SizeBytes: 8 * size, UsedBytes: 8 * used, AvailableBytes: 8 * available}},
	} {
		if got := readingOfStatfs(&tc.fs); got != tc.want {
			t.Errorf("the reading of %s (f_bsize %d, f_frsize %d) = %+v, want %+v", tc.name, tc.fs.Bsize, tc.fs.Frsize, got, tc.want)
		}
	}
}
