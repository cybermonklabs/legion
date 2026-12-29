package builder

import (
	"math"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiskPreflightReadsScratchAvailability(t *testing.T) {
	t.Parallel()
	scratch := t.TempDir()
	if free, err := diskFreeBytes(scratch); err != nil || free <= 0 {
		t.Fatalf("disk availability for the actual scratch device is UNKNOWN (bytes=%d, error=%v)", free, err)
	}
	if err := checkRequiredDiskSpace(scratch, 1); err != nil {
		t.Fatalf("small requirement on the scratch device = %v", err)
	}
	if err := checkRequiredDiskSpace(scratch, math.MaxInt64); err == nil || !strings.HasPrefix(err.Error(), "disk-low:") {
		t.Fatalf("impossible requirement on the scratch device = %v", err)
	}
	if err := checkRequiredDiskSpace(filepath.Join(scratch, "absent"), 1); err == nil || !strings.HasPrefix(err.Error(), "UNKNOWN:") {
		t.Fatalf("requirement on an unavailable scratch device = %v", err)
	}
}
