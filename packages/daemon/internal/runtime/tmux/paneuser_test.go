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

// recordingSwitch is a paneuser.Switch that runs nothing: it records each op the daemon sends and
// answers with no line, so a row reads what went through the switch and a step that would act in
// the daemon's own process leaves its own trace instead.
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

// paneUserOf is the pane user of a deployment whose panes run as account, built whole as boot
// builds it (paneuser.NewDeployment), with host standing in for the helper every act runs
// through and sudo the sudo a pane's own command switches through: "" runs the pane as this
// process's own user, which is what a row that stands its own account in for the pane user asks
// for.
func paneUserOf(t *testing.T, account paneuser.Account, host paneuser.Switch, sudo string) *paneuser.Deployment {
	t.Helper()
	pane, err := paneuser.NewDeployment(account, host, sudo)
	if err != nil {
		t.Fatalf("the pane user %s: %v", account.Name, err)
	}
	return pane
}

// quietLog is a logger that keeps nothing, for a row that reads no line of it.
func quietLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

// New takes the pane user whole or not at all (paneuser.Deployment.Whole): a Deployment that
// paneuser.NewDeployment did not build has no account and no switch, and a runtime built over it
// would read its panes as running as a pane user while every act stayed in this process. A nil
// one is the daemon's own user.
func TestNewRefusesAPaneUserItWasNotHandedWhole(t *testing.T) {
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

// thisAccount is the Unix account the test itself runs as, standing in for the operator's pane
// user: this pod has one user, and what the walk reads is the modes and the group, which hold
// whoever the account names. The live run that uses a second user is the Job's
// (scripts/e2e/pane-user-sudo.sh).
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

// paneUserEntry is one line of the table of modes a deployment with a pane user writes
// (paneuser.Modes): the entries a path matches and the mode each takes under a pane user. The
// patterns are read in order, so a longer one stands before the pattern that would also match it.
var paneUserEntries = []struct {
	pattern string
	mode    fs.FileMode
}{
	// The state directory itself: the group may pass through it to what it is told, and not list
	// it.
	{".", 0o710},
	{"secrets", fs.ModeSetgid | 0o750},
	{"secrets/provider-env", fs.ModeSetgid | 0o750},
	{"secrets/provider-env/*", 0o640},
	// A claim's gh bundle: the pairs file the root holds, which the pane's `legion gh` and
	// `legion git-credential` read (ghconfig.PairsFile), the owner directories beside it, and
	// each owner's gh files. The pairs file stands before the owner directories' pattern, which
	// would otherwise match it and hold a file to a directory's mode.
	{"secrets/*-gh", fs.ModeSetgid | 0o750},
	{"secrets/*-gh/" + ghconfig.PairsFile, 0o640},
	{"secrets/*-gh/*", fs.ModeSetgid | 0o750},
	{"secrets/*-gh/*/*", 0o640},
	// The boot token, the launch secrets, the system prompt and the Dispatch token.
	{"secrets/*", 0o640},
	{"bin", fs.ModeSetgid | 0o750},
	{"bin/*", 0o750},
	// The reviewer's git, which the boot makes the two directories of and a reviewer launch
	// writes the shim into (workspace.ReviewGitDir, workspace.InstallReviewGit): a reviewer pane
	// runs that shim off its PATH before any other git.
	{"review-git", fs.ModeSetgid | 0o750},
	{"review-git/bin", fs.ModeSetgid | 0o750},
	{"review-git/bin/git", 0o750},
	{"worker-stream.sock", 0o660},
	{"claude", fs.ModeSetgid | 0o770},
	{"claude/*/mcp.json", 0o640},
	{"claude/*", fs.ModeSetgid | 0o770},
	{"controller", fs.ModeSetgid | 0o770},
	// The pane user's own LEGION_STATE_DIR and the directory each provisioning credential is
	// made in.
	{"panes", fs.ModeSetgid | 0o770},
	{"panes/credentials", fs.ModeSetgid | 0o770},
	// The daemon composes a prompt and no pane reads it, so the group reaches neither.
	{"prompts", 0o700},
	{"prompts/*", 0o600},
	// The layout the daemon makes before each workspace call, and the issue's own workspace,
	// which the workspace helper makes as the pane user.
	{"workspaces/*/*/*", fs.ModeSetgid | 0o750},
	{"workspaces/*/*", fs.ModeSetgid | 0o770},
	{"workspaces/*", fs.ModeSetgid | 0o770},
	{"workspaces", fs.ModeSetgid | 0o770},
	{"repos/github.com/*/*", fs.ModeSetgid | 0o750},
	{"repos/github.com/*", fs.ModeSetgid | 0o770},
	{"repos/github.com", fs.ModeSetgid | 0o770},
	{"repos", fs.ModeSetgid | 0o770},
	// The layout the daemon makes before each review clone, and the reviewer's own clone of an
	// issue, which the same helper makes as the pane user (workspace.ReviewLocation).
	{"reviews/*/*/*", fs.ModeSetgid | 0o750},
	{"reviews/*/*", fs.ModeSetgid | 0o770},
	{"reviews/*", fs.ModeSetgid | 0o770},
	{"reviews", fs.ModeSetgid | 0o770},
}

// paneUserMode is the mode the table gives rel, a path under the state directory, and whether the
// table names it at all.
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

// A launch under a `runtime.tmux` that names a pane user runs the pane as that user. The
// `argv` and `environment` subtests read the pane's command and what it is told; `walk` reads
// what the launch left on the disk.
func TestAPaneRunsAsTheUserRuntimeTmuxNames(t *testing.T) {
	// The sudo an operator's rule admits. Nothing here runs it: what the row reads is the command
	// the daemon writes for the pane's shell, which the live run under a real sudo is the Job's
	// (paneuser_real_test.go).
	const sudo = "/usr/bin/sudo"

	t.Run("argv", func(t *testing.T) {
		account := thisAccount(t)
		f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
			o.PaneUser = paneUserOf(t, account, &recordingSwitch{}, sudo)
		})
		spec := f.spec(t, claim.RoleTester)
		spec.PathDirs = []string{"/legion/bin", "/usr/bin"}
		if _, err := f.Spawn(context.Background(), spec); err != nil {
			t.Fatalf("Spawn under a pane user: %v", err)
		}
		command := f.paneCommand(t)
		// The marker runs before the switch and as the daemon: only the daemon's own user
		// reaches its private tmux server.
		marker, after, cut := strings.Cut(command, " && ")
		if !cut || !strings.HasPrefix(marker, f.tmuxPath+" set-option -w -t \"$TMUX_PANE\" @legion_owner ") {
			t.Fatalf("the pane's command begins %q, want the ownership marker run by the daemon's own tmux", command)
		}
		if strings.Contains(marker, sudo) {
			t.Errorf("the ownership marker runs through sudo: %q", marker)
		}
		// The PATH the launch composed — the launcher directory, then the directories this spec
		// adds, then the pane's own, which no `pane_env` names here so it is the daemon's
		// (launchPath) — exported for the pane's own process and told to the shim again, since
		// sudo's secure_path replaces it.
		path := strings.Join(append([]string{workerbin.LauncherDir(f.stateDir)}, append(spec.PathDirs, f.paneEnv["PATH"])...), string(filepath.ListSeparator))
		want := "export PATH=" + shellprefix.Word(path) + " && exec " +
			shellprefix.Word(sudo) + " -n -E -H -u " + shellprefix.Word(account.Name) + " -- " +
			shellprefix.Word(f.legion) + " worker-shim --path " + shellprefix.Word(path) + " --dir "
		if !strings.HasPrefix(after, want) {
			t.Errorf("the pane runs\n%s\nwant it to begin\n%s", after, want)
		}
		// A deployment that names no pane user runs the same shim with no sudo at all.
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
		// The daemon's own account, as the operator's shell gave it to the daemon: the three
		// names of whoever started it, the XDG base directories under that user's home, and the
		// four other names of that user's own resources. LEDGER_ENDPOINT is the operator's own
		// variable, which a pane still inherits.
		daemonsOwn := []string{
			"HOME=/home/legion-daemon", "USER=legion-daemon", "LOGNAME=legion-daemon",
			"XDG_CONFIG_HOME=/home/legion-daemon/.config", "XDG_RUNTIME_DIR=/run/user/4040",
			"TMPDIR=/run/user/4040/tmp", "MAIL=/var/mail/legion-daemon",
			"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/4040/bus",
			"SSH_AUTH_SOCK=/run/user/4040/keyring/ssh",
			"LEDGER_ENDPOINT=https://ledger.example",
		}
		f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
			o.StateDir = stateDir
			o.Environ = append(slices.Clone(o.Environ), daemonsOwn...)
			o.PaneUser = paneUserOf(t, account, &recordingSwitch{}, sudo)
		})
		// What every pane inherits beneath its own -e pairs, and what the scrub puts on the
		// private server's tables, so it is read here as the runtime holds it.
		for name, want := range map[string]string{"HOME": account.Home, "USER": account.Name, "LOGNAME": account.Name} {
			if got := f.paneEnv[name]; got != want {
				t.Errorf("a pane's %s is %q, want the pane user's own %q", name, got, want)
			}
		}
		for _, name := range []string{"XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "TMPDIR", "MAIL", "DBUS_SESSION_BUS_ADDRESS", "SSH_AUTH_SOCK"} {
			if got, carried := f.paneEnv[name]; carried {
				t.Errorf("a pane carries the daemon account's own %s=%q", name, got)
			}
		}
		if got := f.paneEnv["LEDGER_ENDPOINT"]; got != "https://ledger.example" {
			t.Errorf("a pane's LEDGER_ENDPOINT is %q, want the operator's own value", got)
		}
		// The daemon's own tmux clients, and the server one of them forks, are the daemon's own
		// processes: they carry the daemon account's own three names and none of its XDG
		// directories (daemonClientEnvironment).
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
		// Every file a pane reads is written again while it runs, so the refresh's own writes are
		// held to the table too, not only the launch's.
		f.refreshGitHubCredentials(context.Background())
		if _, err := config.MaterializeProviderKeys(keys, stateDir, nil, modes, slog.New(slog.DiscardHandler)); err != nil {
			t.Fatalf("refresh the provider keys: %v", err)
		}
		// The reviewer's git shim, which a reviewer's launch writes at the directory the boot
		// made for it (internal/daemon's reviewerGit): a reviewer pane runs it off its PATH.
		if _, err := workspace.InstallReviewGit(workspace.ReviewGitDir(stateDir), modes); err != nil {
			t.Fatalf("install the reviewer's git: %v", err)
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

// givePaneUserTheWorkspace gives the issue's workspace and the layout above it the modes the
// workspace helper leaves behind under a pane user: the helper runs as the pane user
// and is the one maker of a workspace, so a launch finds it already made.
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

// entryGID is the group a walked entry belongs to.
func entryGID(t *testing.T, info fs.FileInfo) int {
	t.Helper()
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("%s carries no Unix file information", info.Name())
	}
	return int(stat.Gid)
}
