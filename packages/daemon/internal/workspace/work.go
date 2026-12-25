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

const WorkRevset = workRevsetPrefix + workRevsetRoots + workRevsetFilter

const (
	workRevsetPrefix = `(::(`
	workRevsetRoots  = `working_copies() | bookmarks() | tags()`
	originRevset     = `remote_bookmarks(remote=exact:"origin") | remote_tags(remote=exact:"origin")`
	workCommitFilter = ` ~ (empty() & description(exact:""))`
	originAncestry   = `::(` + originRevset + `)`
	workRevsetFilter = `) ~ ` + originAncestry + `)` + workCommitFilter
)

const sideHeadCandidates = `heads((visible() ~ ::(working_copies() | bookmarks() | remote_bookmarks() | tags())) ~ (empty() & description(exact:"")))`

func workRevsetWith(sideHeads []string, liveOrigin bool) string {
	roots := workRevsetRoots
	if len(sideHeads) > 0 {
		roots += ` | ` + commitIDs(sideHeads)
	}
	if liveOrigin {
		return `::(` + roots + ` | ` + originRevset + `)` + workCommitFilter
	}
	return workRevsetPrefix + roots + workRevsetFilter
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

func ownSideHeads(r jjRead, mergedHeads []string) ([]string, error) {
	listed, err := r.run(r.command("log", "-R", r.dir, "--ignore-working-copy", "-r", lessMerged(sideHeadCandidates, mergedHeads), "--no-graph", "-T", `commit_id ++ "\n"`)...)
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
		imports, err := r.run(r.command("op", "log", "-R", r.dir, "--ignore-working-copy", "--no-graph", "-T", `if(description == "import git refs" && attributes.contains(" git init --colocate ") && stringify(parents.map(|p| p.description()).join(",")) == "add workspace 'default'" && stringify(parents.map(|p| p.parents().map(|g| g.root()).join(",")).join(",")) == "true", id ++ "\n")`)...)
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

func ordinaryWorkRevset(r jjRead, mergedHeads []string, liveOrigin bool) (string, error) {
	sideHeads, err := ownSideHeads(r, mergedHeads)
	if err != nil {
		return "", err
	}
	return workRevsetWith(sideHeads, liveOrigin), nil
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
		if !commitID.MatchString(head) {
			return fmt.Errorf("the merged head %q is not a commit id: the read takes the final head of each merged pull request as a whole commit id, 40 lowercase hexadecimal digits", head)
		}
	}
	return nil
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
	held, err := heldHeads(git, mergedHeads)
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
	return readWork(r, func() (string, error) {
		ordinary, err := ordinaryWorkRevset(r, mergedHeads, false)
		if err != nil {
			return "", err
		}
		if attribution == "" {
			return ordinary, nil
		}
		return "(" + ordinary + ") | ((" + attribution + `) ~ ::(` + originRevset + `) ~ root() ~ (empty() & description(exact:"")))`, nil
	}, mergedHeads, originAncestry)
}

const allWorkRevset = `(all() ~ ::(remote_bookmarks(remote=exact:"origin") | remote_tags(remote=exact:"origin"))) & (~empty() | ~description(exact:""))`

func ReadAllWork(run func(args ...string) (string, error), jj, dir, tempDir string, mergedHeads []string, global ...string) (head string, changed bool, work []string, err error) {
	r := jjRead{run: run, jj: jj, dir: dir, tempDir: tempDir, global: global}
	head, changed, listed, work, err := readWork(r, func() (string, error) {
		return allWorkRevset, nil
	}, mergedHeads, originAncestry)
	if err != nil {
		return "", false, nil, err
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
	stashes, err := stashReflog(git)
	if err != nil {
		return "", false, nil, err
	}
	held, err := heldHeads(git, mergedHeads)
	if err != nil {
		return "", false, nil, err
	}
	origin := slices.Concat([]string{"--remotes=origin"}, tags, held)
	if len(work) > 0 {
		if work, err = lessGitReaches(r, git, listed, work, origin); err != nil {
			return "", false, nil, err
		}
	}
	args := slices.Concat([]string{"rev-list", "--exclude=refs/jj/*", "--all"}, stashes, []string{"--not"}, origin)
	refs, err := git(args...)
	if err != nil {
		return "", false, nil, fmt.Errorf("read Git refs: %w", err)
	}
	work, err = appendGitRefWork(git, work, OutputLines(refs))
	if err != nil {
		return "", false, nil, err
	}
	if err := historyWhole(git, located.Clone, work, origin); err != nil {
		return "", false, nil, err
	}
	return head, changed, work, nil
}

func ReadWorkWithOrigin(run func(input []byte, args ...string) (string, error), jj, dir, tempDir string, allHeads bool, mergedHeads, originTips []string, heldLimit int, global ...string) (head string, changed bool, work, held []string, err error) {
	command := func(args ...string) (string, error) { return run(nil, args...) }
	if originTips == nil {
		read := ReadWork
		if allHeads {
			read = ReadAllWork
		}
		head, changed, work, err = read(command, jj, dir, tempDir, mergedHeads, global...)
		return head, changed, work, nil, err
	}

	r := jjRead{run: command, jj: jj, dir: dir, tempDir: tempDir, global: global}
	head, changed, _, work, err = readWork(r, func() (string, error) {
		if allHeads {
			return `all()` + workCommitFilter, nil
		}
		return ordinaryWorkRevset(r, mergedHeads, true)
	}, mergedHeads, "")
	if err != nil {
		return "", false, nil, nil, err
	}
	located, err := layoutWorkspace(dir)
	if err != nil {
		return "", false, nil, nil, err
	}
	gitArgs := append([]string{"git"}, gitReadOptions(located.Clone)...)
	runGit := func(input []byte, args ...string) (string, error) {
		return run(input, slices.Concat(gitArgs, args)...)
	}
	git := func(args ...string) (string, error) { return runGit(nil, args...) }
	origin, err := resolveOriginTips(runGit, originTips)
	if err != nil {
		return "", false, nil, nil, err
	}
	merged, err := heldHeads(git, mergedHeads)
	if err != nil {
		return "", false, nil, nil, err
	}
	changed, work, _, err = excludeGitHeld(runGit, head, changed, work, merged)
	if err != nil {
		return "", false, nil, nil, fmt.Errorf("read which of the workspace's commits the merged heads hold: %w", err)
	}
	changed, work, held, err = excludeGitHeld(runGit, head, changed, work, origin)
	if err != nil {
		return "", false, nil, nil, fmt.Errorf("read which of the workspace's commits the verified origin tips hold: %w", err)
	}
	held = held[:min(len(held), heldLimit)]

	var stashes []string
	refs := []string{"--remotes=origin"}
	if allHeads {
		refs = []string{"--exclude=refs/jj/*", "--all"}
		stashes, err = stashReflog(git)
		if err != nil {
			return "", false, nil, nil, err
		}
	}
	walkRefs := func(exclude []string) ([]string, error) {
		out, err := runGit(revisionInput(stashes, exclude), append([]string{"rev-list", "--stdin"}, refs...)...)
		if err != nil {
			return nil, fmt.Errorf("read Git refs: %w", err)
		}
		return OutputLines(out), nil
	}
	unpublished, err := walkRefs(slices.Concat(origin, merged))
	if err != nil {
		return "", false, nil, nil, err
	}
	work, err = appendGitRefWork(git, work, unpublished)
	if err != nil {
		return "", false, nil, nil, err
	}
	if len(origin) > 0 && len(held) < heldLimit {
		candidates, err := walkRefs(merged)
		if err != nil {
			return "", false, nil, nil, err
		}
		held, err = appendGitRefWork(git, held, samplePublishedGitRefs(candidates, unpublished, held, heldLimit-len(held)))
		if err != nil {
			return "", false, nil, nil, err
		}
	}
	return head, changed, work, held, nil
}

func samplePublishedGitRefs(candidates, unpublished, held []string, limit int) []string {
	skip := make(map[string]bool, len(unpublished)+len(held))
	for _, id := range unpublished {
		skip[id] = true
	}
	for _, id := range held {
		skip[id] = true
	}
	sample := make([]string, 0, limit)
	for _, id := range candidates {
		if skip[id] {
			continue
		}
		sample = append(sample, id)
		if len(sample) == limit {
			break
		}
	}
	return sample
}

func appendGitRefWork(git func(args ...string) (string, error), work, refs []string) ([]string, error) {
	counted := make(map[string]bool, len(work))
	for _, id := range work {
		counted[id] = true
	}
	for _, id := range refs {
		if counted[id] {
			continue
		}
		holds, err := gitCommitIsWork(git, id)
		if err != nil {
			return nil, err
		}
		if holds {
			work = append(work, id)
		}
	}
	return work, nil
}

func resolveOriginTips(git func(input []byte, args ...string) (string, error), originTips []string) ([]string, error) {
	if len(originTips) == 0 {
		return nil, nil
	}
	resolved, err := git(revisionInput(originTips, nil), "rev-list", "--no-walk=unsorted", "--ignore-missing", "--stdin")
	if err != nil {
		return nil, fmt.Errorf("resolve verified origin tips in the workspace clone: %w", err)
	}
	return OutputLines(resolved), nil
}

func revisionInput(include, exclude []string) []byte {
	var input strings.Builder
	for _, id := range include {
		input.WriteString(id)
		input.WriteByte('\n')
	}
	for _, id := range exclude {
		input.WriteByte('^')
		input.WriteString(id)
		input.WriteByte('\n')
	}
	return []byte(input.String())
}

func excludeGitHeld(git func(input []byte, args ...string) (string, error), head string, changed bool, work, tips []string) (bool, []string, []string, error) {
	if len(tips) == 0 || (len(work) == 0 && !changed) {
		return changed, work, nil, nil
	}
	candidates := work
	if changed && !slices.Contains(work, head) {
		candidates = append(slices.Clone(work), head)
	}
	remaining := make(map[string]bool, len(candidates))
	for _, id := range candidates {
		if !commitID.MatchString(id) {
			return false, nil, nil, fmt.Errorf("workspace work %q is not a commit id", id)
		}
		remaining[id] = false
	}
	out, err := git(revisionInput(candidates, tips), "rev-list", "--stdin")
	if err != nil {
		return false, nil, nil, err
	}
	for id := range strings.FieldsSeq(out) {
		if _, counted := remaining[id]; counted {
			remaining[id] = true
		}
	}
	var held []string
	work = slices.DeleteFunc(work, func(id string) bool {
		if remaining[id] {
			return false
		}
		held = append(held, id)
		return true
	})
	if changed && !remaining[head] {
		changed = false
		if !slices.Contains(held, head) {
			held = append(held, head)
		}
	}
	return changed, work, held, nil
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

func stashReflog(git func(args ...string) (string, error)) ([]string, error) {
	refs, err := git("for-each-ref", "--format=%(refname)", "refs/stash")
	if err != nil {
		return nil, fmt.Errorf("read whether refs/stash exists: %w", err)
	}
	if !slices.Contains(OutputLines(refs), "refs/stash") {
		return nil, nil
	}
	entries, err := git("rev-list", "--walk-reflogs", "refs/stash")
	if err != nil {
		return nil, fmt.Errorf("read refs/stash's reflog: %w", err)
	}
	return OutputLines(entries), nil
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

func gitCommitIsWork(git func(args ...string) (string, error), id string) (bool, error) {
	object, err := git("cat-file", "commit", id)
	if err != nil {
		return false, fmt.Errorf("read Git commit %s: %w", id, err)
	}
	if _, description, _ := strings.Cut(object, "\n\n"); strings.TrimSpace(description) != "" {
		return true, nil
	}
	changes, err := git("diff-tree", "--no-commit-id", "--root", "-m", "-r", "--raw", "--no-renames", id)
	if err != nil {
		return false, fmt.Errorf("read Git commit %s's change: %w", id, err)
	}
	return changes != "", nil
}

func readWork(r jjRead, revset func() (string, error), mergedHeads []string, held string) (head string, changed bool, listed string, work []string, err error) {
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
	changed = empty == "false"
	if len(mergedHeads) > 0 {
		if held != "" {
			held += " | "
		}
		held += mergedAncestry(mergedHeads)
	}
	if changed && held != "" {
		published, err := r.run(r.command("log", "-R", r.dir, "--ignore-working-copy", "-r", "@ & ("+held+")", "--no-graph", "-T", "commit_id")...)
		if err != nil {
			return "", false, "", nil, fmt.Errorf("read whether origin or a supplied head holds the working copy: %w", err)
		}
		changed = published != head
	}
	counted, err := revset()
	if err != nil {
		return "", false, "", nil, err
	}
	listed = lessMerged(counted, mergedHeads)
	out, err := r.withRevset("log", listed, `commit_id ++ "\n"`)
	if err != nil {
		return "", false, "", nil, err
	}
	return head, changed, listed, OutputLines(out), nil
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
