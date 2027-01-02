package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

type colorRunner struct {
	Runner
	config string
}

func newColorRunner(t *testing.T, runner Runner) *colorRunner {
	t.Helper()
	config := filepath.Join(t.TempDir(), "color.toml")
	if err := os.WriteFile(config, []byte("[ui]\ncolor = \"always\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &colorRunner{Runner: runner, config: config}
}

func (r *colorRunner) Run(ctx context.Context, command Command) (Result, error) {
	command.Env = append(append([]string(nil), command.Env...), "JJ_CONFIG="+r.config)
	return r.Runner.Run(ctx, command)
}

func TestProvisioningParsesUncoloredReadsUnderColorAlways(t *testing.T) {
	t.Parallel()
	local := newLocalRunner(t)
	run := newColorRunner(t, local)
	req := provisionRequest(t)
	first, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("first provision: %v", err)
	}
	runSetup(t, first.Dir, "jj", "bookmark", "create", first.Bookmark, "-r", "@")
	commit := strings.TrimSpace(runSetup(t, first.Clone, "jj", "log", "-r", first.Bookmark, "--no-graph", "-T", "commit_id", "--ignore-working-copy", "--color=never"))
	if err := Remove(context.Background(), run, first, nil); err != nil {
		t.Fatalf("remove: %v", err)
	}
	before := len(local.Calls())
	second, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("second provision: %v", err)
	}
	if got := strings.TrimSpace(runSetup(t, second.Dir, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id", "--color=never")); got != commit {
		t.Errorf("the second workspace starts at %s, want the bookmark's %s", got, commit)
	}
	for _, call := range local.Calls()[before:] {
		if commandWith(call.Argv, "jj", "config", "set") {
			t.Errorf("the second provision wrote a setting the first had written: %q", call.Argv)
		}
	}
}

type pendingRunner struct {
	*recordingRunner
	clone string
	n     int
}

func (r *pendingRunner) Run(ctx context.Context, command Command) (Result, error) {
	if _, err := os.Stat(filepath.Join(r.clone, ".jj")); err == nil {
		r.n++
		if err := os.WriteFile(filepath.Join(r.clone, "pending.txt"), []byte(strings.Repeat("x", r.n)), 0o644); err != nil {
			return Result{}, err
		}
	}
	return r.recordingRunner.Run(ctx, command)
}

func TestProvisioningSnapshotsTheSharedCloneOnlyInWorkspaceAdd(t *testing.T) {
	t.Parallel()
	req := provisionRequest(t)
	location, err := Location(req.StateDir, req.Repo, req.Issue)
	if err != nil {
		t.Fatal(err)
	}
	run := &pendingRunner{recordingRunner: newLocalRunner(t), clone: location.Clone}
	working, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	if err := Remove(context.Background(), run, working, nil); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := Provision(context.Background(), run, req); err != nil {
		t.Fatalf("provision again: %v", err)
	}
	adds := 0
	for _, call := range run.Calls() {
		if commandWith(call.Argv, "jj", "workspace", "add") {
			adds++
		}
	}
	if adds < 2 {
		t.Fatalf("the cycle ran %d workspace adds, want at least 2", adds)
	}
	if snapshots := cloneSnapshots(t, location.Clone); snapshots != adds {
		t.Errorf("the shared clone's log holds %d working-copy snapshots over %d workspace adds, want one each", snapshots, adds)
	}
}

func TestProvisionMarksOriginAndTurnsOffTheAmbiguousRefWarning(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	request := provisionRequest(t)
	working, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	for _, place := range []struct{ name, dir string }{
		{"the shared clone", working.Clone},
		{"the issue's workspace", working.Dir},
	} {
		if output, code := gitConfigRead(t, place.dir, "config", "--get", "core.warnAmbiguousRefs"); output != "false\n" || code != 0 {
			t.Errorf("%s %s reads core.warnAmbiguousRefs as %q (exit %d), want false", place.name, place.dir, output, code)
		}
		if output, code := gitConfigRead(t, place.dir, "config", "--get-regexp", `^remote\..*\.gh-resolved$`); output != "remote.origin.gh-resolved base\n" || code != 0 {
			t.Errorf("%s %s reads its gh-resolved lines as %q (exit %d), want origin's base alone", place.name, place.dir, output, code)
		}
	}
}

func TestProvisionKeepsTmuxCloneMaintenance(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	request := provisionRequest(t)
	working, err := Provision(t.Context(), run, request)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	read := func() {
		t.Helper()
		for _, dir := range []string{working.Clone, working.Dir} {
			for _, setting := range [][2]string{{"gc.auto", "1"}, {"maintenance.auto", "true"}} {
				if output, code := gitConfigRead(t, dir, "config", "--show-scope", "--get-all", setting[0]); output != "local\t"+setting[1]+"\nlocal\t"+setting[1]+"\n" || code != 0 {
					t.Errorf("git in %s reads %s as %q (exit %d), want both existing local values %s", dir, setting[0], output, code, setting[1])
				}
			}
		}
	}
	for _, setting := range noAutoMaintenance {
		if output, code := gitConfigRead(t, working.Clone, "config", "--local", "--get-all", setting[0]); output != "" || code != 1 {
			t.Errorf("a fresh tmux clone reads %s as %q (exit %d), want no local setting", setting[0], output, code)
		}
	}
	for _, setting := range [][2]string{{"gc.auto", "1"}, {"maintenance.auto", "true"}} {
		runSetup(t, working.Clone, "git", "config", "--replace-all", setting[0], setting[1])
		runSetup(t, working.Clone, "git", "config", "--add", setting[0], setting[1])
	}
	if _, err := Provision(t.Context(), run, request); err != nil {
		t.Fatalf("provision the existing clone again: %v", err)
	}
	read()
}

func TestAgentMaintenanceMigrationPreservesOtherConfiguration(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		issueRefs   string
		initialGC   []string
		initialAuto []string
		wantGC      string
		wantAuto    string
	}{
		{"missing issue provenance", "", []string{"0"}, []string{"false"}, "0\n", "false\n"},
		{"another issue's clone", "legion/WIDGETS-43", []string{"0"}, []string{"false"}, "0\n", "false\n"},
		{"different local values", "legion/WIDGETS-42", []string{"19"}, []string{"false"}, "19\n", "false\n"},
		{"duplicate local values", "legion/WIDGETS-42", []string{"0", "0"}, []string{"false"}, "0\n0\n", "false\n"},
		{"one local value", "legion/WIDGETS-42", nil, []string{"false"}, "", "false\n"},
		{"old pair", "legion/WIDGETS-42", []string{"0"}, []string{"false"}, "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			runSetup(t, dir, "git", "init", "--quiet")
			run := newLocalRunner(t)
			if test.issueRefs != "" {
				configureLegacyIssueCloneForTest(t, run, dir, test.issueRefs)
			}
			included := filepath.Join(t.TempDir(), "maintenance.gitconfig")
			if err := os.WriteFile(included, []byte("[maintenance]\n\tauto = false\n[gc]\n\tauto = 83\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, value := range test.initialGC {
				runSetup(t, dir, "git", "config", "--local", "--add", "gc.auto", value)
			}
			for _, value := range test.initialAuto {
				runSetup(t, dir, "git", "config", "--local", "--add", "maintenance.auto", value)
			}
			runSetup(t, dir, "git", "config", "--local", "include.path", included)
			if err := restoreAgentMaintenance(t.Context(), run, Workspace{Clone: dir, Bookmark: "legion/WIDGETS-42"}); err != nil {
				t.Fatal(err)
			}
			checkLocalMaintenance(t, dir, "gc.auto", test.wantGC)
			checkLocalMaintenance(t, dir, "maintenance.auto", test.wantAuto)
			if value, exit := gitConfigRead(t, dir, "config", "--get", "gc.auto"); value != "83\n" || exit != 0 {
				t.Errorf("included gc.auto = %q, exit %d, want 83", value, exit)
			}
			if value, exit := gitConfigRead(t, dir, "config", "--get", "maintenance.auto"); value != "false\n" || exit != 0 {
				t.Errorf("included maintenance.auto = %q, exit %d, want false", value, exit)
			}
		})
	}
}

