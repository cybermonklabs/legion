//go:build linux

package volumestat

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// Read is one statfs of path, as the size, used and available bytes of the volume path is on
// (readingOfStatfs). Its error names the path and statfs's own error, with no package prefix: each
// caller says what it was reading for.
func Read(path string) (Reading, error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(path, &fs); err != nil {
		return Reading{}, fmt.Errorf("statfs %s: %w", path, err)
	}
	return readingOfStatfs(&fs), nil
}

func readingOfStatfs(fs *unix.Statfs_t) Reading {
	block := uint64(fs.Frsize)
	if block == 0 {
		block = uint64(fs.Bsize)
	}
	return Reading{
		SizeBytes:      fs.Blocks * block,
		UsedBytes:      (fs.Blocks - fs.Bfree) * block,
		AvailableBytes: fs.Bavail * block,
	}
}
