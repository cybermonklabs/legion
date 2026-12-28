package fixtureenv

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/lookpath"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/workerbin"
)

func reaches(key string) bool {
	for _, prefix := range []string{"LEGION_", "GIT_", "JJ_", "GH_", "GITHUB_", "PUBLIC_LEAK_CHECK"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return key == "SSH_AUTH_SOCK" || key == "SSH_ASKPASS"
}

func placesSession(key string) bool {
	return key == "OMP_SESSION_SQL_DSN_FILE" || key == "OMP_SESSION_STORAGE" ||
		key == "OMP_SESSION_SQL_DSN"
}

func guarded(key string) bool {
	return reaches(key) || placesSession(key)
}

var imageGit = workerbin.ImageGit

func withoutImageWrappers(path string) string {
	image, err := os.Stat(imageGit)
	if err != nil {
		return path
	}
	entries := slices.DeleteFunc(filepath.SplitList(path), func(entry string) bool {
		if entry == "" {
			return false
		}
		git, err := os.Stat(filepath.Join(entry, "git"))
		return err == nil && os.SameFile(git, image)
	})
	return strings.Join(entries, string(filepath.ListSeparator))
}

func testInput(key string, keep []string) bool {
	return strings.HasPrefix(key, "LEGION_TEST_") || strings.HasPrefix(key, "LEGION_E2E") ||
		key == "LEGION_GO_JOB_ARTIFACTS" || key == "GITHUB_ACTIONS" || slices.Contains(keep, key)
}

var guardedKeep []string

var unguarded []string

func Guard(keep ...string) error {
	first := guardedKeep == nil
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !guarded(key) || testInput(key, keep) {
			continue
		}
		if first {
			unguarded = append(unguarded, entry)
		}
		if key == "GIT_ALLOW_PROTOCOL" {
			continue
		}
		if err := os.Unsetenv(key); err != nil {
			return fmt.Errorf("fixtureenv: unset %s: %w", key, err)
		}
	}
	own := os.Getenv("PATH")
	path := withoutImageWrappers(own)
	tools, err := realTools(path)
	if err != nil {
		return err
	}
	if tools != "" {
		rest := slices.DeleteFunc(filepath.SplitList(path), func(entry string) bool { return entry == tools })
		path = strings.Join(append([]string{tools}, rest...), string(filepath.ListSeparator))
	}
	if path != own {
		if first {
			unguarded = append(unguarded, "PATH="+own)
		}
		if err := os.Setenv("PATH", path); err != nil {
			return fmt.Errorf("fixtureenv: set PATH: %w", err)
		}
	}
	if err := os.Setenv("GIT_ALLOW_PROTOCOL", "file"); err != nil {
		return fmt.Errorf("fixtureenv: set GIT_ALLOW_PROTOCOL: %w", err)
	}
	guardedKeep = append([]string{}, keep...)
	return nil
}

func MustGuard(keep ...string) {
	if err := Guard(keep...); err != nil {
		guardFailed(err)
	}
}

func guardFailed(err error) {
	fmt.Fprintln(os.Stderr, "TestMain:", err)
	os.Exit(1)
}

const parentExe = `readlink "/proc/$PPID/exe"`

func realTools(path string) (string, error) {
	if runtime.GOOS != "linux" {
		return "", nil
	}
	work, err := os.MkdirTemp("", "fixtureenv-tools-")
	if err != nil {
		return "", fmt.Errorf("fixtureenv: make the directory the real git and jj are read in: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()
	emptyConfig := filepath.Join(work, "jj-config.toml")
	if err := os.WriteFile(emptyConfig, nil, 0o600); err != nil {
		return "", fmt.Errorf("fixtureenv: write the empty jj configuration: %w", err)
	}
	targets := map[string]string{}
	for _, tool := range []struct {
		name string
		args []string
		env  []string
	}{
		{"git", []string{"-c", "alias.binary=!" + parentExe, "binary"}, []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}},
		{"jj", []string{"util", "exec", "--", "sh", "-c", parentExe}, []string{"JJ_CONFIG=" + emptyConfig}},
	} {
		onPath, found := lookpath.On(path, tool.name)
		if !found {
			continue
		}
		if tool.name == "git" {
			if declared := os.Getenv("LEGION_TEST_GIT"); filepath.IsAbs(declared) {
				selected, selectedErr := os.Stat(onPath)
				pinned, pinnedErr := os.Stat(declared)
				if selectedErr == nil && pinnedErr == nil && os.SameFile(selected, pinned) {
					targets[tool.name] = declared
					continue
				}
			}
		}
		binary, err := runningBinary(work, path, onPath, tool.args, tool.env)
		if err != nil {
			return "", fmt.Errorf("fixtureenv: %w", err)
		}
		targets[tool.name] = binary
	}
	if len(targets) == 0 {
		return "", nil
	}
	return linkDir(targets)
}

const runningBinaryTimeout = 30 * time.Second

func runningBinary(dir, path, onPath string, args, env []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), runningBinaryTimeout)
	defer cancel()
	return runningBinaryContext(ctx, dir, path, onPath, args, env)
}