func TestAgentMaintenanceMigrationKeepsNonLocalScopes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run := newLocalRunner(t)
	const bookmark = "legion/WIDGETS-42"
	runSetup(t, dir, "git", "init", "--quiet")
	configureLegacyIssueCloneForTest(t, run, dir, bookmark)
	runSetup(t, dir, "git", "config", "--local", "gc.auto", "0")
	runSetup(t, dir, "git", "config", "--local", "maintenance.auto", "false")
	runSetup(t, dir, "git", "config", "--local", "extensions.worktreeConfig", "true")
	runSetup(t, dir, "git", "config", "--worktree", "gc.auto", "91")
	system := filepath.Join(t.TempDir(), "system.gitconfig")
	global := filepath.Join(t.TempDir(), "global.gitconfig")
	runSetup(t, dir, "git", "config", "--file", system, "gc.auto", "19")
	runSetup(t, dir, "git", "config", "--file", global, "gc.auto", "73")
	run.env = []string{"GIT_CONFIG_NOSYSTEM=0", "GIT_CONFIG_SYSTEM=" + system, "GIT_CONFIG_GLOBAL=" + global}
	git := fixturegit.Runner{TB: t, Env: setupEnvironment()}.With(run.env...)
	scopes := func() string {
		return git.Out(dir, "git", "config", "--show-scope", "--get-all", "gc.auto")
	}
	if got := scopes(); got != "system\t19\nglobal\t73\nlocal\t0\nworktree\t91\n" {
		t.Fatalf("before migration Git reports %q", got)
	}
	if err := restoreAgentMaintenance(t.Context(), run, Workspace{Clone: dir, Bookmark: bookmark}); err != nil {
		t.Fatal(err)
	}
	if got := scopes(); got != "system\t19\nglobal\t73\nworktree\t91\n" {
		t.Fatalf("after migration Git reports %q", got)
	}
	checkLocalMaintenance(t, dir, "maintenance.auto", "")
}

