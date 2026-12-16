package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// runGh decides each call it passes with no guard before any other (ghCallModeOf): the exact `gh
// api rate_limit` is the rate-limit call, and a guard's own visibility read is that read. Nor is
// the shared check's own visibility read, which runGh answers before it reads the command
// (sharedCheckVisibilityRead), nor its fork-parent lookup, which runGh answers before it reads the
// command too (sharedCheckParentLookup).
func TestGhCallModeDecidesTheUncheckedCallsFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		rateLimitRead, visibilityRead bool
		want                          ghCallMode
	}{
		{true, false, ghRateLimitCall},
		{false, true, ghVisibilityCall},
		{false, false, ghGuardedCall},
	} {
		if got := ghCallModeOf(tc.rateLimitRead, tc.visibilityRead); got != tc.want {
			t.Errorf("ghCallModeOf(rate limit %v, visibility read %v) = %d, want %d", tc.rateLimitRead, tc.visibilityRead, got, tc.want)
		}
	}
}

// ghFakeToken is a credential of the shape the shared check refuses in every call, a GitHub token
// (its LEAK_SECRET's `gh[pousr]_[A-Za-z0-9]{36,}`, which its own self-test fills with 36 drawn
// characters), built here at run time so that this file holds no string of that shape.
var ghFakeToken = "ghp_" + strings.Repeat("0aZ9", 9)

// ghCheckRefusesACredential is a stand-in shared check that refuses, as the installed check does
// (its gh_guard refuses a SECRET whatever the call), a gh call any argument of which carries a
// GitHub token, and clears every other call. It records each run and reads its standard input, as
// leakguardtest's stand-ins do, and prints the check's own refusal, which names no part of the
// token.
var ghCheckRefusesACredential = leakguardtest.Recording("cat >/dev/null 2>&1\n" +
	"if printf '%s\\n' \"$@\" | grep -Eq '(^|[^A-Za-z0-9_])gh[pousr]_[A-Za-z0-9]{36,}'; then\n" +
	"  echo 'LEAK CHECK: refusing this gh call: it carries a credential, which is refused whatever repository the call goes to'\n" +
	"  exit 3\n" +
	"fi\n" +
	"exit 0\n")

// ghGuardRecord is what one `legion gh` run of ghGuardRig left: its status and standard error,
// what the stand-in gh recorded (`gh <args>`, `env <its pager and browser variables>` and `stdin
// <text>` for the call), what the stand-in shared check recorded of each run, and the call log.
type ghGuardRecord struct {
	code                     int
	stderr, gh, checked, log string
}

// ghGuardRun is the line a recording stand-in check (leakguardtest.Recording) writes for the
// guard's run of the gh call args: the check's gh-guard mode, `--` and the call's words, the call
// form leak-check-v33 takes (leakguard's modeArgv).
func ghGuardRun(args []string) string {
	return "checked gh-guard -- " + strings.Join(args, " ") + "\n"
}

// ghRigEnv is what the stand-in gh records of the pager, browsers and editor the rig's caller
// names for a call: none of them, since gh is run from an allowlist of its caller's environment
// that holds no program (ghChildEnviron), and as its editor a program that fails (ghNoEditor), so
// no editor gh starts can post text the guard never read.
const ghRigEnv = "env GH_PAGER=unset GH_BROWSER=unset BROWSER=unset GH_EDITOR=" + ghNoEditor + " EDITOR=unset VISUAL=unset\n"

// ghGuardRig answers a run of `legion gh args…` with stdin against the shared check at the path
// check (ghCheckAt), a stand-in gh that answers every call with exit 7 after recording it, and a
// state directory of the run's own. The caller's environment names a pager, two browsers and three
// editors, and the deployment's manifest digest as the runtime tells a role it
// (leakguard.CheckerVar), which is the stand-in check's own (ghOwnManifest).
func ghGuardRig(t *testing.T) func(t *testing.T, check, stdin string, args ...string) ghGuardRecord {
	t.Helper()
	return ghGuardRigWith(t, ghOwnManifest)
}

// ghOwnManifest stands, as a rig's checker, for the manifest digest of the check each call names
// (ghManifestOf): a role of a deployment that runs that very check.
const ghOwnManifest = "the check's own manifest digest"

