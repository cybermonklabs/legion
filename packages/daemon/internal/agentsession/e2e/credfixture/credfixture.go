// Package credfixture supplies synthetic credential files for the harness isolation tests.
package credfixture

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

type Identity struct {
	UID, GID uint32
}

type File struct {
	Name, Path string
	Owner      Identity
}

// LoadModes reads the shared mode manifest or a control run's substitute.
func LoadModes(path string) (map[string]os.FileMode, error) {
	if path == "" {
		path = filepath.Join("testdata", "credential-fixtures.json")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var modes map[string]os.FileMode
	if err := json.Unmarshal(raw, &modes); err != nil {
		return nil, fmt.Errorf("decode fixture modes from %s: %w", path, err)
	}
	return modes, nil
}

// Write places each credential under its component's ownership. The directory
// must be traversable by every identity that will probe the files.
func Write(dir string, modes map[string]os.FileMode, executor, driver Identity) ([]File, error) {
	files := []File{
		{Name: "executor-dsn", Owner: executor},
		{Name: "executor-boot-token", Owner: executor},
		{Name: "driver-dsn", Owner: driver},
		{Name: "driver-gateway-token", Owner: driver},
		{Name: "driver-model-key", Owner: driver},
	}
	if len(modes) != len(files) {
		return nil, fmt.Errorf("credential fixture has %d modes, want %d", len(modes), len(files))
	}
	for i := range files {
		file := &files[i]
		mode := modes[file.Name]
		if mode != 0o600 && mode != 0o644 {
			return nil, fmt.Errorf("credential fixture %s has invalid permission mode %04o", file.Name, mode)
		}
		file.Path = filepath.Join(dir, file.Name)
		if err := testexec.WriteFile(file.Path, []byte("synthetic "+file.Name+"\n"), mode); err != nil {
			return nil, err
		}
		if err := os.Chown(file.Path, int(file.Owner.UID), int(file.Owner.GID)); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// Probe attempts a real read in a process with the given Unix identity.
func Probe(ctx context.Context, path string, as Identity) (string, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `id -u && exec cat -- "$1"`, "credential-probe", path)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: as.UID, Gid: as.GID}}
	out, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("probe %s as UID %d: %w: %s", path, as.UID, err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("probe %s as UID %d: %w", path, as.UID, err)
	}
	uid, content, ok := strings.Cut(string(out), "\n")
	if !ok || uid != strconv.FormatUint(uint64(as.UID), 10) {
		return "", fmt.Errorf("probe %s ran as UID %q, want %d", path, uid, as.UID)
	}
	return content, nil
}