func TestAgentMaintenanceMigrationKnowsTheRefspecsWrittenBeforeKeptBranchesWereLeftOut(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"main", "legion/WIDGETS-420", "legion/WIDGETS-42-kept-default"} {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			run := newLocalRunner(t)
			runSetup(t, dir, "git", "init", "--quiet")
			refspecs := []string{"+refs/heads/" + branch + ":refs/remotes/origin/" + branch, "+refs/heads/legion/WIDGETS-42*:refs/remotes/origin/legion/WIDGETS-42*"}
			for _, digit := range "0123456789" {
				refspecs = append(refspecs, "^refs/heads/legion/WIDGETS-42"+string(digit)+"*")
			}
			if err := configureIssueOrigin(t.Context(), run, dir, "https://github.com/acme/widgets", refspecs); err != nil {
				t.Fatal(err)
			}
			if err := configureCloneReads(t.Context(), run, dir); err != nil {
				t.Fatal(err)
			}
			runSetup(t, dir, "git", "config", "--local", "gc.auto", "0")
			runSetup(t, dir, "git", "config", "--local", "maintenance.auto", "false")
			if err := restoreAgentMaintenance(t.Context(), run, Workspace{Clone: dir, Bookmark: "legion/WIDGETS-42"}); err != nil {
				t.Fatal(err)
			}
			checkLocalMaintenance(t, dir, "gc.auto", "")
			checkLocalMaintenance(t, dir, "maintenance.auto", "")
		})
	}
}

func configureLegacyIssueCloneForTest(t *testing.T, run Runner, dir, bookmark string) {
	t.Helper()
	if err := configureIssueOrigin(t.Context(), run, dir, "https://github.com/acme/widgets", issuePodRefspecs("main", bookmark)); err != nil {
		t.Fatal(err)
	}
	if err := configureCloneReads(t.Context(), run, dir); err != nil {
		t.Fatal(err)
	}
}

