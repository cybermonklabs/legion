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

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghroute/ghroutetest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestGhCallModeDecidesTheUncheckedCallsBeforeTheReadGrammar(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		rateLimitRead, visibilityRead, versionRead, writesNothing bool
		want                                                      ghCallMode
	}{
		{true, false, false, true, ghRateLimitCall},
		{true, false, false, false, ghRateLimitCall},
		{false, true, false, true, ghVisibilityCall},
		{false, true, false, false, ghVisibilityCall},
		{false, false, true, false, ghVersionCall},
		{false, false, false, true, ghReadCall},
		{false, false, false, false, ghGuardedCall},
	} {
		if got := ghCallModeOf(tc.rateLimitRead, tc.visibilityRead, tc.versionRead, tc.writesNothing); got != tc.want {
			t.Errorf("ghCallModeOf(rate limit %v, visibility read %v, version %v, writes nothing %v) = %d, want %d", tc.rateLimitRead, tc.visibilityRead, tc.versionRead, tc.writesNothing, got, tc.want)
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
	code                                    int
	stderr, gh, checked, log, body, scanned string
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
	digest, err := leakguard.Manifest("", func(name string) ([]byte, error) {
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
		"prev=\nfor a; do\n  case $prev in --body-file|--env-file|-f|--recover) if [ -f \"$a\" ]; then cat \"$a\" >>\"$GH_STANDIN_RECORD.body\"; fi ;; esac\n  prev=$a\ndone\n" +
		"case \"$1 $2\" in 'release create'|'release upload') (\n  shift 3\n  for a; do\n    case $a in -*) break ;; esac\n    printf 'asset %s\\n' \"${a##*/}\" >>\"$GH_STANDIN_RECORD.body\"\n    cat \"${a%%#*}\" >>\"$GH_STANDIN_RECORD.body\"\n  done\n) ;; esac\n" +
		"case \"$1 $2 $3\" in 'repo deploy-key add') if [ -f \"$4\" ]; then cat \"$4\" >>\"$GH_STANDIN_RECORD.body\"; fi ;; esac\n" +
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
			log:  readRecord(t, filepath.Join(state, "legion-gh", "calls.log")),
			body: readRecord(t, ghRecord+".body"), scanned: readRecord(t, checkRecord+".scanned"),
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

func TestLegionGhChecksAReadAndReadsNoVisibility(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, "")
	const stdin = "a line on standard input\n"
	for _, args := range ghroutetest.ReadCalls() {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			target, err := ghTargetOfKept(t, args, nil, savedGhHelp, noGitRepository, ghroutetest.OwnersOwnDirectories)
			if err != nil {
				t.Fatalf("ghroute.TargetOf(%q) = %v", args, err)
			}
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
			if want := "gh " + strings.Join(args, " ") + "\n" + ghRigReadEnv + "stdin " + strings.TrimSuffix(stdin, "\n") + "\n"; got.gh != want {
				t.Errorf("gh recorded %q, want %q", got.gh, want)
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

func TestOnlyAVersionCallRunsNoCheckButMeetsTheToldDigest(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, "")
	version := []string{"--version"}
	if got := run(t, ghCheckAt(t, ghCheckPasses), "", version...); got.code != 7 || got.checked != "" {
		t.Errorf("legion gh %q = exit %d, check %q, stderr %q; want gh's own 7 and no check run", version, got.code, got.checked, got.stderr)
	}
	const refused = "LEAK CHECK SETUP ERROR: the gh call: the shared public leak check found is not the one the deployment names: LEGION_LEAK_CHECKER_MANIFEST_SHA256=" + "0000"
	if got := ghGuardRigWith(t, strings.Repeat("0", 64), "")(t, ghCheckAt(t, ghCheckPasses), "", version...); got.code != 2 || got.gh != "" || got.checked != "" || !strings.Contains(got.stderr, refused) {
		t.Errorf("legion gh %q under another digest = exit %d, gh %q, check %q, stderr %q; want exit 2, neither run, and the setup error naming the digest told", version, got.code, got.gh, got.checked, got.stderr)
	}
	for _, tc := range []struct{ args, checked []string }{
		{[]string{"-h"}, []string{"-h"}},
		{[]string{"help"}, []string{"--help"}},
		{[]string{"help", "pr"}, []string{"pr", "--help"}},
		{[]string{"pr", "view", "1", "-h"}, []string{"pr", "view", "1", "-h"}},
		{[]string{"pr", "view", "1", "--help"}, []string{"pr", "view", "1", "--help"}},
		{[]string{"pr", "comment", "1", "-R", "acme/widgets", "--help", "--help=false", "--body", "a comment"},
			[]string{"pr", "comment", "1", "-R", "acme/widgets", "--help", "--help=false", "--body", "a comment"}},
	} {
		if got := run(t, ghCheckAt(t, ghCheckPasses), "", tc.args...); got.checked != ghGuardRun(tc.checked) {
			t.Errorf("legion gh %q: the shared check recorded %q, want its one run, of %q: only `gh --version` alone runs no check", tc.args, got.checked, tc.checked)
		}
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

func TestLegionGhRunsAWriteWithNoRuleFile(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, "")
	const text = "the runner answers at " + leakguardtest.RulesHost + " today\n"
	body := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(body, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	write := []string{"pr", "create", "-R", "acme/widgets", "--title", "a title", "--body-file", body}
	read := []string{"pr", "view", "1", "-R", "acme/widgets"}
	for _, tc := range []struct {
		name       string
		args, sent []string
		body       string
		env        string
		visibility string
	}{
		{"a write", write, slices.Concat(write[:len(write)-1], []string{"/dev/fd/3"}), text, ghRigEnv, ghNoRulesVisibility},
		{"a read", read, read, "", ghRigReadEnv, ghCheckedOnlyVisibility},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := run(t, ghCheckAt(t, ghCheckPasses), "", tc.args...)
			if got.code != 7 || got.stderr != "" {
				t.Errorf("legion gh %q with no rule file = exit %d, stderr %q; want gh's own 7 and nothing printed", tc.args, got.code, got.stderr)
			}
			if !ghCheckedTheKeptCall(got.checked, tc.args) {
				t.Errorf("the shared check recorded %q, want its one run of the call, %q, with each file it sends at its kept copy", got.checked, ghGuardRun(tc.args))
			}
			if want := "gh " + strings.Join(tc.sent, " ") + "\n" + tc.env + "stdin \n"; got.gh != want || got.body != tc.body {
				t.Errorf("gh recorded %q and the body %q, want %q and %q", got.gh, got.body, want, tc.body)
			}
			if wants := []string{"visibility=" + ghCallLogValue(tc.visibility), "repository=" + ghCallLogValue("acme/widgets"), "status=7"}; strings.Count(got.log, "\n") != 1 || slices.ContainsFunc(wants, func(want string) bool { return !strings.Contains(got.log, want) }) {
				t.Errorf("the call log reads %q, want one line naming %q", got.log, wants)
			}
		})
	}
}

func ghCheckedTheKeptCall(checked string, args []string) bool {
	last := len(args) - 1
	if last < 1 || args[last-1] != "--body-file" {
		return checked == ghGuardRun(args)
	}
	kept, ok := strings.CutPrefix(checked, strings.TrimSuffix(ghGuardRun(args[:last]), "\n")+" ")
	kept, ended := strings.CutSuffix(kept, "\n")
	return ok && ended && kept != args[last] && strings.Contains(kept, "/gh-files-") && !strings.ContainsAny(kept, " \n")
}

func TestLegionGhSendsTheFileBytesTheSharedCheckScanned(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, "")
	const scanned, later = "the body the shared check scanned\n", "a body another role wrote after the scan\n"
	body := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(body, []byte(scanned), 0o600); err != nil {
		t.Fatal(err)
	}
	check := ghCheckAt(t, leakguardtest.Recording(
		"prev=\nfor a; do\n  if [ \"$prev\" = --body-file ]; then cat \"$a\" >\"$LEAK_CHECK_RECORD.scanned\"; fi\n  prev=$a\ndone\n"+
			"printf '%s' "+shellprefix.Literal(later)+" >"+shellprefix.Literal(body)+"\nexit 0\n"))
	args := []string{"pr", "create", "-R", "acme/widgets", "--title", "a title", "--body-file", body}
	got := run(t, check, "", args...)
	if changed, err := os.ReadFile(body); err != nil || string(changed) != later {
		t.Fatalf("the check left the body file holding %q (%v), want %q: this test proves nothing unless the file changes after the scan", changed, err, later)
	}
	if got.code != 7 || got.scanned != scanned {
		t.Fatalf("legion gh %q = exit %d, stderr %q, and the check scanned %q; want gh's own 7 after a scan of %q", args, got.code, got.stderr, got.scanned, scanned)
	}
	if got.body != got.scanned {
		t.Errorf("gh sent the body %q, and the shared check scanned %q: a file changed after the scan reached GitHub unscanned", got.body, got.scanned)
	}
}

func TestLegionGhSendsTheAssetsAndOptionFilesTheSharedCheckScanned(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, "")
	const scanned, later = "VALUE=the bytes the shared check scanned\n", "VALUE=bytes another role wrote after the scan\n"
	for _, tc := range []struct {
		name, file string
		args       func(path string) []string
		sent       string
	}{
		{"a release asset", "asset.tgz", func(path string) []string {
			return []string{"release", "create", "v1", path + "#Linux-build", "-R", "acme/widgets"}
		}, "asset asset.tgz#Linux-build\n" + scanned},
		{"a secret's --env-file", "secrets.env", func(path string) []string {
			return []string{"secret", "set", "-R", "acme/widgets", "--env-file", path}
		}, scanned},
		{"a secret's -f", "secrets.env", func(path string) []string {
			return []string{"secret", "set", "-R", "acme/widgets", "-f", path}
		}, scanned},
		{"a pull request's --recover", "recover.json", func(path string) []string {
			return []string{"pr", "create", "-R", "acme/widgets", "--recover", path}
		}, scanned},
		{"an issue's --recover", "recover.json", func(path string) []string {
			return []string{"issue", "create", "-R", "acme/widgets", "--recover", path}
		}, scanned},
		{"a repository's deploy key", "key.pub", func(path string) []string {
			return []string{"repo", "deploy-key", "add", path, "-R", "acme/widgets", "--title", "a key"}
		}, scanned},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), tc.file)
			if err := os.WriteFile(file, []byte(scanned), 0o600); err != nil {
				t.Fatal(err)
			}
			check := ghCheckAt(t, leakguardtest.Recording(
				"for a; do\n  p=${a%%#*}\n  if [ -f \"$p\" ]; then cat \"$p\" >>\"$LEAK_CHECK_RECORD.scanned\"; fi\ndone\n"+
					"printf '%s' "+shellprefix.Literal(later)+" >"+shellprefix.Literal(file)+"\nexit 0\n"))
			args := tc.args(file)
			got := run(t, check, "", args...)
			if changed, err := os.ReadFile(file); err != nil || string(changed) != later {
				t.Fatalf("legion gh %q = exit %d, stderr %q, and the check left the file holding %q (%v), want %q: this test proves nothing unless the file changes after the scan", args, got.code, got.stderr, changed, err, later)
			}
			if got.code != 7 || got.scanned != scanned {
				t.Fatalf("legion gh %q = exit %d, stderr %q, and the check scanned %q; want gh's own 7 after a scan of %q", args, got.code, got.stderr, got.scanned, scanned)
			}
			if got.body != tc.sent {
				t.Errorf("gh sent %q, want %q, the bytes the shared check scanned under the caller's file name: a file changed after the scan reached GitHub unscanned", got.body, tc.sent)
			}
			keptGone(t, got.checked)
		})
	}
}

