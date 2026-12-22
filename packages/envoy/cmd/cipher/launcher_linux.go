// packages/envoy/cmd/cipher/launcher_linux.go
//go:build linux

// nearestLauncher names the session launcher above this process: the ancestor whose job it is to
// outlive `agent-secrets register --session-id`, so the helper pins it rather than the register
// command itself, which ends as the command ends. isAncestor checks that
// the root the helper answers is above this process. withServiceRequester names this process in
// the environment `register --exec` runs its command with.
package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/helper"
)

// errNoLauncher is what nearestLauncher answers when no session launcher is an ancestor of this
// process: a `register --session-id` without `--exec` then names no root, and the helper refuses
// it unless the caller is inside a session already.
var errNoLauncher = errors.New("no session launcher is an ancestor of this process")

// launcherComm is the /proc comm of a session launcher: an `omp` process. It is the one a real
// launcher's comm reads (measured on a developer box: `comm=omp`, `exe=.../omp`), and the one
// the helper admits as a root (internal/cipher/helper's launcherComm).
const launcherComm = "omp"

// maxLauncherHops is the helper's bound on its ancestry walk (maxAncestryHops there), which counts
// the caller itself as the first of its 64 processes: a root the helper can reach is at most 63
// parents up, so this side walks no further, and a pathological tree cannot spin the command.
const maxLauncherHops = 64

// nearestLauncher is the pid of the nearest ancestor whose /proc comm is `omp` (walkAncestors), pid
// 1 aside: the helper takes no init as a launcher. It answers errNoLauncher when it finds none, and
// any read error it meets; the caller then names no root. It is a var so a test can set the
// ancestor it means without a real `omp` above it.
var nearestLauncher = func() (int, error) {
	pid, found, err := walkAncestors(func(pid int, comm string) bool { return pid > 1 && comm == launcherComm })
	if err == nil && !found {
		return 0, errNoLauncher
	}
	return pid, err
}

// isAncestor reports whether root is a strict ancestor of this process (walkAncestors), which is
// what a root the helper answers for a register without --exec must be: this process ends with
// the command, and a process not above it is another session's.
func isAncestor(root int) (bool, error) {
	_, found, err := walkAncestors(func(pid int, _ string) bool { return pid == root })
	return found, err
}

// withServiceRequester is env with helper.RequesterVar naming the root of the session the helper
// answered (root, the register reply's RootPID), for the command `register --exec` runs. Where
// root is this process, a new session's, or the helper named none (it did not answer), the value
// names this process, which the exec replaces with the command: an exec keeps the pid and the
// start ticks. A register that joined an existing session rooted at another process, as one run
// inside that session's tree does (the helper's Root by ancestry, which from under omp's service
// broker is the session above the broker), names that root: the value the command starts with is
// the one the helper follows from a requester under the broker, and the command's own process
// would name only itself.
//
// The reply names the root by pid alone, so its start ticks are read here, after the reply. They
// are the root's only if the pid is still an ancestor of this process once they are read, which a
// process that took the pid after the root exited never is; otherwise the value names this process.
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

// withRequester is env with every helper.RequesterVar entry it holds replaced by one holding the
// value name gives. Where name fails, that one entry is empty, which the helper refuses, rather
// than left out: the broker gives a service its own value of a variable the service's environment
// lacks. The error is name's.
func withRequester(env []string, name func() (string, error)) ([]string, error) {
	value, err := name()
	if err != nil {
		value = ""
		err = fmt.Errorf("naming the session's root in %s: %w", helper.RequesterVar, err)
	}
	env = slices.DeleteFunc(env, func(entry string) bool { return strings.HasPrefix(entry, helper.RequesterVar+"=") })
	return append(env, helper.RequesterVar+"="+value), err
}

// walkAncestors is the nearest strict ancestor of this process that match holds for, by its pid
// and /proc comm, walking parents from this process's own parent as far as the helper's walk
// reaches (maxLauncherHops). Pid 1 is matched as any other ancestor, as the helper's walk matches
// it: a container's `register --exec` omp is pid 1 and its sessions' root. It answers no match
// past pid 1 or at a parent of 0 (a process that entered the pid namespace from outside it), and
// an error at a parent it cannot read or past that depth.
func walkAncestors(match func(pid int, comm string) bool) (int, bool, error) {
	return walkAncestorsFrom(os.Getppid(), procCommAndParent, match)
}

// walkAncestorsFrom is walkAncestors from pid, reading each process's comm and parent with read.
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

// procCommAndParent reads pid's comm and parent pid from /proc/<pid>/stat. A process controls its
// comm and may put ')' and spaces in it, so the fields after the comm begin after the LAST ')'
// (proc(5); the helper's own peer.go reads it the same way).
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

// nearestHarness answers which of names the nearest ancestor of this process runs as, by its
// /proc comm read as harnessName reads it, or "" when walkAncestors meets none of them, cannot
// read a parent, or runs past its depth. A variable so a test can stand in for the process tree.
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