func checkLocalMaintenance(t *testing.T, dir, key, want string) {
	t.Helper()
	value, code := gitConfigRead(t, dir, "config", "--local", "--no-includes", "--get-all", key)
	wantCode := 0
	if want == "" {
		wantCode = 1
	}
	if value != want || code != wantCode {
		t.Errorf("repository-local %s = %q, exit %d, want %q, exit %d", key, value, code, want, wantCode)
	}
}

type lockSecondMaintenanceWrite struct {
	Runner
	hit bool
}

func (run *lockSecondMaintenanceWrite) Run(ctx context.Context, command Command) (Result, error) {
	args := command.Argv
	if len(args) >= 3 && strings.Join(args[len(args)-3:], " ") == "--unset maintenance.auto false" {
		run.hit = true
		config := filepath.Join(command.Dir, ".git", "config")
		for i, arg := range args[:len(args)-1] {
			if arg == "--file" {
				config = args[i+1]
				break
			}
		}
		lock := config + ".lock"
		if err := createFile(lock, ""); err != nil {
			return Result{}, err
		}
		result, err := run.Runner.Run(ctx, command)
		return result, errors.Join(err, os.Remove(lock))
	}
	return run.Runner.Run(ctx, command)
}

func TestAgentMaintenanceMigrationCommitsBothEditsTogether(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runSetup(t, dir, "git", "init", "--quiet")
	runSetup(t, dir, "git", "config", "--local", "gc.auto", "0")
	runSetup(t, dir, "git", "config", "--local", "maintenance.auto", "false")
	run := newLocalRunner(t)
	const bookmark = "legion/WIDGETS-42"
	configureLegacyIssueCloneForTest(t, run, dir, bookmark)
	blocked := &lockSecondMaintenanceWrite{Runner: run}
	clone := Workspace{Clone: dir, Bookmark: bookmark}
	err := restoreAgentMaintenance(t.Context(), blocked, clone)
	if !blocked.hit || err == nil || !strings.Contains(err.Error(), "could not lock config file") {
		t.Fatalf("migration when the second edit's Git lock is held = %v, hit %t", err, blocked.hit)
	}
	checkLocalMaintenance(t, dir, "gc.auto", "0\n")
	checkLocalMaintenance(t, dir, "maintenance.auto", "false\n")

	if err := restoreAgentMaintenance(t.Context(), run, clone); err != nil {
		t.Fatal(err)
	}
	checkLocalMaintenance(t, dir, "gc.auto", "")
	checkLocalMaintenance(t, dir, "maintenance.auto", "")

	runSetup(t, dir, "git", "config", "--local", "gc.auto", "0")
	runSetup(t, dir, "git", "config", "--local", "maintenance.auto", "false")
	if err := restoreAgentMaintenance(t.Context(), run, clone); err != nil {
		t.Fatal(err)
	}
	checkLocalMaintenance(t, dir, "gc.auto", "0\n")
	checkLocalMaintenance(t, dir, "maintenance.auto", "false\n")
}

// issueRig provisions an issue's workspace in the pod form, from a checkout of a local remote.
type issueRig struct {
	t       *testing.T
	run     *recordingRunner
	request Request
}

func newIssueRig(t *testing.T) *issueRig {
	t.Helper()
	return &issueRig{t: t, run: newLocalRunner(t), request: Request{
		StateDir: filepath.Join(t.TempDir(), "legion"),
		Repo:     ghrepo.MustParse("acme/widgets"), Issue: "WIDGETS-42", DefaultBranch: "main",
		CredentialHelper: GitHubCredentialHelper, Log: func(line string) { t.Logf("provisioning logged: %s", line) },
	}}
}

func (r *issueRig) checkoutSource() Source {
	return ForIssuePod(staticToken(testInstallationToken), r.t.TempDir(), "", "", newTestClock(), 0, nil, r.request.Log)
}

