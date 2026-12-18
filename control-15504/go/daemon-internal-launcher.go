//go:build linux

package launcher

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

func ctl15504Env(t *testing.T) (string, int) {
	t.Helper()
	dir := os.Getenv("CTL_DIR")
	parent, err := strconv.Atoi(os.Getenv("CTL_PARENT"))
	if dir == "" || err != nil {
		t.Skip("the control run of google/gvisor#15504 sets CTL_DIR and CTL_PARENT")
	}
	return dir, parent
}

func ctl15504List[T comparable](name string, xs []T) {
	seen := map[T]bool{}
	for _, x := range xs {
		seen[x] = true
	}
	fmt.Printf("CONTROL %s: %d listed, %d distinct\n", name, len(xs), len(seen))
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
	dir, parent := ctl15504Env(t)
	pids, err := procPIDs("/proc")
	if err != nil {
		t.Fatal(err)
	}
	ctl15504List("launcher procPIDs (product: signalNamespace, reapListed, gitLockSweep.holders, roleDescendants)", pids)
	before := ctl15504Syscr()
	used := readUsedPaths("/proc", []string{dir})
	fmt.Printf("CONTROL launcher readUsedPaths (product): %d paths, %d refused, %d read syscalls\n", len(used.paths), len(used.Refused), ctl15504Syscr()-before)
	ctl15504List("launcher childrenOf (processrig_orphan_test)", childrenOf(t, parent))
	raw, err := os.ReadFile(dir + "/spawn-parents")
	if err != nil {
		t.Fatal(err)
	}
	refused, parents := 0, strings.Fields(string(raw))
	for _, field := range parents {
		p, _ := strconv.Atoi(field)
		if _, err := onlyChildOf(p); err != nil {
			refused++
		}
	}
	fmt.Printf("CONTROL launcher onlyChildOf (roleinit_group_test): %d of %d one-child parents refused\n", refused, len(parents))
	user, err := os.Open("/proc/self/ns/user")
	if err != nil {
		t.Fatal(err)
	}
	defer user.Close()
	if left := leftInUserNamespace(user); strings.HasPrefix(left, "unreadable") || left == "none" {
		fmt.Printf("CONTROL launcher leftInUserNamespace (roleinit_microvm_stop_test): %s\n", left)
	} else {
		ctl15504List("launcher leftInUserNamespace (roleinit_microvm_stop_test)", strings.Split(left, "; "))
	}
	if found, err := leftBehind([]detachedReading{{who: "control", token: dir + "/bin", hold: roleHold{links: map[string]string{}, user: user}}}); err != nil {
		fmt.Printf("CONTROL launcher leftBehind (roleinit_test): %v\n", err)
	} else {
		ctl15504List("launcher leftBehind (roleinit_test)", found[0])
	}
	fmt.Printf("CONTROL launcher processes (roleinit_test): %d\n", processes())
	ctl15504List("launcher processesIn (testpg_disk_test)", processesIn(t, dir))
	before = ctl15504Syscr()
	running := (&pgDiskRig{dir: dir + "/bin", link: dir + "/bin"}).running(t)
	fmt.Printf("CONTROL launcher pgDiskRig.running (testpg_disk_test): %d processes, %d read syscalls\n", len(running), ctl15504Syscr()-before)
	sizes, _ := controllerLiveProcSizes(nil)
	var keys []string
	for _, field := range strings.Fields(sizes) {
		key, _, _ := strings.Cut(field, "=")
		keys = append(keys, key)
	}
	ctl15504List("launcher controllerLiveProcSizes (memoryguard_live_test)", keys)
}
