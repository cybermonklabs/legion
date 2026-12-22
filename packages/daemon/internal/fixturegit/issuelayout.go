package fixturegit

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// IssueLayout is one issue's jj layout as Legion's provisioning leaves it on a pod's disk
// (workspace.Provision), for a test that runs a line a role runs there: a bare origin (Origin),
// a git seed that pushes to it (Seed), the repository's shared clone (Clone), colocated, holding
// no file and keeping the commits a fetch leaves unreachable (git.abandon-unreachable-commits
// false, as provisioning sets it), and the issue's working copy (Issue), a jj workspace of that
// clone on the issue's branch, checked out whole. The clone and the working copy stand where
// workspace.Location puts them under a state directory, repos/github.com/<owner>/<name> and
// workspaces/<owner>/<name>/<dir>, so a task's working copy lies beside the issue's (Beside).
// Every command runs under fixtureenv.Isolated with the compiled jj (CompiledJJ) first on PATH,
// and JJ is that jj's path, for a caller's own commands: exec.Command looks argv[0] up on the test
// process's PATH, where a machine's own wrapper of jj may stand first.
type IssueLayout struct {
	JJ                               string
	Root, Origin, Seed, Clone, Issue string
	runner                           Runner
	tb                               testing.TB
}

// NewIssueLayout makes an IssueLayout under a temporary directory of tb's: origin's main holds
// base.txt, and branch, the issue's branch, stands at main on origin, as the daemon makes an
// issue's branch before any role of the issue starts; dir is the name of the issue's working copy's
// directory, and of its jj workspace.
func NewIssueLayout(tb testing.TB, branch, dir string) *IssueLayout {
	tb.Helper()
	root := tb.TempDir()
	jj := CompiledJJ(tb)
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		tb.Fatal(err)
	}
	if err := os.Symlink(jj, filepath.Join(bin, "jj")); err != nil {
		tb.Fatal(err)
	}
	state := filepath.Join(root, "state")
	l := &IssueLayout{JJ: jj, Root: root, Origin: filepath.Join(root, "origin.git"), Seed: filepath.Join(root, "seed"),
		Clone: filepath.Join(state, "repos", "github.com", "acme", "widgets"),
		Issue: filepath.Join(state, "workspaces", "acme", "widgets", dir), tb: tb}
	l.runner = Isolated(tb, filepath.Join(root, "home")).With("PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"))
	run := l.runner
	run.Run(root, InitBare(l.Origin, "main")...)
	run.Run(root, InitWorkTree(l.Seed, "main")...)
	run.Run(l.Seed, "git", "remote", "add", "origin", l.Origin)
	base := l.Commit("", map[string]string{"base.txt": "base\n"}, "base")
	l.Push(base, "main")
	l.Push(base, branch)
	for _, made := range []string{filepath.Dir(l.Clone), filepath.Dir(l.Issue)} {
		if err := os.MkdirAll(made, 0o755); err != nil {
			tb.Fatal(err)
		}
	}
	run.Run(filepath.Dir(l.Clone), jj, "git", "clone", "--colocate", l.Origin, l.Clone)
	run.Run(l.Clone, jj, "sparse", "set", "--clear", "-R", l.Clone)
	run.Run(l.Clone, jj, "config", "set", "--repo", "git.abandon-unreachable-commits", "false", "-R", l.Clone)
	run.Run(l.Clone, jj, "bookmark", "track", branch+"@origin", "--ignore-working-copy", "-R", l.Clone)
	run.Run(l.Clone, jj, "workspace", "add", l.Issue, "--name", dir, "-r", branch, "--sparse-patterns", "empty", "-R", l.Clone)
	run.Run(l.Issue, jj, "sparse", "reset", "-R", l.Issue)
	return l
}

// Commit commits files in the seed on top of origin's branch from, or on top of the seed's own
// commit where from is "", and answers the commit, which Push sends.
func (l *IssueLayout) Commit(from string, files map[string]string, message string) string {
	l.tb.Helper()
	if from != "" {
		l.runner.Run(l.Seed, "git", "fetch", "--quiet", "origin", from)
		l.runner.Run(l.Seed, "git", "checkout", "--quiet", "--detach", "FETCH_HEAD")
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(l.Seed, name), []byte(content), 0o644); err != nil {
			l.tb.Fatal(err)
		}
		l.runner.Run(l.Seed, "git", "add", name)
	}
	l.runner.Run(l.Seed, "git", "commit", "--quiet", "-m", message)
	return l.runner.Run(l.Seed, "git", "rev-parse", "HEAD")
}

// Push moves branch on origin to the seed's commit, wherever it stood, and answers the commit.
func (l *IssueLayout) Push(commit, branch string) string {
	l.tb.Helper()
	l.runner.Run(l.Seed, "git", "push", "--quiet", "--force", "origin", commit+":refs/heads/"+branch)
	return commit
}

// SquashMerge merges origin's branch into origin's base as GitHub's squash merge writes it, one
// commit on the base holding the branch's changes, and then moves the branch to that commit, as the
// daemon moves an issue's branch after its merge; it answers the commit.
func (l *IssueLayout) SquashMerge(branch, base string) string {
	l.tb.Helper()
	l.runner.Run(l.Seed, "git", "fetch", "--quiet", "origin", branch)
	merged := l.runner.Run(l.Seed, "git", "rev-parse", "FETCH_HEAD")
	l.runner.Run(l.Seed, "git", "fetch", "--quiet", "origin", base)
	l.runner.Run(l.Seed, "git", "checkout", "--quiet", "--detach", "FETCH_HEAD")
	l.runner.Run(l.Seed, "git", "merge", "--quiet", "--squash", merged)
	l.runner.Run(l.Seed, "git", "commit", "--quiet", "-m", "the squash merge of "+branch)
	head := l.runner.Run(l.Seed, "git", "rev-parse", "HEAD")
	l.Push(head, base)
	return l.Push(head, branch)
}

// Head is the commit origin's branch stands at.
func (l *IssueLayout) Head(branch string) string {
	l.tb.Helper()
	return l.runner.Run(l.Origin, "git", "rev-parse", "refs/heads/"+branch)
}

// Beside is the directory named name beside the issue's working copy, where a task's working copy
// lies (workspace.TaskDir).
func (l *IssueLayout) Beside(name string) string { return filepath.Join(filepath.Dir(l.Issue), name) }

// Do runs argv in dir under the layout's environment, failing the test on an error, and answers
// its standard output, trimmed.
func (l *IssueLayout) Do(dir string, argv ...string) string {
	l.tb.Helper()
	return strings.TrimSpace(l.runner.Out(dir, argv...))
}

// Shell runs line as a role's shell runs a command its task gives it: `sh -c` in the layout's
// root, which is no working copy, so a line that needs one goes there itself, under the layout's
// environment with LEGION_WORKSPACE naming the issue's working copy, as a role's environment names
// it. It answers what the line printed and its error, failing nothing itself.
func (l *IssueLayout) Shell(line string) (string, error) {
	l.tb.Helper()
	cmd := exec.Command("sh", "-c", line)
	cmd.Dir = l.Root
	cmd.Env = append(append([]string(nil), l.runner.Env...), "LEGION_WORKSPACE="+l.Issue)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