func TestIssueProvisionWithAnInterruptedCreationRecord(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	request := rig.request
	request.Source = rig.checkoutSource()
	working, err := Provision(t.Context(), rig.run, request)
	if err != nil {
		t.Fatal(err)
	}
	runSetup(t, working.Clone, "git", "config", "--local", "--unset", "legion.agentMaintenanceMigration")
	runSetup(t, working.Clone, "git", "config", "--local", "gc.auto", "0")
	runSetup(t, working.Clone, "git", "config", "--local", "maintenance.auto", "false")
	if err := os.WriteFile(filepath.Join(working.Dir, ".jj", createdFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Provision(t.Context(), rig.run, request); err != nil {
		t.Fatalf("provision after an interrupted creation record: %v", err)
	}
	checkLocalMaintenance(t, working.Clone, "gc.auto", "")
	checkLocalMaintenance(t, working.Clone, "maintenance.auto", "")
}

type stopBeforeIssueFetchRule struct {
	Runner
}

var errStopBeforeIssueFetchRule = errors.New("fixture interrupted before installing the issue fetch rule")

func (run stopBeforeIssueFetchRule) Run(ctx context.Context, command Command) (Result, error) {
	if len(command.Argv) == 6 && slices.Equal(command.Argv[2:5], []string{"config", "--add", "remote.origin.fetch"}) {
		return Result{}, errStopBeforeIssueFetchRule
	}
	return run.Runner.Run(ctx, command)
}

func TestIssueProvisionUsesRetainedCloneProvenanceForADefaultOnlyRefspec(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		host     bool
		pruned   bool
		wantGC   string
		wantAuto string
	}{
		{name: "old managed clone interrupted after default rule"},
		{name: "ordinary host with the same configuration", host: true, wantGC: "0\n", wantAuto: "false\n"},
		{name: "old managed clone without retained birth operation", pruned: true, wantGC: "0\n", wantAuto: "false\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueRig(t)
			request := rig.request
			request.Source = rig.checkoutSource()
			initial := request
			if tc.host {
				initial.Source = FromGitHub(staticToken(testInstallationToken), t.TempDir())
			}
			working, err := Provision(t.Context(), rig.run, initial)
			if err != nil {
				t.Fatal(err)
			}
			birth := func() string {
				log := runSetup(t, working.Dir, "jj", "op", "log", "--ignore-working-copy", "--no-graph", "-T",
					`id ++ "\t" ++ description ++ "\t" ++ attributes ++ "\n"`)
				for _, line := range strings.Split(log, "\n") {
					if strings.Contains(line, "\timport git refs\t") && strings.Contains(line, " git init --colocate ") {
						id, _, _ := strings.Cut(line, "\t")
						return id
					}
				}
				return ""
			}
			op := birth()
			if tc.host == (op != "") {
				t.Fatalf("unexpected retained issue-clone initialization operation %q for host=%v", op, tc.host)
			}
			if tc.pruned {
				runSetup(t, working.Dir, "jj", "op", "abandon", op, "--ignore-working-copy")
				if got := birth(); got != "" {
					t.Fatalf("fixture left the original issue-clone initialization operation %s", got)
				}
			}
			if _, ok, err := Created(working.Dir); err != nil || !ok {
				t.Fatalf("control: retained checkout creation record = %t, %v", ok, err)
			}
			if !tc.host {
				runSetup(t, working.Clone, "git", "config", "--local", "--unset", "legion.agentMaintenanceMigration")
			}
			runSetup(t, working.Clone, "jj", "config", "set", "--repo", "remotes.origin.fetch-tags", "~*")
			runSetup(t, working.Clone, "git", "config", "--local", "gc.auto", "0")
			runSetup(t, working.Clone, "git", "config", "--local", "maintenance.auto", "false")
			stop := stopBeforeIssueFetchRule{Runner: rig.run}
			err = configureIssueOrigin(t.Context(), stop, working.Clone, "https://github.com/acme/widgets", issuePodRefspecs("main", working.Bookmark))
			if !errors.Is(err, errStopBeforeIssueFetchRule) {
				t.Fatalf("restamp did not stop after writing the default refspec: %v", err)
			}
			if got := runSetup(t, working.Clone, "git", "config", "--local", "--get-all", "remote.origin.fetch"); got != "+refs/heads/main:refs/remotes/origin/main\n" {
				t.Fatalf("interrupted clone refspec = %q, want the default branch alone", got)
			}
			for range 2 {
				if _, err := Provision(t.Context(), rig.run, request); err != nil {
					t.Fatal(err)
				}
				checkLocalMaintenance(t, working.Clone, "gc.auto", tc.wantGC)
				checkLocalMaintenance(t, working.Clone, "maintenance.auto", tc.wantAuto)
			}
		})
	}
}

