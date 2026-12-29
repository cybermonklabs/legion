package fixturegit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type IssueLayout struct {
	JJ                               string
	Root, Origin, Seed, Clone, Issue string
	runner                           Runner
	tb                               testing.TB
}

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

func (l *IssueLayout) Push(commit, branch string) string {
	l.tb.Helper()
	l.runner.Run(l.Seed, "git", "push", "--quiet", "--force", "origin", commit+":refs/heads/"+branch)
	return commit
}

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

func (l *IssueLayout) Head(branch string) string {
	l.tb.Helper()
	return l.runner.Run(l.Origin, "git", "rev-parse", "refs/heads/"+branch)
}

func (l *IssueLayout) Beside(name string) string { return filepath.Join(filepath.Dir(l.Issue), name) }

func (l *IssueLayout) Do(dir string, argv ...string) string {
	l.tb.Helper()
	return strings.TrimSpace(l.runner.Out(dir, argv...))
}

func (l *IssueLayout) Shell(line string) (string, error) {
	l.tb.Helper()
	return l.runner.With("LEGION_WORKSPACE="+l.Issue).Try(l.Root, "sh", "-c", line)
}
