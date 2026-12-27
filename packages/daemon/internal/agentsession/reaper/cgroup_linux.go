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
	// ErrChallengeBinding means the challenge names another instance, generation or pending
	// request. A drain issued for one cgroup, generation or stop can never settle another.
	ErrChallengeBinding = errors.New("reaper: the drain challenge does not name this instance, generation and pending request")
)

// Challenge is the log-issued proof that admission was sealed and every fork right closed before
// this observation began. It names exactly what it was issued for: the kernel's identity for the
// cgroup instance, the generation, the pending stop request, and the cutoff the log recorded at
// retirement. An observer checks every one of them, so a challenge is never a bare token.
type Challenge struct {
	DrainID    string `json:"drain_id"`
	Cutoff     int64  `json:"cutoff"`
	Generation int64  `json:"generation"`
	RequestSeq int64  `json:"request_seq"`
	InstanceID uint64 `json:"instance_id"`
}

// Observation is one reading of a pinned instance made under a challenge.
type Observation struct {
	Challenge  Challenge `json:"challenge"`
	InstanceID uint64    `json:"instance_id"`
	Empty      bool      `json:"empty"`
}

// Instance is a cgroup pinned by an open directory. Every read and write goes through that
// descriptor, never the path, so a directory swapped in under the same name is never read as this
// instance. KernelID is the kernel's own identity for the pinned handle, which a report binds to;
// inode is the directory's inode, which Check compares against the path.
type Instance struct {
	path     string
	dir      *os.File
	inode    uint64
	KernelID uint64
}

// Pin opens the cgroup at path and records the kernel's own identity for the open handle, which
// a report binds to, beside the directory's inode.
func Pin(path string) (*Instance, error) {
	dir, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("reaper: pin cgroup %s: %w", path, err)
	}
	fail := func(err error) (*Instance, error) {
		return nil, errors.Join(fmt.Errorf("reaper: pin cgroup %s: %w", path, err), dir.Close())
	}
	info, err := dir.Stat()
	if err != nil {
		return fail(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fail(errors.New("no kernel identity"))
	}
	kernel, err := kernelID(int(dir.Fd()))
	if err != nil {
		return fail(err)
	}
	return &Instance{path: path, dir: dir, inode: stat.Ino, KernelID: kernel}, nil
}

// kernelID is the kernel's identity for the open handle fd: the cgroup id the kernel reports for
// a cgroup directory, read through the handle rather than the path. A filesystem that cannot
// answer falls back to the handle's inode, which still tells two live directories apart.
func kernelID(fd int) (uint64, error) {
	handle, _, err := unix.NameToHandleAt(fd, "", unix.AT_EMPTY_PATH)
	if err == nil {
		bytes := handle.Bytes()
		var id uint64
		for n := 0; n < len(bytes) && n < 8; n++ {
			id |= uint64(bytes[n]) << (8 * n)
		}
		if id != 0 {
			return id, nil
		}
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return 0, err
	}
	return stat.Ino, nil
}

func (i *Instance) Close() error { return i.dir.Close() }

// Check reports whether the path still names the pinned instance, by the directory's inode and
// by the kernel's identity for the open handle. A removed, replaced or renamed directory answers
// ErrInstanceChanged.
func (i *Instance) Check() error {
	var now unix.Stat_t
	if err := unix.Stat(i.path, &now); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInstanceChanged, i.path, err)
	}
	if now.Ino != i.inode {
		return fmt.Errorf("%w: %s is inode %d, the pinned instance is %d", ErrInstanceChanged, i.path, now.Ino, i.inode)
	}
	kernel, err := kernelID(int(i.dir.Fd()))
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInstanceChanged, i.path, err)
	}
	if kernel != i.KernelID {
		return fmt.Errorf("%w: %s has kernel id %d, the pinned instance is %d", ErrInstanceChanged, i.path, kernel, i.KernelID)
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

// Observe reads the pinned instance under the drain challenge, for the generation this observer
// serves and the pending stop request it was asked about. It refuses without a challenge, refuses
// a challenge issued for another instance, generation or request, and refuses once the instance is
// no longer the pinned one. So neither a cached reading, a reading of a replacement, nor a drain
// issued for a different cgroup or stop can be reported as this instance's answer.
func (i *Instance) Observe(c Challenge, generation, requestSeq int64) (Observation, error) {
	if c.DrainID == "" {
		return Observation{}, ErrNoChallenge
	}
	switch {
	case c.InstanceID != i.KernelID:
		return Observation{}, fmt.Errorf("%w: the challenge names instance %d, this is %d", ErrChallengeBinding, c.InstanceID, i.KernelID)
	case c.Generation != generation:
		return Observation{}, fmt.Errorf("%w: the challenge names generation %d, this observer serves %d", ErrChallengeBinding, c.Generation, generation)
	case c.RequestSeq != requestSeq:
		return Observation{}, fmt.Errorf("%w: the challenge names request %d, the pending request is %d", ErrChallengeBinding, c.RequestSeq, requestSeq)
	}
	if err := i.Check(); err != nil {
		return Observation{}, err
	}
	empty, err := i.Empty()
	if err != nil {
		return Observation{}, err
	}
	return Observation{Challenge: c, InstanceID: i.KernelID, Empty: empty}, nil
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
