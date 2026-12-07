package collect

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// SelectionGit answers the git questions a capacity selection asks of one clone
// (selection.Repository): it reads the clone as every command of a collection does, with no
// transport and lazy fetching off, so a commit the clone lacks is an answer and never a fetch. The
// only objects it writes are the ones a selection prepares locally: a merge's tree (git merge-tree
// --write-tree), a model commit with a fixed identity (git commit-tree), and a copy's reversed base
// (git apply --cached --reverse in an index of its own under the process's temporary directory).
type SelectionGit struct {
	ctx   context.Context
	clone *gitClone
}

// NewSelectionGit is the selection's git over the clone in dir, each command bounded by ctx and
// run under the collector's memory guard.
func NewSelectionGit(ctx context.Context, dir string) *SelectionGit {
	return &SelectionGit{ctx: ctx, clone: &gitClone{dir: dir, guard: &gitGuard{limit: DefaultMemoryCap}}}
}

// selectionIdentity is the author and committer of every commit a selection prepares, so one
// preparation makes one commit.
var selectionIdentity = []string{"GIT_AUTHOR_NAME=legion-sim", "GIT_AUTHOR_EMAIL=legion-sim@example.invalid",
	"GIT_COMMITTER_NAME=legion-sim", "GIT_COMMITTER_EMAIL=legion-sim@example.invalid"}

func (g *SelectionGit) run(stdin []byte, env []string, args ...string) gitRun {
	cmd := g.clone.command(args...)
	cmd.Env = append(cmd.Env, env...)
	return g.clone.guard.run(g.ctx, cmd, gitReadTime, stdin, false)
}

func gitFailure(args []string, run gitRun) error {
	if run.err != nil {
		return fmt.Errorf("git %s: %w", strings.Join(args, " "), run.err)
	}
	if run.killed != "" {
		return fmt.Errorf("git %s was killed: %s", strings.Join(args, " "), run.killed)
	}
	return fmt.Errorf("`git %s` exited %d: %s", strings.Join(args, " "), run.code, stderrSummary(run.stderr))
}

// answered says whether a run exited by itself, 0 or not: an exit code is an answer, a kill or a
// failure to start is not.
func answered(run gitRun) bool { return run.err == nil && run.killed == "" && run.code >= 0 }

func (g *SelectionGit) out(args ...string) (string, error) {
	run := g.run(nil, nil, args...)
	if !run.ok() {
		return "", gitFailure(args, run)
	}
	return strings.TrimSpace(string(run.stdout)), nil
}

// HasCommit says whether the clone holds commit.
func (g *SelectionGit) HasCommit(commit string) (bool, error) {
	args := []string{"cat-file", "-e", commit + "^{commit}"}
	run := g.run(nil, nil, args...)
	if !answered(run) {
		return false, gitFailure(args, run)
	}
	return run.code == 0, nil
}

// Parents is commit's parents in order.
func (g *SelectionGit) Parents(commit string) ([]string, error) {
	line, err := g.out("rev-list", "--parents", "-n", "1", commit)
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(line)
	if len(fields) == 0 || fields[0] != commit {
		return nil, fmt.Errorf("git rev-list --parents names no %s", commit)
	}
	return fields[1:], nil
}

// branchRef is the clone's ref of a branch: its remote-tracking ref, else its own.
func (g *SelectionGit) branchRef(branch string) (string, error) {
	for _, ref := range []string{"refs/remotes/origin/" + branch, "refs/heads/" + branch} {
		run := g.run(nil, nil, "rev-parse", "--verify", "-q", ref+"^{commit}")
		if run.ok() {
			return ref, nil
		}
	}
	return "", fmt.Errorf("the clone holds no branch %s", branch)
}

// OnFirstParents says whether commit is on the first-parent history of the branch's tip.
func (g *SelectionGit) OnFirstParents(branch, commit string) (bool, error) {
	ref, err := g.branchRef(branch)
	if err != nil {
		return false, err
	}
	history, err := g.out("rev-list", "--first-parent", ref)
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(history, "\n") {
		if line == commit {
			return true, nil
		}
	}
	return false, nil
}

// MergeBase is the merge base of a and b, and false where they have none. A branch name is read
// as the clone's ref of that branch.
func (g *SelectionGit) MergeBase(a, b string) (string, bool, error) {
	if !isWholeCommit(b) {
		ref, err := g.branchRef(b)
		if err != nil {
			return "", false, err
		}
		b = ref
	}
	args := []string{"merge-base", a, b}
	run := g.run(nil, nil, args...)
	switch {
	case run.ok():
		return strings.TrimSpace(string(run.stdout)), true, nil
	case answered(run) && run.code == 1:
		return "", false, nil
	}
	return "", false, gitFailure(args, run)
}

// MergeTree is the tree git merge-tree --write-tree writes for head merged onto base, and whether
// the merge is clean: exit 1 is a conflict, which writes a tree too.
func (g *SelectionGit) MergeTree(base, head string) (string, bool, error) {
	args := []string{"merge-tree", "--write-tree", "--no-messages", base, head}
	run := g.run(nil, nil, args...)
	if !answered(run) || run.code > 1 {
		return "", false, gitFailure(args, run)
	}
	tree, _, _ := strings.Cut(string(run.stdout), "\n")
	tree = strings.TrimSpace(tree)
	if !isWholeCommit(tree) {
		return "", false, fmt.Errorf("git merge-tree wrote no tree: %q", tree)
	}
	return tree, run.code == 0, nil
}

