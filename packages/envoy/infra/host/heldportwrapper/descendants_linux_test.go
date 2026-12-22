package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// prSetChildSubreaper is prctl's PR_SET_CHILD_SUBREAPER (linux/prctl.h).
const prSetChildSubreaper = 36

// becomeSubreaper makes this test process the subreaper of everything it starts: a process whose
// parent exits is handed to it, not to the machine's init, so a process the wrapper left behind is
// still one of this test's descendants and requireTheTestsAlone finds it by walking them.
func becomeSubreaper() {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0); errno != 0 {
		panic(fmt.Sprintf("prctl(PR_SET_CHILD_SUBREAPER): %v", errno))
	}
}

// reapOrphans registers the last cleanup to run: call it before starting any process. These tests
// are serial and testnats runs in-process, so after the other cleanups have waited for each
// exec.Cmd, every remaining child is an adopted orphan whose exit no exec.Cmd still needs.
// Kill and reap those children by pid, then repeat for any children their exits orphaned.
// The cleanup finishes only when every thread's children list is empty. Zombies remain in those
// lists until reaped, so an empty list proves this test leaves none; a read or wait error fails t.
func reapOrphans(t *testing.T) {
	t.Helper()
	self := os.Getpid()
	t.Cleanup(func() {
		for {
			children, err := childrenOf(self)
			if err != nil {
				t.Errorf("list this test process's children to reap them: %v", err)
				return
			}
			if len(children) == 0 {
				return
			}
			for _, pid := range children {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			reaped := 0
			for _, pid := range children {
				switch err := reap(pid); {
				case err == nil:
					reaped++
				case !errors.Is(err, syscall.ECHILD):
					t.Errorf("reap process %d, an orphan this test left: %v", pid, err)
					return
				}
			}
			if reaped == 0 {
				t.Errorf("the kernel lists processes %v as this test process's children, and no wait reaps them", children)
				return
			}
		}
	})
}

// reap waits for child pid to exit and reaps it, again after a wait a signal interrupted.
func reap(pid int) error {
	for {
		if _, err := syscall.Wait4(pid, nil, 0, nil); !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// descendantsOf returns pid's descendants, its children and theirs to the bottom (childrenOf).
func descendantsOf(pid int) ([]int, error) {
	var found []int
	seen := map[int]bool{pid: true}
	pending := []int{pid}
	for len(pending) > 0 {
		parent := pending[0]
		pending = pending[1:]
		children, err := childrenOf(parent)
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			if !seen[child] {
				seen[child] = true
				found = append(found, child)
				pending = append(pending, child)
			}
		}
	}
	return found, nil
}

// childrenOf returns pid's children, the zombies it has not reaped among them, from each of its
// threads' children lists (/proc/<pid>/task/<tid>/children). A process or a thread that ended
// since its listing has none to list. A kernel without those lists (CONFIG_PROC_CHILDREN off) is
// an error, never an empty answer, since a walk that cannot read them would find nothing and pass.
func childrenOf(pid int) ([]int, error) {
	tasks, err := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var children []int
	for _, task := range tasks {
		list, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%s/children", pid, task.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			if _, gone := os.Stat(fmt.Sprintf("/proc/%d/task/%s", pid, task.Name())); errors.Is(gone, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("this kernel lists no children of a process (/proc/<pid>/task/<tid>/children): %w", err)
		}
		if err != nil {
			return nil, err
		}
		for _, field := range strings.Fields(string(list)) {
			child, err := strconv.Atoi(field)
			if err != nil {
				return nil, fmt.Errorf("read /proc/%d/task/%s/children: %q is not a pid", pid, task.Name(), field)
			}
			children = append(children, child)
		}
	}
	return children, nil
}
