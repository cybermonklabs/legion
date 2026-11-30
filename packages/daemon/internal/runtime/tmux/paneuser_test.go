package tmux

import (
	"context"
	"io/fs"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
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

// paneUserEntry is one line of the table of departure D14: the entries a path matches and the
// mode each takes under a pane user. The patterns are read in order, so a longer one stands
// before the pattern that would also match it.
var paneUserEntries = []struct {
	pattern string
	mode    fs.FileMode
}{
	// The state directory itself: the group may pass through it to what it is told, and not list
	// it (departure P6).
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
	{"worker-stream.sock", 0o660},
	{"claude", fs.ModeSetgid | 0o770},
	{"claude/*/mcp.json", 0o640},
	{"claude/*", fs.ModeSetgid | 0o770},
	{"controller", fs.ModeSetgid | 0o770},
	// The pane user's own LEGION_STATE_DIR (departure P5) and the directory each provisioning
	// credential is made in.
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

// A launch under a `runtime.tmux` that names a pane user runs the pane as that user (R4). The
// `argv` and `environment` subtests read the pane's command and what it is told; `walk` reads
// what the launch left on the disk.
func TestAPaneRunsAsTheUserRuntimeTmuxNames(t *testing.T) {
	t.Run("walk", func(t *testing.T) {
		account := thisAccount(t)
		stateDir := t.TempDir()
		var modes paneuser.Modes = paneuser.ModesFor(account)
		if err := paneuser.PrepareStateDir(stateDir, modes); err != nil {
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
			o.PaneUser, o.PaneSwitch = account, host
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
// workspace helper leaves behind under a pane user (D13, D14): the helper runs as the pane user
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
