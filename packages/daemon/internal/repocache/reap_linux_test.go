//go:build linux

package repocache

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// reapExited reaps the orphans a process is handed as their subreaper. It runs in a child of the
// test made a subreaper (PR_SET_CHILD_SUBREAPER), so an orphaned grandchild comes to it as one
// comes to a container's PID 1, and no other test's processes are in reach. The child prints the
// orphan's pid and makes its one pass once the orphan has exited (orphanEnded), not after a span
// of real time: a second's sleep left the pass to run before an orphan of 0.2 s had ended whenever
// the machine held the orphan back that long.
func TestReapExitedReapsOrphans(t *testing.T) {
	if os.Getenv("REPOCACHE_REAP_HELPER") == "1" {
		const prSetChildSubreaper = 36
		if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0); errno != 0 {
			fmt.Println("prctl:", errno)
			os.Exit(2)
		}
		// The shell prints the pid of the sleep's shell, which it leaves running as it exits.
		// That shell writes to /dev/null, so the pipe the pid is read from ends with this one.
		printed, err := exec.Command("/bin/sh", "-c", "/bin/sh -c 'sleep 0.2' </dev/null >/dev/null 2>&1 & echo $!").Output()
		if err != nil {
			fmt.Println("spawn:", err)
			os.Exit(2)
		}
		orphan, err := strconv.Atoi(strings.TrimSpace(string(printed)))
		if err != nil {
			fmt.Printf("spawn: the shell printed %q, not the orphan's pid\n", printed)
			os.Exit(2)
		}
		fmt.Printf("orphan=%d\n", orphan)
		fmt.Printf("orphan-ended=%s\n", orphanEnded(orphan))
		reaped, err := reapExited()
		fmt.Printf("reaped=%d err=%v\n", reaped, err)
		os.Exit(0)
	}
	command := exec.Command(os.Args[0], "-test.run=^TestReapExitedReapsOrphans$")
	command.Env = append(os.Environ(), "REPOCACHE_REAP_HELPER=1")
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("the helper failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "reaped=1 err=<nil>") {
		t.Fatalf("the helper said %q, want one orphan reaped", out)
	}
}

// orphanEnded waits until pid has exited and says how it reads then: "zombie" while its parent has
// still to reap it, which here is this process once the orphan has come to it, and "gone" when
// another process reaped it, so the pass after it reaps nothing and the test says so. It has no
// bound of its own: the orphan is a sleep of 0.2 s, so it ends, and how soon is the machine's.
func orphanEnded(pid int) string {
	for {
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if errors.Is(err, os.ErrNotExist) {
			return "gone"
		}
		if err != nil {
			return "unread: " + err.Error()
		}
		// The state is the first field after the command's name, which closes at the last ')'.
		if fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:])); len(fields) > 0 && fields[0] == "Z" {
			return "zombie"
		}
		time.Sleep(10 * time.Millisecond)
	}
}
