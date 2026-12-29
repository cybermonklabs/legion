package builder

import (
	"errors"
	"fmt"
	"math"
	"syscall"
)

func diskFreeBytes(scratch string) (int64, error) {
	var device syscall.Statfs_t
	if err := syscall.Statfs(scratch, &device); err != nil {
		return 0, err
	}
	blockSize := uint64(device.Bsize)
	if blockSize == 0 || device.Bavail > math.MaxInt64/blockSize {
		return 0, errors.New("invalid builder filesystem free space")
	}
	return int64(device.Bavail * blockSize), nil
}

func checkRequiredDiskSpace(scratch string, required int64) error {
	free, err := diskFreeBytes(scratch)
	if err != nil {
		return fmt.Errorf("UNKNOWN: read builder scratch availability: %w", err)
	}
	if free < required {
		return fmt.Errorf("disk-low: builder scratch has %d free bytes, needs %d", free, required)
	}
	return nil
}
