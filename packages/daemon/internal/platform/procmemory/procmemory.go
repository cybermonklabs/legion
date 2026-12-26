package procmemory

import (
	"math"
	"os"
	"strconv"
	"strings"
)

func Read() (resident, peak int64, ok bool) {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, 0, false
	}
	text := string(status)
	resident, hasResident := statusBytes(text, "VmRSS:")
	peak, hasPeak := statusBytes(text, "VmHWM:")
	if !hasResident || !hasPeak {
		return 0, 0, false
	}
	return resident, peak, true
}

func statusBytes(status, name string) (int64, bool) {
	const bytesPerKiB = 1024
	for line := range strings.Lines(status) {
		size, found := strings.CutPrefix(line, name)
		if !found {
			continue
		}
		fields := strings.Fields(size)
		if len(fields) != 2 || fields[1] != "kB" {
			return 0, false
		}
		kib, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || kib < 0 || kib > math.MaxInt64/bytesPerKiB {
			return 0, false
		}
		return kib * bytesPerKiB, true
	}
	return 0, false
}
