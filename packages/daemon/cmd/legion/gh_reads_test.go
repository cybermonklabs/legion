package main

import (
	"crypto/sha256"
	"encoding/hex"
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

// runGh decides each call it passes with no guard before a call that writes nothing, so none of
// them is ever taken for one (ghCallModeOf): the exact `gh api rate_limit`, which the gh api read
// grammar would admit, is the rate-limit call, and a guard's own visibility read is that read,
// whatever ghroute.Target.WritesNothing says of either. Nor is the shared check's own visibility
// read, which runGh answers before it reads the command (sharedCheckVisibilityRead), nor its
// fork-parent lookup, which runGh answers before it reads the command too
// (sharedCheckParentLookup), or either of the guard's own reads in a read grammar: each gives
// --hostname, and the GraphQL read is a POST to `graphql` with fields, so none would be taken for
// a read if the order changed.
func TestGhCallModeDecidesTheUncheckedCallsBeforeTheReadGrammar(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		rateLimitRead, visibilityRead, writesNothing bool
		want                                         ghCallMode
	}{
		{true, false, true, ghRateLimitCall},
		{true, false, false, ghRateLimitCall},
		{false, true, true, ghVisibilityCall},
		{false, true, false, ghVisibilityCall},
		{false, false, true, ghReadCall},
		{false, false, false, ghGuardedCall},
	} {
		if got := ghCallModeOf(tc.rateLimitRead, tc.visibilityRead, tc.writesNothing); got != tc.want {
			t.Errorf("ghCallModeOf(rate limit %v, visibility read %v, writes nothing %v) = %d, want %d", tc.rateLimitRead, tc.visibilityRead, tc.writesNothing, got, tc.want)
		}
	}
	for _, argv := range [][]string{
		leakguard.VisibilityReadArgs("acme/widgets"),
		leakguard.VisibilityReadWithHeadersArgs("acme/widgets"),
		leakguard.VisibilityGraphQLArgs("acme/widgets"),
		leakguard.ParentLookupArgs("acme/widgets"),
	} {
		if target, err := ghTargetOfKept(t, argv, nil, savedGhHelp, noGitRepository, ghroutetest.OwnersOwnDirectories); err != nil || target.WritesNothing {
			t.Errorf("ghroute.TargetOf(%q) = %+v, %v; want an unchecked call outside every read grammar", argv, target, err)
		}
	}
}

var ghFakeToken = "ghp_" + strings.Repeat("0aZ9", 9)

var ghCheckRefusesACredential = leakguardtest.Recording("cat >/dev/null 2>&1\n" +
	"if printf '%s\\n' \"$@\" | grep -Eq '(^|[^A-Za-z0-9_])gh[pousr]_[A-Za-z0-9]{36,}'; then\n" +
	"  echo 'LEAK CHECK: refusing this gh call: it carries a credential, which is refused whatever repository the call goes to'\n" +
	"  exit 3\n" +
	"fi\n" +
	"exit 0\n")

type ghGuardRecord struct {
	code                     int
	stderr, gh, checked, log string
}

func ghGuardRun(args []string) string {
	return "checked gh-guard -- " + strings.Join(args, " ") + "\n"
}

const (
	ghRigEnv     = "env GH_PAGER=unset GH_BROWSER=unset BROWSER=unset GH_EDITOR=" + ghNoEditor + " EDITOR=unset VISUAL=unset\n"
	ghRigReadEnv = "env GH_PAGER=cat GH_BROWSER=unset BROWSER=unset GH_EDITOR=" + ghNoEditor + " EDITOR=unset VISUAL=unset\n"
)

func ghGuardRig(t *testing.T, rules string) func(t *testing.T, check, stdin string, args ...string) ghGuardRecord {
	t.Helper()
	return ghGuardRigWith(t, ghOwnManifest, rules)
}

const ghOwnManifest = "the check's own manifest digest"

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

