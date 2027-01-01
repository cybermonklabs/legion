package atefake

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type cgroup string

func currentCgroup() string {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if path, ok := strings.CutPrefix(line, "0::/"); ok {
			root := filepath.Join("/sys/fs/cgroup", path)
			if filepath.IsLocal(path) || path == "" {
				return root
			}
		}
	}
	return ""
}

func startInCgroup(cmd *exec.Cmd, root, id string) (cgroup, error) {
	if root != "" {
		return startInCgroupAt(cmd, root, id, true)
	}
	if root = currentCgroup(); root == "" {
		return "", cmd.Start()
	}
	return startInCgroupAt(cmd, root, id, false)
}

func startInCgroupAt(cmd *exec.Cmd, root, id string, required bool) (cgroup, error) {
	dir := filepath.Join(root, "atefake-"+id)
	if err := os.Mkdir(dir, 0700); err != nil {
		if !required && (errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.EROFS)) {
			return "", cmd.Start()
		}
		return "", err
	}
	if _, err := os.Stat(filepath.Join(dir, "cgroup.kill")); err != nil {
		if rmErr := os.Remove(dir); rmErr != nil {
			return "", errors.Join(err, rmErr)
		}
		if !required && errors.Is(err, os.ErrNotExist) {
			return "", cmd.Start()
		}
		return "", fmt.Errorf("cgroup %s cannot be stopped: it needs cgroup.kill, from Linux 5.14: %w", dir, err)
	}
	f, err := os.Open(dir)
	if err != nil {
		return "", errors.Join(err, os.Remove(dir))
	}
	cmd.SysProcAttr.UseCgroupFD = true
	cmd.SysProcAttr.CgroupFD = int(f.Fd())
	err = cmd.Start()
	_ = f.Close()
	if err != nil {
		return "", errors.Join(err, os.Remove(dir))
	}
	return cgroup(dir), nil
}

func (g cgroup) freeze(ctx context.Context, stop bool) error {
	bit := "0"
	if stop {
		bit = "1"
	}
	if err := g.write("cgroup.freeze", bit); err != nil {
		return err
	}
	return g.wait(ctx, "frozen "+bit)
}

func (g cgroup) kill(ctx context.Context) error {
	if err := g.write("cgroup.kill", "1"); err != nil {
		return err
	}
	if err := g.wait(ctx, "populated 0"); err != nil {
		return err
	}
	return removeCgroups(string(g))
}

func removeCgroups(path string) error {
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if err := removeCgroups(filepath.Join(path, entry.Name())); err != nil {
				return err
			}
		}
	}
	return os.Remove(path)
}

func (g cgroup) write(file, value string) error {
	return os.WriteFile(filepath.Join(string(g), file), []byte(value), 0600)
}

func (g cgroup) wait(ctx context.Context, event string) error {
	path := filepath.Join(string(g), "cgroup.events")
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for line := range strings.SplitSeq(string(b), "\n") {
			if line == event {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w", event, ctx.Err())
		case <-tick.C:
		}
	}
}

func processGroupMembers(ctx context.Context, pgid int) ([]groupMember, error) {
	proc, err := os.Open("/proc")
	if err != nil {
		return nil, err
	}
	defer proc.Close()
	names, err := proc.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	var members []groupMember
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pid, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		group, err := syscall.Getpgid(pid)
		if errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EPERM) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if group != pgid {
			continue
		}
		dir := "/proc/" + name
		state, parent, err := readTaskStat(dir + "/stat")
		if exitedDuringScan(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		stopped := stoppedTask(state)
		if stopped {
			tasks, err := procReadDir(dir + "/task")
			if exitedDuringScan(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			for _, task := range tasks {
				if task.Name() == name {
					continue
				}
				state, _, err := readTaskStat(dir + "/task/" + task.Name() + "/stat")
				if exitedDuringScan(err) {
					continue
				}
				if err != nil {
					return nil, err
				}
				if !stoppedTask(state) {
					stopped = false
					break
				}
			}
		}
		members = append(members, groupMember{pid: pid, parent: parent, stopped: stopped})
	}
	return members, nil
}

var (
	procReadDir  = os.ReadDir
	procReadFile = os.ReadFile
)

func exitedDuringScan(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func readTaskStat(path string) (byte, int, error) {
	data, err := procReadFile(path)
	if err != nil {
		return 0, 0, err
	}
	end := bytes.LastIndexByte(data, ')')
	if end < 0 || end+3 >= len(data) || data[end+1] != ' ' || data[end+3] != ' ' {
		return 0, 0, fmt.Errorf("invalid process stat: %s", path)
	}
	parent, _, ok := bytes.Cut(data[end+4:], []byte{' '})
	if !ok {
		return 0, 0, fmt.Errorf("missing parent in process stat: %s", path)
	}
	pid, err := strconv.Atoi(string(parent))
	return data[end+2], pid, err
}
