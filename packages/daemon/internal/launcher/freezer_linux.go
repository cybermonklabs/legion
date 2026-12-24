//go:build linux

package launcher

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const cgroupMount = "/sys/fs/cgroup"

func ownCgroup() (string, error) {
	body, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(body), "\n") {
		if path, ok := strings.CutPrefix(line, "0::/"); ok {
			return filepath.Join(cgroupMount, path), nil
		}
	}
	return "", errors.New("the launcher has no cgroup v2 membership")
}

type roleCgroup struct {
	path string
	mu   sync.Mutex
	cpu  map[int]sampledProcess
}

type sampledProcess struct {
	shimwire.ProcessStat
	used time.Time
}

func newRoleCgroup(root string) (*roleCgroup, error) {
	path, err := os.MkdirTemp(root, "legion-role-")
	if err != nil {
		return nil, fmt.Errorf("create a role cgroup in %s: %w", root, err)
	}
	return &roleCgroup{path: path}, nil
}

func (g *roleCgroup) remove() error { return os.Remove(g.path) }

func (g *roleCgroup) attach(attr *syscall.SysProcAttr) (*os.File, error) {
	fd, err := os.Open(g.path)
	if err != nil {
		return nil, err
	}
	attr.UseCgroupFD, attr.CgroupFD = true, int(fd.Fd())
	return fd, nil
}

func (g *roleCgroup) setFrozen(ctx context.Context, frozen bool) error {
	value := "0"
	if frozen {
		value = "1"
	}
	if err := os.WriteFile(filepath.Join(g.path, "cgroup.freeze"), []byte(value), 0); err != nil {
		return err
	}
	return g.waitEvent(ctx, "frozen", value)
}

func (g *roleCgroup) kill() error {
	return os.WriteFile(filepath.Join(g.path, "cgroup.kill"), []byte("1"), 0)
}

func (g *roleCgroup) waitEvent(ctx context.Context, name, value string) error {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	want := []byte(name + " " + value)
	for {
		body, err := os.ReadFile(filepath.Join(g.path, "cgroup.events"))
		if err != nil {
			return err
		}
		for line := range bytes.SplitSeq(body, []byte("\n")) {
			if bytes.Equal(line, want) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for %s in %s: %w", want, g.path, ctx.Err())
		case <-tick.C:
		}
	}
}

func (g *roleCgroup) watch(done <-chan struct{}) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case now := <-tick.C:
			_, _ = g.sample(now, nil)
		}
	}
}

func (g *roleCgroup) sample(now time.Time, idle map[int]uint64) (busy bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	seen := make(map[int]sampledProcess, len(g.cpu))
	if err := g.visitPIDs(func(pid int) error {
		if _, duplicate := seen[pid]; duplicate {
			return nil
		}
		stat, err := shimwire.ReadProcessStat(pid)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		prior := g.cpu[pid]
		used := prior.used
		if prior.Start != stat.Start || prior.CPU != stat.CPU {
			used = now
		}
		seen[pid] = sampledProcess{ProcessStat: stat, used: used}
		if idle == nil || busy || stat.State == 'Z' || stat.State == 'X' {
			return nil
		}
		inside, err := roleLocalPID(pid)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		busy = idle[inside] != stat.Start && ((stat.State != 'S' && stat.State != 'I') || now.Sub(used) <= time.Minute)
		return nil
	}); err != nil {
		return false, err
	}
	g.cpu = seen
	return busy, nil
}

func (g *roleCgroup) visitPIDs(visit func(int) error) error {
	return filepath.WalkDir(g.path, func(path string, entry fs.DirEntry, err error) error {
		if path != g.path && errors.Is(err, os.ErrNotExist) {
			return nil // The role can remove a child group during enumeration.
		}
		if err != nil || !entry.IsDir() {
			return err
		}
		file, err := os.Open(filepath.Join(path, "cgroup.procs"))
		if path != g.path && errors.Is(err, os.ErrNotExist) {
			return filepath.SkipDir
		}
		if err != nil {
			return err
		}
		defer file.Close()
		scan := bufio.NewScanner(file)
		for scan.Scan() {
			pid, err := strconv.Atoi(scan.Text())
			if err != nil {
				return err
			}
			if err := visit(pid); err != nil {
				return err
			}
		}
		return scan.Err()
	})
}

// NSpid is ordered from the proc mount's PID namespace to the process's own.
// A container a role starts can add another column, but not change the role's.
func roleLocalPID(pid int) (int, error) {
	body, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return 0, err
	}
	for line := range bytes.SplitSeq(body, []byte("\n")) {
		if tail, ok := bytes.CutPrefix(line, []byte("NSpid:")); ok {
			fields := bytes.Fields(tail)
			if len(fields) > 1 {
				return strconv.Atoi(string(fields[1]))
			}
			break
		}
	}
	return 0, fmt.Errorf("process %d has no role PID namespace", pid)
}

func admissionPair() (netConn *os.File, child *os.File, err error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	return os.NewFile(uintptr(fds[0]), "launcher-admission"), os.NewFile(uintptr(fds[1]), "shim-admission"), nil
}
