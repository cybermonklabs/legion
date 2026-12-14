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
// with the pod, and the release of a pod no claim owns and the close of a left pod read it to take
// the pod only when it holds no work. Each reader records the working copy of each task of the
// issue first (SnapshotTaskWorkingCopies) and then runs ReadWork.

// WorkRevset is the work the read counts where its caller names no merged head: every commit
// under a workspace's working copy or a local bookmark, less three kinds of commit that are not
// work. Where the caller names the final heads of the issue's merged pull requests, the read
// subtracts a fourth kind, those heads and their ancestors (lessMerged).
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
const WorkRevset = `(::(working_copies() | bookmarks()) ~ ::(remote_bookmarks() | tags())) ~ (empty() & description(exact:""))`

// lessMerged is revset, the work a read counts, given mergedHeads, the final head of each of the
// issue's merged pull requests as the daemon recorded it: revset less each head and every ancestor
// of one (mergedAncestry), which for WorkRevset is each head subtracted beside origin's branches and
// tags.
//
// A merged pull request's commits are not work: their change is on the base, and it belongs to the
// pull request, not to this workspace. Origin's branches do not say so after a squash merge, which
// writes a new commit on the base rather than taking the pull request's own: once GitHub deletes the
// pull request's branch, its final head is on no branch of origin, while Legion's clones keep it
// visible (git.abandon-unreachable-commits = false, ensureFetchConfiguration), and a working copy a
// role left on it, or on an empty commit over it, reaches it. Without the heads, the release of a
// pod no claim owns and the update round would read that commit as work origin does not hold and keep the pod for
// ever. A commit over a merged head is still work, as is a change in a working copy over one.
func lessMerged(revset string, mergedHeads []string) string {
	if len(mergedHeads) == 0 {
		return revset
	}
	return "(" + revset + ") ~ " + mergedAncestry(mergedHeads)
}

// mergedAncestry is the revset of every merged head and every ancestor of one,
// `::(present(commit_id(<head>)) | …)`, for one or more heads CheckMergedHeads has passed. jj takes
// a bare symbol as a tag, then a bookmark, then a Git ref, and as a commit id only after those, and
// a role can give a bookmark or a tag any name: under a bookmark named with a head's id, a bare
// ::<head> would be the ancestry of that bookmark's commit and subtract the work under it.
// commit_id() names the commit alone. present() answers none for a commit the clone does not hold,
// as a fresh pod's clone lacks a head its fetch found on no branch after a squash merge deleted the
// branch, where jj would answer `Revision "<id>" doesn't exist` and the read fail.
func mergedAncestry(mergedHeads []string) string {
	named := make([]string, len(mergedHeads))
	for i, head := range mergedHeads {
		named[i] = "present(commit_id(" + head + "))"
	}
	return "::(" + strings.Join(named, " | ") + ")"
}

// CheckMergedHeads refuses a merged head that is not a commit id, 40 lowercase hexadecimal digits
// (commitID), naming it. ReadWork runs it before any command (readWork), since each
// head goes into a jj revset, so a value of any other shape is never put
// into either: a revset such as `all()` in a head's place would subtract every commit and read a
// workspace full of work as none. The daemon's frame is held to the same shape
// (shimwire.WorkspaceWork.Validate); this is the read's own guard, which the launcher's read in a
// namespace of its own also runs on the heads its command line carries (internal/launcher's
// WorkspaceRead).
func CheckMergedHeads(mergedHeads []string) error {
	for _, head := range mergedHeads {
		if !commitID.MatchString(head) {
			return fmt.Errorf("the merged head %q is not a commit id: the read takes the final head of each merged pull request as a whole commit id, 40 lowercase hexadecimal digits", head)
		}
	}
	return nil
}

// leftBehindRevset is the work a start of the working copy at the issue's branch would leave
// behind (StartAtBranch): every commit the working copy reaches that no local bookmark, remote
// bookmark, tag, other workspace's working copy, or the merged head reaches, less a commit with no
// change and no description, the exclusions WorkRevset makes. It differs from WorkRevset in two
// ways. It reaches from this workspace's working copy alone, the one a start moves. It also
// subtracts every commit a local bookmark or another workspace's working copy reaches: such work
// stays counted by the release and the round after the move, through that bookmark or that working
// copy (WorkRevset), so the start need not refuse it. What this workspace's working copy alone
// reaches they count only while it is the working copy, so a move would let them take the pod with
// it. And, as the read does with the merged heads its caller names (lessMerged), it subtracts the
// ancestry of mergedHead, the pull request's final head, not the merge or squash commit GitHub
// writes on the base: a squash merge's head is a commit the branch no longer reaches, which no
// bookmark holds once a fetch has moved the branch off it, but its work is on the base and belongs
// to the merged pull request, not to this workspace, so the start must not name it. mergedHead is a
// commit id the caller has already validated, named as mergedAncestry names a merged head. A start
// needs the merged head — without it the start cannot tell the merged pull request's commits from
// work only this workspace holds — so an empty mergedHead is refused before the revset is built
// (runtime.StartAt.MergedHead, StartAtBranch), where the read takes no head as no merged pull
// request to leave out.
func leftBehindRevset(mergedHead string) string {
	return fmt.Sprintf(`(::@ ~ (::(bookmarks() | remote_bookmarks() | tags() | (working_copies() ~ @)) | %s)) ~ (empty() & description(exact:""))`, mergedAncestry([]string{mergedHead}))
}