func runningBinaryContext(ctx context.Context, dir, path, onPath string, args, env []string) (string, error) {
	cmd := exec.CommandContext(ctx, onPath, args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "PATH="+path), env...)
	cmd.WaitDelay = 5 * time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", fmt.Errorf("could not read the program %s runs: `%s %s` did not answer within %s: %w; stderr: %s",
			onPath, onPath, strings.Join(args, " "), runningBinaryTimeout, ctx.Err(), stderr.String())
	}
	binary := strings.TrimSpace(string(out))
	if err == nil && filepath.IsAbs(binary) {
		_, err = os.Stat(binary)
		if err == nil {
			return binary, nil
		}
	}
	return "", fmt.Errorf("could not read the program %s runs: `%s %s` answered %q (%v), and reading it needs Linux's /proc; stderr: %s",
		onPath, onPath, strings.Join(args, " "), binary, err, stderr.String())
}

func linkDir(targets map[string]string) (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("fixtureenv: find the cache that holds the real git and jj: %w", err)
	}
	parent := filepath.Join(cache, "legion-fixtureenv")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", fmt.Errorf("fixtureenv: make %s: %w", parent, err)
	}
	hash := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(targets)) {
		fmt.Fprintf(hash, "%s=%s\n", name, targets[name])
	}
	dir := filepath.Join(parent, hex.EncodeToString(hash.Sum(nil))[:16])
	if holds(dir, targets) {
		return dir, nil
	}
	made, err := os.MkdirTemp(parent, filepath.Base(dir)+".")
	if err != nil {
		return "", fmt.Errorf("fixtureenv: make the links to the real git and jj: %w", err)
	}
	for name, target := range targets {
		if err := os.Symlink(target, filepath.Join(made, name)); err != nil {
			_ = os.RemoveAll(made)
			return "", fmt.Errorf("fixtureenv: link %s: %w", name, err)
		}
	}
	if err := os.Rename(made, dir); err != nil {
		_ = os.RemoveAll(made)
		if holds(dir, targets) {
			return dir, nil
		}
		return "", fmt.Errorf("fixtureenv: put the links to the real git and jj at %s: %w", dir, err)
	}
	return dir, nil
}

func holds(dir string, targets map[string]string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != len(targets) {
		return false
	}
	for name, target := range targets {
		if got, err := os.Readlink(filepath.Join(dir, name)); err != nil || got != target {
			return false
		}
	}
	return true
}

func Live(t testing.TB) {
	t.Helper()
	if guardedKeep == nil {
		return
	}
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	if err := os.Unsetenv("GIT_ALLOW_PROTOCOL"); err != nil {
		t.Fatalf("fixtureenv: unset GIT_ALLOW_PROTOCOL: %v", err)
	}
	for _, entry := range unguarded {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
}

func RequireGuarded(t testing.TB) {
	t.Helper()
	if guardedKeep == nil {
		t.Fatal("the package's TestMain never called fixtureenv.Guard")
	}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if guarded(key) && !testInput(key, guardedKeep) && key != "GIT_ALLOW_PROTOCOL" && key != "JJ_CONFIG" {
			t.Errorf("the test process holds %s, which Guard takes out", key)
		}
	}
	if path := os.Getenv("PATH"); withoutImageWrappers(path) != path {
		t.Errorf("PATH=%s holds a directory of Legion's image wrappers, which Guard takes out", path)
	}
	if got := os.Getenv("GIT_ALLOW_PROTOCOL"); got != "file" {
		t.Errorf("GIT_ALLOW_PROTOCOL=%q, want file", got)
	}
}

func Isolated(home string) []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return guarded(key) || key == "HOME" || key == "XDG_CONFIG_HOME" || key == "XDG_STATE_HOME"
	})
	env = append(env, Home(home)...)
	return append(env,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL=file",
		"GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion-test@example.invalid",
		"GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion-test@example.invalid",
		"JJ_USER=Legion test", "JJ_EMAIL=legion-test@example.invalid",
	)
}

func Home(home string) []string {
	return []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"JJ_CONFIG=" + filepath.Join(home, "no-jj-config.toml"),
	}
}

func Unset(t testing.TB, names ...string) {
	t.Helper()
	for _, name := range names {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
}