func TestIssueProvisionClassifiesAPartialLegacyRefspecByItsCheckout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		hasOwner   bool
		host       bool
		unreadable bool
		overridden bool
		wantGC     string
		wantAuto   string
	}{
		{name: "retained managed checkout", hasOwner: true},
		{name: "no creation evidence", wantGC: "0\n", wantAuto: "false\n"},
		{name: "host-style checkout", hasOwner: true, host: true, wantGC: "0\n", wantAuto: "false\n"},
		{name: "unreadable creation record", hasOwner: true, unreadable: true},
		{name: "unreadable record with local override", hasOwner: true, unreadable: true, overridden: true, wantGC: "19\n", wantAuto: "false\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueRig(t)
			request := rig.request
			request.Source = rig.checkoutSource()
			working, err := Provision(t.Context(), rig.run, request)
			if err != nil {
				t.Fatal(err)
			}
			runSetup(t, working.Clone, "git", "config", "--local", "--unset", "legion.agentMaintenanceMigration")
			runSetup(t, working.Clone, "git", "config", "--local", "gc.auto", "0")
			runSetup(t, working.Clone, "git", "config", "--local", "maintenance.auto", "false")
			if tc.overridden {
				runSetup(t, working.Clone, "git", "config", "--local", "gc.auto", "19")
			}
			runSetup(t, working.Clone, "git", "config", "--local", "--replace-all", "remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/main")
			runSetup(t, working.Clone, "git", "config", "--local", "--add", "remote.origin.fetch", "+refs/heads/legion/WIDGETS-42*:refs/remotes/origin/legion/WIDGETS-42*")
			if tc.host {
				runSetup(t, working.Clone, "jj", "config", "unset", "--repo", "remotes.origin.fetch-tags")
				global := filepath.Join(t.TempDir(), "global-jj.toml")
				if err := os.WriteFile(global, []byte("[remotes.origin]\nfetch-tags = \"~*\"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				rig.run.env = []string{"JJ_CONFIG=" + global}
				user := fixturegit.Runner{TB: t, Env: setupEnvironment()}.With(rig.run.env...)
				if got := user.Run(working.Clone, "jj", "config", "get", "remotes.origin.fetch-tags"); got != "~*" {
					t.Fatalf("control: inherited Jujutsu fetch-tags = %q, want ~*", got)
				}
			}
			if !tc.hasOwner {
				if err := os.Remove(filepath.Join(working.Dir, ".jj", createdFile)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.unreadable {
				allowRead := makeCreationRecordUnreadable(t, working.Dir)
				if tc.overridden {
					if err := migrateIssueAgentMaintenance(t.Context(), rig.run, working); err != nil {
						t.Errorf("migration with an unreadable record and a local override = %v, want preserved", err)
					}
					if got := runSetup(t, working.Clone, "git", "config", "--local", "--get", "legion.agentMaintenanceMigration"); got != "preserved\n" {
						t.Errorf("migration decision = %q, want preserved", got)
					}
				} else {
					_, err := Provision(t.Context(), rig.run, request)
					if !errors.Is(err, ErrAgentMaintenanceMigration) || !errors.Is(err, os.ErrPermission) {
						t.Errorf("provision with an unreadable creation record = %v, want volume-preserving refusal", err)
					}
				}
				allowRead()
			}
			for range 2 {
				if _, err := Provision(t.Context(), rig.run, request); err != nil {
					t.Fatal(err)
				}
				checkLocalMaintenance(t, working.Clone, "gc.auto", tc.wantGC)
				checkLocalMaintenance(t, working.Clone, "maintenance.auto", tc.wantAuto)
			}
		})
	}
}

func makeCreationRecordUnreadable(t *testing.T, workspaceDir string) func() {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the unreadable-creation-record case needs the worker's unprivileged user")
	}
	path := filepath.Join(workspaceDir, ".jj", createdFile)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Created(workspaceDir); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("creation record permission control: got %v, want permission denied", err)
	}
	return func() {
		t.Helper()
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatalf("the interrupted upgrade did not retain the creation record: %v", err)
		}
	}
}

