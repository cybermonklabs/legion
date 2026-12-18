//go:build linux

package memoryguard

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

func ctl15504Parent(t *testing.T) int {
	t.Helper()
	parent, err := strconv.Atoi(os.Getenv("CTL_PARENT"))
	if err != nil {
		t.Skip("the control run of google/gvisor#15504 sets CTL_PARENT")
	}
	return parent
}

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
	parent := ctl15504Parent(t)
	before := ctl15504Syscr()
	table, err := Scan("/proc")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("CONTROL memoryguard Scan (product): %d processes, %d read syscalls\n", len(table.Processes()), ctl15504Syscr()-before)
	g := &Guard{proc: "/proc", heldTable: &Table{byPID: map[int]*Process{}, unread: map[int]error{}}}
	var sr startedSearch
	g.listStarted(&sr)
	seen := map[int]bool{}
	for _, pid := range sr.pids {
		seen[pid] = true
	}
	fmt.Printf("CONTROL memoryguard listStarted (product): %d listed, %d distinct\n", len(sr.pids), len(seen))
	size, members, err := NewGroupReader("/proc").Read(parent)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("CONTROL memoryguard GroupReader.Read (product): %d processes, %d bytes\n", members, size)
	before = ctl15504Syscr()
	family := liveDescendants(parent)
	fmt.Printf("CONTROL memoryguard liveDescendants (live_test): %d processes, %d read syscalls\n", len(family), ctl15504Syscr()-before)
}
