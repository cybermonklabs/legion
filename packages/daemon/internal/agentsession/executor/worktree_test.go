package executor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestWorktreeGitThroughDirectory(t *testing.T) {
	e, w, dest := worktreeFixture(t)
	gitForkSource(t, w.Base)
	putWorktreeFile(t, w.Base, "source-only", "not committed")
	// Neither a repository hook nor configuration inherited from the executor belongs in the fork.
	hooks := filepath.Join(w.Base, ".git", "hooks")
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte("#!/bin/sh\ntouch unexpected-hook\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_DIR", filepath.Join(w.Base, "missing-git-dir"))
	wantHead := cmdInWorktree(t, w.Base, "git", "rev-parse", "HEAD")
	h, err := Handler(e, "test-bearer")
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	if _, err := NewClient(s.URL, "wrong", s.Client()).Worktree(t.Context(), w); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unauthorized Worktree: %v", err)
	}
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unauthorized request materialized %s: %v", dest, err)
	}
	hc := s.Client()
	transport := hc.Transport
	lose := true
	hc.Transport = worktreeTransport(func(req *http.Request) (*http.Response, error) {
		res, err := transport.RoundTrip(req)
		if err == nil && lose && res.StatusCode == http.StatusOK {
			lose = false
			_ = res.Body.Close()
			return nil, io.ErrUnexpectedEOF
		}
		return res, err
	})
	hc.Timeout = time.Nanosecond
	lookups := 0
	d := NewDirectory(func(context.Context, string) (sessionlog.Executor, error) {
		lookups++
		return sessionlog.Executor{URL: s.URL, Token: "test-bearer"}, nil
	}, hc)
	c, err := d.Cached(t.Context(), e.cfg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Worktree(t.Context(), w); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("lost reply: %v, want ErrUnreachable", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "committed")); err != nil {
		t.Fatalf("lost reply did not follow a completed checkout: %v", err)
	}
	putWorktreeFile(t, dest, "retained", "not recreated")
	c, err = d.Cached(t.Context(), e.cfg.ID)
	if err != nil || lookups != 2 {
		t.Fatalf("directory did not discard unreachable client: lookups=%d err=%v", lookups, err)
	}
	if got, err := c.Worktree(t.Context(), w); got != dest || err != nil {
		t.Fatalf("Worktree retry = %q, %v; want %q", got, err, dest)
	}
	if got := cmdInWorktree(t, dest, "git", "rev-parse", "HEAD"); got != wantHead {
		t.Fatalf("fork at %s, not source HEAD", got)
	}
	if got := cmdInWorktree(t, dest, "git", "branch", "--show-current"); got != "" {
		t.Fatalf("fork branch %q, want detached HEAD", got)
	}
	for _, name := range []string{"source-only", "unexpected-hook"} {
		if _, err := os.Stat(filepath.Join(dest, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected %s in the fork: %v", name, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dest, "retained")); string(b) != "not recreated" || err != nil {
		t.Fatalf("retry did not preserve work: %q, %v", b, err)
	}
}

func TestWorktreeUsesConfiguredToolUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("changing the child UID requires a root test runner with setuid and setgid capabilities")
	}
	e, w, _ := worktreeFixture(t)
	root, err := os.MkdirTemp("/tmp", "fork-tool-user-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	// The configured user can traverse this fixture but cannot read the executor receipt dir.
	if err := os.Chmod(root, 0o711); err != nil {
		t.Fatal(err)
	}
	identity := &toolwrap.Identity{UID: 65534, GID: 65534}
	w.Base = filepath.Join(root, "source")
	parent := w.Base + ".forks"
	for _, dir := range []string{w.Base, parent} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	gitForkSource(t, w.Base)
	// These are the ordinary DAC-protected file classes, not masked paths.
	credentialNames := []string{"database-dsn", "gateway-token", "executor-token", "model-key"}
	filter := "printf 'filter-ran\\n'; grep -Eq '^NoNewPrivs:[[:space:]]+1$' /proc/$$/status && printf 'no-new-privs\\n'; "
	for _, name := range credentialNames {
		path := filepath.Join(root, name)
		putWorktreeFile(t, root, name, "synthetic-"+name+"\n")
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		filter += "if test -r '" + path + "'; then cat '" + path + "'; fi; "
	}
	installWorktreeFilter(t, w.Base, filter+"cat")
	if err := filepath.WalkDir(w.Base, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chown(path, int(identity.UID), int(identity.GID))
	}); err != nil {
		t.Fatal(err)
	}
	e.cfg.User = identity
	e.cfg.Toolwrap = worktreeFixtureBinary(t, worktreeDistinctUID)
	e.cfg.Log.(*worktreeHeadLog).head.Spec.Workspace.Dir = w.Base
	if got, err := e.Worktree(t.Context(), w); err == nil || got != "" {
		t.Fatalf("accepted executor-owned .forks for tool user: %q, %v", got, err)
	}
	if err := os.Chown(parent, int(identity.UID), int(identity.GID)); err != nil {
		t.Fatal(err)
	}
	// Only the tool user may create below parent. Give that user the directory without
	// requiring permission to create arbitrary siblings under root.
	dest := filepath.Join(parent, "3ed86b04-3274-4fb3-ac71-baec97b37a7c")
	if got, err := e.Worktree(t.Context(), w); err != nil || got != dest {
		t.Fatalf("Worktree as tool user = %q, %v; want %q", got, err, dest)
	}
	for _, path := range []string{dest, filepath.Join(dest, ".git"), filepath.Join(dest, "committed")} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Sys().(*syscall.Stat_t).Uid; got != identity.UID {
			t.Fatalf("%q owner UID = %d; want %d", path, got, identity.UID)
		}
	}
	observeFilter := func(dir string, readable bool) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "committed"))
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if !strings.Contains(text, "filter-ran\n") || !strings.Contains(text, "no-new-privs\n") {
			t.Fatalf("repository filter did not run under the configured privilege boundary: %q", text)
		}
		for _, name := range credentialNames {
			if got := strings.Contains(text, "synthetic-"+name+"\n"); got != readable {
				t.Fatalf("%s fixture visible = %t, want %t", name, got, readable)
			}
		}
	}
	observeFilter(dest, true)
	for _, name := range credentialNames {
		if err := os.Chmod(filepath.Join(root, name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	second := uuid.New()
	e.cfg.Log.(*worktreeHeadLog).fork.ID = second
	w.CallID = "fork:" + second.String()
	dir, err := e.Worktree(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	observeFilter(dir, false)
}

func TestWorktreeDoesNotFallBackFromSelectedNamespace(t *testing.T) {
	e, w, _ := worktreeFixture(t)
	gitForkSource(t, w.Base)
	e.namespaced = true
	e.cfg.Toolwrap = filepath.Join(t.TempDir(), "missing-toolwrap")
	if dir, err := e.Worktree(t.Context(), w); err == nil || dir != "" {
		t.Fatalf("worktree bypassed a required namespace: directory %q, error %v", dir, err)
	}
	if _, err := os.Stat(w.Base + ".forks"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree prepared a destination after isolation failed: %v", err)
	}
}

func TestWorktreeHelperSetsNoNewPrivilegesBeforeExec(t *testing.T) {
	if err := toolwrap.RequireNoCapabilities(); err != nil {
		t.Skipf("same-UID helper fixture requires an already unprivileged runner: %v", err)
	}
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	script := `test -d /proc/self/fd/3 && grep -E '^(NoNewPrivs|CapEff|CapPrm):' /proc/$$/status`
	cmd := exec.CommandContext(t.Context(), toolwrapBin, toolwrap.ModeHelper, "1", "sh", "-c", script)
	cmd.ExtraFiles = []*os.File{dir}
	out, err := cmd.CombinedOutput()
	text := string(out)
	if err != nil || !strings.Contains(text, "NoNewPrivs:\t1\n") ||
		!strings.Contains(text, "CapEff:\t0000000000000000\n") || !strings.Contains(text, "CapPrm:\t0000000000000000\n") {
		t.Fatalf("toolwrap helper status = %q, %v", text, err)
	}
}

const worktreeDeathFixture = "LEGION_TEST_WORKTREE_DEATH_FIXTURE"
const worktreeDeathMode = "LEGION_TEST_WORKTREE_DEATH_MODE"
const worktreeDistinctUID = "distinct-uid"
const worktreeDeathForkID = "3ed86b04-3274-4fb3-ac71-baec97b37a7c"

func TestWorktreeHelperStopsOnExecutorDeath(t *testing.T) {
	if root := os.Getenv(worktreeDeathFixture); root != "" {
		source, err := os.Open(filepath.Join(root, "source"))
		if err != nil {
			t.Fatal(err)
		}
		defer source.Close()
		mode := os.Getenv(worktreeDeathMode)
		launch, user := fixtureWorktreeIdentity(mode)
		cmd, cleanup, err := worktreeSupervisor(t.Context(), toolwrapBin, launch, user,
			[]*os.File{source}, "git", "-C", "/proc/self/fd/3", "worktree", "add", "--detach",
			sessionlog.ForkWorktreeDir(filepath.Join(root, "source"), uuid.MustParse(worktreeDeathForkID)), "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "supervisor-pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0600); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, mode := range []string{toolwrap.ModeHelperSupervisor, worktreeDistinctUID, toolwrap.ModeHelperNamespace} {
		t.Run(mode, func(t *testing.T) {
			requireWorktreeTestMode(t, mode)
			checkWorktreeExecutorDeath(t, mode)
		})
	}
}

func requireWorktreeTestMode(t *testing.T, mode string) {
	t.Helper()
	switch mode {
	case toolwrap.ModeHelperNamespace:
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if err := toolwrap.CheckNamespace(ctx, toolwrapBin); err != nil {
			t.Skipf("private tool namespace unavailable: %v", err)
		}
	case worktreeDistinctUID:
		if os.Geteuid() != 0 {
			t.Skip("distinct Unix tool user requires a root runner with setuid and setgid capabilities")
		}
	default:
		if err := toolwrap.RequireNoCapabilities(); err != nil {
			t.Skipf("same-UID supervisor fixture needs an unprivileged runner: %v", err)
		}
	}
}

func checkWorktreeExecutorDeath(t *testing.T, mode string) {
	t.Helper()
	root, err := os.MkdirTemp("/dev/shm", "worktree-executor-death-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	gitForkSource(t, source)
	marker := filepath.Join(root, "filter-pid")
	installWorktreeFilter(t, source, "exec setsid sh -c 'echo $$ > \""+marker+"\"; exec sleep 30'")
	binary := worktreeFixtureBinary(t, mode)
	if mode == worktreeDistinctUID {
		if err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return os.Chown(path, 65534, 65534)
		}); err != nil {
			t.Fatal(err)
		}
	}
	parent := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWorktreeHelperStopsOnExecutorDeath$")
	parent.Env = append(os.Environ(), worktreeDeathFixture+"="+root, worktreeDeathMode+"="+mode, toolwrapBinEnv+"="+binary)
	parent.Stdout, parent.Stderr = os.Stdout, os.Stderr
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = parent.Process.Kill()
		_ = parent.Wait()
	}()
	parentStart, ok := toolwrap.StartTime(parent.Process.Pid)
	if !ok {
		t.Fatal("could not read disposable executor identity")
	}
	var supervisorPID, filterPID int
	var supervisorStart, filterStart uint64
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "checkout filter and its supervisor to be alive", func() bool {
		supervisorPID = fixturePID(filepath.Join(root, "supervisor-pid"))
		innerPID := fixturePID(marker)
		if supervisorPID <= 0 || innerPID <= 0 {
			return false
		}
		supervisorStart, _ = toolwrap.StartTime(supervisorPID)
		filterPID = innerPID
		if mode == toolwrap.ModeHelperNamespace {
			filterPID = findNamespacedFixturePID(t, supervisorPID, innerPID)
		}
		filterStart, _ = toolwrap.StartTime(filterPID)
		return supervisorStart != 0 && filterStart != 0
	})
	if !toolwrap.Alive(parent.Process.Pid, parentStart) {
		t.Fatal("disposable executor was no longer alive before the injected kill")
	}
	defer func() { _ = toolwrap.SignalKnown(filterPID, filterStart, syscall.SIGKILL) }()
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = parent.Wait()
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "exact filter and supervisor to exit after executor death", func() bool {
		return !toolwrap.Alive(filterPID, filterStart) && !toolwrap.Alive(supervisorPID, supervisorStart)
	})
	// The external checkout began, but the killed executor could not attest it.
	// A replacement must leave the directory alone rather than adopt it.
	e, w, _ := worktreeFixture(t)
	w.Base = source
	w.CallID = "fork:" + worktreeDeathForkID
	e.cfg.Log.(*worktreeHeadLog).head.Spec.Workspace.Dir = source
	_, e.cfg.User = fixtureWorktreeIdentity(mode)
	dir := sessionlog.ForkWorktreeDir(source, uuid.MustParse(worktreeDeathForkID))
	before, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("fixture did not leave a partial checkout: %v", err)
	}
	if got, err := e.Worktree(t.Context(), w); got != "" || err == nil || !strings.Contains(err.Error(), "without a matching creation receipt") {
		t.Fatalf("replacement executor did not refuse the partial checkout: %q, %v", got, err)
	}
	if after, err := os.Stat(dir); err != nil || !os.SameFile(before, after) {
		t.Fatalf("replacement executor changed the partial checkout: %v", err)
	}
}

