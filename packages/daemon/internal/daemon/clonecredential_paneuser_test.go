package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser/paneusertest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

type helperInThisProcess struct{}

func (helperInThisProcess) Host(ctx context.Context, op string, request any, answer func(line []byte) error) error {
	wanted, ok := request.(paneuser.ConfigureCredentialRequest)
	if op != paneuser.OpConfigureCredential || !ok {
		return fmt.Errorf("the stand-in helper makes the %s op alone, and was sent %s", paneuser.OpConfigureCredential, op)
	}
	var broke error
	say := func(line paneuser.ActLine) {
		raw, err := json.Marshal(line)
		if err != nil {
			broke = errors.Join(broke, err)
			return
		}
		if broke == nil {
			broke = answer(raw)
		}
	}
	err := ConfigurePaneUsersCloneCredentials(ctx, workspace.NewRunner(procgroup.NoReaper, workspace.CommandTimeout, wanted.Tools), wanted.StateDir,
		func(clone string) { say(paneuser.ActLine{Kind: paneuser.LineClone, Text: clone}) },
		func(path, why string) { say(paneuser.ActLine{Kind: paneuser.LinePassed, Text: path, Error: why}) })
	done := paneuser.ActLine{Kind: paneuser.LineDone}
	if err != nil {
		done.Error = err.Error()
	}
	say(done)
	return broke
}

type refusingSwitch struct{ err error }

func (s refusingSwitch) Host(context.Context, string, any, func([]byte) error) error { return s.err }

func olderClone(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	fixturegit.Isolated(t, t.TempDir()).Run(dir, append([]string{realGit}, fixturegit.InitWorkTree(dir, "")[1:]...)...)
	git(t, dir, "config", "--add", "credential.helper", "!gh auth git-credential")
	return dir
}

func rowsClone(t *testing.T, stateDir string, modes paneuser.Modes) string {
	t.Helper()
	located, err := workspace.Location(stateDir, ghrepo.MustParse("acme/widgets"), "WIDGETS-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureLayout(located, modes); err != nil {
		t.Fatal(err)
	}
	return olderClone(t, located.Clone)
}

func configOf(t *testing.T, dir string) string {
	t.Helper()
	if dir == "" {
		return ""
	}
	return git(t, dir, "config", "--list", "--local")
}

func logLinesNaming(logs, key, path string) []string {
	var named []string
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line+" ", " "+key+"="+path+" ") {
			named = append(named, line)
		}
	}
	return named
}

