package reaper

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

var (
	ErrInstanceChanged  = errors.New("reaper: the cgroup instance at that path is not the pinned one")
	ErrNoChallenge      = errors.New("reaper: an observation needs its drain challenge first")
	ErrChallengeBinding = errors.New("reaper: the drain challenge does not name this instance, generation and pending request")
	ErrNotCgroup2       = errors.New("reaper: the path is not a cgroup v2 directory")
	ErrNoKernelID       = errors.New("reaper: the kernel gave no identity for the pinned cgroup")
)

type Challenge struct {
	DrainID    string `json:"drain_id"`
	Cutoff     int64  `json:"cutoff"`
	Generation int64  `json:"generation"`
	RequestSeq int64  `json:"request_seq"`
	InstanceID uint64 `json:"instance_id"`
}

type Observation struct {
	Challenge  Challenge `json:"challenge"`
	InstanceID uint64    `json:"instance_id"`
	Empty      bool      `json:"empty"`
}

type Instance struct {
	path           string
	dir            *os.File
	inode          uint64
	KernelID       uint64
	kernelIdentity bool
}

func Pin(path string) (*Instance, error) { return pin(path, true) }

func pin(path string, kernelIdentity bool) (*Instance, error) {
	dir, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("reaper: pin cgroup %s: %w", path, err)
	}
	fail := func(err error) (*Instance, error) {
		return nil, errors.Join(fmt.Errorf("reaper: pin cgroup %s: %w", path, err), dir.Close())
	}
	if kernelIdentity {
		var fs unix.Statfs_t
		if err := unix.Fstatfs(int(dir.Fd()), &fs); err != nil {
			return fail(err)
		}
		if fs.Type != unix.CGROUP2_SUPER_MAGIC {
			return fail(fmt.Errorf("%w: filesystem type %#x", ErrNotCgroup2, fs.Type))
		}
	}
	info, err := dir.Stat()
	if err != nil {
		return fail(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fail(errors.New("no kernel identity"))
	}
	kernel := stat.Ino
	if kernelIdentity {
		if kernel, err = kernelID(int(dir.Fd())); err != nil {
			return fail(err)
		}
	}
	return &Instance{path: path, dir: dir, inode: stat.Ino, KernelID: kernel, kernelIdentity: kernelIdentity}, nil
}

func kernelID(fd int) (uint64, error) {
	handle, _, err := unix.NameToHandleAt(fd, "", unix.AT_EMPTY_PATH)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrNoKernelID, err)
	}
	bytes := handle.Bytes()
	if len(bytes) < 8 {
		return 0, fmt.Errorf("%w: the kernel gave %d bytes", ErrNoKernelID, len(bytes))
	}
	id := binary.LittleEndian.Uint64(bytes[:8])
	if id == 0 {
		return 0, fmt.Errorf("%w: the kernel gave a zero identity", ErrNoKernelID)
	}
	return id, nil
}

func (i *Instance) Close() error { return i.dir.Close() }

func (i *Instance) FD() int { return int(i.dir.Fd()) }

func (i *Instance) Check() error {
	var now unix.Stat_t
	if err := unix.Lstat(i.path, &now); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInstanceChanged, i.path, err)
	}
	if now.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("%w: %s is no longer a directory", ErrInstanceChanged, i.path)
	}
	if now.Ino != i.inode {
		return fmt.Errorf("%w: %s is inode %d, the pinned instance is %d", ErrInstanceChanged, i.path, now.Ino, i.inode)
	}
	if !i.kernelIdentity {
		return nil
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

func (i *Instance) Kill() error {
	f, err := i.openWrite("cgroup.kill")
	if err != nil {
		return err
	}
	_, err = f.WriteString("1")
	return errors.Join(err, f.Close())
}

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
