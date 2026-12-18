package tmux

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

func ctl15504Syscr() int {
	raw, _ := os.ReadFile("/proc/self/io")
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, "syscr: "); ok {
			n, _ := strconv.Atoi(v)
			return n
		}
	}
	return -1
}

func TestControl15504(t *testing.T) {
	parent, err := strconv.Atoi(os.Getenv("CTL_PARENT"))
	if err != nil {
		t.Skip("the control run of google/gvisor#15504 sets CTL_PARENT")
	}
	// descendant walks the whole listing into a children map, then takes its first match: its
	// result is one pid either way, and a repeat costs a second read of that process's stat.
	before := ctl15504Syscr()
	found := descendant(t, parent, "sleep")
	fmt.Printf("CONTROL tmux descendant (tmux_real_test): found a sleep %v, %d read syscalls\n", found > 0, ctl15504Syscr()-before)
}