func TestIssueProvisionDefersWithAnUnclassifiedSymlinkedGitConfig(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	request := rig.request
	request.Source = rig.checkoutSource()
	working, err := Provision(t.Context(), rig.run, request)
	if err != nil {
		t.Fatal(err)
	}
	runSetup(t, working.Clone, "git", "config", "--local", "--unset", "legion.agentMaintenanceMigration")
	config := filepath.Join(working.Clone, ".git", "config")
	target := filepath.Join(t.TempDir(), "config")
	before, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(config, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, config); err != nil {
		t.Fatal(err)
	}
	if _, err := Provision(t.Context(), rig.run, request); !errors.Is(err, ErrAgentMaintenanceMigration) {
		t.Errorf("provision with an undecided symlinked config: %v, want a volume-preserving migration error", err)
	}
	if after, err := os.ReadFile(target); err != nil || string(after) != string(before) {
		t.Errorf("provision edited the symlinked config: %v", err)
	}
}

var packWindows = [][2]string{
	{"core.packedGitWindowSize", "32m"},
	{"core.packedGitLimit", "256m"},
	{"pack.windowMemory", "64m"},
	{"core.deltaBaseCacheLimit", "64m"},
}

func TestTheSharedCloneMapsPacksInSmallWindows(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	request := provisionRequest(t)
	readsAll := func(t *testing.T, working Workspace) {
		t.Helper()
		for _, setting := range packWindows {
			if output, code := gitConfigRead(t, working.Dir, "config", "--show-scope", "--get", setting[0]); output != "local\t"+setting[1]+"\n" || code != 0 {
				t.Errorf("the issue's workspace %s reads %s as %q (exit %d), want %s from the clone's own configuration", working.Dir, setting[0], output, code, setting[1])
			}
		}
	}
	working, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	readsAll(t, working)
	runSetup(t, working.Clone, "git", "--git-dir="+filepath.Join(working.Clone, ".git"), "config", "core.packedGitLimit", "32g")
	again, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("provision again: %v", err)
	}
	readsAll(t, again)
}

func gitConfigRead(t *testing.T, dir string, args ...string) (string, int) {
	t.Helper()
	output, err := fixturegit.Runner{TB: t, Env: setupEnvironment()}.Try(dir, append([]string{"git"}, args...)...)
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return output, exit.ExitCode()
	case err != nil:
		t.Fatalf("git %s in %s: %v", strings.Join(args, " "), dir, err)
	}
	return output, 0
}

func TestProvisionMarksOriginAsGhsDefaultRepository(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	request := provisionRequest(t)
	working, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("first provision: %v", err)
	}
	runSetup(t, working.Clone, "git", "config", "--unset", "remote.origin.gh-resolved")
	runSetup(t, working.Clone, "git", "config", "remote.upstream.gh-resolved", "base")
	if _, err := Provision(context.Background(), run, request); err != nil {
		t.Fatalf("provision the existing workspace: %v", err)
	}
	const want = "remote.upstream.gh-resolved base\n"
	for _, place := range []struct{ name, dir string }{
		{"the shared clone", working.Clone},
		{"the issue's workspace", working.Dir},
	} {
		if output, code := gitConfigRead(t, place.dir, "config", "--get-regexp", `^remote\..*\.gh-resolved$`); output != want || code != 0 {
			t.Errorf("%s %s reads its gh-resolved lines as %q (exit %d), want %q", place.name, place.dir, output, code, want)
		}
	}
}
