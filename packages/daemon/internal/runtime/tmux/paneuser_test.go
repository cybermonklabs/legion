package tmux

import (
	"context"
	"io/fs"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type recordingSwitch struct {
	mu  sync.Mutex
	ops []string
}

var _ paneuser.Switch = (*recordingSwitch)(nil)

func (s *recordingSwitch) Host(_ context.Context, op string, _ any, _ func(line []byte) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ops = append(s.ops, op)
	return nil
}

func paneUserOf(t *testing.T, account paneuser.Account, host paneuser.Switch, sudo string) *paneuser.Deployment {
	t.Helper()
	pane, err := paneuser.NewDeployment(account, host, sudo)
	if err != nil {
		t.Fatalf("the pane user %s: %v", account.Name, err)
	}
	return pane
}

func quietLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestNewRefusesAPaneUserItWasNotHandedWhole(t *testing.T) {
	t.Parallel()
	opts := tmuxPathOptions(t.TempDir(), "/usr/bin/tmux")
	opts.PaneUser = &paneuser.Deployment{}
	if _, err := New(opts); err == nil {
		t.Error("New took a pane user paneuser.NewDeployment did not build, which has no account and no switch")
	}
	opts.PaneUser = nil
	if _, err := New(opts); err != nil {
		t.Errorf("New with no pane user: %v", err)
	}
	opts.PaneUser = paneUserOf(t, thisAccount(t), &recordingSwitch{}, "/usr/bin/sudo")
	if _, err := New(opts); err != nil {
		t.Errorf("New over a whole pane user: %v", err)
	}
}

func thisAccount(t *testing.T) paneuser.Account {
	t.Helper()
	me, err := user.Current()
	if err != nil {
		t.Fatalf("read this process's own account: %v", err)
	}
	uid, err := strconv.Atoi(me.Uid)
	if err != nil {
		t.Fatalf("this process's uid %q is no number: %v", me.Uid, err)
	}
	gid, err := strconv.Atoi(me.Gid)
	if err != nil {
		t.Fatalf("this process's gid %q is no number: %v", me.Gid, err)
	}
	return paneuser.Account{Name: me.Username, UID: uid, GID: gid, Home: me.HomeDir}
}

var paneUserEntries = []struct {
	pattern string
	mode    fs.FileMode
}{
	{".", 0o710},
	{"secrets", fs.ModeSetgid | 0o750},
	{"secrets/provider-env", fs.ModeSetgid | 0o750},
	{"secrets/provider-env/*", 0o640},
	{"secrets/*-gh", fs.ModeSetgid | 0o750},
	{"secrets/*-gh/" + ghconfig.PairsFile, 0o640},
	{"secrets/*-gh/*", fs.ModeSetgid | 0o750},
	{"secrets/*-gh/*/*", 0o640},
	{"secrets/*", 0o640},
	{"bin", fs.ModeSetgid | 0o750},
	{"bin/*", 0o750},
	{"worker-stream.sock", 0o660},
	{"agents", fs.ModeSetgid | 0o770},
	{"agents/*", fs.ModeSetgid | 0o770},
	{"launchers", 0o700},
	{"launchers/*", 0o600},
	{"claude", fs.ModeSetgid | 0o770},
	{"claude/*/mcp.json", 0o640},
	{"claude/*", fs.ModeSetgid | 0o770},
	{"controller", fs.ModeSetgid | 0o770},
	{"panes", fs.ModeSetgid | 0o770},
	{"panes/credentials", fs.ModeSetgid | 0o770},
	{"prompts", 0o700},
	{"prompts/*", 0o600},
	{"workspaces/*/*/*", fs.ModeSetgid | 0o750},
	{"workspaces/*/*", fs.ModeSetgid | 0o770},
	{"workspaces/*", fs.ModeSetgid | 0o770},
	{"workspaces", fs.ModeSetgid | 0o770},
	{"repos/github.com/*/*", fs.ModeSetgid | 0o750},
	{"repos/github.com/*", fs.ModeSetgid | 0o770},
	{"repos/github.com", fs.ModeSetgid | 0o770},
	{"repos", fs.ModeSetgid | 0o770},
}

func paneUserMode(t *testing.T, rel string) (fs.FileMode, bool) {
	t.Helper()
	for _, entry := range paneUserEntries {
		ok, err := filepath.Match(entry.pattern, rel)
		if err != nil {
			t.Fatalf("the pattern %q is no pattern: %v", entry.pattern, err)
		}
		if ok {
			return entry.mode, true
		}
	}
	return 0, false
}

func TestAPaneRunsAsTheUserRuntimeTmuxNames(t *testing.T) {
	t.Parallel()
	const sudo = "/usr/bin/sudo"

	t.Run("argv", func(t *testing.T) {
		account := thisAccount(t)
		stateDir := t.TempDir()
		path := strings.Join([]string{workerbin.LauncherDir(stateDir), "/legion/bin", "/usr/bin"}, string(filepath.ListSeparator))
		f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
			o.StateDir, o.PaneEnv = stateDir, map[string]string{"PATH": path}
			o.PaneUser = paneUserOf(t, account, &recordingSwitch{}, sudo)
		})
		spec := f.spec(t, claim.RoleTester)
		if _, err := f.Spawn(context.Background(), spec); err != nil {
			t.Fatalf("Spawn under a pane user: %v", err)
		}
		command := f.paneCommand(t)
		generation, launch, cut := strings.Cut(command, " && ")
		wantGeneration := "export LEGION_GENERATION=" + strconv.FormatUint(spec.Generation, 10)
		if !cut || generation != wantGeneration {
			t.Fatalf("the pane's command begins %q, want %q", generation, wantGeneration)
		}
		directory, launch, cut := strings.Cut(launch, " && ")
		if !cut || !strings.HasPrefix(directory, "cd ") {
			t.Fatalf("the pane's command begins %q, want it to enter the workspace", command)
		}
		marker, after, cut := strings.Cut(launch, " && ")
		if !cut || !strings.HasPrefix(marker, f.tmuxPath+" set-option -w -t \"$TMUX_PANE\" @legion_owner ") {
			t.Fatalf("the pane's command begins %q, want the ownership marker run by the daemon's own tmux", command)
		}
		if strings.Contains(marker, sudo) {
			t.Errorf("the ownership marker runs through sudo: %q", marker)
		}
		want := "export PATH=" + shellprefix.Word(path) + " && exec " +
			shellprefix.Word(sudo) + " -n -E -H -u " + shellprefix.Word(account.Name) + " -- " +
			shellprefix.Word(f.legion) + " pane-host launcher --connect "
		if !strings.HasPrefix(after, want) {
			t.Errorf("the pane runs\n%s\nwant it to begin\n%s", after, want)
		}
		own := newFakeServerRuntimeWith(t, staticCredential, nil, nil)
		if _, err := own.Spawn(context.Background(), own.spec(t, claim.RoleTester)); err != nil {
			t.Fatalf("Spawn with no pane user: %v", err)
		}
		if got := own.paneCommand(t); strings.Contains(got, " -u ") || strings.Contains(got, "sudo") {
			t.Errorf("a pane of a deployment with no pane user switches user: %q", got)
		}
	})

	t.Run("environment", func(t *testing.T) {
		account := thisAccount(t)
		stateDir := t.TempDir()
		if err := paneuser.PrepareStateDir(stateDir, paneuser.ModesFor(account), StateDirLayout(stateDir), quietLog()); err != nil {
			t.Fatalf("prepare the state directory under a pane user: %v", err)
		}
		daemonsOwn := []string{
			"HOME=/home/legion-daemon", "USER=legion-daemon", "LOGNAME=legion-daemon",
			"XDG_CONFIG_HOME=/home/legion-daemon/.config", "XDG_RUNTIME_DIR=/run/user/4040",
			"TMPDIR=/run/user/4040/tmp", "MAIL=/var/mail/legion-daemon",
			"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/4040/bus",
			"SSH_AUTH_SOCK=/run/user/4040/keyring/ssh",
			"GOCACHE=/home/legion-daemon/.cache/go-build", "GOMODCACHE=/home/legion-daemon/go/pkg/mod",
			"BUN_INSTALL_CACHE_DIR=/home/legion-daemon/.bun/install/cache",
			"LEDGER_ENDPOINT=https://ledger.example",
		}
		shared := "GOMODCACHE=/srv/cache/go/pkg/mod"
		f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
			o.StateDir = stateDir
			o.Environ = append(slices.Clone(o.Environ), daemonsOwn...)
			o.PaneUser = paneUserOf(t, account, &recordingSwitch{}, sudo)
			name, value, _ := strings.Cut(shared, "=")
			o.PaneEnv = map[string]string{name: value}
		})
		for name, want := range map[string]string{"HOME": account.Home, "USER": account.Name, "LOGNAME": account.Name} {
			if got := f.paneEnv[name]; got != want {
				t.Errorf("a pane's %s is %q, want the pane user's own %q", name, got, want)
			}
		}
		for _, name := range []string{"XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "TMPDIR", "MAIL", "DBUS_SESSION_BUS_ADDRESS", "SSH_AUTH_SOCK", "GOCACHE", "GOMODCACHE", "BUN_INSTALL_CACHE_DIR"} {
			if got, carried := f.paneEnv[name]; carried {
				t.Errorf("a pane carries the daemon account's own %s=%q", name, got)
			}
		}
		if got := f.paneEnv["LEDGER_ENDPOINT"]; got != "https://ledger.example" {
			t.Errorf("a pane's LEDGER_ENDPOINT is %q, want the operator's own value", got)
		}
		clients := map[string]string{}
		for _, entry := range f.environ {
			name, value, _ := strings.Cut(entry, "=")
			clients[name] = value
			if strings.HasPrefix(name, "XDG_") {
				t.Errorf("the private server is forked with %s, which belongs to the daemon's own account", name)
			}
		}
		for name, want := range map[string]string{"HOME": "/home/legion-daemon", "USER": "legion-daemon", "LOGNAME": "legion-daemon"} {
			if got := clients[name]; got != want {
				t.Errorf("the daemon's own tmux clients run with %s=%q, want its own %q", name, got, want)
			}
		}

		spec := f.spec(t, claim.RoleTester)
		if _, err := f.Spawn(context.Background(), spec); err != nil {
			t.Fatalf("Spawn under a pane user: %v", err)
		}
		want := "LEGION_STATE_DIR=" + paneuser.PaneStateDir(stateDir)
		if !slices.Contains(f.pairs(t), want) {
			t.Errorf("the pane's pairs are %q, want %q among them: the pane user writes its own state directory and not the daemon's", f.pairs(t), want)
		}
		if !slices.Contains(f.pairs(t), shared) {
			t.Errorf("the pane's pairs are %q, want pane_env's own %q among them: an operator keeps a shared cache there", f.pairs(t), shared)
		}
	})

	t.Run("walk", func(t *testing.T) {
		account := thisAccount(t)
		stateDir := t.TempDir()
		var modes paneuser.Modes = paneuser.ModesFor(account)
		if err := paneuser.PrepareStateDir(stateDir, modes, StateDirLayout(stateDir), quietLog()); err != nil {
			t.Fatalf("prepare the state directory under a pane user: %v", err)
		}
		host := &recordingSwitch{}
		providerKey := filepath.Join(t.TempDir(), "LEDGER_ENDPOINT")
		if err := os.WriteFile(providerKey, []byte("https://ledger.example\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		keys := []config.ProviderKey{{Env: "LEDGER_ENDPOINT", File: providerKey}}
		providerEnvDir, err := config.MaterializeProviderKeys(keys, stateDir, nil, modes, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatalf("materialize the provider keys: %v", err)
		}
		f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
			o.StateDir, o.ProviderEnvDir = stateDir, providerEnvDir
			o.PaneUser = paneUserOf(t, account, host, "")
		})
		spec := f.spec(t, claim.RoleTester)
		givePaneUserTheWorkspace(t, stateDir, spec.Issue)
		if _, err := f.Spawn(context.Background(), spec); err != nil {
			t.Fatalf("Spawn under a pane user: %v", err)
		}
		f.refreshGitHubCredentials(context.Background())
		if _, err := config.MaterializeProviderKeys(keys, stateDir, nil, modes, slog.New(slog.DiscardHandler)); err != nil {
			t.Fatalf("refresh the provider keys: %v", err)
		}

		walked := 0
		if err := filepath.WalkDir(stateDir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(stateDir, path)
			if err != nil {
				return err
			}
			walked++
			info, err := entry.Info()
			if err != nil {
				return err
			}
			want, named := paneUserMode(t, rel)
			if !named {
				t.Errorf("the launch left %s, which the table of what a pane uses does not name: give it a row with its mode, or stop writing it under the state directory", rel)
				return nil
			}
			if got := info.Mode().Perm() | (info.Mode() & fs.ModeSetgid); got != want {
				t.Errorf("%s is %04o, want %04o", rel, got, want)
			}
			if gid := entryGID(t, info); gid != account.GID {
				t.Errorf("%s belongs to group %d, want the pane user's own group %d", rel, gid, account.GID)
			}
			if other := info.Mode().Perm() & 0o007; other != 0 {
				t.Errorf("%s gives other users %03o; no user outside the group reads what a pane uses", rel, other)
			}
			return nil
		}); err != nil {
			t.Fatalf("walk %s: %v", stateDir, err)
		}
		if walked < 2 {
			t.Fatalf("the walk read %d entries under %s; the launch writes the pane's own files there", walked, stateDir)
		}
	})
}

func givePaneUserTheWorkspace(t *testing.T, stateDir, issue string) {
	t.Helper()
	repo, err := acmeWidgets(context.Background(), claim.Token(""))
	if err != nil {
		t.Fatal(err)
	}
	located, err := workspace.Location(stateDir, repo, issue)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(located.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for dir := located.Dir; dir != stateDir; dir = filepath.Dir(dir) {
		mode := fs.ModeSetgid | fs.FileMode(0o770)
		if dir == located.Dir {
			mode = fs.ModeSetgid | 0o750
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
	}
}

func entryGID(t *testing.T, info fs.FileInfo) int {
	t.Helper()
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("%s carries no Unix file information", info.Name())
	}
	return int(stat.Gid)
}