// Tree is commit's tree.
func (g *SelectionGit) Tree(commit string) (string, error) {
	return g.out("rev-parse", "--verify", commit+"^{tree}")
}

// Blob is the blob at path in a tree or commit, and false where it holds none.
func (g *SelectionGit) Blob(treeish, path string) (string, bool, error) {
	args := []string{"rev-parse", "--verify", "-q", treeish + ":" + path}
	run := g.run(nil, nil, args...)
	switch {
	case run.ok():
		return strings.TrimSpace(string(run.stdout)), true, nil
	case answered(run):
		return "", false, nil
	}
	return "", false, gitFailure(args, run)
}

// Contents is a blob's bytes.
func (g *SelectionGit) Contents(blob string) ([]byte, error) {
	args := []string{"cat-file", "blob", blob}
	run := g.run(nil, nil, args...)
	if !run.ok() {
		return nil, gitFailure(args, run)
	}
	return run.stdout, nil
}

// ListTree is the blob of each file directly in dir (a path ending in "/") of a tree or commit,
// by its path, as git ls-tree lists them: a subdirectory is no file. It answers false where the
// clone holds no such tree or commit.
func (g *SelectionGit) ListTree(treeish, dir string) (map[string]string, bool, error) {
	args := []string{"rev-parse", "--verify", "-q", treeish + "^{tree}"}
	run := g.run(nil, nil, args...)
	switch {
	case answered(run) && run.code != 0:
		return nil, false, nil
	case !run.ok():
		return nil, false, gitFailure(args, run)
	}
	args = []string{"ls-tree", "-z", treeish, "--", dir}
	run = g.run(nil, nil, args...)
	if !run.ok() {
		return nil, false, gitFailure(args, run)
	}
	files := map[string]string{}
	for _, entry := range strings.Split(string(run.stdout), "\x00") {
		if entry == "" {
			continue
		}
		meta, path, separated := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !separated || len(fields) != 3 {
			return nil, false, fmt.Errorf("git ls-tree listed %q, which is no entry", entry)
		}
		if fields[1] == "blob" {
			files[path] = fields[2]
		}
	}
	return files, true, nil
}

// ChangedPaths is git diff --no-renames --name-only from..to: a rename is its old path and its new.
func (g *SelectionGit) ChangedPaths(from, to string) ([]string, error) {
	args := []string{"diff", "--no-renames", "--name-only", "-z", from, to}
	run := g.run(nil, nil, args...)
	if !run.ok() {
		return nil, gitFailure(args, run)
	}
	paths := []string{}
	for _, path := range strings.Split(string(run.stdout), "\x00") {
		if path != "" {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

// FirstParents is the branch's first-parent commits from since, inclusive, through the last one
// dated at or before until, oldest first: a superset of the tips in force then, since a commit
// lands after its committer date.
func (g *SelectionGit) FirstParents(branch, since string, until time.Time) ([]string, error) {
	ref, err := g.branchRef(branch)
	if err != nil {
		return nil, err
	}
	list, err := g.out("rev-list", "--first-parent", "--reverse", "--before="+strconv.FormatInt(until.Unix(), 10), ref, "^"+since)
	if err != nil {
		return nil, err
	}
	commits := []string{since}
	for _, line := range strings.Split(list, "\n") {
		if line != "" {
			commits = append(commits, line)
		}
	}
	return commits, nil
}

// CommitTree commits tree with parents and the message under the fixed identity at the time, so
// one preparation makes one commit.
func (g *SelectionGit) CommitTree(tree string, parents []string, message string, at time.Time) (string, error) {
	args := []string{"commit-tree", tree}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	args = append(args, "-m", message)
	date := fmt.Sprintf("@%d +0000", at.Unix())
	env := append([]string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}, selectionIdentity...)
	run := g.run(nil, env, args...)
	if !run.ok() {
		return "", gitFailure(args, run)
	}
	return strings.TrimSpace(string(run.stdout)), nil
}

// ReverseApply commits onto with the change from..to taken back out of it, in an index of its own,
// and false where the change does not apply in reverse.
func (g *SelectionGit) ReverseApply(onto, from, to, message string, at time.Time) (string, bool, error) {
	scratch, err := os.MkdirTemp("", "selection-index-")
	if err != nil {
		return "", false, err
	}
	defer os.RemoveAll(scratch)
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(scratch, "index")}
	if run := g.run(nil, index, "read-tree", onto); !run.ok() {
		return "", false, gitFailure([]string{"read-tree", onto}, run)
	}
	diffArgs := []string{"diff", "--binary", "--no-renames", from, to}
	diff := g.run(nil, nil, diffArgs...)
	if !diff.ok() {
		return "", false, gitFailure(diffArgs, diff)
	}
	apply := g.run(diff.stdout, index, "apply", "--cached", "--reverse")
	if !answered(apply) {
		return "", false, gitFailure([]string{"apply", "--cached", "--reverse"}, apply)
	}
	if apply.code != 0 {
		return "", false, nil
	}
	write := g.run(nil, index, "write-tree")
	if !write.ok() {
		return "", false, gitFailure([]string{"write-tree"}, write)
	}
	commit, err := g.CommitTree(strings.TrimSpace(string(write.stdout)), []string{onto}, message, at)
	if err != nil {
		return "", false, err
	}
	return commit, true, nil
}

func isWholeCommit(sha string) bool {
	if len(sha) != 40 {
		return false
	}
	for i := range len(sha) {
		if c := sha[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
