package reaper

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// ErrNoOwnCgroup is a process whose own cgroup v2 identity no route here could read. It is a
// refusal: no zero and no made-up number ever stands in for the kernel's answer.
var ErrNoOwnCgroup = errors.New("reaper: the kernel gave no identity for this process's own cgroup")

// ViaPidfd is OwnCgroup.Via for an identity the kernel reported through a pidfd.
const ViaPidfd = "pidfd"

// OwnCgroup is the kernel's identity for the cgroup v2 this process is in.
type OwnCgroup struct {
	// ID is the kernel's cgroup ID: the first eight bytes of the directory's handle, which is
	// the same number PIDFD_GET_INFO reports for a process in that cgroup.
	ID uint64
	// Via is the directory the ID was read from, or ViaPidfd.
	Via string
}

// ReadOwnCgroup reads the kernel's identity for the cgroup v2 this process is in, and holds
// nothing of it afterwards.
//
// It reads the ID from the cgroup's own directory wherever a cgroup v2 mount shows it, which
// need not be /sys/fs/cgroup: a remote build action sees its runner's tree at /dev/cgroup and
// nothing at /sys/fs/cgroup. A directory counts only if its cgroup.procs lists this process, so
// a path worked out from a misread or covered mount table can never lend its identity. When no
// mount shows the directory, as under Bazel's linux-sandbox, which mounts a fresh sysfs over
// /sys, the kernel is asked through a pidfd, which needs Linux 6.13 or later.
func ReadOwnCgroup() (OwnCgroup, error) {
	var refusals []error
	dirs, err := ownCgroupDirs()
	if err != nil {
		refusals = append(refusals, err)
	}
	for _, dir := range dirs {
		id, err := memberCgroupID(dir)
		if err == nil {
			return OwnCgroup{ID: id, Via: dir}, nil
		}
		refusals = append(refusals, err)
	}
	id, err := PidfdCgroupID(os.Getpid())
	if err == nil {
		return OwnCgroup{ID: id, Via: ViaPidfd}, nil
	}
	refusals = append(refusals, err)
	return OwnCgroup{}, fmt.Errorf("%w: %w", ErrNoOwnCgroup, errors.Join(refusals...))
}

// PidfdCgroupID asks the kernel, through a pidfd, for the cgroup v2 ID of the process pid.
// PIDFD_GET_INFO is in Linux 6.13 and later; an older kernel refuses it.
func PidfdCgroupID(pid int) (uint64, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return 0, fmt.Errorf("reaper: pidfd_open(%d): %w", pid, err)
	}
	defer unix.Close(fd)
	info := unix.PidfdInfo{Mask: unix.PIDFD_INFO_CGROUPID}
	if err := unix.IoctlPidfdInfo(fd, &info); err != nil {
		return 0, fmt.Errorf("reaper: PIDFD_GET_INFO for pid %d, which needs Linux 6.13 or later: %w", pid, err)
	}
	if info.Mask&unix.PIDFD_INFO_CGROUPID == 0 || info.Cgroupid == 0 {
		return 0, fmt.Errorf("%w: PIDFD_GET_INFO for pid %d answered mask %#x and cgroup ID %d", ErrNoKernelID, pid, info.Mask, info.Cgroupid)
	}
	return info.Cgroupid, nil
}

// memberCgroupID pins dir, reads its identity and keeps it only if the kernel lists this process
// among the directory's members.
func memberCgroupID(dir string) (uint64, error) {
	instance, err := Pin(dir)
	if err != nil {
		return 0, err
	}
	defer instance.Close()
	procs, err := instance.open("cgroup.procs")
	if err != nil {
		return 0, fmt.Errorf("reaper: %s: %w", dir, err)
	}
	defer procs.Close()
	body, err := io.ReadAll(procs)
	if err != nil {
		return 0, fmt.Errorf("reaper: read cgroup.procs of %s: %w", dir, err)
	}
	self := strconv.Itoa(os.Getpid())
	if !slices.Contains(strings.Split(string(body), "\n"), self) {
		return 0, fmt.Errorf("reaper: %s is cgroup %d, whose cgroup.procs does not list this process, pid %s", dir, instance.KernelID, self)
	}
	return instance.KernelID, nil
}

func ownCgroupDirs() ([]string, error) {
	membership, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return nil, fmt.Errorf("reaper: read this process's cgroup: %w", err)
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, fmt.Errorf("reaper: read this process's mounts: %w", err)
	}
	return cgroupDirsFor(string(membership), string(mounts))
}

// cgroupDirsFor is every directory that, by the mount table, is the cgroup v2 named in
// membership, in mount-table order. Both files name cgroups relative to the reader's cgroup
// namespace, so a mount whose root is the membership path or one of its ancestors shows it at
// that mount point plus the rest of the path. A mount rooted elsewhere, including above the
// namespace's root, shows nothing that can be named, and is skipped.
func cgroupDirsFor(membership, mountinfo string) ([]string, error) {
	path, err := unifiedPath(membership)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, line := range strings.Split(mountinfo, "\n") {
		before, after, found := strings.Cut(line, " - ")
		if !found {
			continue
		}
		fields, source := strings.Fields(before), strings.Fields(after)
		if len(fields) < 5 || len(source) == 0 || source[0] != "cgroup2" {
			continue
		}
		rest, below := cutCgroupRoot(path, unescapeMountField(fields[3]))
		if !below {
			continue
		}
		dir := filepath.Join(unescapeMountField(fields[4]), rest)
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	if len(dirs) == 0 {
		return nil, fmt.Errorf("reaper: no cgroup v2 mount in this mount namespace shows cgroup %s", path)
	}
	return dirs, nil
}

// unifiedPath is the cgroup v2 path in a /proc/<pid>/cgroup body. A path with a ".." element is
// refused: it names a cgroup outside this cgroup namespace, which no mount made inside it shows,
// and joining it to a mount point would climb out of that mount.
func unifiedPath(membership string) (string, error) {
	for _, line := range strings.Split(membership, "\n") {
		path, found := strings.CutPrefix(line, "0::")
		if !found {
			continue
		}
		if !strings.HasPrefix(path, "/") || slices.Contains(strings.Split(path, "/"), "..") {
			return "", fmt.Errorf("reaper: this process's cgroup v2 path %q is not one a mount in its cgroup namespace can show", path)
		}
		return path, nil
	}
	return "", errors.New("reaper: /proc/self/cgroup names no cgroup v2 membership")
}

// cutCgroupRoot is path relative to root, when root is path or one of its ancestors.
func cutCgroupRoot(path, root string) (string, bool) {
	switch {
	case root == "/":
		return path, true
	case path == root:
		return "/", true
	}
	rest, found := strings.CutPrefix(path, root+"/")
	return "/" + rest, found
}

// unescapeMountField undoes the octal escapes mountinfo writes for a space, tab, newline or
// backslash in a path.
func unescapeMountField(field string) string {
	if !strings.Contains(field, `\`) {
		return field
	}
	var b strings.Builder
	for i := 0; i < len(field); i++ {
		if field[i] == '\\' && i+3 < len(field) {
			if n, err := strconv.ParseUint(field[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(field[i])
	}
	return b.String()
}
