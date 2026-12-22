package main

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
)

// loggingGhWrapper is a directory holding a pane's `gh` wrapper, for the head of a test's PATH:
// the script `legion gh` accepts as the wrapper (ghWrapperScript), whose `legion` is a script
// that writes one line to log for every start of `legion gh`, its arguments, and then runs this
// test binary as `legion` with them. It answers the directory and the log.
func loggingGhWrapper(t *testing.T) (dir, log string) {
	t.Helper()
	dir, shims := t.TempDir(), t.TempDir()
	log = filepath.Join(shims, "starts.log")
	legion := filepath.Join(shims, "legion")
	if err := execfile.Write(legion, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+shellWord(log)+"\nexec "+shellWord(legionCopy(t))+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(filepath.Join(dir, "gh"), []byte("#!/bin/sh\nexec "+shellWord(legion)+" gh \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir, log
}

// A guarded call, run as a pane runs it, through its `gh` wrapper, starts `legion gh` once: the
// call itself. The guard of that `legion gh` runs its own visibility read of the call's repository
// with the real gh itself, routed as `legion gh` routes the read (ghVisibilityReadChild), and not
// `gh` from PATH, the wrapper, since a second `legion gh` would cost a loaded pod about 0.6 s
// before its real gh started. For a private repository of an owner the bundle holds, with no kept
// answer, the stand-in real gh runs gh's help, the read and then the call. For a repository of an
// owner the bundle holds no directory for, a read that writes nothing and that `legion gh` runs
// with GH_CONFIG_DIR, the read is refused before any gh runs and the guard reads the visibility
// with git's ls-remote instead, once: the real gh runs gh's help and the call alone. The stand-in
// check is no copy of the one the read rule was proven against and the deployment names a rule
// file (the fixture's), so the guard runs whole and reads the visibility of both.
func TestAGuardedGhCallStartsOneLegionGhAndReadsItsVisibilityWithTheRealGh(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	for _, tc := range []struct {
		name, slug string
		// read is whether the real gh runs the guard's REST read of slug, lsRemotes how many times
		// git's ls-remote runs.
		read      bool
		lsRemotes int
	}{
		{name: "a private repository of an owner the bundle holds", slug: "acme/widgets", read: true},
		{name: "a repository of an owner the bundle holds no directory for", slug: "other-owner/invented-repo", lsRemotes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub, log := loggingGh(t)
			wrappers, starts := loggingGhWrapper(t)
			// The stand-in git answers ls-remote as git does for a public repository, and records
			// it; every other git, the one `legion gh` reads the working directory's configuration
			// and remotes with among them, is the real one.
			bin, lsRemote := t.TempDir(), filepath.Join(t.TempDir(), "ls-remote")
			git := "#!/bin/sh\nfor a; do if [ \"$a\" = ls-remote ]; then echo ls-remote >> " + shellWord(lsRemote) +
				"; printf '%s\\tHEAD\\n' " + strings.Repeat("1", 40) + "; exit 0; fi; done\nexec " + shellWord(fixturegit.CompiledGit(t)) + " \"$@\"\n"
			if err := execfile.Write(filepath.Join(bin, "git"), []byte(git), 0o700); err != nil {
				t.Fatal(err)
			}
			args := []string{"api", "repos/" + tc.slug, "--jq", ".full_name"}
			cmd := legionGhCommand(t, t.TempDir(), map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
				"PATH": wrappers + ":" + bin + ":" + os.Getenv("PATH"), "GH_STANDIN_VISIBILITY": "private",
				"XDG_STATE_HOME": t.TempDir(), "XDG_DATA_HOME": t.TempDir(), "HOME": t.TempDir(), testRoleStateEnv: t.TempDir(),
				"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), ghCheckPasses), leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
			}, args...)
			// The call starts at the pane's wrapper, as a role's `gh` does, so that its own start
			// is the first line of the log.
			wrapper := filepath.Join(wrappers, "gh")
			cmd.Path, cmd.Args = wrapper, append([]string{wrapper}, args...)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil || stdout.String() != "gh ran\n" {
				t.Fatalf("gh %q through the wrapper = %v, stdout %q, stderr %q; want exit 0 and gh's answer", args, err, stdout.String(), stderr.String())
			}
			if got, want := processes(t, starts), []string{"gh " + strings.Join(args, " ")}; !slices.Equal(got, want) {
				t.Errorf("the call started `legion gh` %d times:\n%q\nwant once, the call itself:\n%q", len(got), got, want)
			}
			want := []string{"--help", "api --help", strings.Join(args, " ")}
			if tc.read {
				want = slices.Insert(want, 2, strings.Join(leakguard.VisibilityReadWithHeadersArgs(tc.slug), " "))
			}
			if got := processes(t, log); !slices.Equal(got, want) {
				t.Errorf("the real gh ran as\n%q\nwant\n%q", got, want)
			}
			if got := strings.Count(readRecord(t, lsRemote), "\n"); got != tc.lsRemotes {
				t.Errorf("git's ls-remote ran %d times, want %d", got, tc.lsRemotes)
			}
		})
	}
}

// CI skips this regression because no job supplies LEGION_TEST_SHARED_GH_CHECK.
// The off-box proof runs it with the installed checker.
func TestNumberedPullRequestsWithTheInstalledLeakChecker(t *testing.T) {
	check := os.Getenv("LEGION_TEST_SHARED_GH_CHECK")
	if check == "" {
		t.Skip("set LEGION_TEST_SHARED_GH_CHECK to an absolute path to the installed shared checker")
	}
	t.Parallel()
	check, err := filepath.Abs(check)
	if err != nil {
		t.Fatal(err)
	}
	root, defaultDir := gitCredentialBundle(t)
	home := t.TempDir()
	fixture := fixturegit.Isolated(t, home)
	checkout := t.TempDir()
	fixture.Run(checkout, fixturegit.InitWorkTree("", "")...)
	fixture.Run(checkout, "git", "remote", "add", "origin", "https://github.com/acme/widgets.git")
	noRemote := t.TempDir()
	fixture.Run(noRemote, fixturegit.InitWorkTree("", "")...)

	// A failed API read makes the installed checker run without its protected-name list.
	stub := filepath.Join(t.TempDir(), "gh")
	script := "#!/bin/sh\n" +
		"for last; do :; done\n" +
		"if [ \"$last\" = --help ]; then exec " + shellWord(ghHelpStandIn(t)) + " \"$@\"; fi\n" +
		"if [ \"$1\" = api ]; then exit 1; fi\n" +
		"printf '%s\\000' \"$@\" >>\"$GH_STANDIN_RECORD\"\n"
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	const comment = "Closed unmerged. Evidence: https://example.invalid/check/17"
	for _, tc := range []struct {
		name    string
		args    []string
		refusal string
		dir     string
	}{
		{name: "close", args: []string{"close", "17", "--delete-branch", "--comment", comment}},
		{name: "explicit close", args: []string{"close", "17", "--repo", "acme/widgets", "--delete-branch", "--comment", comment}, dir: noRemote},
		{name: "view", args: []string{"view", "17"}},
		{name: "comment", args: []string{"comment", "17", "--body", comment}},
		{name: "merge", args: []string{"merge", "17", "--squash", "--body", comment}},
		{name: "unserved owner", args: []string{"close", "17", "--repo", "unserved-owner/widgets"}, refusal: `not installed on "unserved-owner"`},
		{name: "unknown destination", args: []string{"close", "17"}, refusal: "the destination is not known", dir: noRemote},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := filepath.Join(t.TempDir(), "gh-ran")
			args := append([]string{"pr"}, tc.args...)
			dir := tc.dir
			if dir == "" {
				dir = checkout
			}
			code, stdout, stderr := legionGhIn(t, dir, map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
				"HOME": home, "XDG_CACHE_HOME": t.TempDir(), "XDG_STATE_HOME": t.TempDir(),
				"PATH":              ghWrapperDir(t) + ":" + filepath.Dir(fixturegit.CompiledGit(t)) + ":/usr/bin:/bin",
				"PUBLIC_LEAK_CHECK": check, "GH_STANDIN_RECORD": record,
			}, "", args...)
			if tc.refusal != "" {
				if code != 2 || stdout != "" || !strings.Contains(stderr, tc.refusal) || readRecord(t, record) != "" {
					t.Fatalf("gh %q = %d, stdout %q, stderr %q; want %q before real gh runs", args, code, stdout, stderr, tc.refusal)
				}
				return
			}
			want := strings.Join(args, "\x00") + "\x00"
			if got := readRecord(t, record); code != 0 || got != want {
				t.Fatalf("gh %q = %d, stdout %q, stderr %q; recorded arguments %q, want %q", args, code, stdout, stderr, got, want)
			}
		})
	}
}

