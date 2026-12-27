package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// The shared check reads the text a gh call names, so legion gh refuses a call whose text gh writes
// itself from the clone (pr create's autofill, release create's --notes-from-tag) before gh starts.
func TestLegionGhRefusesTextGhWritesFromTheClone(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if _, err := ghconfig.WriteBundle(root, ghconfig.Bundle{Default: "acme", Dirs: map[string]ghconfig.Rendered{
		"acme": ghconfig.Render("fixture", "implement", time.Now().Add(time.Hour)),
	}}, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	help, err := filepath.Abs(filepath.Join(ghHelpWalkDir, "2.104.0"))
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	if err := execfile.Write(stub, []byte(ghStandInPrefix(help)+"printf '%s\\n' \"$*\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	check := ghCheckAt(t, refusesAGitHubToken)
	token := plantedGitHubToken()
	pr := []string{"pr", "create", "-R", "acme/widgets"}
	with := func(base []string, args ...string) []string { return append(slices.Clone(base), args...) }
	const (
		autofill = "has gh write the pull request's title and body from the clone's commits, which the leak guard never reads"
		explicit = "pass the text explicitly with --title and --body or --body-file"
	)
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"autofill", with(pr, "--fill"), []string{`"--fill" ` + autofill, explicit}},
		{"autofill by its short option", with(pr, "-f", "--title", "Clean title"), []string{`"--fill" ` + autofill, explicit}},
		{"autofill from the first commit", with(pr, "--fill-first", "--body", "Clean body"), []string{`"--fill-first" ` + autofill, explicit}},
		{"verbose autofill", with(pr, "--fill-verbose", "--title", "Clean title"), []string{`"--fill-verbose" ` + autofill, explicit}},
		{"autofill in the browser", with(pr, "--fill", "--title", "Clean title", "--body", "Clean body", "--web"), []string{`"--fill" ` + autofill, explicit}},
		{"release notes from the tag", []string{"release", "create", "v1.0.0", "-R", "acme/widgets", "--notes-from-tag"},
			[]string{`"--notes-from-tag" has gh write the release notes from the clone's tag annotation or commit message`, "pass the notes explicitly with --notes or --notes-file"}},
		{"explicit text holding a credential", with(pr, "--title", "Clean title", "--body", "the token is "+token), []string{"LEAK CHECK: refusing the gh call"}},
		{"explicit text", with(pr, "--title", "Clean title", "--body", "Clean body"), nil},
		{"autofill under explicit text", with(pr, "--fill", "--title", "Clean title", "--body", "Clean body"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": ghconfig.Dir(root, "acme"), "LEGION_GH_OWNERS_DIR": root,
				"PUBLIC_LEAK_CHECK": check, "HOME": t.TempDir(), "XDG_CONFIG_HOME": t.TempDir(), "XDG_STATE_HOME": t.TempDir(),
			}
			code, sent, stderr := legionGhIn(t, t.TempDir(), env, "", tc.args...)
			if strings.Contains(stderr, token) {
				t.Fatalf("stderr %q holds the planted token", stderr)
			}
			if tc.want == nil {
				if want := strings.Join(tc.args, " ") + "\n"; code != 0 || sent != want || stderr != "" {
					t.Errorf("legion gh %q = exit %d, sent %q, stderr %q; want gh run with exit 0 and %q", tc.args, code, sent, stderr, want)
				}
				return
			}
			if code != 2 || sent != "" {
				t.Errorf("legion gh %q = exit %d, sent %q, stderr %q; want exit 2 before gh starts", tc.args, code, sent, stderr)
			}
			for _, want := range tc.want {
				if !strings.Contains(stderr, want) {
					t.Errorf("legion gh %q printed %q, want it to say %q", tc.args, stderr, want)
				}
			}
		})
	}
}