// ghManifestOf is the manifest digest (leakguard.Manifest) of the stand-in check at check.
func ghManifestOf(t *testing.T, check string) string {
	t.Helper()
	digest, err := leakguard.Manifest(func(name string) ([]byte, error) {
		return os.ReadFile(filepath.Join(filepath.Dir(check), name))
	})
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// ghGuardRigWith is ghGuardRig with checker as the deployment's manifest digest the caller's
// environment names (ghOwnManifest for each call's check's own), and none at all where checker is
// empty: a role of a deployment that names no check.
func ghGuardRigWith(t *testing.T, checker string) func(t *testing.T, check, stdin string, args ...string) ghGuardRecord {
	t.Helper()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	script := ghStandInPrefix(help) +
		"printf 'gh %s\\n' \"$*\" >>\"$GH_STANDIN_RECORD\"\n" +
		"printf 'env GH_PAGER=%s GH_BROWSER=%s BROWSER=%s GH_EDITOR=%s EDITOR=%s VISUAL=%s\\n' \"${GH_PAGER-unset}\" \"${GH_BROWSER-unset}\" \"${BROWSER-unset}\" \"${GH_EDITOR-unset}\" \"${EDITOR-unset}\" \"${VISUAL-unset}\" >>\"$GH_STANDIN_RECORD\"\n" +
		"printf 'stdin %s\\n' \"$(cat)\" >>\"$GH_STANDIN_RECORD\"\n" +
		"exit 7\n"
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return func(t *testing.T, check, stdin string, args ...string) ghGuardRecord {
		t.Helper()
		records := t.TempDir()
		ghRecord, checkRecord, state := filepath.Join(records, "gh"), filepath.Join(records, "check"), filepath.Join(records, "state")
		told := checker
		if told == ghOwnManifest {
			// A check that is not there has no manifest: its role is one of a deployment that
			// names some digest, which a stand-in stands for; the call is refused for the
			// missing check whatever the digest.
			told = strings.Repeat("5e", 32)
			if _, err := os.Stat(check); err == nil {
				told = ghManifestOf(t, check)
			}
		}
		env := map[string]string{
			"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
			"PUBLIC_LEAK_CHECK": check, leakguard.CheckerVar: told,
			"GH_STANDIN_RECORD": ghRecord, "LEAK_CHECK_RECORD": checkRecord, "XDG_STATE_HOME": state,
			"LEGION_ROLE": "merger", "LEGION_ISSUE": "issue-9", "LEAK_CHECK_STANDIN_TARGET": "acme/widgets",
			"GH_PAGER": "rig-pager", "GH_BROWSER": "rig-gh-browser", "BROWSER": "rig-browser",
			"GH_EDITOR": "rig-gh-editor", "EDITOR": "rig-editor", "VISUAL": "rig-visual",
		}
		if told == "" {
			delete(env, leakguard.CheckerVar)
		}
		code, _, stderr := legionGhIn(t, t.TempDir(), env, stdin, args...)
		return ghGuardRecord{
			code: code, stderr: stderr,
			gh: readRecord(t, ghRecord), checked: readRecord(t, checkRecord),
			log: readRecord(t, filepath.Join(state, "legion-gh", "calls.log")),
		}
	}
}

// ghCheckProgram is the public_leak_check.py of the stand-in checks these tests run.
const ghCheckProgram = "# stands for the shared check's program\n"

// ghCheckAt is the path of a stand-in shared check whose body is script, in a directory of the
// test's own, with ghCheckProgram beside it as its public_leak_check.py and the other files of its
// manifest.
func ghCheckAt(t *testing.T, script string) string {
	t.Helper()
	check := leakguardtest.Write(t, t.TempDir(), script)
	leakguardtest.Companions(t, filepath.Dir(check), ghCheckProgram)
	return check
}

// Every call `legion gh` guards, reads and writes alike, runs the shared check and nothing more:
// the stand-in check records its one run of the call and clears it, and gh runs the call (with
// `--interval 60` added where the call is `run watch`, ghRunWatchArgs), which gets the run's
// standard input whole and whose status comes back. gh runs it with none of the pager, the
// browsers and the editors the caller set (ghRigEnv). Its line in the call log names the
// repository the call resolved, and standard error holds nothing but run watch's notice of the
// interval it raised (ghRunWatchNotice), so a script that reads gh's output reads gh's alone.
// The calls are those of every leaf ghroute reads as a read
// (ghroutetest.ReadCalls), the calls of commands other than gh api, calls of listed leaves typed
// outside their grammar, and gh api calls with a guarded option or a guarded endpoint
// (ghroutetest.GuardedCalls, GuardedLeafSpellings and GuardedAPICalls).
func TestLegionGhRunsTheSharedCheckOverEveryCall(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t)
	const stdin = "a line on standard input\n"
	for _, args := range slices.Concat(ghroutetest.ReadCalls(), ghroutetest.GuardedCalls, ghroutetest.GuardedLeafSpellings, ghroutetest.GuardedAPICalls()) {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			got := run(t, ghCheckAt(t, ghCheckRefusesACredential), stdin, args...)
			wantCall, wantStderr := "gh "+strings.Join(args, " "), ""
			if slices.Equal(args, ghroutetest.ReadLeafCalls["run watch"]) {
				wantCall, wantStderr = wantCall+" --interval 60", ghRunWatchNotice+"\n"
			}
			if got.code != 7 || got.stderr != wantStderr {
				t.Errorf("legion gh %q = exit %d, stderr %q; want gh's own 7 and %q", args, got.code, got.stderr, wantStderr)
			}
			if want := ghGuardRun(args); got.checked != want {
				t.Errorf("the shared check recorded %q, want its one run of the call, %q", got.checked, want)
			}
			if want := wantCall + "\n" + ghRigEnv + "stdin " + strings.TrimSuffix(stdin, "\n") + "\n"; got.gh != want {
				t.Errorf("gh recorded %q, want %q", got.gh, want)
			}
			target, err := ghTargetOfKept(t, args, nil, savedGhHelp, noGitRepository, ghroutetest.OwnersOwnDirectories)
			if err != nil {
				t.Fatalf("ghroute.TargetOf(%q) = %v", args, err)
			}
			repository := ""
			if target.Repo != "" {
				repository = target.Owner + "/" + target.Repo
			}
			if wants := []string{"repository=" + ghCallLogValue(repository), "status=7"}; strings.Count(got.log, "\n") != 1 || slices.ContainsFunc(wants, func(want string) bool { return !strings.Contains(got.log, want) }) {
				t.Errorf("the call log reads %q, want one line naming %q", got.log, wants)
			}
		})
	}

	// The guard refuses what its check refuses, so gh never runs a call the check refused.
	args := []string{"pr", "comment", "1", "-R", "acme/widgets", "--body", "a comment"}
	got := run(t, ghCheckAt(t, ghCheckRefuses), "", args...)
	if got.code != 2 || !strings.Contains(got.stderr, "LEAK CHECK: refusing") || strings.Contains(got.gh, "gh ") {
		t.Errorf("legion gh %q under a check that refuses = exit %d, stderr %q, gh %q; want exit 2, the guard's refusal and no gh run", args, got.code, got.stderr, got.gh)
	}
}

