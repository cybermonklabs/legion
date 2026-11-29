package workspace

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// The workspace read: whether the workspace every role of an issue shares holds work that no
// branch or tag on origin holds. A role's shim makes it in the workspace it works in, and the
// issue pod's launcher makes it where no role process runs (R6 of #5285). A pod
// update round that replaces the pod without waiting for every role reads it to name what goes
// with the pod, and the idle release, the release of a pod no claim owns and the close of a left
// pod read it to take the pod only when it holds no work. They use ReadWork,
// except that an unused post-pause disk requires ReadAllWork's complete proof.

// WorkRevset is the work the read counts: every commit under a workspace's working copy or a
// local bookmark, less three kinds of commit that are not work.
//
// A commit origin holds is not work: one under a remote bookmark or a tag is already pushed, and
// the replacement pod's fetch gets it back. Tags are subtracted beside remote bookmarks because a
// clone of this repository holds thousands of them, jj makes each tagged commit a visible head,
// and the release commits they point at are reachable from no remote bookmark: with remote
// bookmarks alone subtracted, every such commit under a working copy or a bookmark would count as
// work that origin already holds.
//
// A commit with no change and no description is not work: it carries nothing a replacement can
// lose, whether it is a working copy or the parent a bare `jj new` leaves. Every issue pod's clone
// keeps such a working copy, and jj 0.45.1 keeps the old empty working copy as the new one's
// parent after a bare `jj new` (measured). A described empty commit is work: a role wrote its
// description.
//
// A commit a fetch left visible, and a side head that no working copy and no bookmark reaches,
// are not counted, because Legion's clones keep unreachable commits
// (git.abandon-unreachable-commits = false, ensureFetchConfiguration): after any role's
// `jj git fetch`, the commits of every branch origin deleted or rewrote stay visible with no
// bookmark, hundreds of them other issues' work. Counting every visible head would name those as
// this issue's. The cost is a side head of this issue's own (a role ran `jj new` over a rewritten
// parent, bookmark.go), which goes uncounted: a round does not name it, and a release does not
// keep the pod for it.
//
// This is the ordinary round and release read. A disk retained by a project
// pause uses ReadAllWork until a role runs again.
const WorkRevset = `(::(working_copies() | bookmarks()) ~ ::(remote_bookmarks() | tags())) ~ (empty() & description(exact:""))`

// ReadWork runs the read's two jj commands in the workspace dir with jj, through run, which runs
// one command and answers its trimmed standard output (RunCommand under the caller's budget and
// environment, which for the pod's launcher holds no configuration of anyone's). global are jj
// options the caller puts before each command's own. The first command
// reads the working copy's commit and whether it is empty, and it is the one jj snapshot the read
// makes; the second is --ignore-working-copy, so both describe one state of the workspace. It
// answers the working copy's commit, whether that commit holds a change, and every work commit
// (WorkRevset), newest first. The snapshot is what the read writes, as every jj command that reads
// the working copy does: jj records an operation and, where files of the working copy changed, a
// new working-copy commit and the git ref jj keeps for it (refs/jj/keep). The read changes no file
// of the working copy, moves no bookmark and pushes nothing, and it needs no git.
func ReadWork(run func(args ...string) (string, error), jj, dir string, global ...string) (head string, changed bool, work []string, err error) {
	return readWork(run, jj, dir, WorkRevset, global...)
}

// ReadAllWork includes every visible jj commit and every non-internal Git ref,
// including side heads, tags and nonstandard refs. jj's internal refs retain
// hidden rewrite snapshots, which are not unpublished work. Origin-reachable
// and undescribed empty commits do not count either.
func ReadAllWork(run func(args ...string) (string, error), jj, dir string, global ...string) (head string, changed bool, work []string, err error) {
	head, changed, work, err = readWork(run, jj, dir, `(all() ~ ::(remote_bookmarks(remote=exact:"origin") | remote_tags(remote=exact:"origin"))) & (~empty() | ~description(exact:""))`, global...)
	if err != nil {
		return "", false, nil, err
	}
	located, err := layoutWorkspace(dir)
	if err != nil {
		return "", false, nil, err
	}
	// Use the guarded clone, never a role-written .git pointer in the workspace.
	git := func(args ...string) (string, error) {
		return run(append([]string{"git", "--git-dir=" + filepath.Join(located.Clone, ".git")}, args...)...)
	}
	// jj knows which tags came from origin; an unpushed local tag is work.
	tags, err := run(append(append([]string{jj}, global...), "log", "-R", dir, "--ignore-working-copy", "-r", `remote_tags(remote=exact:"origin")`, "--no-graph", "-T", `commit_id ++ "\n"`)...)
	if err != nil {
		return "", false, nil, fmt.Errorf("read origin's tags: %w", err)
	}
	args := []string{"rev-list", "--exclude=refs/jj/*", "--all", "--not", "--remotes=origin"}
	args = append(args, OutputLines(tags)...)
	refs, err := git(args...)
	if err != nil {
		return "", false, nil, fmt.Errorf("read Git refs: %w", err)
	}
	for _, id := range OutputLines(refs) {
		if slices.Contains(work, id) {
			continue
		}
		// Git-only commits need not be in jj's index. Git also decides whether
		// such a commit has a description or a change, including a root commit.
		content, err := git("show", "--format=%B", "--raw", "--root", "-m", "--no-renames", "--no-ext-diff", "--no-textconv", id)
		if err != nil {
			return "", false, nil, fmt.Errorf("read Git commit %s: %w", id, err)
		}
		if strings.TrimSpace(content) != "" {
			work = append(work, id)
		}
	}
	return head, changed, work, nil
}

func readWork(run func(args ...string) (string, error), jj, dir, revset string, global ...string) (head string, changed bool, work []string, err error) {
	command := func(args ...string) []string {
		return append(append([]string{jj}, global...), args...)
	}
	at, err := run(command("log", "-R", dir, "-r", "@", "--no-graph", "-T", `commit_id ++ " " ++ empty`)...)
	if err != nil {
		return "", false, nil, err
	}
	head, empty, _ := strings.Cut(at, " ")
	if head == "" || (empty != "true" && empty != "false") {
		return "", false, nil, fmt.Errorf("jj answered %q for the working copy, not its commit and whether it is empty", at)
	}
	listed, err := run(command("log", "-R", dir, "--ignore-working-copy", "-r", revset, "--no-graph", "-T", `commit_id ++ "\n"`)...)
	if err != nil {
		return "", false, nil, err
	}
	return head, empty == "false", OutputLines(listed), nil
}
