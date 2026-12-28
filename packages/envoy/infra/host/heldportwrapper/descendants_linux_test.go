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

const prSetChildSubreaper = 36

func becomeSubreaper() {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0); errno != 0 {
		panic(fmt.Sprintf("prctl(PR_SET_CHILD_SUBREAPER): %v", errno))
	}
}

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

func reap(pid int) error {
	for {
		if _, err := syscall.Wait4(pid, nil, 0, nil); !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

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