// A read whose arguments carry a credential is refused by the shared check, exit 2 with the
// check's refusal, and never reaches gh.
func TestLegionGhRefusesAReadThatCarriesACredential(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t)
	for _, args := range [][]string{
		{"pr", "list", "-R", "acme/widgets", "--search", ghFakeToken},
		{"api", "repos/acme/widgets/issues?q=" + ghFakeToken},
		{"search", "code", ghFakeToken},
		{"api", "-H", "Authorization: token " + ghFakeToken, "repos/acme/widgets/pulls"},
	} {
		t.Run(strings.Join(args[:2], " "), func(t *testing.T) {
			got := run(t, ghCheckAt(t, ghCheckRefusesACredential), "", args...)
			if got.code != 2 || !strings.Contains(got.stderr, "LEAK CHECK: refusing") || !strings.Contains(got.stderr, "it carries a credential") {
				t.Errorf("legion gh %q = exit %d, stderr %q; want exit 2 and the check's refusal of a credential", args, got.code, got.stderr)
			}
			if want := ghGuardRun(args); got.checked != want {
				t.Errorf("the shared check recorded %q, want its run of the call", got.checked)
			}
			if got.gh != "" {
				t.Errorf("gh ran for a call the check refused: %q", got.gh)
			}
		})
	}
}

// A call whose shared check cannot run is refused, exit 2 with the guard's setup error, and never
// reaches gh: a check that is not there, and one that exits with its own setup error (exit 2),
// have cleared nothing.
func TestLegionGhRefusesACallWhoseGuardCannotRun(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t)
	for _, tc := range []struct {
		name  string
		check func(t *testing.T) string
	}{
		{"no shared check", func(t *testing.T) string { return filepath.Join(t.TempDir(), "gone", leakguardtest.CheckName) }},
		{"a shared check that cannot finish", func(t *testing.T) string { return ghCheckAt(t, leakguardtest.CannotFinish) }},
	} {
		for _, args := range [][]string{
			{"pr", "view", "1", "-R", "acme/widgets"},
			{"api", "repos/acme/widgets/pulls"},
		} {
			t.Run(tc.name+": "+strings.Join(args, " "), func(t *testing.T) {
				got := run(t, tc.check(t), "", args...)
				if got.code != 2 || !strings.Contains(got.stderr, "LEAK CHECK SETUP ERROR") {
					t.Errorf("legion gh %q = exit %d, stderr %q; want exit 2 and the guard's setup error", args, got.code, got.stderr)
				}
				if got.gh != "" {
					t.Errorf("gh ran for a call whose check could not run: %q", got.gh)
				}
			})
		}
	}
}