func fixturePID(path string) int {
	data, _ := os.ReadFile(path)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid
}

func findNamespacedFixturePID(t *testing.T, supervisor, inner int) int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == supervisor {
			continue
		}
		if got := fixtureProcStatus(pid, "NSpid:"); len(got) < 2 || got[len(got)-1] != strconv.Itoa(inner) {
			continue
		}
		for at := pid; at > 1; {
			fields := fixtureProcStatus(at, "PPid:")
			if len(fields) != 1 {
				break
			}
			at, _ = strconv.Atoi(fields[0])
			if at == supervisor {
				return pid
			}
		}
	}
	return 0
}

func fixtureProcStatus(pid int, key string) []string {
	data, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	for _, line := range strings.Split(string(data), "\n") {
		if rest, found := strings.CutPrefix(line, key); found {
			return strings.Fields(rest)
		}
	}
	return nil
}

func worktreeFixtureBinary(t *testing.T, mode string) string {
	t.Helper()
	if mode != worktreeDistinctUID {
		return toolwrapBin
	}
	dir, err := os.MkdirTemp("/tmp", "legion-worktree-toolwrap-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0711); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(toolwrapBin)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "toolwrap")
	if err := os.WriteFile(binary, body, 0755); err != nil {
		t.Fatal(err)
	}
	return binary
}

func TestWorktreeHelperLifetimeAtLaunchAndNormalExit(t *testing.T) {
	for _, mode := range []string{toolwrap.ModeHelperSupervisor, worktreeDistinctUID, toolwrap.ModeHelperNamespace} {
		t.Run(mode, func(t *testing.T) {
			requireWorktreeTestMode(t, mode)
			dir, err := os.Open("/")
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			binary := worktreeFixtureBinary(t, mode)
			for _, preclosed := range []bool{false, true} {
				launch, user := fixtureWorktreeIdentity(mode)
				cmd, cleanup, err := worktreeSupervisor(t.Context(), binary, launch, user, []*os.File{dir}, "sh", "-c",
					"test -d /proc/self/fd/3 && test ! -e /proc/self/fd/4 && printf reached")
				if err != nil {
					t.Fatal(err)
				}
				defer cleanup()
				if preclosed {
					if err := cmd.Cancel(); err != nil {
						t.Fatal(err)
					}
				}
				out, err := cmd.CombinedOutput()
				if !preclosed && (err != nil || string(out) != "reached") {
					t.Fatalf("normal helper = %q, %v", out, err)
				}
				if preclosed {
					var exit *exec.ExitError
					if !errors.As(err, &exit) || exit.ExitCode() != 125 || len(out) != 0 {
						t.Fatalf("helper with no live executor = %q, %v; want refused before exec", out, err)
					}
				}
			}
		})
	}
}

func TestWorktreeRefusesDistinctUserWithoutSignalAuthority(t *testing.T) {
	if err := toolwrap.RequireNoCapabilities(); err != nil {
		t.Skipf("fixture requires an executor with no effective or permitted capabilities: %v", err)
	}
	dir, err := os.Open("/")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	uid := uint32(65534)
	if uint32(os.Geteuid()) == uid {
		uid--
	}
	cmd, cleanup, err := worktreeSupervisor(t.Context(), toolwrapBin, toolwrap.ModeHelperSupervisor,
		&toolwrap.Identity{UID: uid, GID: uid}, []*os.File{dir}, "sh", "-c", "printf 'unexpected launch'")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "without CAP_KILL") || strings.Contains(string(out), "unexpected launch") {
		t.Fatalf("signal authority guard = %q, %v", out, err)
	}
}