func ghGuardRigWith(t *testing.T, checker, rules string) func(t *testing.T, check, stdin string, args ...string) ghGuardRecord {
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
			told = strings.Repeat("5e", 32)
			if _, err := os.Stat(check); err == nil {
				told = ghManifestOf(t, check)
			}
		}
		env := map[string]string{
			"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
			"PUBLIC_LEAK_CHECK": check, leakguard.CheckerVar: told, testProvenCheckEnv: ghProvenProgramSHA256,
			"GH_STANDIN_RECORD": ghRecord, "LEAK_CHECK_RECORD": checkRecord, "XDG_STATE_HOME": state,
			"LEGION_ROLE": "merger", "LEGION_ISSUE": "issue-9", "LEAK_CHECK_STANDIN_TARGET": "acme/widgets",
			"GH_PAGER": "rig-pager", "GH_BROWSER": "rig-gh-browser", "BROWSER": "rig-browser",
			"GH_EDITOR": "rig-gh-editor", "EDITOR": "rig-editor", "VISUAL": "rig-visual",
		}
		if told == "" {
			delete(env, leakguard.CheckerVar)
		}
		if rules != "" {
			env[leakguard.RulesFileVar] = rules
		}
		code, _, stderr := legionGhIn(t, t.TempDir(), env, stdin, args...)
		return ghGuardRecord{
			code: code, stderr: stderr,
			gh: readRecord(t, ghRecord), checked: readRecord(t, checkRecord),
			log: readRecord(t, filepath.Join(state, "legion-gh", "calls.log")),
		}
	}
}

const testProvenCheckEnv = "LEGION_TEST_PROVEN_CHECK_SHA256"

const ghProvenProgram = "# stands for the shared check the read rule was proven against\n"

var ghProvenProgramSHA256 = func() string {
	sum := sha256.Sum256([]byte(ghProvenProgram))
	return hex.EncodeToString(sum[:])
}()

func ghCheckAt(t *testing.T, script string) string {
	t.Helper()
	return ghCheckWithProgram(t, script, ghProvenProgram)
}

func ghCheckWithProgram(t *testing.T, script, program string) string {
	t.Helper()
	check := leakguardtest.Write(t, t.TempDir(), script)
	leakguardtest.Companions(t, filepath.Dir(check), program)
	return check
}

// A call that writes nothing, a call of every leaf ghroute reads as a read among them
// (ghroutetest.ReadCalls), runs the shared check and no visibility read: the stand-in check
// records its run of the call and clears it, the stand-in gh records no visibility read, only the
// call (with `--interval 60` added where the call is `run watch`, ghRunWatchArgs), which gets the
// run's standard input whole and whose status comes back. gh runs it with GH_PAGER=cat and with
// neither GH_BROWSER nor BROWSER, though the caller set all three. Its line in the call log says
// `visibility="checked-only"` and names the repository the call resolved.
func TestLegionGhChecksAReadAndReadsNoVisibility(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, "")
	const stdin = "a line on standard input\n"
	for _, args := range ghroutetest.ReadCalls() {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			got := run(t, ghCheckAt(t, ghCheckRefusesACredential), stdin, args...)
			if got.code != 7 {
				t.Errorf("legion gh %q = exit %d, stderr %q; want gh's own 7", args, got.code, got.stderr)
			}
			if want := ghGuardRun(args); got.checked != want {
				t.Errorf("the shared check recorded %q, want its one run of the call, %q", got.checked, want)
			}
			if strings.Contains(got.gh, "visibility ") {
				t.Errorf("gh was asked the repository's visibility for a call that writes nothing: %q", got.gh)
			}
			wantCall := "gh " + strings.Join(args, " ")
			if slices.Equal(args, ghroutetest.ReadLeafCalls["run watch"]) {
				wantCall += " --interval 60"
			}
			if want := wantCall + "\n" + ghRigReadEnv + "stdin " + strings.TrimSuffix(stdin, "\n") + "\n"; got.gh != want {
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
			if wants := []string{`visibility="checked-only"`, "repository=" + ghCallLogValue(repository), "status=7"}; strings.Count(got.log, "\n") != 1 || slices.ContainsFunc(wants, func(want string) bool { return !strings.Contains(got.log, want) }) {
				t.Errorf("the call log reads %q, want one line naming %q", got.log, wants)
			}
		})
	}
}

