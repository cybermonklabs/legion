//go:build !linux

package builder

type diskProcessTable struct {
	root int
	pids []int
}

func openDiskAllocation(string) (int64, bool) {
	return 0, false
}

func (diskProcessTable) openAllocation(string) (int64, bool) {
	return 0, false
}