func fixtureWorktreeIdentity(mode string) (string, *toolwrap.Identity) {
	if mode == worktreeDistinctUID {
		return toolwrap.ModeHelperSupervisor, &toolwrap.Identity{UID: 65534, GID: 65534}
	}
	return mode, nil
}

func TestWorktreeRepositoryFilterUsesSelectedNamespace(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		name := "unconfined_control"
		if isolated {
			name = "namespace"
		}
		t.Run(name, func(t *testing.T) {
			e, w, dest := worktreeFixture(t)
			e.cfg.Toolwrap = toolwrapBin
			if isolated {
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				if err := toolwrap.CheckNamespace(ctx, toolwrapBin); err != nil {
					t.Skipf("private tool namespace unavailable: %v", err)
				}
				e.namespaced = true
			}
			gitForkSource(t, w.Base)
			host := "/proc/" + strconv.Itoa(os.Getpid()) + "/cmdline"
			fixture := filepath.Join(t.TempDir(), "synthetic-executor-file")
			if err := os.WriteFile(fixture, []byte("synthetic descriptor"), 0600); err != nil {
				t.Fatal(err)
			}
			checkDescriptor := "for fd in /proc/$$/fd/*; do " +
				"if test \"$(readlink \"$fd\")\" = '" + fixture + "'; then printf 'foreign-descriptor\\n'; fi; done; "
			script := "printf 'ran\\n'; " +
				"if test -r '" + host + "'; then printf 'host-readable\\n'; fi; " +
				"if grep -Eq '^NoNewPrivs:[[:space:]]+1$' /proc/$$/status; then printf 'no-new-privs\\n'; fi; " +
				"if test -d /proc/self/fd/3 && test -d /proc/self/fd/4; then printf 'checkout-descriptors\\n'; fi; " + checkDescriptor + "cat"
			installWorktreeFilter(t, w.Base, script)
			private, err := os.Open(fixture)
			if err != nil {
				t.Fatal(err)
			}
			defer private.Close()
			control := exec.CommandContext(t.Context(), "sh", "-c", checkDescriptor)
			control.ExtraFiles = []*os.File{private}
			if out, err := control.Output(); err != nil || string(out) != "foreign-descriptor\n" {
				t.Fatalf("descriptor control did not observe its injected fixture: %q %v", out, err)
			}
			if _, err := e.Worktree(t.Context(), w); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(dest, "committed"))
			if err != nil {
				t.Fatal(err)
			}
			text := string(got)
			if strings.Contains(text, "foreign-descriptor\n") {
				t.Fatalf("VCS process inherited an unrelated open file: %q", text)
			}
			if !strings.Contains(text, "ran\n") || !strings.Contains(text, "checkout-descriptors\n") {
				t.Fatalf("repository filter did not execute with the checkout descriptors: %q", text)
			}
			if visible := strings.Contains(text, "host-readable\n"); visible == isolated {
				t.Fatalf("host process visibility = %t, want %t", visible, !isolated)
			}
			if isolated && !strings.Contains(text, "no-new-privs\n") {
				t.Fatalf("isolated filter could gain privileges: %q", text)
			}
		})
	}
}

