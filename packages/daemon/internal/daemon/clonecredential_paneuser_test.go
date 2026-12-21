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

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// helperInThisProcess is the pane user's helper of the configure-credential op as these rows stand
// it in: a paneuser.Switch that makes the op in this process, as this process's user, which the
// rows stand the pane user in with, through the fix-up `legion worker-shim host
// configure-credential` makes (ConfigurePaneUsersCloneCredentials), and that writes each line that
// helper writes: a clone line for each clone it rewrote, a passed line for each entry it passed
// over, and its done line. cmd/legion's TestTheHelpersCredentialFixUpPassesWhatAPaneLeftBelowTheClones
// runs the helper itself.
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

// refusingSwitch is a paneuser.Switch whose every helper is refused before it runs, as sudo refuses
// a run its rule does not admit.
type refusingSwitch struct{ err error }

func (s refusingSwitch) Host(context.Context, string, any, func([]byte) error) error { return s.err }

// olderClone makes a git repository at dir whose credential helper is an earlier daemon's, as the
// boot's fix-up finds a clone that daemon provisioned, and answers dir.
func olderClone(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	fixturegit.Isolated(t, t.TempDir()).Run(dir, append([]string{realGit}, fixturegit.InitWorkTree(dir, "")[1:]...)...)
	git(t, dir, "config", "--add", "credential.helper", "!gh auth git-credential")
	return dir
}

// rowsClone is the shared clone of acme/widgets every row leaves its entry beside, an earlier
// daemon's whose helper the fix-up rewrites, under the layout a provision makes above it
// (ensureLayout) with modes.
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

// configOf is the local configuration of the repository at dir, "" for no repository.
func configOf(t *testing.T, dir string) string {
	t.Helper()
	if dir == "" {
		return ""
	}
	return git(t, dir, "config", "--list", "--local")
}

// logLinesNaming is every line of logs that names path as the value of key, as the text handler
// writes it.
func logLinesNaming(logs, key, path string) []string {
	var named []string
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line+" ", " "+key+"="+path+" ") {
			named = append(named, line)
		}
	}
	return named
}

// cloneEntries are what a pane can leave below the shared clones, `<state_dir>/repos/github.com`,
// which the pane user writes at every level: each leaves its entry under root, beside the row's
// own clone of acme/widgets, and answers its path and, where it leads to or is a repository of
// its own, that repository, whose configuration the fix-up must leave as it was.
var cloneEntries = []struct {
	name  string
	leave func(t *testing.T, root string) (left, kept string)
	// refusesWithNoPaneUser is whether the fix-up of a deployment with no pane user stops the boot
	// over the entry: every entry there is then the daemon's own.
	refusesWithNoPaneUser bool
	// aCloneToTheBackfill is whether the boot's backfill of the records' repositories, which reads
	// the clones' names and nothing in them, takes the entry for a clone, and
	// backfillRefusesWithNoPaneUser whether its read with no pane user stops the boot over it.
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

// A pane cannot stop a boot through the boot's fix-up of the shared clones' git credential
// helper. Under a pane user the fix-up runs in that user's helper, over `repos/github.com` and
// every owner's directory in it, which the pane user writes: a pane may leave a symlink, a file, a
// directory that holds no clone, an empty `.git`, a name that is no repository's or a clone whose
// `.git/config` git cannot read there. The fix-up reads the clones with no symlink followed and
// only under a repository's name, passes over each entry it cannot configure with one line naming
// it and why, and configures every other clone, the row's own acme/widgets among them; nothing a
// symlink leads to is written. The boot before it, which reads the same directory for an earlier
// daemon's clone (refuseWhatThePaneUserDoesNotOwn) and makes its own directories
// (paneuser.PrepareStateDir), goes on as well, naming the entry once at most, and `legion config
// check` passes the same volume.
//
// The pane user is this process's own user, which owns every clone and entry a row makes, as the
// pane user's helper and its panes own theirs.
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

			if _, _, err := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), *panes); err != nil {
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

// With no pane user every entry below the shared clones is the daemon's own, so the boot's
// credential fix-up stops the boot at the first it cannot read or configure, naming it, and goes
// on past one it can — a symlink it follows, a directory with no `.git`, an entry beside the
// owners' directories.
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

// With no pane user the boot's credential fix-up runs the daemon's own git, which says of a
// command the fix-up's bound ended only that it timed out. The fix-up's error names the
// configure-credential op and that bound (cloneCredentialFixUpBound) before git's words, as the
// switch's end of the act does under a pane user. The row's clone includes in its `.git/config` a
// FIFO no process writes, so the git that reads it blocks until the bound ends it.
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

	// A fix-up that waits on the blocked git past its bound waits for ever: no process writes the
	// FIFO. testwait.Receive catches that, at the end of testwait.DefaultSpan or at the test
	// binary's deadline less its margin, whichever is sooner.
	err = testwait.Receive(t, "the fix-up's answer", answered)

	var ended *paneuser.BoundError
	if err == nil || !errors.As(err, &ended) || ended.Op != paneuser.OpConfigureCredential || ended.Bound != cloneCredentialFixUpBound || !strings.Contains(err.Error(), "command timed out") {
		t.Fatalf("the fix-up with no pane user whose git blocked past its bound answered %v, want the end of the configure-credential op's bound of %s before git's own words", err, cloneCredentialFixUpBound)
	}
}

