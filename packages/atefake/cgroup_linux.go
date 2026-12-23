package atefake

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	required := root != ""
	if !required {
		root = currentCgroup()
	}
	if root == "" {
		return "", cmd.Start()
	}
	dir := filepath.Join(root, "atefake-"+id)
	if err := os.Mkdir(dir, 0700); err != nil {
		if !required && (errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.EROFS)) {
			return "", cmd.Start()
		}
		return "", err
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
