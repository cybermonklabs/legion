package reaper

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

var (
	// ErrInstanceChanged means the directory at the pinned path is no longer the pinned instance:
	// it was removed, replaced or renamed away. A report must never be attributed to it.
	ErrInstanceChanged = errors.New("reaper: the cgroup instance at that path is not the pinned one")
	// ErrNoChallenge is an observation attempted without the drain challenge it must carry. A
	// reading made before the challenge cannot be labelled with it afterwards.
	ErrNoChallenge = errors.New("reaper: an observation needs its drain challenge first")
)

// Challenge is the log-issued proof that admission was sealed and every fork right closed before
// this observation began.
type Challenge struct {
	DrainID string `json:"drain_id"`
	Cutoff  int64  `json:"cutoff"`
}

// Observation is one reading of a pinned instance made under a challenge.
type Observation struct {
	Challenge  Challenge `json:"challenge"`
	InstanceID uint64    `json:"instance_id"`
	Empty      bool      `json:"empty"`
}

// Instance is a cgroup pinned by an open directory. Every read and write goes through that
// descriptor, never the path, so a directory swapped in under the same name is never read as this
// instance. ID is the pinned directory's inode, the identity a report binds to.
type Instance struct {
	path string
	dir  *os.File
	ID   uint64
}

// Pin opens the cgroup at path and records its kernel identity.
func Pin(path string) (*Instance, error) {
	dir, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("reaper: pin cgroup %s: %w", path, err)
	}
	info, err := dir.Stat()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("reaper: pin cgroup %s: %w", path, err), dir.Close())
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, errors.Join(fmt.Errorf("reaper: pin cgroup %s: no kernel identity", path), dir.Close())
	}
	return &Instance{path: path, dir: dir, ID: stat.Ino}, nil
}

func (i *Instance) Close() error { return i.dir.Close() }

// Check reports whether the path still names the pinned instance. A removed, replaced or renamed
// directory answers ErrInstanceChanged.
func (i *Instance) Check() error {
	var now unix.Stat_t
	if err := unix.Stat(i.path, &now); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInstanceChanged, i.path, err)
	}
	if now.Ino != i.ID {
		return fmt.Errorf("%w: %s is inode %d, the pinned instance is %d", ErrInstanceChanged, i.path, now.Ino, i.ID)
	}
	return nil
}

// Empty reports the kernel's own answer for the pinned instance: whether no process is in it.
func (i *Instance) Empty() (bool, error) {
	f, err := i.open("cgroup.events")
	if err != nil {
		return false, err
	}
	defer f.Close()
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		field, value, ok := strings.Cut(strings.TrimSpace(lines.Text()), " ")
		if ok && field == "populated" {
			return value == "0", nil
		}
	}
	if err := lines.Err(); err != nil {
		return false, fmt.Errorf("reaper: read cgroup.events: %w", err)
	}
	return false, errors.New("reaper: cgroup.events names no populated state")
}

// Kill asks the kernel to end every process of the pinned instance at once.
func (i *Instance) Kill() error {
	f, err := i.openWrite("cgroup.kill")
	if err != nil {
		return err
	}
	_, err = f.WriteString("1")
	return errors.Join(err, f.Close())
}

// Observe reads the pinned instance under the drain challenge. It refuses without a challenge,
// and it refuses once the instance is no longer the pinned one, so neither a cached reading nor a
// reading of a replacement can be reported as this instance's.
func (i *Instance) Observe(c Challenge) (Observation, error) {
	if c.DrainID == "" {
		return Observation{}, ErrNoChallenge
	}
	if err := i.Check(); err != nil {
		return Observation{}, err
	}
	empty, err := i.Empty()
	if err != nil {
		return Observation{}, err
	}
	return Observation{Challenge: c, InstanceID: i.ID, Empty: empty}, nil
}

func (i *Instance) open(name string) (*os.File, error) {
	fd, err := unix.Openat(int(i.dir.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("reaper: open %s of the pinned cgroup: %w", name, err)
	}
	return os.NewFile(uintptr(fd), name), nil
}

func (i *Instance) openWrite(name string) (*os.File, error) {
	fd, err := unix.Openat(int(i.dir.Fd()), name, unix.O_WRONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("reaper: open %s of the pinned cgroup: %w", name, err)
	}
	return os.NewFile(uintptr(fd), name), nil
}
