package workflow

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// workingCopyShellArgs runs the rendered command with a shell function in place of jj. Its
// NUL-separated output preserves every argument boundary and byte; no repository command runs.
func workingCopyShellArgs(t *testing.T, command, workspace string) []string {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), "sh", "-c", `jj() { printf '%s\000' "$@"; }; `+command)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/expanded-home", "LEGION_WORKSPACE=" + workspace}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("run %q in the shell: %v; stderr %s", command, err, stderr.String())
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

func TestALaterRoleReusesItsWorkingCopyWithoutCreatingAnOriginRef(t *testing.T) {
	t.Parallel()
	const issueBranch, branch = "legion/LEGION-208", "legion/LEGION-208.b"
	const ref = "refs/heads/" + branch
	l := fixturegit.NewIssueLayout(t, issueBranch, "legion-208")
	head := l.Push(l.Commit(issueBranch, map[string]string{"task.txt": "task work\n"}, "task work"), branch)
	dir := l.Beside("legion-208.b")
	l.Do(l.Clone, l.JJ, "--ignore-working-copy", "git", "fetch", "--branch", branch)
	l.Do(l.Clone, l.JJ, "--ignore-working-copy", "bookmark", "track", branch+"@origin")
	l.Do(l.Clone, l.JJ, "workspace", "add", dir, "--name", "legion-208.b", "--revision", branch, "--sparse-patterns", "full")
	currentRef := func() string {
		return l.Do(l.Origin, "git", "for-each-ref", "--format=%(refname)", ref)
	}
	if got := currentRef(); got != ref {
		t.Fatalf("origin ref before deletion = %q, want %q", got, ref)
	}
	l.Do(l.Origin, "git", "update-ref", "-d", ref)
	if got := currentRef(); got != "" {
		t.Fatalf("origin ref after deletion = %q, want none", got)
	}
	const localEdit = "the implementer's uncommitted work\n"
	edit := filepath.Join(dir, "task.txt")
	if err := os.WriteFile(edit, []byte(localEdit), 0o644); err != nil {
		t.Fatal(err)
	}

	stored := textPlan(textTask{id: "a", roles: []string{"implementer"}}, textTask{id: "b", roles: []string{"implementer", "reviewer"}})
	issue := record.Issue{Key: joinTextKey, Title: "root", DefaultBranch: "main", Repo: "acme/widgets"}
	text := branchOfferText(t, issue, stored, stepPlace(2))
	_, tail, _ := strings.Cut(text, "\n")
	offer, body, _ := strings.Cut(tail, "\n")
	hasPrefix(t, "reviewer", body, "Continue root. Issue: LEGION-208. Phase: reviewing. Task: b. Step 2 of 2: reviewer:b.")
	spans := regexp.MustCompile("`([^`]+)`").FindStringSubmatch(offer)
	if len(spans) == 0 {
		t.Fatalf("reviewer's offer has no command: %q", offer)
	}
	// Do not let a regression issue a remote request. Both the CLI's creating mode
	// and a direct GitHub call must be visible even if a surrounding shell ignores their exit.
	const guard = `legion() { printf 'forbidden legion %s\n' "$*" >&2; exit 91; }
gh() { printf 'forbidden gh %s\n' "$*" >&2; exit 92; }
`
	if out, err := l.Shell(guard + spans[1]); err != nil || strings.Contains(out, "forbidden ") {
		t.Errorf("reviewer's offer with the checkout present but no origin ref: %v (%s), want success without a ref-create command", err, out)
	}
	if got := currentRef(); got != "" {
		t.Errorf("reviewer's offer recreated %q on origin", got)
	}
	if got, err := os.ReadFile(edit); err != nil || string(got) != localEdit {
		t.Errorf("reviewer's offer left the checkout edit at %q (%v), want %q", got, err, localEdit)
	}
	if got := l.Do(dir, l.JJ, "log", "--ignore-working-copy", "--no-graph", "-r", "@-", "-T", "commit_id"); got != head {
		t.Errorf("reviewer's offer moved the checkout's parent to %q, want %q", got, head)
	}
}

// A remedy's -R argument preserves a task directory as one literal argument, including spaces,
// both kinds of quote, variable expansion and command substitution. The issue's own working copy
// still expands LEGION_WORKSPACE intentionally. The old double-quoted concatenation either splits
// this path or expands its bytes; neither can satisfy the exact argv assertion.
func TestARemedysWorkingCopyIsOneLiteralShellArgument(t *testing.T) {
	t.Parallel()
	const where = `/work/a space/'single'/"double"/$HOME/$(printf expanded)`
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Phase: phase.Implementing}
	engine := &Engine{cfg: Config{WorkspaceDir: func(string, ghrepo.Repository) string { return where }}}
	for _, tc := range []struct {
		name    string
		branch  string
		engine  *Engine
		expands bool
	}{
		{"task copy", "legion/LEGION-208.b", engine, false},
		{"issue copy", "legion/LEGION-208", engine, true},
		{"no plan rows", "", engine, true},
		{"no configured directory", "legion/LEGION-208.b", &Engine{}, true},
		{"unknown task branch", "legion/LEGION-209.b", engine, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arg := tc.engine.WorkingCopyArg(issue, tc.branch)
			workspace := "/not-the-task-copy"
			if tc.expands {
				workspace = where
				if arg != issueWorkingCopyArg {
					t.Fatalf("WorkingCopyArg = %q, want the intentional expansion %s", arg, issueWorkingCopyArg)
				}
			}
			got := workingCopyShellArgs(t, "jj -R "+arg+" new --no-edit --insert-after @- -m 'carry the pull request'", workspace)
			want := []string{"-R", where, "new", "--no-edit", "--insert-after", "@-", "-m", "carry the pull request"}
			if !slices.Equal(got, want) {
				t.Fatalf("the remedy's shell argv = %q, want %q", got, want)
			}
		})
	}
}
