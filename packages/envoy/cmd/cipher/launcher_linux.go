//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/helper"
)

var errNoLauncher = errors.New("no session launcher is an ancestor of this process")

const launcherComm = "omp"

const maxLauncherHops = 64

var nearestLauncher = func() (int, error) {
	pid, found, err := walkAncestors(func(pid int, comm string) bool { return pid > 1 && comm == launcherComm })
	if err == nil && !found {
		return 0, errNoLauncher
	}
	return pid, err
}

func isAncestor(root int) (bool, error) {
	_, found, err := walkAncestors(func(pid int, _ string) bool { return pid == root })
	return found, err
}

func withServiceRequester(env []string, root int) ([]string, error) {
	return withRequester(env, func() (string, error) {
		if root != 0 && root != os.Getpid() {
			value, err := helper.Requester(root)
			if above, _ := isAncestor(root); err == nil && above {
				return value, nil
			}
		}
		return helper.Requester(os.Getpid())
	})
}

func withRequester(env []string, name func() (string, error)) ([]string, error) {
	value, err := name()
	if err != nil {
		value = ""
		err = fmt.Errorf("naming the session's root in %s: %w", helper.RequesterVar, err)
	}
	env = slices.DeleteFunc(env, func(entry string) bool { return strings.HasPrefix(entry, helper.RequesterVar+"=") })
	return append(env, helper.RequesterVar+"="+value), err
}

func walkAncestors(match func(pid int, comm string) bool) (int, bool, error) {
	return walkAncestorsFrom(os.Getppid(), procCommAndParent, match)
}

func walkAncestorsFrom(pid int, read func(int) (string, int, error), match func(pid int, comm string) bool) (int, bool, error) {
	for range maxLauncherHops - 1 {
		if pid <= 0 {
			return 0, false, nil
		}
		comm, parent, err := read(pid)
		if err != nil {
			return 0, false, err
		}
		if match(pid, comm) {
			return pid, true, nil
		}
		if pid == 1 {
			return 0, false, nil
		}
		pid = parent
	}
	return 0, false, fmt.Errorf("the ancestry of this process runs past the %d processes the helper's walk reaches", maxLauncherHops-1)
}

func procCommAndParent(pid int) (comm string, parent int, err error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, err
	}
	stat := string(data)
	open := strings.IndexByte(stat, '(')
	closeIdx := strings.LastIndexByte(stat, ')')
	if open < 0 || closeIdx < open+1 || closeIdx+2 > len(stat) {
		return "", 0, fmt.Errorf("/proc/%d/stat has no comm", pid)
	}
	comm = stat[open+1 : closeIdx]
	fields := strings.Fields(stat[closeIdx+2:])
	if len(fields) < 2 {
		return "", 0, fmt.Errorf("/proc/%d/stat has %d fields after its comm", pid, len(fields))
	}
	parent, err = strconv.Atoi(fields[1])
	if err != nil {
		return "", 0, fmt.Errorf("/proc/%d/stat names the parent %q: %w", pid, fields[1], err)
	}
	return comm, parent, nil
}

var nearestHarness = func(names ...string) string {
	found := ""
	_, _, _ = walkAncestors(func(_ int, comm string) bool {
		name := harnessName(comm)
		for _, wanted := range names {
			if name == wanted {
				found = name
				return true
			}
		}
		return false
	})
	return found
}
