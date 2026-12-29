package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

func TestGhCallModeDecidesTheUnguardedCalls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		rateLimitRead, visibilityRead, versionRead bool
		want                                       ghCallMode
	}{
		{true, false, false, ghRateLimitCall},
		{false, true, false, ghVisibilityCall},
		{false, false, true, ghVersionCall},
		{false, false, false, ghGuardedCall},
	} {
		if got := ghCallModeOf(tc.rateLimitRead, tc.visibilityRead, tc.versionRead); got != tc.want {
			t.Errorf("ghCallModeOf(rate limit %v, visibility read %v, version %v) = %d, want %d", tc.rateLimitRead, tc.visibilityRead, tc.versionRead, got, tc.want)
		}
	}
	for _, argv := range [][]string{
		leakguard.VisibilityReadWithHeadersArgs("acme/widgets"),
		leakguard.VisibilityGraphQLArgs("acme/widgets"),
	} {
		if target, err := ghTargetOfKept(t, argv, nil, savedGhHelp, noGitRepository, ghroutetest.OwnersOwnDirectories); err != nil || target.WritesNothing {
			t.Errorf("ghroute.TargetOf(%q) = %+v, %v; want an unchecked call outside every read grammar", argv, target, err)
		}
	}
}

type ghGuardRecord struct {
	code            int
	stderr, gh, log string
}

const ghRigEnv = "env GH_PAGER=unset GH_BROWSER=unset BROWSER=unset GH_EDITOR=" + ghNoEditor + " EDITOR=unset VISUAL=unset\n"

func ghGuardRig(t *testing.T, rules string) func(t *testing.T, stdin string, args ...string) ghGuardRecord {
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
	return func(t *testing.T, stdin string, args ...string) ghGuardRecord {
		t.Helper()
		records := t.TempDir()
		ghRecord, state := filepath.Join(records, "gh"), filepath.Join(records, "state")
		env := map[string]string{
			"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
			"GH_STANDIN_RECORD": ghRecord, "XDG_STATE_HOME": state,
			"LEGION_ROLE": "merger", "LEGION_ISSUE": "issue-9",
			"GH_PAGER": "rig-pager", "GH_BROWSER": "rig-gh-browser", "BROWSER": "rig-browser",
			"GH_EDITOR": "rig-gh-editor", "EDITOR": "rig-editor", "VISUAL": "rig-visual",
		}
		if rules != "" {
			env[leakguard.RulesFileVar] = rules
		}
		code, _, stderr := legionGhIn(t, t.TempDir(), env, stdin, args...)
		return ghGuardRecord{
			code: code, stderr: stderr,
			gh:  readRecord(t, ghRecord),
			log: readRecord(t, filepath.Join(state, "legion-gh", "calls.log")),
		}
	}
}

func TestLegionGhGuardsAReadWhole(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, leakguardtest.WriteRules(t, t.TempDir()))
	for _, args := range [][]string{
		{"pr", "view", "1", "-R", "acme/widgets"},
		{"api", "repos/acme/widgets/pulls"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			guardedWhole(t, run(t, "", args...), args)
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
	if strings.Contains(got.log, "visibility="+ghCallLogValue(ghNoRulesVisibility)) {
		t.Errorf("the call log reads a call the guard read whole as %s: %q", ghNoRulesVisibility, got.log)
	}
}

func TestLegionGhGuardsEveryWrite(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, leakguardtest.WriteRules(t, t.TempDir()))
	for _, args := range slices.Concat(ghroutetest.GuardedCalls, ghroutetest.GuardedLeafSpellings, ghroutetest.GuardedAPICalls()) {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			guardedWhole(t, run(t, "", args...), args)
		})
	}

	args := []string{"pr", "comment", "1", "-R", "acme/widgets", "--body", "a comment naming " + leakguardtest.RulesHost}
	got := run(t, "", args...)
	if got.code != 2 || !strings.Contains(got.stderr, "LEAK CHECK: refusing") || !strings.Contains(got.stderr, leakguardtest.RulesHostClass) || strings.Contains(got.gh, "gh ") {
		t.Errorf("legion gh %q naming a private host = exit %d, stderr %q, gh %q; want exit 2, the private-name rules' refusal and no gh run", args, got.code, got.stderr, got.gh)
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
		name string
		args []string
	}{
		{"a write", []string{"pr", "create", "-R", "acme/widgets", "--title", "a title", "--body-file", body}},
		{"a read", []string{"pr", "view", "1", "-R", "acme/widgets"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := run(t, "", tc.args...)
			if got.code != 7 || got.stderr != "" {
				t.Errorf("legion gh %q with no rule file = exit %d, stderr %q; want gh's own 7 and nothing printed", tc.args, got.code, got.stderr)
			}
			if want := "gh " + strings.Join(tc.args, " ") + "\n" + ghRigEnv + "stdin \n"; got.gh != want {
				t.Errorf("gh recorded %q, want %q", got.gh, want)
			}
			if wants := []string{"visibility=" + ghCallLogValue(ghNoRulesVisibility), "repository=" + ghCallLogValue("acme/widgets"), "status=7"}; strings.Count(got.log, "\n") != 1 || slices.ContainsFunc(wants, func(want string) bool { return !strings.Contains(got.log, want) }) {
				t.Errorf("the call log reads %q, want one line naming %q", got.log, wants)
			}
		})
	}
}
