//go:build !linux

package builder

func openDiskAllocation(string) (int64, bool) {
	return 0, false
}
