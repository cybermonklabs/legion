package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const WorkRevset = workRevsetPrefix + workRevsetRoots + workRevsetFilter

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

const initialGitImportTemplate = `if(description == "import git refs" && attributes.contains(" git init --colocate ") && stringify(parents.map(|p| p.description()).join(",")) == "add workspace 'default'" && stringify(parents.map(|p| p.parents().map(|g| g.root()).join(",")).join(",")) == "true", id ++ "\n")`

func ownSideHeads(r jjRead, mergedHeads []string) ([]string, error) {
	listed, err := r.run(r.command("log", "-R", r.dir, "--ignore-working-copy", "-r", lessMerged(sideHeadCandidates, mergedHeads), "--no-graph", "-T", `commit_id ++ "\n"`)...)
	if err != nil {
		return nil, fmt.Errorf("read the side heads: %w", err)
	}
	candidates := OutputLines(listed)
	for _, id := range candidates {
		if !commitid.Valid(id) {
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
		if !commitid.Valid(id) {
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

func lessMerged(revset string, mergedHeads []string) string {
	if len(mergedHeads) == 0 {
		return revset
	}
	return "(" + revset + ") ~ " + mergedAncestry(mergedHeads)
}

func mergedAncestry(mergedHeads []string) string {
	named := make([]string, len(mergedHeads))
	for i, head := range mergedHeads {
		named[i] = "present(commit_id(" + head + "))"
	}
	return "::(" + strings.Join(named, " | ") + ")"
}

func CheckMergedHeads(mergedHeads []string) error {
	for _, head := range mergedHeads {
		if !commitid.Valid(head) {
			return fmt.Errorf("the merged head %q is not a commit id: the read takes the final head of each merged pull request as a whole commit id, %s", head, commitid.Words)
		}
	}
	return nil
}

// MatchingMergedHeads returns the merged heads that are in the object format of head, the only
// ones that head's repository can hold. Where head is no whole commit id, it returns heads itself.
func MatchingMergedHeads(heads []string, head string) []string {
	format := commitid.FormatName(head)
	if format == "" {
		return heads
	}
	var matching []string
	for _, candidate := range heads {
		if commitid.FormatName(candidate) == format {
			matching = append(matching, candidate)
		}
	}
	return matching
}

func leftBehindRevset(mergedHead string) string {
	return fmt.Sprintf(`(::@ ~ (::(bookmarks() | remote_bookmarks() | tags() | (working_copies() ~ @)) | %s)) ~ (empty() & description(exact:""))`, mergedAncestry([]string{mergedHead}))
}

func ReadWork(run func(args ...string) (string, error), jj, dir, tempDir string, mergedHeads []string, global ...string) (head string, changed bool, work []string, err error) {
	r := jjRead{run: run, jj: jj, dir: dir, tempDir: tempDir, global: global}
	head, changed, listed, work, err := readOrdinaryWork(r, "", mergedHeads)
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
	held, err := heldHeads(git, MatchingMergedHeads(mergedHeads, head))
	if err != nil {
		return "", false, nil, err
	}
	origin := slices.Concat([]string{"--remotes=origin"}, tags, held)
	if work, err = lessGitReaches(r, git, listed, work, origin); err != nil {
		return "", false, nil, err
	}
	if err := historyWhole(git, located.Clone, work, origin); err != nil {
		return "", false, nil, err
	}
	return head, changed, work, nil
}

func ReadReleaseWork(run func(args ...string) (string, error), jj, dir, attribution string, mergedHeads []string) (changed bool, count int, err error) {
	_, changed, _, work, err := readOrdinaryWork(jjRead{run: run, jj: jj, dir: dir}, attribution, mergedHeads)
	return changed, len(work), err
}

func readOrdinaryWork(r jjRead, attribution string, mergedHeads []string) (string, bool, string, []string, error) {
	return readWork(r, func(heads []string) (string, error) {
		sideHeads, err := ownSideHeads(r, heads)
		if err != nil {
			return "", err
		}
		ordinary := workRevsetWith(sideHeads)
		if attribution == "" {
			return ordinary, nil
		}
		return "(" + ordinary + ") | ((" + attribution + `) ~ ::(` + originRevset + `) ~ root() ~ (empty() & description(exact:"")))`, nil
	}, mergedHeads)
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

func heldHeads(git func(args ...string) (string, error), mergedHeads []string) ([]string, error) {
	if len(mergedHeads) == 0 {
		return nil, nil
	}
	held, err := git(append([]string{"rev-list", "--no-walk", "--ignore-missing"}, mergedHeads...)...)
	if err != nil {
		return nil, fmt.Errorf("read which merged heads Git holds: %w", err)
	}
	return OutputLines(held), nil
}

func readWork(r jjRead, revset func([]string) (string, error), mergedHeads []string) (head string, changed bool, listed string, work []string, err error) {
	if err := CheckMergedHeads(mergedHeads); err != nil {
		return "", false, "", nil, err
	}
	at, err := r.run(r.command("log", "-R", r.dir, "-r", "@", "--no-graph", "-T", `commit_id ++ " " ++ empty`)...)
	if err != nil {
		return "", false, "", nil, err
	}
	head, empty, _ := strings.Cut(at, " ")
	if head == "" || (empty != "true" && empty != "false") {
		return "", false, "", nil, fmt.Errorf("jj answered %q for the working copy, not its commit and whether it is empty", at)
	}
	mergedHeads = MatchingMergedHeads(mergedHeads, head)
	changed = empty == "false"
	if changed {
		held := "::(" + originRevset + ")"
		if len(mergedHeads) > 0 {
			held += " | " + mergedAncestry(mergedHeads)
		}
		published, err := r.run(r.command("log", "-R", r.dir, "--ignore-working-copy", "-r", "@ & ("+held+")", "--no-graph", "-T", "commit_id")...)
		if err != nil {
			return "", false, "", nil, fmt.Errorf("read whether origin or a supplied head holds the working copy: %w", err)
		}
		changed = published != head
	}
	counted, err := revset(mergedHeads)
	if err != nil {
		return "", false, "", nil, err
	}
	listed = lessMerged(counted, mergedHeads)
	out, err := r.withRevset("log", listed, `commit_id ++ "\n"`)
	if err != nil {
		return "", false, "", nil, err
	}
	work = OutputLines(out)
	held, err := originHeldRefs(r, listed, work)
	if err != nil {
		return "", false, "", nil, err
	}
	if len(held) == 0 {
		return head, changed, listed, work, nil
	}
	listed = "(" + listed + ") ~ ::(" + commitIDs(held) + ")"
	if out, err = r.withRevset("log", listed, `commit_id ++ "\n"`); err != nil {
		return "", false, "", nil, err
	}
	return head, changed, listed, OutputLines(out), nil
}

// originHeldRefs returns the commits of the work that a local tag or bookmark points at and that a
// branch or tag of origin points at too: origin holds each of them and its history. jj records no
// origin for a tag or branch that plain Git fetched, so the read asks origin for its refs and
// compares object ids. Where origin does not answer, it returns none, and the clone's refs decide.
func originHeldRefs(r jjRead, listed string, work []string) ([]string, error) {
	if len(work) == 0 {
		return nil, nil
	}
	answered, err := r.withRevset("log", "(tags() | bookmarks()) & ("+listed+")", `commit_id ++ "\n"`)
	if err != nil {
		return nil, fmt.Errorf("read the commits of the work that local tags and bookmarks point at: %w", err)
	}
	pointed := OutputLines(answered)
	if len(pointed) == 0 {
		return nil, nil
	}
	located, err := layoutWorkspace(r.dir)
	if err != nil {
		return nil, nil
	}
	refs, err := readGit(r.run, located.Clone)("ls-remote", "--heads", "--tags", "origin")
	if err != nil {
		return nil, nil
	}
	objects := make(map[string]bool)
	for _, line := range OutputLines(refs) {
		object, _, _ := strings.Cut(line, "\t")
		objects[object] = true
	}
	return slices.DeleteFunc(pointed, func(id string) bool { return !objects[id] }), nil
}

func SnapshotTaskWorkingCopies(run func(dir string, args ...string) (string, error), jj, dir, issue string, guard func(dir string) error, global ...string) error {
	command := func(args ...string) []string {
		return append(append([]string{jj}, global...), args...)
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
		if guard != nil {
			if err := guard(taskDir); err != nil {
				return err
			}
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
