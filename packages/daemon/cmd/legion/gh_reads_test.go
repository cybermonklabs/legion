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
	code                             int
	stderr, gh, checked, log, misses string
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
			log:    readRecord(t, filepath.Join(state, "legion-gh", "calls.log")),
			misses: readRecord(t, filepath.Join(state, "public-leak-check", "misses.jsonl")),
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

const ghCheckAsksForStandardInputThenCannotFinish = "if [ -z \"${PUBLIC_LEAK_CHECK_STDIN:-}\" ]; then exit 4; fi\n" +
	"cat \"$PUBLIC_LEAK_CHECK_STDIN\" >/dev/null\n" +
	"echo 'LEAK CHECK SETUP ERROR: python3 did not start'\nexit 2\n"

func TestLegionGhSendsACallWhoseGuardCannotFinish(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, "")
	const stdin = "a body of nothing in particular\n"
	for _, tc := range []struct {
		name  string
		check func(t *testing.T) string
		why   string
	}{
		{"no shared check", func(t *testing.T) string { return filepath.Join(t.TempDir(), "gone", leakguardtest.CheckName) }, "the shared public leak check could not be found"},
		{"a shared check that cannot finish", func(t *testing.T) string { return ghCheckAt(t, leakguardtest.CannotFinish) }, "the shared public leak check could not finish (exit 2)"},
		{"a shared check that reads the standard input and cannot finish", func(t *testing.T) string { return ghCheckAt(t, ghCheckAsksForStandardInputThenCannotFinish) }, "the shared public leak check could not finish (exit 2)"},
	} {
		for _, args := range [][]string{
			{"pr", "view", "1", "-R", "acme/widgets"},
			{"api", "repos/acme/widgets/pulls"},
			{"pr", "comment", "1", "-R", "acme/widgets", "--body-file", "-"},
		} {
			t.Run(tc.name+": "+strings.Join(args, " "), func(t *testing.T) {
				t.Parallel()
				got := run(t, tc.check(t), stdin, args...)
				line := "LEAK CHECK DID NOT FINISH: " + tc.why + ". This gh call went out unchecked.\n"
				if got.code != 7 || got.stderr != line {
					t.Errorf("legion gh %q = exit %d, stderr %q; want gh's own 7 and %q", args, got.code, got.stderr, line)
				}
				if want := "gh " + strings.Join(args, " ") + "\n"; !strings.HasPrefix(got.gh, want) || !strings.HasSuffix(got.gh, "stdin "+strings.TrimSuffix(stdin, "\n")+"\n") {
					t.Errorf("gh recorded %q, want the call as it was asked, with its whole standard input", got.gh)
				}
				record := `{"time":`
				if !strings.HasPrefix(got.misses, record) || strings.Count(got.misses, "\n") != 1 ||
					!strings.Contains(got.misses, `"mode":"gh-guard","destination":"acme/widgets","why":"`+tc.why+`"}`) {
					t.Errorf("the misses file holds %q, want one gh-guard record of acme/widgets that says %q", got.misses, tc.why)
				}
			})
		}
	}
}

func TestLegionGhSendsTheWholeStandardInputItsGuardStoppedReading(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, "")
	body := strings.Repeat("a line of a long body\n", (1<<20)/22+64)
	args := []string{"pr", "comment", "1", "-R", "acme/widgets", "--body-file", "-"}
	got := run(t, ghCheckAt(t, ghCheckAsksForStandardInputThenCannotFinish), body, args...)
	const line = "LEAK CHECK DID NOT FINISH: the call's standard input is longer than 1048576 bytes, the most this guard reads of what a call sends. This gh call went out unchecked.\n"
	if got.code != 7 || got.stderr != line {
		t.Errorf("legion gh %q = exit %d, stderr %q; want gh's own 7 and %q", args, got.code, got.stderr, line)
	}
	if !strings.HasSuffix(got.gh, "stdin "+strings.TrimSuffix(body, "\n")+"\n") {
		t.Errorf("gh recorded %d bytes ending %q, want the whole standard input of %d bytes", len(got.gh), got.gh[max(0, len(got.gh)-80):], len(body))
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
		got := ghGuardRigWith(t, another, "")(t, ghCheckAt(t, ghCheckPasses), "", args...)
		const why = "the shared public leak check found is not the one the deployment names"
		line, sent := uncheckedLine(why, "This gh call"), "gh "+strings.Join(args, " ")+"\n"+ghRigEnv+"stdin \n"
		if got.code != 7 || got.gh != sent || got.stderr != line {
			t.Errorf("legion gh %q = exit %d, gh %q, stderr %q; want gh's own 7, gh run with the call as it was asked, %q, and %q", args, got.code, got.gh, got.stderr, sent, line)
		}
		if want := `"mode":"gh-guard","destination":"acme/widgets","why":"` + why + `"}`; strings.Count(got.misses, "\n") != 1 || !strings.Contains(got.misses, want) {
			t.Errorf("the misses file holds %q, want one record ending %q", got.misses, want)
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
