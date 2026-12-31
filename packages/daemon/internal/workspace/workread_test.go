package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// readWorkOf reads the work of a workspace as the provisioning tests count it: the commits under its
// working copies, bookmarks, tags and its own side heads that origin does not hold, and whether its
// working copy holds a change origin does not hold. snapshotTaskCopies brings the edits of the task
// working copies into the operation log first, so that the read sees them.

const (
	workRevsetPrefix = `(::(`
	workRevsetRoots  = `working_copies() | bookmarks() | tags()`
	originRevset     = `remote_bookmarks(remote=exact:"origin") | remote_tags(remote=exact:"origin")`
	workRevsetFilter = `) ~ ::(` + originRevset + `)) ~ (empty() & description(exact:""))`
)

const sideHeadCandidates = `heads((visible() ~ ::(working_copies() | bookmarks() | remote_bookmarks() | tags())) ~ (empty() & description(exact:"")))`

func workRevsetWith(sideHeads []string) string {
	if len(sideHeads) == 0 {
		return WorkRevset
	}
	return workRevsetPrefix + workRevsetRoots + ` | ` + commitIDs(sideHeads) + workRevsetFilter
}

const workRevset = workRevsetPrefix + workRevsetRoots + workRevsetFilter

const sideHeadCandidates = `heads((visible() ~ ::(working_copies() | bookmarks() | remote_bookmarks() | tags())) ~ (empty() & description(exact:"")))`

func workRevsetWith(sideHeads []string) string {
	if len(sideHeads) == 0 {
		return workRevset
	}
	return workRevsetPrefix + workRevsetRoots + ` | ` + commitIDs(sideHeads) + workRevsetFilter
}

func commitIDs(ids []string) string {
	named := make([]string, len(ids))
	for i, id := range ids {
		named[i] = "commit_id(" + id + ")"
	}
	return strings.Join(named, " | ")
}

type jjRead struct {
	run     func(args ...string) (string, error)
	jj      string
	dir     string
	tempDir string
	global  []string
}

func (r jjRead) command(args ...string) []string {
	return slices.Concat([]string{r.jj}, r.global, args)
}

func (r jjRead) withRevset(verb, revset, template string) (string, error) {
	const alias = "legion_internal_workspace_work()"
	file, err := os.CreateTemp(r.tempDir, "legion-revset-*.toml")
	if err != nil {
		return "", fmt.Errorf("make the file of a jj read's revision set: %w", err)
	}
	defer os.Remove(file.Name())
	_, err = fmt.Fprintf(file, "[revset-aliases]\n%s = %s\n", TOMLString(alias), TOMLString(revset))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", fmt.Errorf("write the file of a jj read's revision set: %w", err)
	}
	return r.run(slices.Concat([]string{r.jj, "--config-file", file.Name()}, r.global, []string{verb, "-R", r.dir, "--ignore-working-copy", "-r", alias, "--no-graph", "-T", template})...)
}

