package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The workspace read: whether the workspace every role of an issue shares holds work that no
// branch or tag on origin holds. A role's shim makes it in the workspace it works in, and the
// issue pod's launcher makes it where no role process runs (R6 of #5285). A pod
// update round that replaces the pod without waiting for every role reads it to name what goes
// with the pod, and the idle release, the release of a pod no claim owns and the close of a left
// pod read it to take the pod only when it holds no work. Both readers record the working copy of
// each task of the issue first (SnapshotTaskWorkingCopies) and then run ReadWork, so they count
// the same work.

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
// This read is the one the pod update round and every release make, so the work a round names as
// going with a pod is the work that keeps a release from taking it.
const WorkRevset = `(::(working_copies() | bookmarks()) ~ ::(remote_bookmarks() | tags())) ~ (empty() & description(exact:""))`

// leftBehindRevset is the work a start of the working copy at the issue's branch would leave
// behind (StartAtBranch): every commit the working copy reaches that no local bookmark, remote
// bookmark, tag, other workspace's working copy, or the merged head reaches, less a commit with no
// change and no description, the exclusions WorkRevset makes. It differs from WorkRevset in three
// ways. It reaches from this workspace's working copy alone, the one a start moves. It also
// subtracts every commit a local bookmark or another workspace's working copy reaches: such work
// stays counted by the release and the round after the move, through that bookmark or that working
// copy (WorkRevset), so the start need not refuse it. What this workspace's working copy alone
// reaches they count only while it is the working copy, so a move would let them take the pod with
// it. And it subtracts the ancestry of mergedHead, the pull request's final head, not the merge or
// squash commit GitHub writes on the base: a squash merge's head is a commit the branch no longer
// reaches, which no bookmark holds once a fetch has moved the branch off it, but its work is on the
// base and belongs to the merged pull request, not to this workspace, so the start must not name
// it. mergedHead is a commit id the caller has already validated, named through present() so it is
// a revset symbol wherever the clone holds it: a fresh pod clone after a release fetches origin's
// branches, and after a squash merge that deleted or moved the branch no branch holds the merged
// head, so the clone lacks that commit; a bare ::<mergedHead> would make jj answer
// `Revision "<id>" doesn't exist` and the read error at every start, while present() answers none
// for a commit the clone does not hold. A start needs the merged head — without it the start cannot
// tell the merged pull request's commits from work only this workspace holds — so an empty mergedHead
// is refused before the revset is built (StartAt.MergedHead, shimwire.StartAtBranch.Validate,
// StartAtBranch).
func leftBehindRevset(mergedHead string) string {
	return fmt.Sprintf(`(::@ ~ ::(bookmarks() | remote_bookmarks() | tags() | (working_copies() ~ @) | present(%s))) ~ (empty() & description(exact:""))`, mergedHead)
}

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
	listed, err := run(command("log", "-R", dir, "--ignore-working-copy", "-r", WorkRevset, "--no-graph", "-T", `commit_id ++ "\n"`)...)
	if err != nil {
		return "", false, nil, err
	}
	return head, empty == "false", OutputLines(listed), nil
}

// SnapshotTaskWorkingCopies records the working copy of each task of issue that the clone of the
// issue's own working copy dir holds, before a read of the clone's work (ReadWork): WorkRevset
// counts the working copy of every workspace of the clone (working_copies()), and jj counts a
// working copy only as its last snapshot left it, while no jj command may have run in a task's
// working copy since its agent last wrote there. A task's working copy is the workspace of the
// clone named for its branch without legion/ and lower-cased, beside the issue's own (TaskDir),
// the part after the key read whole, a later give's `<slug>.<n>` included. A workspace of any
// other name — the clone's own, whose working copy is never snapshotted (onClone), or one of no
// task's branch — is not read, and neither is one whose directory is gone. guard, when not nil,
// runs on each task's directory before any jj command does, as the caller guards the issue's own
// directory (the launcher's GuardJJ), and its refusal is the read's.
//
// run runs one command in the directory it is given, the one its -R names (RunCommand under the
// caller's budget, starter and environment), and answers its trimmed standard output. global are
// jj options the caller puts before each command's own, as for ReadWork. The listing reads no
// working copy (--ignore-working-copy); each recording is a read of a task's working-copy commit,
// which snapshots it, as ReadWork's first command does the issue's. An error other than a missing
// directory fails the recording, so the caller answers no read rather than one that says the disk
// holds no work.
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
		if _, err := run(taskDir, command("log", "-R", taskDir, "-r", "@", "--no-graph", "-T", "commit_id")...); err != nil {
			return err
		}
	}
	return nil
}