func TestLegionGhRemovesTheKeptFilesAfterTheCall(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, "")
	body := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(body, []byte("a body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"pr", "create", "-R", "acme/widgets", "--title", "a title", "--body-file", body}
	for _, tc := range []struct {
		name, check string
		code        int
	}{
		{"a call gh ran", ghCheckPasses, 7},
		{"a call the check refused", ghCheckRefuses, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := run(t, ghCheckAt(t, tc.check), "", args...)
			if got.code != tc.code {
				t.Fatalf("legion gh %q = exit %d, stderr %q; want %d", args, got.code, got.stderr, tc.code)
			}
			keptGone(t, got.checked)
		})
	}
}

func keptGone(t *testing.T, checked string) {
	t.Helper()
	var kept string
	for _, word := range strings.Fields(checked) {
		if strings.Contains(word, "/gh-files-") {
			kept, _, _ = strings.Cut(word, "#")
		}
	}
	if kept == "" {
		t.Fatalf("the shared check recorded %q, which names no kept copy under gh-files-, so this test proves nothing", checked)
	}
	dir := kept
	for !strings.HasPrefix(filepath.Base(dir), "gh-files-") {
		dir = filepath.Dir(dir)
	}
	for _, path := range []string{kept, dir} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("%s is still there after the call (%v), want it removed", path, err)
		}
	}
}
