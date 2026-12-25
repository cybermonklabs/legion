package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/vwsgit"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestVirtualRoutingLeavesCheckoutOnSystemGit(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "checkout")
	if out, err := exec.Command(workerSystemGit, "init", "--quiet", dir).CombinedOutput(); err != nil {
		t.Fatalf("make the ordinary checkout: %v\n%s", err, out)
	}
	args := []string{"-C", dir, "-c", "core.abbrev=12", "status", "--porcelain"}
	got, routed, err := virtualGitCommand(t.Context(), workerSystemGit, args, nil, gitSubcommand(args))
	if err != nil || got != workerSystemGit || !slices.Equal(routed, args) {
		t.Fatalf("ordinary checkout routed to %q %q, %v; want %q %q", got, routed, err, workerSystemGit, args)
	}
	got, routed, err = routeVirtualGit(t.Context(), workerSystemGit, args, nil, gitSubcommand(args), workspace.OpenVirtualGit)
	if err != nil || got != workerSystemGit || !slices.Equal(routed, args) {
		t.Fatalf("ordinary checkout after the repository probe routed to %q %q, %v", got, routed, err)
	}
}

type virtualGitFixture struct {
	t       *testing.T
	w       vwsgit.Workspace
	env     []string
	records int
}

func newVirtualGitFixture(t *testing.T) *virtualGitFixture {
	t.Helper()
	root := t.TempDir()
	dir, clone := filepath.Join(root, "worktree"), filepath.Join(root, "clone")
	f := &virtualGitFixture{
		t:   t,
		env: []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C"},
		w:   vwsgit.Workspace{Dir: root, BootID: "fixture-boot"},
	}
	f.git("init", "--quiet", "--object-format=sha1", "--template=", clone)
	f.w.Dir = clone
	if err := os.WriteFile(filepath.Join(clone, "tracked"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.git("add", "tracked")
	f.git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "-m", "base")
	f.git("worktree", "add", "--quiet", "--detach", dir)
	f.w.Dir = dir
	f.w.Base = strings.TrimSpace(f.git("rev-parse", "HEAD"))
	f.w.GitDir = strings.TrimSpace(f.git("rev-parse", "--absolute-git-dir"))
	f.w.Record = func(context.Context) ([]vwsgit.Change, error) {
		f.records++
		return nil, fmt.Errorf("overlay record unavailable: %w", os.ErrNotExist)
	}
	return f
}

func (f *virtualGitFixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.CommandContext(f.t.Context(), workerSystemGit, append([]string{"-C", f.w.Dir}, args...)...)
	cmd.Env = f.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %q: %v\n%s", args, err, out)
	}
	return string(out)
}

func (f *virtualGitFixture) route(args ...string) (string, []string, error) {
	f.t.Helper()
	args = append([]string{"-C", f.w.Dir}, args...)
	return routeVirtualGit(f.t.Context(), workerSystemGit, args, f.env, gitSubcommand(args),
		func(dir, gitDir string, _ vwsgit.Run) (vwsgit.Workspace, bool, error) {
			if dir != f.w.Dir || gitDir != f.w.GitDir {
				f.t.Fatalf("Git found worktree %q with Git directory %q, want %q and %q", dir, gitDir, f.w.Dir, f.w.GitDir)
			}
			return f.w, true, nil
		})
}

func (f *virtualGitFixture) native(args ...string) (string, error) {
	f.t.Helper()
	real, routed, err := f.route(append([]string{
		"-c", "core.fsmonitor=/bin/false", "-c", "core.untrackedCache=true",
		"-c", "core.checkStat=minimal", "-c", "core.trustctime=false",
	}, args...)...)
	if err != nil {
		f.t.Fatalf("route git %q: %v", args, err)
	}
	if real != workerSystemGit {
		f.t.Fatalf("git %q routed to %q, want %q", args, real, workerSystemGit)
	}
	for key, want := range map[string]string{
		"core.fsmonitor": "false", "core.untrackedCache": "false",
		"core.checkStat": "default", "core.trustctime": "true",
	} {
		if got := strings.TrimSpace(f.git(append(slices.Clone(routed[:gitSubcommand(routed)]), "config", "--get", key)...)); got != want {
			f.t.Fatalf("git %q: effective %s = %q, want %q", args, key, got, want)
		}
	}
	cmd := exec.CommandContext(f.t.Context(), real, routed...)
	cmd.Env = f.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (f *virtualGitFixture) index() []byte {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.w.GitDir, "index"))
	if err != nil {
		f.t.Fatal(err)
	}
	return data
}

func TestVirtualRoutingRecoversVersionFourIndex(t *testing.T) {
	f := newVirtualGitFixture(t)
	f.git("update-index", "--index-version", "4")
	if got := binary.BigEndian.Uint32(f.index()[4:]); got != 4 {
		t.Fatalf("stock Git wrote index version %d, want 4", got)
	}
	if out, err := f.native("status", "--porcelain"); err != nil || out != "" {
		t.Fatalf("status with version 4 index = %q, %v", out, err)
	}
	if out, err := f.native("update-index", "--index-version", "2"); err != nil {
		t.Fatalf("convert index to version 2: %v\n%s", err, out)
	}
	if got := binary.BigEndian.Uint32(f.index()[4:]); got != 2 {
		t.Fatalf("converted index version = %d, want 2", got)
	}
	if f.records != 0 {
		t.Fatalf("native recovery read the overlay record %d times", f.records)
	}
}

