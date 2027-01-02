package launcher

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/volumestat"
)

func readVolumeUsage(path string) (volumeUsage, error) {
	reading, err := volumestat.Read(path)
	if err != nil {
		return volumeUsage{}, fmt.Errorf("launcher: %w", err)
	}
	return volumeUsage{UsedBytes: reading.UsedBytes, AvailableBytes: reading.AvailableBytes}, nil
}

type volumeUsage struct{ UsedBytes, AvailableBytes uint64 }

func (u volumeUsage) Percent() float64 {
	total := u.UsedBytes + u.AvailableBytes
	if total == 0 {
		return 0
	}
	return 100 * float64(u.UsedBytes) / float64(total)
}
