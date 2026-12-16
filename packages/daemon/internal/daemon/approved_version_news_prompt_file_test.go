//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Part two reads each pane's prompt back from the file its `--append-system-prompt` word names
// (launchedPrompt) and holds the arm to it (checkArm): the prompt opens with the bytes of the
// role prompt parts of that arm's own checkout, which the addressing follows. A pane whose file
// holds no prompt at all, and one launched with any other text, are neither arm's, so the run
// must stop rather than count that pane's outcome for the base arm: a base run judged on a pane
// with another prompt would make the control bite for a reason the prompts under test do not
// give. A file that opens with the base commit's own role text is the base arm's, and passes; one
// that opens with the head's role text is the head arm's, and fails.
//
// checkArm ends the run through its testing.T, so each case runs it in a child of this test
// binary and reads whether that child failed.
func TestTheBaseArmTakesOnlyAPaneLaunchedWithItsOwnRoleText(t *testing.T) {
	t.Parallel()
	if os.Getenv(promptFileChildEnv) != "" {
		runPromptFileChild(t)
		return
	}
	// head is the head arm's reviewer role text, as the run composes it from this checkout
	// (sessionsRun.roleText).
	head := roleProofText(t, roleProofComposer(t), claim.RoleReviewer, false)
	for _, tc := range []struct {
		name string
		// prompt is the text the pane's prompt file holds, from the role text the base checkout
		// the case wrote composes.
		prompt func(roleText string) string
		fails  bool
	}{
		{"an empty prompt file", func(string) string { return "" }, true},
		{"a file holding only whitespace", func(string) string { return "\n\n" }, true},
		{"a file holding another role text", func(string) string { return "# Another reviewer\n\nReview the pull request.\n" }, true},
		{"a file holding the base commit's role text", func(text string) string { return text + "\n\nYou are the reviewer of AS0001-2." }, false},
		{"a file holding the head's role text", func(string) string { return head + "\n\nYou are the reviewer of AS0001-2." }, true},
	} {
		for _, layout := range []string{"", "legacy"} {
			t.Run(tc.name+"/"+layout, func(t *testing.T) {
				dir := t.TempDir()
				file := filepath.Join(dir, "reviewer-system-prompt.md")
				if err := os.WriteFile(file, []byte(tc.prompt(writeBaseRoleText(t, dir, layout))), 0o600); err != nil {
					t.Fatal(err)
				}
				evidence := t.TempDir()
				child := promptFileChildCommand(dir, append(os.Environ(), stepModelsEvidenceEnv+"="+evidence))
				out, err := child.CombinedOutput()
				if failed := err != nil; failed != tc.fails {
					t.Fatalf("the base arm's check of a pane launched with %s failed %t, want %t; the child said:\n%s", tc.name, failed, tc.fails, out)
				}
			})
		}
	}
}

const promptFileChildEnv = "APPROVED_VERSION_NEWS_PROMPT_FILE_CHILD"

// The child checks one pane, not the outer chain that must write passed.txt.
func promptFileChildCommand(directory string, environ []string) *exec.Cmd {
	child := exec.Command(os.Args[0], "-test.run", "^TestTheBaseArmTakesOnlyAPaneLaunchedWithItsOwnRoleText$", "-test.count=1")
	child.Env = testexec.SelfEnv(environ, promptFileChildEnv+"="+directory, stepModelsEvidenceEnv+"=")
	return child
}

// promptFileParts gives each part of the base reviewer's legacy composition a distinct text.
var promptFileParts = map[string]string{
	"roles/core/common.md":        "# The base worker\n\nYou hold one claim.\n\n",
	"roles/core/reviewer.md":      "# The base reviewer\n\nRead the change.\n\n",
	"roles/mechanics/headless.md": "# The base runtime\n\nYou work headless.\n\n",
	"roles/reviewer.md":           "# The base review\n\nReview the pull request.\n\n",
	"go/reviewer.md":              "# The base daemon review\n\nReport the result.\n\n",
	"go/worker-common.md":         "# The base daemon worker\n\nFinish your phase.\n\n",
}

// writeBaseRoleText writes those parts below dir as the base checkout holds them, under
// packages/daemon/internal/prompts, and answers the role text the base arm composes from them:
// their bytes in the composition's order, the final newlines dropped, as a launch joins them
// (runtime.ComposePrompt).
func writeBaseRoleText(t *testing.T, dir, layout string) string {
	t.Helper()
	var composed strings.Builder
	for _, part := range []string{"roles/core/common.md", "roles/core/reviewer.md", "roles/mechanics/headless.md",
		"roles/reviewer.md", "go/reviewer.md", "go/worker-common.md"} {
		body, held := promptFileParts[part]
		if !held {
			t.Fatalf("the reviewer's composition holds %s, which this test writes no text for", part)
		}
		path := filepath.Join(dir, "base", "packages", "daemon", "internal", "prompts", layout, filepath.FromSlash(part))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		composed.WriteString(body)
	}
	return strings.TrimRight(composed.String(), "\n")
}

// runPromptFileChild runs checkArm over one pane of the base arm: a child process of this test,
// standing in for the shim's Oh My Pi, launched with the prompt file the parent wrote in dir,
// beside the base checkout the parent wrote there, and the operator's claim listing of a stand-in
// daemon naming this process as that claim's shim.
func runPromptFileChild(t *testing.T) {
	dir := os.Getenv(promptFileChildEnv)
	omp := filepath.Join(t.TempDir(), "omp")
	pane := exec.Command("/bin/sh", "-c", "sleep 30", promptWord, filepath.Join(dir, "reviewer-system-prompt.md"))
	pane.Args[0] = omp
	if err := pane.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pane.Process.Kill(); _ = pane.Wait() })

	const project = "as0001"
	member := &sessionsMember{key: "AS0001-2"}
	token, err := claim.NewToken(project, member.key, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	listing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(api.OperatorClaims{Claims: []api.OperatorClaim{{Token: token, State: "working",
			Locator: &runtime.Locator{Runtime: "tmux", Claim: token, Incarnation: strconv.Itoa(os.Getpid()) + ":1"}}}})
	}))
	t.Cleanup(listing.Close)
	run := &sessionsRun{arm: sessionsBase, s: &sessionsLive{t: t, base: filepath.Join(dir, "base")}}
	run.t, run.project, run.omp = t, project, omp
	run.d = &daemon{t: t, client: listing.Client(), base: listing.URL}
	run.checkArm(member, claim.RoleReviewer)
}
