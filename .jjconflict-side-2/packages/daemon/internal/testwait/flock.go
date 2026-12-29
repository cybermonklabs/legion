package testwait

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

func WaitsOnAFlock(t testing.TB, pid int) bool {
	t.Helper()
	locks, err := os.ReadFile("/proc/locks")
	if err != nil {
		t.Fatalf("read the kernel's list of locks: %v", err)
	}
	want := strconv.Itoa(pid)
	for line := range strings.SplitSeq(string(locks), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 5 && fields[1] == "->" && fields[2] == "FLOCK" && fields[5] == want {
			return true
		}
	}
	return false
}