func TestVirtualRoutingRecoversMissingIndex(t *testing.T) {
	f := newVirtualGitFixture(t)
	if err := os.Remove(filepath.Join(f.w.GitDir, "index")); err != nil {
		t.Fatal(err)
	}
	if out, err := f.native("status", "--porcelain"); err != nil || out != "D  tracked\n?? tracked\n" {
		t.Fatalf("status without an index = %q, %v", out, err)
	}
	if out, err := f.native("reset", "--mixed", "HEAD"); err != nil || out != "" {
		t.Fatalf("rebuild index from HEAD = %q, %v", out, err)
	}
	if got := f.git("status", "--porcelain"); got != "" {
		t.Fatalf("status after rebuilding index = %q", got)
	}
	if f.records != 0 {
		t.Fatalf("native recovery read the overlay record %d times", f.records)
	}
}

func TestVirtualRoutingHonorsNoOptionalLocks(t *testing.T) {
	for _, tc := range []struct {
		name    string
		globals []string
		env     string
	}{
		{name: "global option", globals: []string{"--no-optional-locks"}},
		{name: "environment", env: "GIT_OPTIONAL_LOCKS=0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newVirtualGitFixture(t)
			path := filepath.Join(f.w.Dir, "tracked")
			mtime := time.Unix(946684800, 0)
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatal(err)
			}
			f.git("update-index", "--refresh")
			if _, _, err := f.route("status", "--porcelain"); err == nil || !strings.Contains(err.Error(), "overlay record unavailable") || f.records != 1 {
				t.Fatalf("default status: error %v, %d overlay record reads", err, f.records)
			}
			index := f.index()
			lock := filepath.Join(f.w.GitDir, "index.lock")
			if err := os.WriteFile(lock, []byte("another Git process"), 0o600); err != nil {
				t.Fatal(err)
			}
			replacement := filepath.Join(f.w.Dir, "replacement")
			if err := os.WriteFile(replacement, []byte("edit\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(replacement, mtime, mtime); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(replacement, path); err != nil {
				t.Fatal(err)
			}
			if got := f.git("--no-optional-locks", "-c", "core.checkStat=minimal", "-c", "core.trustctime=false", "status", "--porcelain"); got != "" {
				t.Fatalf("minimal stat control detected the same-size, same-mtime edit: %q", got)
			}
			if tc.env != "" {
				f.env = append(f.env, tc.env)
			}
			if out, err := f.native(append(slices.Clone(tc.globals), "status", "--porcelain")...); err != nil || out != " M tracked\n" {
				t.Fatalf("status with a held lock = %q, %v", out, err)
			}
			add := append(slices.Clone(tc.globals), "add", "tracked")
			if out, err := f.native(add...); err == nil || !strings.Contains(out, "index.lock") {
				t.Fatalf("add with a held lock = %q, %v", out, err)
			}
			if data, err := os.ReadFile(lock); err != nil || string(data) != "another Git process" {
				t.Fatalf("held index lock = %q, %v", data, err)
			}
			if !bytes.Equal(f.index(), index) || f.records != 1 {
				t.Fatalf("no-optional-lock commands changed the index or read the overlay record (%d reads)", f.records)
			}
			if err := os.Remove(lock); err != nil {
				t.Fatal(err)
			}
			if out, err := f.native(add...); err != nil {
				t.Fatalf("add after release of the index lock: %v\n%s", err, out)
			}
			if got := f.git("diff", "--cached", "--name-only"); got != "tracked\n" {
				t.Fatalf("staged files after add = %q", got)
			}
		})
	}
}

func TestVirtualRoutingRejectsCorruptIndex(t *testing.T) {
	f := newVirtualGitFixture(t)
	f.git("update-index", "--index-version", "4")
	index := f.index()
	index[len(index)-1] ^= 1
	if err := os.WriteFile(filepath.Join(f.w.GitDir, "index"), index, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"status"}, {"--no-optional-locks", "status"}} {
		if _, _, err := f.route(args...); err == nil || !strings.Contains(err.Error(), "checksum") {
			t.Fatalf("git %q accepted a version 4 index with a corrupt checksum: %v", args, err)
		}
	}
	if !bytes.Equal(f.index(), index) || f.records != 0 {
		t.Fatalf("corrupt index was changed or the overlay record was read (%d reads)", f.records)
	}
}

