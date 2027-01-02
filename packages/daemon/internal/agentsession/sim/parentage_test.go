package sim

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
)

// A tool's parent is read from /proc while the tool is held alive, in the tool's own PID
// namespace, and never from what a tool_started row claims. A row naming a reaper is a claim; the
// parent this file reads is the fact.
//
// The identity is the parent's pid together with the start time the kernel recorded for it and the
// boot id of the running kernel. The pid alone is not an identity: pids are reused, and a reaper
// that died and whose number was taken by another process would otherwise pass.

// errNotLive is a process that is not running: gone, or a zombie whose exit only awaits its
// parent's wait. A check over a process that is not live proves nothing about who forked it.
var errNotLive = errors.New("sim: the process is not live")

// errWrongParent is a live process whose parent is not the expected one.
var errWrongParent = errors.New("sim: the process has another parent")

// identity names one process: its pid, the start time the kernel recorded, and the boot id. Two
// processes of one boot share a pid only if the first is gone and its number was reused, and then
// the start times differ.
type identity struct {
	PID       int
	StartTime uint64
	BootID    string
}

var (
	bootOnce sync.Once
	bootID   string
	bootErr  error
)

// kernelBootID is the running kernel's boot id, read once.
func kernelBootID() (string, error) {
	bootOnce.Do(func() {
		b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
		if err != nil {
			bootErr = fmt.Errorf("read the boot id: %w", err)
			return
		}
		bootID = strings.TrimSpace(string(b))
		if bootID == "" {
			bootErr = errors.New("the kernel reported an empty boot id")
		}
	})
	return bootID, bootErr
}

// procStat is a process's /proc/<pid>/stat, split after the comm field, which can hold spaces and
// parentheses and so cannot be split on whitespace from the left.
func procStat(pid int) ([]string, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errNotLive, err)
	}
	close := strings.LastIndexByte(string(raw), ')')
	if close < 0 || close+2 >= len(raw) {
		return nil, fmt.Errorf("the stat of %d is unreadable", pid)
	}
	// Field 3 (state) is the first after the comm, so fields[0] is the state, fields[1] the ppid
	// and fields[19] the start time, counting from the kernel's field 3.
	return strings.Fields(string(raw[close+2:])), nil
}

// live says whether pid is a running process: present, and not a zombie whose exit only awaits its
// parent's wait.
func live(pid int) bool {
	fields, err := procStat(pid)
	return err == nil && len(fields) > 0 && fields[0] != "Z"
}

// identify is the identity of a live process. A process that is gone or a zombie answers
// errNotLive, so a caller cannot read an identity out of a corpse.
func identify(pid int) (identity, error) {
	fields, err := procStat(pid)
	if err != nil {
		return identity{}, err
	}
	if len(fields) < 20 {
		return identity{}, fmt.Errorf("the stat of %d holds %d fields", pid, len(fields))
	}
	if fields[0] == "Z" {
		return identity{}, fmt.Errorf("%w: %d is a zombie", errNotLive, pid)
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return identity{}, fmt.Errorf("the start time of %d: %w", pid, err)
	}
	boot, err := kernelBootID()
	if err != nil {
		return identity{}, err
	}
	return identity{PID: pid, StartTime: start, BootID: boot}, nil
}

// sameNamespace says whether this process reads pid's /proc in pid's own PID namespace. A parent
// read across namespaces is a different process's number, so the check refuses it.
func sameNamespace(pid int) (bool, error) {
	mine, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return false, fmt.Errorf("read this process's pid namespace: %w", err)
	}
	theirs, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", pid))
	if err != nil {
		return false, fmt.Errorf("%w: read the pid namespace of %d: %v", errNotLive, pid, err)
	}
	return mine == theirs, nil
}

// observeParent is the identity of the parent of a live process, read in that process's own PID
// namespace. It refuses a process that is not live, so a child that exited and was reparented to
// init cannot be read as though its parent were still its forker.
func observeParent(pid int) (identity, error) {
	same, err := sameNamespace(pid)
	if err != nil {
		return identity{}, err
	}
	if !same {
		return identity{}, fmt.Errorf("process %d is in another pid namespace, so its parent cannot be read here", pid)
	}
	fields, err := procStat(pid)
	if err != nil {
		return identity{}, err
	}
	if len(fields) < 2 {
		return identity{}, fmt.Errorf("the stat of %d holds %d fields", pid, len(fields))
	}
	if fields[0] == "Z" {
		return identity{}, fmt.Errorf("%w: %d is a zombie", errNotLive, pid)
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return identity{}, fmt.Errorf("the parent of %d: %w", pid, err)
	}
	parent, err := identify(ppid)
	if err != nil {
		return identity{}, fmt.Errorf("the parent %d of %d: %w", ppid, pid, err)
	}
	// The child must still be live now that its parent has been read: a child that exited
	// between the two reads was reparented, and the parent read is of whoever adopted it.
	if !live(pid) {
		return identity{}, fmt.Errorf("%w: %d ended while its parent was read", errNotLive, pid)
	}
	return parent, nil
}

// checkParentage holds a live process to the parent that must have forked it. It answers
// errNotLive for a process that is not running, and errWrongParent where the parent is another
// process, including one that supplies the expected metadata without having forked the child.
func checkParentage(pid int, want identity) error {
	got, err := observeParent(pid)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%w: %d's parent is %+v, not %+v", errWrongParent, pid, got, want)
	}
	return nil
}

// errNoChildren is a run that observed no child at all. Checking every child of an empty set
// passes for free, so a run that started nothing is unverified, not verified.
var errNoChildren = errors.New("sim: no child was observed, so the parentage is unverified")

// checkEveryChild holds each observed child to the parent that must have forked it, and refuses a
// run that observed none.
func checkEveryChild(pids []int, want identity) error {
	if len(pids) == 0 {
		return errNoChildren
	}
	for _, pid := range pids {
		if err := checkParentage(pid, want); err != nil {
			return err
		}
	}
	return nil
}