// The shared check's own visibility read, which the check makes through `gh` on PATH, the pane's
// wrapper, starts `legion gh` once: the read itself, which `legion gh` answers by the guard's rule
// (answerVisibilityRead). The guard of that answer runs its REST read with the real gh itself, as
// the guard of a guarded call does (ghGuardRead), and not `gh` from PATH, the wrapper, since a
// second `legion gh` would cost a loaded pod about 0.6 s before its real gh started. The stand-in
// real gh runs that REST read and nothing else, and `legion gh` prints the visibility it answered.
func TestTheSharedChecksOwnVisibilityReadStartsOneLegionGh(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	stub, log := loggingGh(t)
	wrappers, starts := loggingGhWrapper(t)
	const slug = "acme/widgets"
	args := leakguard.VisibilityReadArgs(slug)
	cmd := legionGhCommand(t, t.TempDir(), map[string]string{
		"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
		"PATH": wrappers + ":" + os.Getenv("PATH"), "GH_STANDIN_VISIBILITY": "private", leakguard.VisibilityReadVar: slug,
		"XDG_STATE_HOME": t.TempDir(), "XDG_DATA_HOME": t.TempDir(), "HOME": t.TempDir(), testRoleStateEnv: t.TempDir(),
	}, args...)
	// The read starts at the pane's wrapper, as the check's `gh` does, so that its own start is the
	// first line of the log.
	wrapper := filepath.Join(wrappers, "gh")
	cmd.Path, cmd.Args = wrapper, append([]string{wrapper}, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil || stdout.String() != "private\n" {
		t.Fatalf("gh %q through the wrapper = %v, stdout %q, stderr %q; want exit 0 and the visibility", args, err, stdout.String(), stderr.String())
	}
	if got, want := processes(t, starts), []string{"gh " + strings.Join(args, " ")}; !slices.Equal(got, want) {
		t.Errorf("the read started `legion gh` %d times:\n%q\nwant once, the read itself:\n%q", len(got), got, want)
	}
	if got, want := processes(t, log), []string{strings.Join(leakguard.VisibilityReadWithHeadersArgs(slug), " ")}; !slices.Equal(got, want) {
		t.Errorf("the real gh ran as\n%q\nwant the guard's REST read alone:\n%q", got, want)
	}
}

// The real gh that runs a visibility read of the guard's is handed one environment, whichever of
// the three callers of ghVisibilityReadChild makes the read: the guard over a guarded call and the
// guard that answers the shared check's own visibility read (answerVisibilityRead), which both run
// it through ghGuardRead, and runGh's ghVisibilityCall mode, which runs the read a guard that runs
// `gh` from PATH, such as one a `legion` of another build runs, sends to `legion gh`. The stand-in
// real gh writes its whole environment for the guard's REST read of the repository, and three
// runs of `legion gh` make that read, under one environment of theirs and in one working
// directory: a guarded call on that repository; the shared check's own visibility read of it,
// whose call names PUBLIC_LEAK_CHECK_VISIBILITY_READ; and the guard's REST read itself
// (leakguard.VisibilityReadWithHeadersArgs), with the names a guard puts on top of its own
// environment for that read, as it starts `gh` from PATH (leakguard's Guard.env and ghReadEnv:
// GIT_TERMINAL_PROMPT=0, GIT_ASKPASS, SSH_ASKPASS and SSH_ASKPASS_REQUIRE=force, an empty
// LEGION_GH_RUN_BY_REAL_GH, PUBLIC_LEAK_CHECK_VISIBILITY_READ, GH_HOST=github.com, NO_COLOR=1 and
// CLICOLOR_FORCE=0). The last two hand the real gh what the first does. Read off the code, that
// is the gh directory the repository routes to (ghroute.DirFor), the `to` owner's for a
// repository a configured rename moved and the owner's own for its sibling; the wrapper as
// GH_PATH; the real gh as LEGION_GH_RUN_BY_REAL_GH; cat as GH_PAGER; the names the guard gives
// each read of its own that gh's allowlist keeps (leakguard's ghReadEnv and promptsNothing):
// NO_COLOR=1, CLICOLOR_FORCE=0 and GIT_TERMINAL_PROMPT=0; and no PUBLIC_LEAK_CHECK_VISIBILITY_READ.
func TestAGuardedCallTheSharedChecksReadAndTheGuardsReadThroughLegionGhHandTheRealGhOneEnvironment(t *testing.T) {
	t.Parallel()
	root := pairRoutedBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	wrappers := ghWrapperDir(t)
	for _, tc := range []struct{ slug, owner string }{
		{"sjawhar/legion", "cybermonklabs"},
		{"sjawhar/legion-smoke", "sjawhar"},
	} {
		t.Run(tc.slug, func(t *testing.T) {
			read := strings.Join(leakguard.VisibilityReadWithHeadersArgs(tc.slug), " ")
			environ := filepath.Join(t.TempDir(), "environ")
			stub := filepath.Join(t.TempDir(), "real-gh")
			script := ghStandInHelp(help) +
				"if [ \"$*\" = " + shellWord(read) + " ]; then\n  env | LC_ALL=C sort > " + shellWord(environ) + "\n  echo private\n  exit 0\nfi\n" +
				"echo 'gh ran'\n"
			if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			env := map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": ghconfig.Dir(root, "cybermonklabs"), "LEGION_GH_OWNERS_DIR": root,
				"PATH": wrappers + ":" + os.Getenv("PATH"), "XDG_STATE_HOME": t.TempDir(), testRoleStateEnv: t.TempDir(),
				"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), ghCheckPasses), leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
			}
			// readBy is the environment the real gh wrote for one call of args under env, which
			// prints want.
			readBy := func(env map[string]string, want string, args ...string) []string {
				t.Helper()
				if err := os.Remove(environ); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				code, stdout, stderr := legionGhIn(t, dir, env, "", args...)
				if code != 0 || stdout != want {
					t.Fatalf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 0 and %q", args, code, stdout, stderr, want)
				}
				written := readRecord(t, environ)
				if written == "" {
					t.Fatalf("legion gh %q ran no visibility read of %s with the real gh", args, tc.slug)
				}
				// Relay directories are private to each call; the routed environment is the
				// shared contract, not those unique socket paths.
				entries := strings.Split(strings.TrimSuffix(written, "\n"), "\n")
				return slices.DeleteFunc(entries, func(entry string) bool { return strings.HasPrefix(entry, "GH_CONFIG_DIR=") })
			}
			guardedCall := readBy(env, "gh ran\n", "api", "repos/"+tc.slug, "--jq", ".full_name")
			shared := map[string]string{leakguard.VisibilityReadVar: tc.slug}
			maps.Copy(shared, env)
			sharedCheckRead := readBy(shared, "private\n", leakguard.VisibilityReadArgs(tc.slug)...)
			// The askpass program a guard names is `false` on its PATH, else /bin/false
			// (leakguard's noAnswer).
			noAnswer, ok := lookpath.On(env["PATH"], "false")
			if !ok {
				noAnswer = "/bin/false"
			}
			fromPath := map[string]string{
				"GIT_TERMINAL_PROMPT": "0", "GIT_ASKPASS": noAnswer, "SSH_ASKPASS": noAnswer, "SSH_ASKPASS_REQUIRE": "force",
				leakguard.RunByRealGhVar: "", leakguard.VisibilityReadVar: tc.slug, "GH_HOST": "github.com", "NO_COLOR": "1", "CLICOLOR_FORCE": "0",
			}
			maps.Copy(fromPath, env)
			readThroughLegionGh := readBy(fromPath, "private\n", leakguard.VisibilityReadWithHeadersArgs(tc.slug)...)
			for _, arm := range []struct {
				name   string
				handed []string
			}{
				{"the shared check's read", sharedCheckRead},
				{"the guard's read through `legion gh`", readThroughLegionGh},
			} {
				if !slices.Equal(guardedCall, arm.handed) {
					t.Errorf("the guarded call's guard handed the real gh\n%s\n%s handed it\n%s", strings.Join(guardedCall, "\n"), arm.name, strings.Join(arm.handed, "\n"))
				}
			}
			for _, want := range []string{
				"LEGION_GH_ROUTED_DIR=" + ghconfig.Dir(root, tc.owner), "GH_PATH=" + filepath.Join(wrappers, "gh"),
				leakguard.RunByRealGhVar + "=" + stub, "GH_PAGER=cat",
				"NO_COLOR=1", "CLICOLOR_FORCE=0", "GIT_TERMINAL_PROMPT=0",
			} {
				if !slices.Contains(guardedCall, want) {
					t.Errorf("the guarded call's guard handed the real gh no %s:\n%s", want, strings.Join(guardedCall, "\n"))
				}
			}
			for _, entry := range guardedCall {
				if strings.HasPrefix(entry, leakguard.VisibilityReadVar+"=") {
					t.Errorf("the guarded call's guard handed the real gh %s, which no read hands it", entry)
				}
			}
		})
	}
}