func installWorktreeFilter(t *testing.T, base, script string) {
	t.Helper()
	putWorktreeFile(t, base, ".gitattributes", "committed filter=fixture\n")
	cmdInWorktree(t, base, "git", "add", ".gitattributes")
	cmdInWorktree(t, base, "git", "-c", "user.name=Worktree Test", "-c", "user.email=worktree@example.invalid", "commit", "-m", "filter")
	cmdInWorktree(t, base, "git", "config", "filter.fixture.smudge", script)
	cmdInWorktree(t, base, "git", "config", "filter.fixture.required", "true")
}

func TestWorktreeJujutsuUsesSourceWorkingCopy(t *testing.T) {
	e, w, dest := worktreeFixture(t)
	cmdInWorktree(t, w.Base, "jj", "git", "init", "--colocate")
	putWorktreeFile(t, w.Base, "source-edit", "from the working copy")
	if got, err := e.Worktree(t.Context(), w); got != dest || err != nil {
		t.Fatalf("Worktree = %q, %v; want %q", got, err, dest)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "source-edit")); string(got) != "from the working copy" || err != nil {
		t.Fatalf("fork content = %q, %v", got, err)
	}
	source := cmdInWorktree(t, w.Base, "jj", "log", "--no-graph", "-r", "@", "-T", "commit_id")
	if got := cmdInWorktree(t, dest, "jj", "log", "--no-graph", "-r", "@-", "-T", "commit_id"); source == "" || got != source {
		t.Fatalf("fork parent commit = %q, source = %q", got, source)
	}
	if got, err := e.Worktree(t.Context(), w); got != dest || err != nil {
		t.Fatalf("Worktree retry = %q, %v; want %q", got, err, dest)
	}
}