// A call whose shared check is stopped before it answers never reaches gh, and `legion gh` ends
// with the status of the signal that stopped it, 143 for a SIGTERM, as for any signal that comes
// before gh starts (runGh), rather than with the setup error the stopped check would otherwise be
// refused with. `legion gh` gives the check no bound of its own; what ends a check that hangs is
// this process's own end, a SIGTERM to its pid, which cancels the context the check runs under
// (main's signal.NotifyContext), and the guard kills the check's process group (procgroup).
func TestLegionGhRefusesACallWhoseGuardIsStopped(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	if err := execfile.Write(stub, []byte(ghStandInPrefix(help)+"printf 'gh %s\\n' \"$*\" >>\"$GH_STANDIN_RECORD\"\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	records := t.TempDir()
	ghRecord, checkRecord := filepath.Join(records, "gh"), filepath.Join(records, "check")
	// The check records its run and then waits in ticks for thirty seconds before it clears the
	// call, so a stop that never reaches it is a gh run this test reads, not a test that hangs.
	hangs := leakguardtest.Recording("cat >/dev/null 2>&1\nticks=0\nwhile [ \"$ticks\" -lt 600 ]; do sleep 0.05; ticks=$((ticks+1)); done\nexit 0\n")
	check := ghCheckAt(t, hangs)
	command := legionGhCommand(t, t.TempDir(), map[string]string{
		"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
		"PUBLIC_LEAK_CHECK": check, leakguard.CheckerVar: ghManifestOf(t, check),
		"GH_STANDIN_RECORD": ghRecord, "LEAK_CHECK_RECORD": checkRecord,
	}, "pr", "view", "1", "-R", "acme/widgets")
	printed, err := os.Create(filepath.Join(records, "printed"))
	if err != nil {
		t.Fatal(err)
	}
	defer printed.Close()
	command.Stdout, command.Stderr = printed, printed
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the shared check to be running", func() bool {
		_, err := os.Stat(checkRecord)
		return err == nil
	})
	// To this one pid, never to the group, which is this test binary's own.
	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waited := command.Wait()
	exit, ok := waited.(*exec.ExitError)
	if !ok || exit.ExitCode() != 128+int(syscall.SIGTERM) {
		t.Fatalf("legion gh under a stopped check = %v, want exit %d: %s", waited, 128+int(syscall.SIGTERM), readRecord(t, printed.Name()))
	}
	if out := readRecord(t, printed.Name()); out != "" {
		t.Errorf("legion gh printed %q, want nothing: a stopped check is no refusal", out)
	}
	if ran := readRecord(t, ghRecord); ran != "" {
		t.Errorf("gh ran for a call whose check was stopped: %q", ran)
	}
}

// The manifest digest a role is told (leakguard.CheckerVar) holds the check to the deployment's:
// a call is read by the stand-in check where the role is told that check's own manifest digest or
// none at all, as a pane of a tmux daemon that names no setting is. A role told another digest has
// a check that is not its deployment's, so the guard refuses the call before gh runs, naming the
// digest it was told and the check's own.
func TestGhCallsUnderTheDeploymentsChecker(t *testing.T) {
	t.Parallel()
	args := []string{"pr", "view", "1", "-R", "acme/widgets"}
	for _, tc := range []struct{ name, checker string }{
		{name: "the check's own manifest digest", checker: ghOwnManifest},
		{name: "no digest", checker: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ghGuardRigWith(t, tc.checker)(t, ghCheckAt(t, ghCheckPasses), "", args...)
			if got.code != 7 || got.checked != ghGuardRun(args) {
				t.Errorf("legion gh %q = exit %d, check %q; want gh's own 7 after the check's one run", args, got.code, got.checked)
			}
		})
	}
	t.Run("another digest", func(t *testing.T) {
		another := strings.Repeat("0", 64)
		check := ghCheckAt(t, ghCheckPasses)
		got := ghGuardRigWith(t, another)(t, check, "", args...)
		const refused = "LEAK CHECK SETUP ERROR: the gh call: the shared public leak check found is not the one the deployment names: LEGION_LEAK_CHECKER_MANIFEST_SHA256=" + "0000"
		if got.code != 2 || got.gh != "" || !strings.Contains(got.stderr, refused) || !strings.Contains(got.stderr, "has the manifest digest "+ghManifestOf(t, check)) {
			t.Errorf("legion gh %q = exit %d, gh %q, stderr %q; want exit 2, gh never run, and the setup error naming the digest told and the check's own", args, got.code, got.gh, got.stderr)
		}
	})
}