// A helper that cannot read the shared clones' root itself passes that root over, as
// paneuser.SharedClones passes it where the read of its names fails: the act takes the one line
// naming the root, which is no path of a pane's choosing, and finishes, and the boot logs that
// line and no failure of the fix-up.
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

// The boot goes on where the fix-up as the pane user fails whole: its helper refused before it
// ran, a helper that answered that its own deadline ended it before two clones, a helper line the
// daemon refuses as untrusted input, and a helper the pane user stopped, which the daemon ends at
// the op's bound. The boot logs one line with the reason, which names the clones the helper said
// it had not configured, and each clone left as it was fails at most its own next provision.
func TestABootGoesOnWhenItsCredentialFixUpAsThePaneUserFails(t *testing.T) {
	// Not parallel: a row gives the op a bound of its own (paneusertest.Bound).
	account := boundRowAccount(t)
	stateDir := t.TempDir()
	cfg := config.Config{StateDir: stateDir, Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{PaneUser: account.Name}}}
	tools := map[string]string{"git": realGit}
	root := workspace.CloneRoot(stateDir)
	notReached := "the fix-up ended before it configured " + filepath.Join(root, "acme", "widgets") + ", " + filepath.Join(root, "zeta", "tools") + ": context deadline exceeded"
	for _, tc := range []struct {
		name string
		host func(t *testing.T) paneuser.Switch
		// says is what the boot's one line must name of why.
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

// neverAnswers is the pane user's helper as a pane that holds the boot's fix-up makes it: the
// configure-credential helper never answers, as one the pane stopped with SIGSTOP, or one whose git
// blocks on a clone the pane owns, does not, so the act waits until its context ends and then
// answers that end, as the switch does (paneuser.Switch). Every other op answers nothing, as
// paneUserSwitch's do.
type neverAnswers struct{ account paneuser.Account }

func (h neverAnswers) Host(ctx context.Context, op string, _ any, _ func(line []byte) error) error {
	if op != paneuser.OpConfigureCredential {
		return nil
	}
	<-ctx.Done()
	return fmt.Errorf("%s as the pane user %s: %w", op, h.account.Name, context.Cause(ctx))
}

// Under a pane user a pane can hold the boot's clone credential fix-up for as long as the fix-up
// waits on its helper, and a pane outlives the daemon's restart. The fix-up waits no longer than a
// bound of its own (cloneCredentialFixUpBound), which no other step of the boot shares: the boot
// logs one warning that names the configure-credential op and that bound, makes its budget for
// the steps after the fix-up once the fix-up has returned, and serves.
//
// The row gives the boot's budget (bootTimeout) less time than the fix-up's bound, and reads that
// the boot serves and that its one warning names the fix-up's own bound. A fix-up run on the
// budget of the steps before it would end at that budget's end instead, its warning naming no
// bound, and supervision, which opens on the same budget, would have none of it left and fail the
// boot.
func TestABootServesWhereItsCredentialFixUpAsThePaneUserNeverAnswers(t *testing.T) {
	// Not parallel: it shortens the boot's budget (bootTimeout) and the fix-up's bound (cloneCredentialFixUpBound), variables of the whole test binary.
	budget, bound := bootTimeout, cloneCredentialFixUpBound
	t.Cleanup(func() { bootTimeout, cloneCredentialFixUpBound = budget, bound })
	// The budget holds the boot's steps on a loaded machine; the fix-up's bound outlasts it.
	bootTimeout = 5 * paneusertest.RowBound
	cloneCredentialFixUpBound = bootTimeout + paneusertest.RowBound
	cfg := testConfig(t)
	// A project of the deployment's own, for which boot resolves the git the fix-up runs.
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

// oneFixUpFailure fails t unless logs holds exactly one warning, which names each of says.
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