func TestWorktreeUsesLoggedSubdirectoryOfGitRepository(t *testing.T) {
	e, w, dest := worktreeFixture(t)
	gitForkSource(t, w.Base)
	w.Base = filepath.Join(w.Base, "nested")
	if err := os.Mkdir(w.Base, 0o700); err != nil {
		t.Fatal(err)
	}
	e.cfg.Log.(*worktreeHeadLog).head.Spec.Workspace.Dir = w.Base
	want := filepath.Join(w.Base+".forks", filepath.Base(dest))
	if got, err := e.Worktree(t.Context(), w); got != want || err != nil {
		t.Fatalf("Worktree from subdirectory = %q, %v; want %q", got, err, want)
	}
	if got, err := os.ReadFile(filepath.Join(want, "committed")); string(got) != "source HEAD" || err != nil {
		t.Fatalf("fork did not check out the whole repository: %q, %v", got, err)
	}
}

func TestWorktreeRefusesUnrelatedPaths(t *testing.T) {
	for _, name := range []string{"wrong executor", "wrong base", "bad call", "not a fork", "fork closing", "fork ended", "fork not pending", "wrong fork lineage", "no repository", "source symlink", "symlink parent", "symlink destination", "shared writable parent", "foreign empty directory", "foreign registered worktree", "replaced checkout", "repointed gitdir"} {
		t.Run(name, func(t *testing.T) {
			e, w, dest := worktreeFixture(t)
			head := e.cfg.Log.(*worktreeHeadLog)
			if name != "no repository" {
				gitForkSource(t, w.Base)
			}
			parent := filepath.Dir(dest)
			switch name {
			case "wrong executor":
				head.head.Spec.Workspace.ExecutorID = "another-executor"
			case "wrong base":
				head.head.Spec.Workspace.Dir = t.TempDir()
			case "bad call":
				w.CallID = "fork:../../escaped; touch injected"
			case "not a fork":
				w.Fork = false
			case "fork closing":
				head.fork.ClosePending = true
			case "fork ended":
				head.fork.State = sessionlog.StateEnded
			case "fork not pending":
				head.fork.WorktreePending = false
			case "wrong fork lineage":
				head.fork.Spec.Fork.Session = uuid.New()
			case "source symlink":
				alias := filepath.Join(filepath.Dir(w.Base), "alias")
				if err := os.Symlink(w.Base, alias); err != nil {
					t.Fatal(err)
				}
				w.Base, head.head.Spec.Workspace.Dir = alias, alias
			case "symlink parent", "symlink destination", "shared writable parent", "foreign empty directory", "foreign registered worktree":
				if name == "symlink parent" {
					if err := os.Symlink(t.TempDir(), parent); err != nil {
						t.Fatal(err)
					}
					break
				}
				if err := os.Mkdir(parent, 0o700); err != nil {
					t.Fatal(err)
				}
				switch name {
				case "symlink destination":
					if err := os.Symlink(t.TempDir(), dest); err != nil {
						t.Fatal(err)
					}
				case "shared writable parent":
					if err := os.Chmod(parent, 0o777); err != nil {
						t.Fatal(err)
					}
				case "foreign empty directory":
					if err := os.Mkdir(dest, 0o700); err != nil {
						t.Fatal(err)
					}
				case "foreign registered worktree":
					cmdInWorktree(t, w.Base, "git", "worktree", "add", "--detach", dest, "HEAD")
				}
			case "replaced checkout":
				if _, err := e.Worktree(t.Context(), w); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(dest, dest+"-original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(dest, 0o700); err != nil {
					t.Fatal(err)
				}
			case "repointed gitdir":
				if _, err := e.Worktree(t.Context(), w); err != nil {
					t.Fatal(err)
				}
				other := t.TempDir()
				gitForkSource(t, other)
				putWorktreeFile(t, dest, ".git", "gitdir: "+filepath.Join(other, ".git")+"\n")
			}
			if got, err := e.Worktree(t.Context(), w); err == nil || got != "" {
				t.Fatalf("accepted %s: %q, %v", name, got, err)
			} else if name == "no repository" && !strings.Contains(err.Error(), "is in no git or jj repository") {
				t.Fatalf("no repository detail: %v", err)
			}
		})
	}
}

