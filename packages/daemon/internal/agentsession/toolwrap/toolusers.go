package toolwrap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hosttrust"
	"gopkg.in/yaml.v3"
)

type toolUsers struct {
	Users []string `yaml:"users"`
}

type toolUser struct {
	Name   string
	UID    uint32
	GID    uint32
	Groups []uint32
	Home   string
}

func loadToolUsers(ctx context.Context, path string, executorUID uint32) (map[string]toolUser, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open tool users %s: %w", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat tool users %s: %w", path, err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("tool users %s must be a root-owned regular file not writable by group or others", path)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read tool users %s: %w", path, err)
	}
	return parseToolUsers(ctx, data, executorUID)
}

func parseToolUsers(ctx context.Context, data []byte, executorUID uint32) (map[string]toolUser, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var config toolUsers
	if err := dec.Decode(&config); err != nil {
		return nil, fmt.Errorf("read tool users: %w", err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("multiple YAML documents")
		}
		return nil, fmt.Errorf("read tool users: %w", err)
	}
	users := make(map[string]toolUser, len(config.Users))
	for _, name := range config.Users {
		if name == "" || strings.TrimSpace(name) != name || strings.ContainsAny(name, ":\x00\r\n") {
			return nil, fmt.Errorf("tool users: invalid user name %q", name)
		}
		if _, exists := users[name]; exists {
			return nil, fmt.Errorf("tool users: duplicate user %q", name)
		}
		u, err := resolveToolUser(ctx, name, executorUID)
		if err != nil {
			return nil, err
		}
		users[name] = u
	}
	return users, nil
}

func resolveToolUser(ctx context.Context, name string, executorUID uint32) (toolUser, error) {
	for _, path := range []string{"/usr/bin/getent", "/usr/bin/id"} {
		if err := hosttrust.CheckPath(path, 0); err != nil {
			return toolUser{}, fmt.Errorf("tool users: NSS executable %s: %w", path, err)
		}
	}
	passwd, err := nssOutput(ctx, "/usr/bin/getent", "passwd", "--", name)
	if err != nil {
		return toolUser{}, fmt.Errorf("tool users: resolve %q: %w", name, err)
	}
	fields := strings.Split(strings.TrimSuffix(passwd, "\n"), ":")
	if len(fields) != 7 || fields[0] != name || strings.ContainsAny(passwd, "\r\x00") || strings.Contains(strings.TrimSuffix(passwd, "\n"), "\n") {
		return toolUser{}, fmt.Errorf("tool users: noncanonical passwd entry for %q", name)
	}
	uid, err := strconv.ParseUint(fields[2], 10, 32)
	if err != nil || uid == 0 || uint32(uid) == executorUID {
		return toolUser{}, fmt.Errorf("tool users: user %q is not an allowed canonical user", name)
	}
	gid, err := strconv.ParseUint(fields[3], 10, 32)
	if err != nil || !filepath.IsAbs(fields[5]) {
		return toolUser{}, fmt.Errorf("tool users: invalid passwd entry for %q", name)
	}
	uidText, err := nssOutput(ctx, "/usr/bin/id", "-u", "--", name)
	if err != nil || strings.TrimSpace(uidText) != fields[2] {
		return toolUser{}, fmt.Errorf("tool users: inconsistent uid for %q: %w", name, err)
	}
	gidText, err := nssOutput(ctx, "/usr/bin/id", "-g", "--", name)
	if err != nil || strings.TrimSpace(gidText) != fields[3] {
		return toolUser{}, fmt.Errorf("tool users: inconsistent gid for %q: %w", name, err)
	}
	groupText, err := nssOutput(ctx, "/usr/bin/id", "-G", "--", name)
	if err != nil {
		return toolUser{}, fmt.Errorf("tool users: resolve groups for %q: %w", name, err)
	}
	var groups []uint32
	primary := false
	for _, word := range strings.Fields(groupText) {
		group, err := strconv.ParseUint(word, 10, 32)
		if err != nil {
			return toolUser{}, fmt.Errorf("tool users: invalid group for %q: %w", name, err)
		}
		groups = append(groups, uint32(group))
		primary = primary || group == gid
	}
	if !primary {
		return toolUser{}, fmt.Errorf("tool users: groups for %q omit the primary gid", name)
	}
	return toolUser{Name: name, UID: uint32(uid), GID: uint32(gid), Groups: groups, Home: fields[5]}, nil
}

func nssOutput(ctx context.Context, path string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = []string{"LC_ALL=C"}
	out, err := cmd.Output()
	return string(out), err
}

