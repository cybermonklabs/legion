package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type codexTagsStart struct {
	dir     string
	install CodexInstall
	prompt  string
	legion  string
	token   string
}

func newCodexTagsStart(t *testing.T) codexTagsStart {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(path, body string, mode os.FileMode) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	plugin := filepath.Join(dir, "plugin")
	write(filepath.Join(plugin, ".codex-plugin", "plugin.json"), "{}", 0o600)
	write(filepath.Join(plugin, "hooks", "hooks.json"), "{}", 0o600)
	write(filepath.Join(plugin, "dist", "envoy-channel.js"), "", 0o600)
	return codexTagsStart{
		dir: dir,
		install: CodexInstall{
			Binary: "/bin/true", Bun: write(filepath.Join(dir, "bun"), "#!/bin/sh\n", 0o700), Plugin: plugin,
			RoleEntry: write(filepath.Join(dir, "codex-role-server.js"), "", 0o600),
		},
		prompt: write(filepath.Join(dir, "system-prompt.md"), "Implement the current phase.", 0o600),
		legion: write(filepath.Join(dir, "legion"), `#!/bin/sh
printf '%s|%s' "${`+CodexTagsVariable+`+set}" "${`+CodexTagsVariable+`-}"
`, 0o700),
		token: write(filepath.Join(dir, "gateway-token"), "fixture-credential", 0o600),
	}
}

func (s codexTagsStart) sent(t *testing.T, argv []string, env ...string) (string, bool) {
	t.Helper()
	home, err := os.MkdirTemp(s.dir, "claim-")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(append(s.install.Environment(filepath.Join(home, "1"), s.prompt, SpawnSpec{Generation: 1}),
		"GIT_CONFIG_COUNT=0", "PATH=/usr/bin:/bin"), env...)
	out, err := cmd.CombinedOutput()
	set, value, ok := strings.Cut(string(out), "|")
	if err != nil || !ok {
		t.Fatalf("the Codex start with %q ended with %v, %q; want it to reach the legion executable", env, err, out)
	}
	return value, set == "set"
}

func (s codexTagsStart) starts(t *testing.T) map[string][]string {
	t.Helper()
	model := codexAuthModel(t)
	return map[string][]string{
		"a file credential (Argv)":        s.install.Argv(s.legion, codexAuthBase, model, s.prompt, s.token),
		"a credential command (ArgvWith)": s.install.ArgvWith(s.legion, codexAuthBase, model, s.prompt, codexAuthCommand),
	}
}

// TestACodexLaunchWithNoTagCommandSendsTheTagsOfItsOwnIssue runs the startup shell of Argv, and of
// ArgvWith for a credential command, with no LEGION_CODEX_TAGS_COMMAND: Codex gets LEGION_CODEX_TAGS,
// the value it sends as the x-litellm-tags header, with legion-project and legion-issue of the
// launch's LEGION_ISSUE. A launch of issue A and a launch of issue B each get their own issue, so a
// start that sends no header, or one fixed issue, fails. A LEGION_CODEX_TAGS in the launch's
// environment does not reach Codex.
func TestACodexLaunchWithNoTagCommandSendsTheTagsOfItsOwnIssue(t *testing.T) {
	t.Parallel()
	s := newCodexTagsStart(t)
	for name, argv := range s.starts(t) {
		for _, tc := range []struct{ issue, want string }{
			{"ABC-12", "legion-project:ABC,legion-issue:ABC-12"},
			{"INFRA-9380", "legion-project:INFRA,legion-issue:INFRA-9380"},
		} {
			t.Run(name+"/"+tc.issue, func(t *testing.T) {
				t.Parallel()
				got, set := s.sent(t, argv, CodexTagsVariable+"=legion-project:FORGED,legion-issue:FORGED-1", "LEGION_ISSUE="+tc.issue)
				if !set || got != tc.want {
					t.Errorf("a launch of %s with no tag command gives Codex %s %q (set: %t), want %q", tc.issue, CodexTagsVariable, got, set, tc.want)
				}
			})
		}
	}
}

// TestACodexLaunchReportsItsIssueByTheRuleOfSpendTags runs the startup shell with no
// LEGION_CODEX_TAGS_COMMAND for issue keys and for values that are not one issue key, among them the
// controller's project key: Codex gets LEGION_CODEX_TAGS exactly where SpendTags gives a value, and
// that value, so Codex reports the issue that Claude Code and Oh My Pi report, and no issue for the rest.
func TestACodexLaunchReportsItsIssueByTheRuleOfSpendTags(t *testing.T) {
	t.Parallel()
	s := newCodexTagsStart(t)
	argv := s.install.Argv(s.legion, codexAuthBase, codexAuthModel(t), s.prompt, s.token)
	for _, tc := range []struct {
		name, issue string
		set         bool
	}{
		{"an issue key", "ABC-12", true},
		{"a long project and number", "INFRA9-0012345", true},
		{"a project of one letter", "A-1", true},
		{"the controller's project key", "INFRA", true},
		{"a project in lower case", "abc-12", true},
		{"a project that starts with a digit", "9BC-12", true},
		{"no number", "ABC-", true},
		{"no project", "-12", true},
		{"two dashes", "ABC--12", true},
		{"two numbers", "ABC-12-3", true},
		{"a letter in the number", "ABC-1A", true},
		{"a project of another script", "ÅBC-12", true},
		{"a number of another script", "ABC-١٢", true},
		{"a glob in the project", "A*-12", true},
		{"a range in the number", "ABC-[0-9]", true},
		{"two keys on two lines", "ABC-12\nDEF-3", true},
		{"a key and a line end", "ABC-12\n", true},
		{"a line end in the project", "AB\nC-12", true},
		{"a key and a space", "ABC-12 ", true},
		{"a comma", "ABC-12,legion-issue:DEF-3", true},
		{"an empty LEGION_ISSUE", "", true},
		{"no LEGION_ISSUE", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var env []string
			if tc.set {
				env = append(env, "LEGION_ISSUE="+tc.issue)
			}
			want := SpendTags(tc.issue)
			got, set := s.sent(t, argv, env...)
			if got != want || set != (want != "") {
				t.Errorf("a launch of LEGION_ISSUE %q gives Codex %s %q (set: %t), want %q (set: %t)", tc.issue, CodexTagsVariable, got, set, want, want != "")
			}
		})
	}
}

// TestTheOperatorsCodexTagCommandWinsOverTheLaunchsIssue runs the startup shell with
// LEGION_CODEX_TAGS_COMMAND set: Codex gets what the command prints, not the tags of LEGION_ISSUE,
// and no LEGION_CODEX_TAGS where the command prints nothing.
func TestTheOperatorsCodexTagCommandWinsOverTheLaunchsIssue(t *testing.T) {
	t.Parallel()
	s := newCodexTagsStart(t)
	for name, argv := range s.starts(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, set := s.sent(t, argv, "LEGION_ISSUE=ABC-12", CodexTagsCommandVariable+`=printf 'legion-issue:%s,legion-team:ops' "$LEGION_ISSUE"`)
			if want := "legion-issue:ABC-12,legion-team:ops"; !set || got != want {
				t.Errorf("a launch with a tag command gives Codex %s %q (set: %t), want the command's %q", CodexTagsVariable, got, set, want)
			}
			if got, set := s.sent(t, argv, "LEGION_ISSUE=ABC-12", CodexTagsCommandVariable+"=true"); set {
				t.Errorf("a launch whose tag command prints nothing gives Codex %s %q, want none", CodexTagsVariable, got)
			}
		})
	}
}