func ownSideHeads(r jjRead) ([]string, error) {
	listed, err := r.run(r.command("log", "-R", r.dir, "--ignore-working-copy", "-r", sideHeadCandidates, "--no-graph", "-T", `commit_id ++ "\n"`)...)
	if err != nil {
		return nil, fmt.Errorf("read the side heads: %w", err)
	}
	candidates := OutputLines(listed)
	for _, id := range candidates {
		if !commitID.MatchString(id) {
			return nil, fmt.Errorf("jj answered %q for a side head, not a commit id", id)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	entries, err := r.withRevset("evolog", commitIDs(candidates), `commit.commit_id() ++ " " ++ operation.id() ++ "\n"`)
	if err != nil {
		return nil, fmt.Errorf("read the operations that made the side heads: %w", err)
	}
	madeBy := map[string]string{}
	for _, line := range OutputLines(entries) {
		id, op, _ := strings.Cut(line, " ")
		if !commitID.MatchString(id) {
			return nil, fmt.Errorf("jj answered %q for a side head's evolution, not a commit id and its operation", line)
		}
		if _, seen := madeBy[id]; !seen {
			if !operationID.MatchString(op) {
				op = ""
			}
			madeBy[id] = op
		}
	}
	var initialImport string
	if slices.ContainsFunc(candidates, func(id string) bool { return madeBy[id] == "" }) {
		imports, err := r.run(r.command("op", "log", "-R", r.dir, "--ignore-working-copy", "--no-graph", "-T", initialGitImportTemplate)...)
		if err != nil {
			return nil, fmt.Errorf("read the initial Git import: %w", err)
		}
		for _, id := range OutputLines(imports) {
			if !operationID.MatchString(id) {
				return nil, fmt.Errorf("jj answered %q for a Git import, not an operation id", id)
			}
			initialImport = id
		}
	}
	var ops []string
	byOp := map[string][]string{}
	for _, id := range candidates {
		op := madeBy[id]
		if op == "" {
			op = initialImport
			if op == "" {
				continue
			}
		}
		if _, seen := byOp[op]; !seen {
			ops = append(ops, op)
		}
		byOp[op] = append(byOp[op], id)
	}
	fetched := map[string]bool{}
	if len(ops) > 0 {
		terms := make([]string, len(ops))
		for i, op := range ops {
			terms[i] = "((" + commitIDs(byOp[op]) + ") & ::at_operation(" + op + ", " + originRevset + "))"
		}
		held, err := r.withRevset("log", strings.Join(terms, " | "), `commit_id ++ "\n"`)
		if err != nil {
			return nil, fmt.Errorf("read which side heads origin held at their creating operations: %w", err)
		}
		for _, id := range OutputLines(held) {
			fetched[id] = true
		}
	}
	var own []string
	for _, id := range candidates {
		if !fetched[id] {
			own = append(own, id)
		}
	}
	return own, nil
}

func readWorkOf(run func(args ...string) (string, error), jj, dir, tempDir string) (head string, changed bool, work []string, err error) {
	r := jjRead{run: run, jj: jj, dir: dir, tempDir: tempDir}
	head, changed, listed, work, err := readWork(r)
	if err != nil || len(work) == 0 {
		return head, changed, work, err
	}
	located, err := layoutWorkspace(dir)
	if err != nil {
		return "", false, nil, err
	}
	git := readGit(run, located.Clone)
	tags, err := originTagHeads(r)
	if err != nil {
		return "", false, nil, err
	}
	origin := slices.Concat([]string{"--remotes=origin"}, tags)
	if work, err = lessGitReaches(r, git, listed, work, origin); err != nil {
		return "", false, nil, err
	}
	if err := historyWhole(git, located.Clone, work, origin); err != nil {
		return "", false, nil, err
	}
	return head, changed, work, nil
}

func gitReadOptions(clone string) []string {
	return []string{"--no-pager", "--no-lazy-fetch", "--no-replace-objects", "--shallow-file", "",
		"--git-dir=" + filepath.Join(clone, ".git"),
		"-c", "log.showSignature=false", "-c", "core.fsmonitor=false", "-c", "core.commitGraph=false"}
}

func readGit(run func(args ...string) (string, error), clone string) func(args ...string) (string, error) {
	return func(args ...string) (string, error) {
		return run(slices.Concat([]string{"git"}, gitReadOptions(clone), args)...)
	}
}

func originTagHeads(r jjRead) ([]string, error) {
	tags, err := r.run(r.command("log", "-R", r.dir, "--ignore-working-copy", "-r", `remote_tags(remote=exact:"origin")`, "--no-graph", "-T", `commit_id ++ "\n"`)...)
	if err != nil {
		return nil, fmt.Errorf("read origin's tags: %w", err)
	}
	return OutputLines(tags), nil
}

func lessGitReaches(r jjRead, git func(args ...string) (string, error), revset string, listed, origin []string) ([]string, error) {
	answered, err := r.withRevset("log", "heads("+revset+")", `commit_id ++ "\n"`)
	if err != nil {
		return nil, fmt.Errorf("read the heads of the work: %w", err)
	}
	heads := OutputLines(answered)
	if len(heads) == 0 || slices.ContainsFunc(heads, func(id string) bool { return !slices.Contains(listed, id) }) {
		return nil, fmt.Errorf("jj answered %q as the heads of the %d commits of work it listed, which are not commits of that work", heads, len(listed))
	}
	unreached, err := git(slices.Concat([]string{"rev-list"}, heads, []string{"--not"}, origin)...)
	if err != nil {
		return nil, fmt.Errorf("read which of the work origin's refs reach in Git: %w", err)
	}
	kept := make(map[string]bool)
	for _, id := range OutputLines(unreached) {
		kept[id] = true
	}
	return slices.DeleteFunc(listed, func(id string) bool { return !kept[id] }), nil
}

func historyWhole(git func(args ...string) (string, error), clone string, work, origin []string) error {
	if len(work) == 0 {
		return nil
	}
	if _, err := os.Lstat(filepath.Join(clone, ".git", "shallow")); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if _, err := git(slices.Concat([]string{"rev-list", "--quiet"}, origin)...); err != nil {
		return fmt.Errorf("the clone %s is shallow and its Git lacks part of the history origin's refs reach, so whether origin holds the %d commits of work the read lists cannot be read; `git fetch --unshallow origin` in the clone fetches that history: %w", clone, len(work), err)
	}
	return nil
}

func readWork(r jjRead) (head string, changed bool, listed string, work []string, err error) {
	at, err := r.run(r.command("log", "-R", r.dir, "-r", "@", "--no-graph", "-T", `commit_id ++ " " ++ empty`)...)
	if err != nil {
		return "", false, "", nil, err
	}
	head, empty, _ := strings.Cut(at, " ")
	if head == "" || (empty != "true" && empty != "false") {
		return "", false, "", nil, fmt.Errorf("jj answered %q for the working copy, not its commit and whether it is empty", at)
	}
	changed = empty == "false"
	if changed {
		held := "::(" + originRevset + ")"
		published, err := r.run(r.command("log", "-R", r.dir, "--ignore-working-copy", "-r", "@ & ("+held+")", "--no-graph", "-T", "commit_id")...)
		if err != nil {
			return "", false, "", nil, fmt.Errorf("read whether origin holds the working copy: %w", err)
		}
		changed = published != head
	}
	sideHeads, err := ownSideHeads(r)
	if err != nil {
		return "", false, "", nil, err
	}
	listed = workRevsetWith(sideHeads)
	out, err := r.withRevset("log", listed, `commit_id ++ "\n"`)
	if err != nil {
		return "", false, "", nil, err
	}
	return head, changed, listed, OutputLines(out), nil
}

func snapshotTaskCopies(run func(dir string, args ...string) (string, error), jj, dir, issue string) error {
	command := func(args ...string) []string {
		return append([]string{jj}, args...)
	}
	listed, err := run(dir, command("workspace", "list", "-R", dir, "--ignore-working-copy", "-T", `name ++ "\n"`)...)
	if err != nil {
		return err
	}
	prefix := strings.ToLower(issue) + "."
	for _, name := range OutputLines(listed) {
		part, ok := strings.CutPrefix(name, prefix)
		if !ok {
			continue
		}
		branch := claim.TaskBranch(issue, part)
		taskDir, err := TaskDir(dir, branch)
		if err != nil || filepath.Base(taskDir) != name {
			continue
		}
		if _, err := os.Lstat(taskDir); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return fmt.Errorf("the working copy of %s: %w", branch, err)
		}
		unlock, err := tryLockTaskCopy(taskDir)
		if err != nil {
			return err
		}
		_, err = run(taskDir, command("log", "-R", taskDir, "-r", "@", "--no-graph", "-T", "commit_id")...)
		unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

func tryLockTaskCopy(dir string) (func(), error) {
	file, err := openTaskCopyLock(dir)
	if err != nil {
		return nil, fmt.Errorf("open the lock of the working copy %s, without which no snapshot of it runs: %w", dir, err)
	}
	took, err := tryFlock(file)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !took {
		path := file.Name()
		_ = file.Close()
		return nil, fmt.Errorf("the working copy %s is locked (a flock of %s is held by another holder); refusing to snapshot it", dir, path)
	}
	return func() { unlockTaskCopy(file) }, nil
}
