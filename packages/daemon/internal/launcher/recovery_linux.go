//go:build linux

package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// stopActorChildren runs only in the actor's PID namespace. Its proof is a
// kernel cgroup census, not a one-time /proc scan that can miss a new child
// while its parent exits. The shared activation gate excludes launcher starts.
func stopActorChildren(ctx context.Context) error {
	pid, err := os.Readlink("/proc/self")
	if err != nil {
		return err
	}
	if os.Getpid() != 1 || pid != "1" {
		return errors.New("launcher is not PID 1 in its proc namespace")
	}
	root, err := ownCgroup()
	if err != nil {
		return err
	}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		alone, err := stopRootChildren(root)
		if err != nil {
			return err
		}
		if alone {
			// Children have no writable path back to the actor's root cgroup.
			// After the root holds only PID 1, each existing child subtree can
			// be killed and verified empty without any source of new siblings.
			entries, err := os.ReadDir(root)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				group := &roleCgroup{path: filepath.Join(root, entry.Name())}
				err := group.kill()
				if err == nil {
					err = group.waitEvent(ctx, "populated", "0")
				}
				if errors.Is(err, os.ErrNotExist) {
					if _, statErr := os.Stat(group.path); errors.Is(statErr, os.ErrNotExist) {
						continue // The kernel can remove only an empty cgroup.
					}
				}
				if err != nil {
					return err
				}
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func stopRootChildren(root string) (bool, error) {
	body, err := os.ReadFile(filepath.Join(root, "cgroup.procs"))
	if err != nil {
		return false, err
	}
	foundInit, other := false, false
	for _, raw := range strings.Fields(string(body)) {
		pid, err := strconv.Atoi(raw)
		if err != nil || pid <= 0 {
			return false, fmt.Errorf("unreadable actor root process %q", raw)
		}
		if pid == 1 {
			foundInit = true
			continue
		}
		other = true
		fd, err := unix.PidfdOpen(pid, 0)
		if errors.Is(err, unix.ESRCH) {
			continue
		}
		if err != nil {
			return false, err
		}
		err = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
		_ = unix.Close(fd)
		if err != nil && !errors.Is(err, unix.ESRCH) {
			return false, err
		}
	}
	if !foundInit {
		return false, errors.New("actor cgroup census did not see PID 1")
	}
	return !other, nil
}