var cloneEntries = []struct {
	name                          string
	leave                         func(t *testing.T, root string) (left, kept string)
	refusesWithNoPaneUser         bool
	aCloneToTheBackfill           bool
	backfillRefusesWithNoPaneUser bool
}{
	{name: "a symlink at a clone's name", leave: func(t *testing.T, root string) (string, string) {
		t.Helper()
		kept := olderClone(t, filepath.Join(t.TempDir(), "elsewhere"))
		left := filepath.Join(root, "acme", "linked")
		if err := os.Symlink(kept, left); err != nil {
			t.Fatal(err)
		}
		return left, kept
	}},
	{name: "a file at a clone's name", refusesWithNoPaneUser: true, backfillRefusesWithNoPaneUser: true, leave: func(t *testing.T, root string) (string, string) {
		t.Helper()
		left := filepath.Join(root, "acme", "notes")
		if err := os.WriteFile(left, []byte("what the pane wrote"), 0o600); err != nil {
			t.Fatal(err)
		}
		return left, ""
	}},
	{name: "a directory of the pane user's that holds no .git", leave: func(t *testing.T, root string) (string, string) {
		t.Helper()
		left := filepath.Join(root, "acme", "nothing")
		if err := os.Mkdir(left, 0o750); err != nil {
			t.Fatal(err)
		}
		return left, ""
	}},
	{name: "an empty .git", refusesWithNoPaneUser: true, aCloneToTheBackfill: true, leave: func(t *testing.T, root string) (string, string) {
		t.Helper()
		left := filepath.Join(root, "acme", "junk")
		if err := os.MkdirAll(filepath.Join(left, ".git"), 0o750); err != nil {
			t.Fatal(err)
		}
		return left, ""
	}},
	{name: "a name that is no repository's", refusesWithNoPaneUser: true, backfillRefusesWithNoPaneUser: true, leave: func(t *testing.T, root string) (string, string) {
		t.Helper()
		left := olderClone(t, filepath.Join(root, "acme", "x.git"))
		return left, left
	}},
	{name: "a broken .git/config", refusesWithNoPaneUser: true, aCloneToTheBackfill: true, leave: func(t *testing.T, root string) (string, string) {
		t.Helper()
		left := olderClone(t, filepath.Join(root, "acme", "broken"))
		if err := os.WriteFile(filepath.Join(left, ".git", "config"), []byte("[credential\n\thelper = what the pane wrote\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return left, ""
	}},
	{name: "a symlink at an owner's name", leave: func(t *testing.T, root string) (string, string) {
		t.Helper()
		owner := filepath.Join(t.TempDir(), "elsewhere")
		kept := olderClone(t, filepath.Join(owner, "tools"))
		left := filepath.Join(root, "zeta")
		if err := os.Symlink(owner, left); err != nil {
			t.Fatal(err)
		}
		return left, kept
	}},
	{name: "a file at an owner's name", leave: func(t *testing.T, root string) (string, string) {
		t.Helper()
		left := filepath.Join(root, "notes")
		if err := os.WriteFile(left, []byte("what the pane wrote"), 0o600); err != nil {
			t.Fatal(err)
		}
		return left, ""
	}},
}

func TestTheBootsCredentialFixUpPassesWhatAPaneLeftBelowTheClones(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process, for the reason TestTmuxBootRewritesEveryOlderClonesCredentialHelper says.
	if _, err := os.Stat(realGit); err != nil {
		t.Skipf("no git at %s: %v", realGit, err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	tools := map[string]string{"git": realGit}
	for _, entry := range cloneEntries {
		t.Run(entry.name, func(t *testing.T) {
			account := paneuser.Account{Name: "legion-pane", UID: os.Getuid(), GID: os.Getgid(), Home: t.TempDir()}
			cfg, panes := standInPaneUser(testConfig(t), account, &paneUserSwitch{})
			o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
			o.paneUser = panes
			if _, err := prepare(cfg, quietLogger(), o); err != nil {
				t.Fatalf("the first boot under the pane user: %v", err)
			}
			clone := rowsClone(t, cfg.StateDir, paneuser.ModesFor(account))
			left, kept := entry.leave(t, workspace.CloneRoot(cfg.StateDir))
			keptBefore := configOf(t, kept)

			if _, _, err := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), *panes, ""); err != nil {
				t.Errorf("legion config check refused what a pane left at %s: %v", left, err)
			}
			var booted syncBuffer
			if _, err := prepare(cfg, slog.New(slog.NewTextHandler(&booted, nil)), o); err != nil {
				t.Fatalf("the boot refused what a pane left at %s: %v", left, err)
			}
			if named := logLinesNaming(booted.String(), "path", left); len(named) > 1 {
				t.Errorf("the boot named %s in %d lines, want one at most:\n%s", left, len(named), strings.Join(named, "\n"))
			}
			var logs syncBuffer
			acts := newPaneActs(paneUserOf(t, account, helperInThisProcess{}), tools, "")
			if err := reconfigureCloneCredential(context.Background(), cfg, tools, acts, slog.New(slog.NewTextHandler(&logs, nil))); err != nil {
				t.Fatalf("the boot's credential fix-up refused what a pane left at %s: %v; a pane cannot stop a boot", left, err)
			}

			if named := logLinesNaming(logs.String(), "path", left); len(named) != 1 {
				t.Errorf("the fix-up named %s in %d lines, want the one line that says it passed it over; the log reads:\n%s", left, len(named), logs.String())
			}
			if helper := git(t, clone, "config", "--get-all", "credential.helper"); !strings.HasSuffix(helper, workspace.GitHubCredentialHelper+"\n") {
				t.Errorf("the credential helper of %s reads %q after the fix-up, want it to end in %q: an entry beside a clone stops the fix-up of none", clone, helper, workspace.GitHubCredentialHelper)
			}
			if after := configOf(t, kept); after != keptBefore {
				t.Errorf("the configuration of %s, which the entry at %s leads to or is, was %q before the fix-up and is %q after it", kept, left, keptBefore, after)
			}
		})
	}
}

func TestTheBootsCredentialFixUpWithNoPaneUserStopsAtWhatItStoppedAt(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process, as TestTheBootsCredentialFixUpPassesWhatAPaneLeftBelowTheClones does.
	if _, err := os.Stat(realGit); err != nil {
		t.Skipf("no git at %s: %v", realGit, err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	tools := map[string]string{"git": realGit}
	for _, entry := range cloneEntries {
		t.Run(entry.name, func(t *testing.T) {
			cfg := config.Config{StateDir: t.TempDir(), Runtime: config.Runtime{Name: "tmux"}}
			rowsClone(t, cfg.StateDir, paneuser.Modes{})
			left, _ := entry.leave(t, workspace.CloneRoot(cfg.StateDir))

			err := reconfigureCloneCredential(context.Background(), cfg, tools, newPaneActs(nil, tools, ""), quietLogger())

			switch {
			case entry.refusesWithNoPaneUser && err == nil:
				t.Errorf("the fix-up with no pane user went on over %s, want the boot stopped: with no pane user every entry there is the daemon's own", left)
			case !entry.refusesWithNoPaneUser && err != nil:
				t.Errorf("the fix-up with no pane user stopped the boot over %s: %v; want it to go on, as a fix-up with no pane user goes on past such an entry", left, err)
			}
		})
	}
}

func TestTheBootsCredentialFixUpWithNoPaneUserNamesItsBound(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process, as TestTheBootsCredentialFixUpPassesWhatAPaneLeftBelowTheClones does, and shortens the fix-up's bound (cloneCredentialFixUpBound), a variable of the whole test binary.
	if _, err := os.Stat(realGit); err != nil {
		t.Skipf("no git at %s: %v", realGit, err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	bound := cloneCredentialFixUpBound
	t.Cleanup(func() { cloneCredentialFixUpBound = bound })
	cloneCredentialFixUpBound = paneusertest.RowBound
	tools := map[string]string{"git": realGit}
	cfg := config.Config{StateDir: t.TempDir(), Runtime: config.Runtime{Name: "tmux"}}
	clone := rowsClone(t, cfg.StateDir, paneuser.Modes{})
	held := filepath.Join(t.TempDir(), "held")
	if err := syscall.Mkfifo(held, 0o600); err != nil {
		t.Fatal(err)
	}
	local, err := os.OpenFile(filepath.Join(clone, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := local.WriteString("[include]\n\tpath = " + held + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}
	answered := make(chan error, 1)
	go func() {
		answered <- reconfigureCloneCredential(context.Background(), cfg, tools, newPaneActs(nil, tools, ""), quietLogger())
	}()

	err = testwait.Receive(t, "the fix-up's answer", answered)

	var ended *paneuser.BoundError
	if err == nil || !errors.As(err, &ended) || ended.Op != paneuser.OpConfigureCredential || ended.Bound != cloneCredentialFixUpBound || !strings.Contains(err.Error(), "command timed out") {
		t.Fatalf("the fix-up with no pane user whose git blocked past its bound answered %v, want the end of the configure-credential op's bound of %s before git's own words", err, cloneCredentialFixUpBound)
	}
}

func TestTheBootsCredentialFixUpLogsTheCloneRootItsHelperPassedOver(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	root := workspace.CloneRoot(stateDir)
	cfg := config.Config{StateDir: stateDir, Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{PaneUser: rigPaneUser.Name}}}
	acts := newPaneActs(paneUserOf(t, rigPaneUser, sayingSwitch{lines: []string{
		helperLine(t, paneuser.ActLine{Kind: paneuser.LinePassed, Text: root, Error: "readdirent " + root + ": input/output error"}),
		helperLine(t, paneuser.ActLine{Kind: paneuser.LineDone}),
	}}), nil, "")
	var logs syncBuffer

	if err := reconfigureCloneCredential(context.Background(), cfg, map[string]string{"git": realGit}, acts, slog.New(slog.NewTextHandler(&logs, nil))); err != nil {
		t.Fatalf("the boot's credential fix-up whose helper passed over the clone root: %v", err)
	}

	if named := logLinesNaming(logs.String(), "path", root); len(named) != 1 {
		t.Errorf("the boot named the clone root %s in %d lines, want the one line that says the fix-up passed it over; the log reads:\n%s", root, len(named), logs.String())
	}
	if warned := strings.Count(logs.String(), "level=WARN"); warned != 1 {
		t.Errorf("the boot logged %d warnings, want the one line of the root passed over and no failure of the fix-up; the log reads:\n%s", warned, logs.String())
	}
}

//nolint:paralleltest // a row gives the op a bound of its own (paneusertest.Bound).
func TestABootGoesOnWhenItsCredentialFixUpAsThePaneUserFails(t *testing.T) {
	account := boundRowAccount(t)
	stateDir := t.TempDir()
	cfg := config.Config{StateDir: stateDir, Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{PaneUser: account.Name}}}
	tools := map[string]string{"git": realGit}
	root := workspace.CloneRoot(stateDir)
	notReached := "the fix-up ended before it configured " + filepath.Join(root, "acme", "widgets") + ", " + filepath.Join(root, "zeta", "tools") + ": context deadline exceeded"
	for _, tc := range []struct {
		name string
		host func(t *testing.T) paneuser.Switch
		says []string
	}{
		{
			name: "the helper's sudo refused it",
			host: func(*testing.T) paneuser.Switch {
				return refusingSwitch{err: errors.New("sudo: a password is required")}
			},
			says: []string{"sudo: a password is required"},
		},
		{
			name: "the helper's own deadline ended it before two clones",
			host: func(*testing.T) paneuser.Switch {
				done, err := json.Marshal(paneuser.ActLine{Kind: paneuser.LineDone, Error: notReached})
				if err != nil {
					t.Fatal(err)
				}
				return sayingSwitch{lines: []string{string(done)}}
			},
			says: []string{notReached},
		},
		{
			name: "the helper named an entry outside the clones",
			host: func(t *testing.T) paneuser.Switch {
				return sayingSwitch{lines: []string{
					helperLine(t, paneuser.ActLine{Kind: paneuser.LinePassed, Text: "/etc", Error: "what the pane wrote"}),
					helperLine(t, paneuser.ActLine{Kind: paneuser.LineDone}),
				}}
			},
			says: []string{paneuser.OpConfigureCredential, paneuser.LinePassed},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs syncBuffer
			acts := newPaneActs(paneUserOf(t, account, tc.host(t)), tools, "")
			if err := reconfigureCloneCredential(context.Background(), cfg, tools, acts, slog.New(slog.NewTextHandler(&logs, nil))); err != nil {
				t.Fatalf("the boot stopped where its credential fix-up as the pane user failed: %v", err)
			}
			oneFixUpFailure(t, logs.String(), tc.says...)
		})
	}

	t.Run("a helper the pane user stopped", func(t *testing.T) {
		paneusertest.Bound(t, paneuser.OpConfigureCredential, paneusertest.RowBound)
		stood := paneusertest.StandIn(t, account, paneusertest.Stops())
		pane, err := paneuser.NewDeployment(account, stood.Switch, "")
		if err != nil {
			t.Fatal(err)
		}
		var logs syncBuffer
		err = paneusertest.Ended(t, paneuser.OpConfigureCredential, func() error {
			return reconfigureCloneCredential(context.Background(), cfg, tools, newPaneActs(pane, tools, ""), slog.New(slog.NewTextHandler(&logs, nil)))
		})
		if err != nil {
			t.Fatalf("the boot stopped where its credential fix-up's helper did not answer by its bound: %v", err)
		}
		stood.Gone(t)
		oneFixUpFailure(t, logs.String(), paneuser.OpConfigureCredential, paneuser.Bound(paneuser.OpConfigureCredential).String())
	})
}

type neverAnswers struct{ account paneuser.Account }

func (h neverAnswers) Host(ctx context.Context, op string, _ any, _ func(line []byte) error) error {
	if op != paneuser.OpConfigureCredential {
		return nil
	}
	<-ctx.Done()
	return fmt.Errorf("%s as the pane user %s: %w", op, h.account.Name, context.Cause(ctx))
}

//nolint:paralleltest // it shortens the boot's budget (bootTimeout) and the fix-up's bound (cloneCredentialFixUpBound), variables of the whole test binary.
func TestABootServesWhereItsCredentialFixUpAsThePaneUserNeverAnswers(t *testing.T) {
	budget, bound := bootTimeout, cloneCredentialFixUpBound
	t.Cleanup(func() { bootTimeout, cloneCredentialFixUpBound = budget, bound })
	bootTimeout = 5 * paneusertest.RowBound
	cloneCredentialFixUpBound = bootTimeout + paneusertest.RowBound
	cfg := testConfig(t)
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	cfg, o.paneUser = standInPaneUser(cfg, account, neverAnswers{account: account})
	var logged syncBuffer

	startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logged, nil)))

	lines := loggedLines(t, logged.String(), "the boot's credential fix-up as the pane user did not finish")
	if len(lines) != 1 {
		t.Fatalf("the boot logged its fix-up's end in %d lines, want one; the log reads:\n%s", len(lines), logged.String())
	}
	ended := (&paneuser.BoundError{Op: paneuser.OpConfigureCredential, Bound: cloneCredentialFixUpBound}).Error()
	if why, _ := lines[0]["error"].(string); lines[0]["level"] != slog.LevelWarn.String() || !strings.Contains(why, ended) {
		t.Errorf("the boot's line of its fix-up's end is %v, want a warning whose error says %q", lines[0], ended)
	}
}

func oneFixUpFailure(t *testing.T, logs string, says ...string) {
	t.Helper()
	var warned []string
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if strings.Contains(line, "level=WARN") {
			warned = append(warned, line)
		}
	}
	if len(warned) != 1 {
		t.Fatalf("the boot logged %d warnings of its failed fix-up, want one; the log reads:\n%s", len(warned), logs)
	}
	for _, said := range says {
		if !strings.Contains(warned[0], said) {
			t.Errorf("the boot's line of its failed fix-up is %q, and it does not name %q", warned[0], said)
		}
	}
}