func TestVirtualRoutingRejectsForeignCommonDirectory(t *testing.T) {
	f := newVirtualGitFixture(t)
	dir := filepath.Join(t.TempDir(), "foreign")
	f.git("init", "--quiet", "--template=", dir)
	index := f.index()
	link := filepath.Join(dir, "common-link")
	if err := os.Symlink(filepath.Dir(filepath.Dir(f.w.GitDir)), link); err != nil {
		t.Fatal(err)
	}
	f.env = append(f.env, "GIT_COMMON_DIR="+link)
	if _, _, err := f.route("status", "--porcelain"); err == nil || !strings.Contains(err.Error(), "overlay record unavailable") || f.records != 1 {
		t.Fatalf("same common directory through a symlink did not reach preparation: %v (%d record reads)", err, f.records)
	}
	f.env[len(f.env)-1] = "GIT_COMMON_DIR=" + filepath.Join(dir, ".git")
	if real, _, err := f.route("status", "--porcelain"); real != workerSystemGit || err == nil || !strings.Contains(err.Error(), "common directory") {
		t.Fatalf("foreign common directory routed to %q, %v", real, err)
	}
	if !bytes.Equal(f.index(), index) || f.records != 1 {
		t.Fatalf("foreign repository touched the virtual index or read the overlay record (%d reads)", f.records)
	}
	if _, err := os.Lstat(filepath.Join(f.w.GitDir, "index.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("foreign repository left an index lock: %v", err)
	}
}

func TestVirtualGitUsesRequestedUntrackedMode(t *testing.T) {
	for _, mode := range []struct {
		name    string
		globals []string
		args    []string
		config  string
		all     bool
	}{
		{name: "all flag", args: []string{"--untracked-files=all"}, all: true},
		{name: "short all flag", args: []string{"-suall"}, all: true},
		{name: "no flag", args: []string{"-uno"}},
		{name: "repository configuration", config: "all", all: true},
		{name: "configured no", config: "no"},
		{name: "command configuration", globals: []string{"-c", "status.showUntrackedFiles=all"}, all: true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			f := newVirtualGitFixture(t)
			f.w.Record = func(context.Context) ([]vwsgit.Change, error) { return nil, nil }
			for path, content := range map[string]string{
				".gitattributes": ".gitignore text=auto\n",
				".gitignore":     "*.ignored\n",
				"one/sub/file":   "unchanged",
				"two/sub/file":   "unchanged",
			} {
				name := filepath.Join(f.w.Dir, path)
				if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			f.git("add", ".")
			f.git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "-m", "nested files")
			f.w.Base = strings.TrimSpace(f.git("rev-parse", "HEAD"))
			hook := filepath.Join(t.TempDir(), "monitor")
			if err := os.WriteFile(hook, []byte("#!/bin/sh\nprintf '%s\\0' \"$2\"\nif [ -f \"$0.paths\" ]; then cat \"$0.paths\"; fi\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			f.git("config", "core.fsmonitor", hook)
			f.git("config", "core.fsmonitorHookVersion", "2")
			f.git("config", "core.untrackedCache", "true")
			f.git("config", "status.showUntrackedFiles", "normal")
			reset := func() {
				f.git("-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "read-tree", "--empty")
				f.git("-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "read-tree", "HEAD")
			}
			reset()
			runStatus := func(globals, options []string, want string) string {
				t.Helper()
				native := slices.Concat(globals, []string{"status", "--porcelain"}, options)
				stock := f.git(append([]string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false"}, native...)...)
				if stock != want {
					t.Fatalf("stock Git control for %q = %q, want %q", native, stock, want)
				}
				trace := filepath.Join(t.TempDir(), "trace")
				original := f.env
				f.env = append(f.env, "GIT_TRACE2_PERF="+trace)
				defer func() { f.env = original }()
				real, args, err := f.route(native...)
				if err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(t.Context(), real, args...)
				cmd.Env = f.env
				out, err := cmd.CombinedOutput()
				if err != nil || string(out) != stock {
					t.Fatalf("routed Git %q = %q, %v; stock = %q", native, out, err, stock)
				}
				data, err := os.ReadFile(trace)
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			if mode.all {
				runStatus(nil, nil, "") // Start with a normal-mode cache.
			}
			if mode.config != "" {
				f.git("config", "status.showUntrackedFiles", mode.config)
			}
			trace := runStatus(mode.globals, mode.args, "")
			if mode.all && !strings.Contains(trace, "opendir:0") {
				t.Error("all-mode status crawled directories outside its cache")
			}
			if !mode.all && strings.Contains(trace, "check-attr") {
				t.Error("no-untracked status rebuilt a directory cache that Git does not read")
			}
			loose := filepath.Join(f.w.Dir, "scratch", "sub")
			if err := os.MkdirAll(loose, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(loose, "new"), []byte("new\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(hook+".paths", []byte("scratch\x00scratch/sub\x00scratch/sub/new\x00"), 0o600); err != nil {
				t.Fatal(err)
			}
			f.w.Record = func(context.Context) ([]vwsgit.Change, error) {
				return []vwsgit.Change{
					{Path: "scratch", Kind: 4}, {Path: "scratch/sub", Kind: 4}, {Path: "scratch/sub/new", Kind: 1},
				}, nil
			}
			if mode.all {
				runStatus(mode.globals, mode.args, "?? scratch/sub/new\n")
			} else {
				runStatus(mode.globals, mode.args, "")
			}
			f.git("config", "status.showUntrackedFiles", "normal")
			runStatus(nil, nil, "?? scratch/\n")
		})
	}
}