func TestWorktreeClientRejectsUnrelatedResultAndKeepsCancellation(t *testing.T) {
	_, w, _ := worktreeFixture(t)
	s := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(rw).Encode(w.Base)
	}))
	t.Cleanup(s.Close)
	c := NewClient(s.URL, "test-bearer", s.Client())
	if dir, err := c.Worktree(t.Context(), w); dir != "" || err == nil {
		t.Fatalf("unrelated HTTP result accepted: %q, %v", dir, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Worktree(ctx, w); !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnreachable) {
		t.Fatalf("cancelled Worktree: %v, want context.Canceled only", err)
	}
}

type worktreeTransport func(*http.Request) (*http.Response, error)

func (f worktreeTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type worktreeHeadLog struct {
	Log
	head sessionlog.Head
	fork sessionlog.Head
}

func (l *worktreeHeadLog) Head(_ context.Context, session uuid.UUID) (sessionlog.Head, error) {
	if session == l.fork.ID {
		return l.fork, nil
	}
	if session != l.head.ID {
		return sessionlog.Head{}, sessionlog.ErrNoSession
	}
	return l.head, nil
}

func TestWorktreePinnedDestinationCannotWriteThroughSwappedLink(t *testing.T) {
	e, w, _ := worktreeFixture(t)
	gitForkSource(t, w.Base)
	root := t.TempDir()
	target, saved, unrelated := filepath.Join(root, "target"), filepath.Join(root, "saved"), filepath.Join(root, "unrelated")
	for _, dir := range []string{target, unrelated} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	uid := uint32(os.Geteuid())
	source, _, err := openWorktreeDirectory(w.Base, uid, true)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	destination, _, err := openWorktreeDirectory(target, uid, true)
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	if err := os.Rename(target, saved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(unrelated, target); err != nil {
		t.Fatal(err)
	}
	if _, err := e.worktreeGit(t.Context(), source, destination, "worktree", "add", "--detach", "--", "/proc/self/fd/4/.", "HEAD"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(saved, "committed")); err != nil {
		t.Fatalf("the pinned directory did not receive the checkout: %v", err)
	}
	if files, err := os.ReadDir(unrelated); err != nil || len(files) != 0 {
		t.Fatalf("the checkout wrote through the replacement link: %v, %v", files, err)
	}
}

func TestWorktreeDeadlineBoundsCheckoutFilter(t *testing.T) {
	e, w, _ := worktreeFixture(t)
	gitForkSource(t, w.Base)
	putWorktreeFile(t, w.Base, ".gitattributes", "committed filter=fixture\n")
	cmdInWorktree(t, w.Base, "git", "add", ".gitattributes")
	cmdInWorktree(t, w.Base, "git", "-c", "user.name=Worktree Test", "-c", "user.email=worktree@example.invalid", "commit", "-m", "filter")
	marker := filepath.Join(t.TempDir(), "filter-ran")
	cmdInWorktree(t, w.Base, "git", "config", "filter.fixture.smudge", "echo reached > "+marker+"; exec sleep 30")
	cmdInWorktree(t, w.Base, "git", "config", "filter.fixture.required", "true")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	started := time.Now()
	_, err := e.Worktree(ctx, w)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 8*time.Second {
		t.Fatalf("filter checkout did not stop at the worktree deadline: %v (%v)", err, time.Since(started))
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "reached\n" {
		t.Fatalf("test did not enter the checkout filter: %q, %v", data, err)
	}
}

func worktreeFixture(t *testing.T) (*Executor, Worktree, string) {
	t.Helper()
	// The VCS test needs a source with no replaceable ancestor, not the work volume's
	// group-writable build scratch. The executor runner already requires this Linux tmpfs.
	t.Setenv("TMPDIR", "/dev/shm")
	t.Setenv("GOTMPDIR", "/dev/shm")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "source repo;literal")
	state := filepath.Join(root, "executor")
	for _, dir := range []string{base, state} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const forkID = "3ed86b04-3274-4fb3-ac71-baec97b37a7c"
	w := Worktree{Session: uuid.New(), CallID: "fork:" + forkID, Base: base, Fork: true}
	l := &worktreeHeadLog{
		head: sessionlog.Head{ID: w.Session, State: sessionlog.StateEnded, Spec: sessionlog.SessionSpec{Workspace: &event.WorkspaceRef{ExecutorID: "local", Dir: base}}},
		fork: sessionlog.Head{ID: uuid.MustParse(forkID), State: sessionlog.StateOpen, WorktreePending: true,
			Spec: sessionlog.SessionSpec{Fork: &sessionlog.ForkPoint{Session: w.Session, Seq: 1}}},
	}
	e := &Executor{cfg: Config{ID: "local", Dir: state, Log: l}, ctx: t.Context(), identityPath: filepath.Join(state, ".identity"), identity: "worktree fixture\n", sessions: make(map[uuid.UUID]*session)}
	if err := os.WriteFile(e.identityPath, []byte(e.identity), 0o600); err != nil {
		t.Fatal(err)
	}
	return e, w, filepath.Join(base+".forks", forkID)
}

func gitForkSource(t *testing.T, path string) {
	t.Helper()
	cmdInWorktree(t, path, "git", "init")
	putWorktreeFile(t, path, "committed", "source HEAD")
	cmdInWorktree(t, path, "git", "add", "committed")
	cmdInWorktree(t, path, "git", "-c", "user.name=Worktree Test", "-c", "user.email=worktree@example.invalid", "commit", "-m", "source HEAD")
}

func cmdInWorktree(t *testing.T, path, program string, args ...string) string {
	t.Helper()
	c := exec.CommandContext(t.Context(), program, args...)
	c.Dir = path
	c.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "JJ_CONFIG=/dev/null", "JJ_USER=Worktree Test", "JJ_EMAIL=worktree@example.invalid"}
	output, err := c.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("%s %v in %q: %v\n%s", program, args, path, err, exit.Stderr)
		}
		t.Fatalf("%s %v in %q: %v", program, args, path, err)
	}
	return strings.TrimSpace(string(output))
}

func putWorktreeFile(t *testing.T, root, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
