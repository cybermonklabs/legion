package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

func TestLegionGhPrivateNamesAlias(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if _, err := ghconfig.WriteBundle(root, ghconfig.Bundle{Default: "cybermonklabs", Dirs: map[string]ghconfig.Rendered{
		"cybermonklabs": ghconfig.Render("fixture", "implement", time.Now().Add(time.Hour)),
	}}, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	dir := ghconfig.Dir(root, "cybermonklabs")
	writeGhPrivateNamesTestFile(t, filepath.Join(dir, ghconfig.ConfigFile), `version: "1"
aliases:
  post-note: 'pr comment $1 -R cybermonklabs/legion --body "$2"'
  chain-note: 'post-note'
  pr add-note: 'pr comment 42'
  api-note: 'api repos/cybermonklabs/legion/issues/42/comments'
  planted-note: 'pr comment 42 -R cybermonklabs/legion --body "Text `+fakePrivateName+`"'
  other-note: 'pr comment $1 -R cybermonklabs/other --body "$2"'
  read-note: 'pr view $1 -R cybermonklabs/legion'
  shell-note: '!printf "shell ran\n"'
  pr: '!printf "shadow ran\n"'
`)
	rules := writeGhPrivateNamesTestFile(t, filepath.Join(t.TempDir(), "rules.toml"), ghPrivateNamesTestRules)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	// Record any invocation of a shell alias, including an unsafe help probe.
	// Report the configured aliases in root help, but not the shadowed name pr.
	stub := filepath.Join(t.TempDir(), "gh")
	script := strings.Replace(ghStandInPrefix(help), "#!/bin/sh\n", `#!/bin/sh
case "$1" in
  shell-note) printf 'shell ran\n' >"$0.shell-ran"; exit 1;;
esac
if [ "$#" -eq 1 ] && [ "$1" = --help ]; then
  cat <<'HELP'
USAGE
  gh <command> <subcommand> [flags]

CORE COMMANDS
  api: Make an authenticated request
  pr: Work with pull requests

ALIAS COMMANDS
  post-note: Alias for pull request comment
  chain-note: Alias for post-note
  api-note: Alias for pull request comment
  planted-note: Alias for pull request comment
  other-note: Alias for pull request comment
  read-note: Alias for pull request view
  shell-note: Shell alias
HELP
  exit 0
fi
if [ "$#" -eq 2 ] && [ "$1" = pr ] && [ "$2" = --help ]; then
  cat <<'HELP'
USAGE
  gh pr <command> [flags]

AVAILABLE COMMANDS
  comment: Add a comment
  view: View a pull request

ALIAS COMMANDS
  add-note: Alias for pull request comment
HELP
  exit 0
fi
`, 1) + "printf '<%s>\\n' \"$@\"\n"
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	check := ghCheckAt(t, ghCheckPasses)
	for _, tc := range []struct {
		name    string
		args    []string
		want    []string
		refusal string
	}{
		{"private argument", []string{"post-note", "42", "Text " + fakePrivateName}, nil, "private-name rules match"},
		{"private configuration", []string{"planted-note"}, nil, "private-name rules match"},
		{"private API write", []string{"api-note", "-f", "body=Text " + fakePrivateName}, nil, "private-name rules match"},
		{"API read stays refused", []string{"api-note"}, nil, "alias"},
		{"clean expansion", []string{"post-note", "42", "Public text", "--edit-last"}, []string{"pr", "comment", "42", "-R", "cybermonklabs/legion", "--body", "Public text", "--edit-last"}, ""},
		{"chained expansion", []string{"chain-note", "42", "Public text"}, []string{"pr", "comment", "42", "-R", "cybermonklabs/legion", "--body", "Public text"}, ""},
		{"nested expansion", []string{"pr", "-R", "cybermonklabs/legion", "add-note", "--body", "Public text"}, []string{"pr", "comment", "42", "-R", "cybermonklabs/legion", "--body", "Public text"}, ""},
		{"shell alias", []string{"shell-note"}, nil, "alias"},
		{"shell alias help", []string{"shell-note", "--help"}, nil, "alias"},
		{"outside protected repositories", []string{"other-note", "42", "Public text"}, nil, "alias"},
		{"outside guarded leaves", []string{"read-note", "42"}, nil, "alias"},
		{"builtin wins", []string{"pr", "comment", "42", "-R", "cybermonklabs/legion", "--body", "Public text"}, []string{"pr", "comment", "42", "-R", "cybermonklabs/legion", "--body", "Public text"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkRecord := filepath.Join(t.TempDir(), "check")
			code, sent, stderr := legionGhIn(t, t.TempDir(), map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": dir, "LEGION_GH_OWNERS_DIR": root,
				"PUBLIC_LEAK_CHECK": check, "LEAK_CHECK_RECORD": checkRecord,
				"PRIVATE_NAMES_GITLEAKS_CONFIG": rules,
			}, "", tc.args...)
			if tc.refusal != "" {
				if code != 2 || sent != "" || !strings.Contains(stderr, tc.refusal) || strings.Contains(stderr, fakePrivateName) {
					t.Fatalf("exit %d, sent %q, stderr %q; want %q refusal without invoking an alias or a write", code, sent, stderr, tc.refusal)
				}
				return
			}
			if want := "<" + strings.Join(tc.want, ">\n<") + ">\n"; code != 0 || sent != want || stderr != "" {
				t.Fatalf("exit %d, sent %q, stderr %q; want exit 0 and %q", code, sent, stderr, want)
			}
			if got, want := readRecord(t, checkRecord), ghGuardRun(tc.want); got != want {
				t.Errorf("shared guard read %q; want %q", got, want)
			}
		})
	}
	t.Cleanup(func() {
		if _, err := os.Stat(stub + ".shell-ran"); !os.IsNotExist(err) {
			t.Errorf("shell alias was invoked, or its execution marker could not be checked: %v", err)
		}
	})
}