// A read whose arguments carry a credential is refused by the shared check, exit 2 with the
// check's refusal, and never reaches gh: the check runs for a call that writes nothing, and it
// refuses a credential in every call the wrapper counts as a read (ghroute.Target.WritesNothing).
// Each of these is in a read grammar as typed, and the refusal comes before any visibility read.
func TestLegionGhRefusesAReadThatCarriesACredential(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, "")
	for _, args := range [][]string{
		{"pr", "list", "-R", "acme/widgets", "--search", ghFakeToken},
		{"api", "repos/acme/widgets/issues?q=" + ghFakeToken},
		{"search", "code", ghFakeToken},
		{"api", "-H", "Authorization: token " + ghFakeToken, "repos/acme/widgets/pulls"},
	} {
		t.Run(strings.Join(args[:2], " "), func(t *testing.T) {
			if target, err := ghTargetOfKept(t, args, nil, savedGhHelp, noGitRepository, ghroutetest.OwnersOwnDirectories); err != nil || !target.WritesNothing {
				t.Fatalf("ghroute.TargetOf(%q) = %+v, %v; want a call that writes nothing", args, target, err)
			}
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

// A read whose shared check cannot run is refused as every guarded call is, exit 2 with the
// guard's setup error, and never reaches gh: a check that is not there, and one that exits with
// its own setup error (exit 2), have cleared nothing.
func TestLegionGhRefusesAReadWhoseGuardCannotRun(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, "")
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

// A read whose shared check is stopped before it answers never reaches gh, and `legion gh` ends
// with the status of the signal that stopped it, 143 for a SIGTERM, as for any signal that comes
// before gh starts (runGh), rather than with the setup error the stopped check would otherwise be
// refused with. `legion gh` gives the check no bound of its own, as it gives a write's none; what
// ends a check that hangs is this process's own end, a SIGTERM to its pid, which cancels the
// context the check runs under (main's signal.NotifyContext), and the guard kills the check's
// process group (procgroup). The bound the guard reads a check's stop against is leakguard's own
// test of a read past its bound (TestAGhCallThatWritesNothingRunsTheSharedCheckAlone).
func TestLegionGhRefusesAReadWhoseGuardIsStopped(t *testing.T) {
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
	hangs := leakguardtest.Recording("cat >/dev/null 2>&1\nticks=0\nwhile [ \"$ticks\" -lt 600 ]; do sleep 0.05; ticks=$((ticks+1)); done\nexit 0\n")
	check := ghCheckAt(t, hangs)
	command := legionGhCommand(t, t.TempDir(), map[string]string{
		"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
		"PUBLIC_LEAK_CHECK": check, leakguard.CheckerVar: ghManifestOf(t, check), testProvenCheckEnv: ghProvenProgramSHA256,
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

// A listed read under a shared check that is not the one the read rule was proven against — its
// public_leak_check.py another file, or no such file, as a tmux pane's check of another version
// may be — gets the whole guard, the visibility read included where the deployment names its
// rule file, and its log line is no checked-only one. The role is told no checker, as a pane of a
// daemon with no leak check setting is: told one, a check whose program is not that checker is
// refused before the read (TestGhReadsUnderTheDeploymentsChecker).
func TestLegionGhGuardsAReadWholeUnderAnUnprovenCheck(t *testing.T) {
	t.Parallel()
	run := ghGuardRigWith(t, "", leakguardtest.WriteRules(t, t.TempDir()))
	for _, program := range []struct{ name, text string }{
		{"another program", ghProvenProgram + "# an edit under the same tag\n"},
		{"no program", ""},
	} {
		for _, args := range [][]string{
			{"pr", "view", "1", "-R", "acme/widgets"},
			{"api", "repos/acme/widgets/pulls"},
		} {
			t.Run(program.name+": "+strings.Join(args, " "), func(t *testing.T) {
				guardedWhole(t, run(t, ghCheckWithProgram(t, ghCheckPasses, program.text), "", args...), args)
			})
		}
	}
}

// The manifest digest a role is told (leakguard.CheckerVar) widens no read: whether `legion gh`
// reads a call by the check alone is the check's program's, compared with the digest `legion gh`
// holds for every call, as main does. Under the proven stand-in check, a read is read by the check
// alone where the role is told that check's own manifest digest or none at all, as a pane of a
// tmux daemon that names no setting is. A role told another digest has a check that is not its
// deployment's, so the guard refuses the call before gh runs, naming the digest it was told and
// the check's own.
func TestGhReadsUnderTheDeploymentsChecker(t *testing.T) {
	t.Parallel()
	args := []string{"pr", "view", "1", "-R", "acme/widgets"}
	for _, tc := range []struct{ name, checker string }{
		{name: "the check's own manifest digest", checker: ghOwnManifest},
		{name: "no digest", checker: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ghGuardRigWith(t, tc.checker, "")(t, ghCheckAt(t, ghCheckPasses), "", args...)
			if got.code != 7 || strings.Contains(got.gh, "visibility ") || !strings.Contains(got.log, `visibility="checked-only"`) {
				t.Errorf("legion gh %q = exit %d, gh %q, log %q; want gh's own 7, no visibility read and a checked-only line", args, got.code, got.gh, got.log)
			}
		})
	}
	t.Run("another digest", func(t *testing.T) {
		another := strings.Repeat("0", 64)
		check := ghCheckAt(t, ghCheckPasses)
		got := ghGuardRigWith(t, another, "")(t, check, "", args...)
		const refused = "LEAK CHECK SETUP ERROR: the gh call: the shared public leak check found is not the one the deployment names: LEGION_LEAK_CHECKER_MANIFEST_SHA256=" + "0000"
		if got.code != 2 || got.gh != "" || !strings.Contains(got.stderr, refused) || !strings.Contains(got.stderr, "has the manifest digest "+ghManifestOf(t, check)) {
			t.Errorf("legion gh %q = exit %d, gh %q, stderr %q; want exit 2, gh never run, and the setup error naming the digest told and the check's own", args, got.code, got.gh, got.stderr)
		}
	})
}

// A deployment whose own check's program is not the one the read rule was proven against gets the
// whole guard for a read, though that check is its deployment's (the role is told its own manifest
// digest): the read rule was never compared with that check, whose program is not the one the
// digest `legion gh` holds names, so the guard reads the call's visibility and runs the
// private-name pass as for a write, under the rule file the deployment names (the fixture's).
func TestARoleCheckerNamingAnotherDigestGetsTheWholeGuard(t *testing.T) {
	t.Parallel()
	const another = "# another shared check, which the read rule was never compared with\n"
	sum := sha256.Sum256([]byte(another))
	if hex.EncodeToString(sum[:]) == ghProvenProgramSHA256 {
		t.Fatal("the other check's program hashes to the proven one's")
	}
	for _, args := range [][]string{
		{"pr", "view", "1", "-R", "acme/widgets"},
		{"api", "repos/acme/widgets/pulls"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			guardedWhole(t, ghGuardRigWith(t, ghOwnManifest, leakguardtest.WriteRules(t, t.TempDir()))(t, ghCheckWithProgram(t, ghCheckPasses, another), "", args...), args)
		})
	}
}

func guardedWhole(t *testing.T, got ghGuardRecord, args []string) {
	t.Helper()
	if got.code != 7 {
		t.Errorf("legion gh %q = exit %d, stderr %q; want the guard to clear it and gh's own 7", args, got.code, got.stderr)
	}
	if want := ghGuardRun(args); !strings.Contains(got.checked, want) {
		t.Errorf("the shared check recorded %q, want its run of the call, %q", got.checked, want)
	}
	wantReads := 0
	if strings.Contains(strings.Join(args, " "), "acme/widgets") {
		wantReads = 1
	}
	if reads := strings.Count(got.gh, "visibility "); reads != wantReads {
		t.Errorf("the guard read the visibility %d times, want %d: %q", reads, wantReads, got.gh)
	}
	if want := "gh " + strings.Join(args, " ") + "\n" + ghRigEnv; !strings.Contains(got.gh, want) {
		t.Errorf("gh recorded %q, want the call %q after the guard, with none of the caller's pager and browsers", got.gh, want)
	}
	for _, partial := range []string{ghCheckedOnlyVisibility, ghNoRulesVisibility} {
		if strings.Contains(got.log, "visibility="+ghCallLogValue(partial)) {
			t.Errorf("the call log reads a call the guard read whole as %s: %q", partial, got.log)
		}
	}
}

// Every other call runs the whole guard as before, one visibility read included, where the
// deployment names its rule file: the calls of commands other than gh api, calls of listed leaves
// typed outside their grammar, and gh api calls with a guarded option, the spellings review
// 5911414081 named among them, or a guarded endpoint (ghroutetest.GuardedCalls,
// GuardedLeafSpellings and GuardedAPICalls).
func TestLegionGhGuardsEveryWrite(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, leakguardtest.WriteRules(t, t.TempDir()))
	for _, args := range slices.Concat(ghroutetest.GuardedCalls, ghroutetest.GuardedLeafSpellings, ghroutetest.GuardedAPICalls()) {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			guardedWhole(t, run(t, ghCheckAt(t, ghCheckPasses), "", args...), args)
		})
	}

	args := []string{"pr", "comment", "1", "-R", "acme/widgets", "--body", "a comment"}
	got := run(t, ghCheckAt(t, ghCheckRefuses), "", args...)
	if got.code != 2 || !strings.Contains(got.stderr, "LEAK CHECK: refusing") || strings.Contains(got.gh, "gh ") {
		t.Errorf("legion gh %q under a check that refuses = exit %d, stderr %q, gh %q; want exit 2, the guard's refusal and no gh run", args, got.code, got.stderr, got.gh)
	}
}

// With no rule file named, a write `legion gh` guards gets the shared check alone: the check
// runs, no visibility is read, gh runs the call with the environment of a call guarded whole
// (ghRigEnv: none of the pager, browsers and editors the caller set), the call's log line says
// no-rules, and standard error holds nothing, no guard line among it, though the body file names
// the fixture's host, which the fixture's rules refuse: a script that reads gh's output reads gh's
// alone. A read the shared check alone clears skips no private-name step, and its log line stays
// checked-only.
func TestLegionGhRunsAWriteWithNoRuleFile(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, "")
	body := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(body, []byte("the runner answers at "+leakguardtest.RulesHost+" today\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		args       []string
		env        string
		visibility string
	}{
		{"a write", []string{"pr", "create", "-R", "acme/widgets", "--title", "a title", "--body-file", body}, ghRigEnv, ghNoRulesVisibility},
		{"a read", []string{"pr", "view", "1", "-R", "acme/widgets"}, ghRigReadEnv, ghCheckedOnlyVisibility},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := run(t, ghCheckAt(t, ghCheckPasses), "", tc.args...)
			if got.code != 7 || got.stderr != "" {
				t.Errorf("legion gh %q with no rule file = exit %d, stderr %q; want gh's own 7 and nothing printed", tc.args, got.code, got.stderr)
			}
			if want := ghGuardRun(tc.args); got.checked != want {
				t.Errorf("the shared check recorded %q, want its one run of the call, %q", got.checked, want)
			}
			if want := "gh " + strings.Join(tc.args, " ") + "\n" + tc.env + "stdin \n"; got.gh != want {
				t.Errorf("gh recorded %q, want %q", got.gh, want)
			}
			if wants := []string{"visibility=" + ghCallLogValue(tc.visibility), "repository=" + ghCallLogValue("acme/widgets"), "status=7"}; strings.Count(got.log, "\n") != 1 || slices.ContainsFunc(wants, func(want string) bool { return !strings.Contains(got.log, want) }) {
				t.Errorf("the call log reads %q, want one line naming %q", got.log, wants)
			}
		})
	}
}