// ReadWork runs the read's jj commands in the workspace dir with jj, through run, which runs
// one command and answers its trimmed standard output (RunCommand under the caller's budget and
// environment, which for the pod's launcher holds no configuration of anyone's). mergedHeads are
// the final heads of the issue's merged pull requests, which the read leaves out with their
// ancestors (lessMerged); a head that is not a commit id is refused before any command runs
// (CheckMergedHeads). global are jj options the caller puts before each command's own. The first
// command reads the working copy's commit and whether it is empty, and it is the one jj snapshot
// the read makes; every later one is --ignore-working-copy, so all describe one state of the
// workspace. Where heads are given and the working copy is not empty, a second command reads
// whether the working copy's commit is a merged head or an ancestor of one, such as a working copy
// a role made of the head itself with `jj edit`: that commit holds the merged pull request's
// change, not one of this workspace's, so the read answers it unchanged. With no head that command
// does not run. The last command lists the work. It answers the working copy's commit, whether
// that commit holds a change, and every work commit (WorkRevset, lessMerged), newest first. The
// snapshot is what the read writes, as every jj command that reads the working copy does: jj
// records an operation and, where files of the working copy changed, a new working-copy commit and
// the git ref jj keeps for it (refs/jj/keep). The read changes no file of the working copy, moves
// no bookmark and pushes nothing, and it needs no git.
func ReadWork(run func(args ...string) (string, error), jj, dir string, mergedHeads []string, global ...string) (head string, changed bool, work []string, err error) {
	return readWork(run, jj, dir, WorkRevset, mergedHeads, global...)
}

// readWork is the jj read of ReadWork, with revset the work it lists; ReadWork
// says which commands it runs. A check of the working copy against the merged heads that answers
// anything but the working copy's commit leaves the change counted, so a reading jj does not answer
// as expected keeps the pod rather than taking it.
func readWork(run func(args ...string) (string, error), jj, dir, revset string, mergedHeads []string, global ...string) (head string, changed bool, work []string, err error) {
	if err := CheckMergedHeads(mergedHeads); err != nil {
		return "", false, nil, err
	}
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
	changed = empty == "false"
	if changed && len(mergedHeads) > 0 {
		merged, err := run(command("log", "-R", dir, "--ignore-working-copy", "-r", "@ & "+mergedAncestry(mergedHeads), "--no-graph", "-T", "commit_id")...)
		if err != nil {
			return "", false, nil, fmt.Errorf("read whether the working copy is a merged head or an ancestor of one: %w", err)
		}
		changed = merged != head
	}
	listed, err := run(command("log", "-R", dir, "--ignore-working-copy", "-r", lessMerged(revset, mergedHeads), "--no-graph", "-T", `commit_id ++ "\n"`)...)
	if err != nil {
		return "", false, nil, err
	}
	return head, changed, OutputLines(listed), nil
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
// working copy (--ignore-working-copy); each recording takes the task's working-copy lock without
// waiting (tryLockTaskCopy) and then reads the working-copy commit, which snapshots it, as
// ReadWork's first command does the issue's. Where another holder has the lock (such as a
// ProvisionTask checkout), the read fails rather than waiting on jj's working-copy lock while
// holding jj's git lock of the clone, so the pod is kept. An error other than a missing directory
// fails the recording, so the caller answers no read rather than one that says the disk holds no
// work.
func SnapshotTaskWorkingCopies(run func(dir string, args ...string) (string, error), jj, dir, issue string, guard func(dir string) error, global ...string) error {
	_, err := snapshotTaskCopies(run, jj, dir, issue, guard, global...)
	return err
}

// snapshotTaskCopies is SnapshotTaskWorkingCopies answering the directory of each task's working
// copy it recorded, in the order jj lists the workspaces.
func snapshotTaskCopies(run func(dir string, args ...string) (string, error), jj, dir, issue string, guard func(dir string) error, global ...string) ([]string, error) {
	command := func(args ...string) []string {
		return append(append([]string{jj}, global...), args...)
	}
	listed, err := run(dir, command("workspace", "list", "-R", dir, "--ignore-working-copy", "-T", `name ++ "\n"`)...)
	if err != nil {
		return nil, err
	}
	var copies []string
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
			return nil, fmt.Errorf("the working copy of %s: %w", branch, err)
		}
		if guard != nil {
			if err := guard(taskDir); err != nil {
				return nil, err
			}
		}
		unlock, err := tryLockTaskCopy(taskDir)
		if err != nil {
			return nil, err
		}
		_, err = run(taskDir, command("log", "-R", taskDir, "-r", "@", "--no-graph", "-T", "commit_id")...)
		unlock()
		if err != nil {
			return nil, err
		}
		copies = append(copies, taskDir)
	}
	return copies, nil
}
