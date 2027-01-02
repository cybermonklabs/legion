package reaper

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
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
	path   string
	dir    *os.File
	handle handle

	// KernelID is the instance's identity as a challenge names it. It is the first eight bytes
	// of the kernel's handle; the whole handle, in i.handle, is what Check compares.
	KernelID uint64
}

// handle is the kernel's own name for a cgroup directory: the opaque bytes it gave, and the type
// that says how to read them. Two handles name the same object only when both match.
type handle struct {
	kind  int32
	bytes []byte
}

func (h handle) same(other handle) bool {
	return h.kind == other.kind && bytes.Equal(h.bytes, other.bytes)
}

func Pin(path string) (*Instance, error) {
	dir, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("reaper: pin cgroup %s: %w", path, err)
	}
	fail := func(err error) (*Instance, error) {
		return nil, errors.Join(fmt.Errorf("reaper: pin cgroup %s: %w", path, err), dir.Close())
	}
	if err := requireCgroup2(int(dir.Fd())); err != nil {
		return fail(err)
	}
	kernel, err := kernelHandle(int(dir.Fd()))
	if err != nil {
		return fail(err)
	}
	return &Instance{path: path, dir: dir, handle: kernel, KernelID: kernelID(kernel)}, nil
}

func requireCgroup2(fd int) error {
	var fs unix.Statfs_t
	if err := unix.Fstatfs(fd, &fs); err != nil {
		return err
	}
	if fs.Type != unix.CGROUP2_SUPER_MAGIC {
		return fmt.Errorf("%w: filesystem type %#x", ErrNotCgroup2, fs.Type)
	}
	return nil
}

func kernelHandle(fd int) (handle, error) {
	raw, _, err := unix.NameToHandleAt(fd, "", unix.AT_EMPTY_PATH)
	if err != nil {
		return handle{}, fmt.Errorf("%w: %w", ErrNoKernelID, err)
	}
	body := raw.Bytes()
	if len(body) < 8 {
		return handle{}, fmt.Errorf("%w: the kernel gave %d bytes", ErrNoKernelID, len(body))
	}
	if binary.NativeEndian.Uint64(body[:8]) == 0 {
		return handle{}, fmt.Errorf("%w: the kernel gave a zero identity", ErrNoKernelID)
	}
	return handle{kind: raw.Type(), bytes: slices.Clone(body)}, nil
}

// kernelID reads the kernfs ID the kernel wrote at the start of the handle, in its own byte order.
func kernelID(h handle) uint64 { return binary.NativeEndian.Uint64(h.bytes[:8]) }

func (i *Instance) Close() error { return i.dir.Close() }

func (i *Instance) FD() int { return int(i.dir.Fd()) }

// Path is where this instance was pinned. The identity is the kernel handle, not the path, but
// the path is what another process must be given to pin the same cgroup itself.
func (i *Instance) Path() string { return i.path }

// Check opens what the path names now and compares the kernel's whole handle for that fresh
// descriptor with the pinned one. Rereading the pinned descriptor would answer the pinned
// identity whatever the path names, so it would detect nothing.
//
// The fresh open is the whole check. O_NOFOLLOW|O_DIRECTORY refuses a symbolic link or a
// non-directory at the path, the filesystem must still be cgroup v2, and the handle is compared
// entire, with its type: the first eight bytes alone would let a replacement on another
// filesystem pass on a prefix collision. The handle covers an inode comparison, including the
// reuse of an inode number that an inode comparison would miss, so no inode comparison sits
// above it answering first and leaving this one unexercised.
func (i *Instance) Check() error {
	named, err := unix.Open(i.path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInstanceChanged, i.path, err)
	}
	defer unix.Close(named)
	if err := requireCgroup2(named); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInstanceChanged, i.path, err)
	}
	kernel, err := kernelHandle(named)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInstanceChanged, i.path, err)
	}
	if !kernel.same(i.handle) {
		return fmt.Errorf("%w: %s has kernel handle %d/%x, the pinned instance is %d/%x", ErrInstanceChanged, i.path, kernel.kind, kernel.bytes, i.handle.kind, i.handle.bytes)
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

// Observe reads this whole instance under the challenge. On a cgroup whose reaper lives inside
// it, `populated` stays 1 while the reaper itself is alive, so this answers the question "is
// everything in this instance gone", which only a separate observer can usefully ask after the
// reaper has exited, or a lost-generation fallback. The reaper's own normal-path report is
// ObserveAs, which answers for the calls it ended.
func (i *Instance) Observe(c Challenge, generation, requestSeq int64) (Observation, error) {
	if err := i.bound(c, generation, requestSeq); err != nil {
		return Observation{}, err
	}
	empty, err := i.Empty()
	if err != nil {
		return Observation{}, err
	}
	return Observation{Challenge: c, InstanceID: i.KernelID, Empty: empty}, nil
}

// ObserveAs answers the challenge with an emptiness the caller established, for a reporter that
// cannot use this instance's own `populated` because it is itself inside it. The challenge is
// bound and the instance re-checked exactly as for Observe, so the reading still cannot be
// relabelled or made about a replaced cgroup.
func (i *Instance) ObserveAs(c Challenge, generation, requestSeq int64, empty bool) (Observation, error) {
	if err := i.bound(c, generation, requestSeq); err != nil {
		return Observation{}, err
	}
	return Observation{Challenge: c, InstanceID: i.KernelID, Empty: empty}, nil
}

// bound refuses a challenge issued for another instance, generation or request, and refuses an
// instance that is no longer the one pinned.
func (i *Instance) bound(c Challenge, generation, requestSeq int64) error {
	if c.DrainID == "" {
		return ErrNoChallenge
	}
	switch {
	case c.InstanceID != i.KernelID:
		return fmt.Errorf("%w: the challenge names instance %d, this is %d", ErrChallengeBinding, c.InstanceID, i.KernelID)
	case c.Generation != generation:
		return fmt.Errorf("%w: the challenge names generation %d, this observer serves %d", ErrChallengeBinding, c.Generation, generation)
	case c.RequestSeq != requestSeq:
		return fmt.Errorf("%w: the challenge names request %d, the pending request is %d", ErrChallengeBinding, c.RequestSeq, requestSeq)
	}
	return i.Check()
}

func (i *Instance) open(name string) (*os.File, error) { return i.openIn(name, unix.O_RDONLY) }

func (i *Instance) openWrite(name string) (*os.File, error) { return i.openIn(name, unix.O_WRONLY) }

// openIn opens one of the pinned cgroup's own control files through the pinned descriptor. The
// file must be that directory's own: no symlink, nothing outside it, and no mount crossed, so a
// file bind-mounted over cgroup.kill or cgroup.events cannot redirect a kill to another cgroup or
// lend it another cgroup's population.
func (i *Instance) openIn(name string, mode int) (*os.File, error) {
	fd, err := unix.Openat2(int(i.dir.Fd()), name, &unix.OpenHow{
		Flags:   uint64(mode | unix.O_CLOEXEC),
		Resolve: unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH,
	})
	if err != nil {
		return nil, fmt.Errorf("reaper: open %s of the pinned cgroup: %w", name, err)
	}
	return os.NewFile(uintptr(fd), name), nil
}
