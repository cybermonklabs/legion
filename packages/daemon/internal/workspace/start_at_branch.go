package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core/jjrevset"
)

// WorkingCopyStart names the initial revision of a branch or the merge a next change starts from.
type WorkingCopyStart struct {
	Branch, From, Base, MergedHead string
}

// Prepare ensures the branch exists on origin. For the issue's first or next change it also
// starts the issue workspace; task workspaces are provisioned separately.
// A failed create reports whether the server said the ref already exists.
func (s WorkingCopyStart) Prepare(run func(args ...string) (string, error), create func(repo, ref, commit string) (alreadyExists bool, err error), git, jj, dir string) (StartedAt, error) {
	issue, err := locationOf(dir)
	if err != nil {
		return StartedAt{}, err
	}
	task, err := taskLocation(issue, s.Branch)
	if err != nil {
		return StartedAt{}, err
	}
	if _, err := guardWorkspace(issue.Dir, issue.Clone, true); err != nil {
		return StartedAt{}, err
	}
	if s.Base != "" {
		if err := checkStartMergedHead(dir, s.Branch, s.MergedHead); err != nil {
			return StartedAt{}, err
		}
	}
	gitDir := filepath.Join(issue.Clone, ".git")
	inGit := func(args ...string) (string, error) {
		return run(append([]string{git, "--git-dir=" + gitDir}, args...)...)
	}
	ref := "refs/heads/" + s.Branch
	startRef := "HEAD"
	if s.Base != "" {
		startRef = "refs/heads/" + s.Base
	}
	old, at, err := originStartTips(inGit, ref, startRef)
	if err != nil {
		return StartedAt{}, err
	}
	if old != "" && s.Base == "" {
		return StartedAt{}, nil
	}
	if old == "" && s.From != "" {
		at = s.From
		if !commitID.MatchString(at) {
			at, err = inGit("rev-parse", "--verify", "--end-of-options", s.From+"^{commit}")
			if err != nil {
				return StartedAt{}, fmt.Errorf("resolve --from %q: %w", s.From, err)
			}
		}
	}
	base := s.Base
	if at == "" && base != "" {
		base, at, err = fallbackStartTip(inGit, startRef)
		if err != nil {
			return StartedAt{}, err
		}
	}
	if at == "" {
		return StartedAt{}, fmt.Errorf("origin has no %s to start %s from", startRef, ref)
	}

	var prepare func() error
	if old == "" {
		prepare = func() error {
			if err := checkBranchOrigin(inGit, issue, gitDir); err != nil {
				return err
			}
			alreadyExists, err := create(issue.Repo.String(), ref, at)
			if err == nil {
				return nil
			}
			refusal := fmt.Errorf("create %s at %s on %s: %w", ref, at, issue.Repo, err)
			if !alreadyExists {
				return refusal
			}
			winner, _, err := originStartTips(inGit, ref, "")
			if err != nil {
				return fmt.Errorf("%w\nConfirm the ref on origin: %w", refusal, err)
			}
			if winner == "" {
				return fmt.Errorf("%w\nOrigin still has no %s.", refusal, ref)
			}
			// A first start excluded the start revision's ancestry from its check for
			// unheld work. Only take that path if the newly created ref holds that start.
			if s.Base == "" && winner != at {
				return fmt.Errorf("%w\nOrigin has %s at %s instead of the start revision %s.", refusal, ref, winner, at)
			}
			return nil
		}
	} else if old != at {
		move, err := mergedBranchTip(inGit, old, s.MergedHead)
		if err != nil {
			return StartedAt{}, err
		}
		if move {
			prepare = func() error {
				if err := checkBranchOrigin(inGit, issue, gitDir); err != nil {
					return err
				}
				return moveOriginBranch(inGit, ref, old, at)
			}
		}
	}
	if s.Base == "" {
		if task.Dir != issue.Dir {
			return StartedAt{}, prepare()
		}
		// The new branch will hold the start revision's ancestry, even if no local bookmark does.
		return startAtBranch(run, jj, dir, s.Branch, "", at, at, prepare)
	}
	started, err := startAtBranch(run, jj, dir, s.Branch, base, s.MergedHead, at, prepare)
	if err == nil {
		started.Base = base
	}
	return started, err
}

func originStartTips(git func(args ...string) (string, error), ref, startRef string) (old, at string, err error) {
	args := []string{"ls-remote", "origin", ref}
	if startRef != "" {
		args = append(args, startRef)
	}
	refs, err := git(args...)
	if err != nil {
		return "", "", fmt.Errorf("read origin refs %s: %w", strings.Join(args[2:], " and "), err)
	}
	for line := range strings.SplitSeq(refs, "\n") {
		if line == "" {
			continue
		}
		id, name, ok := strings.Cut(line, "\t")
		if !ok || !commitID.MatchString(id) {
			return "", "", fmt.Errorf("git ls-remote returned an invalid ref record")
		}
		if name == ref {
			old = id
		}
		if name == startRef {
			at = id
		}
	}
	return old, at, nil
}

// fallbackStartTip prefers the recorded origin/HEAD branch if origin still has it.
// Use its live tip, not the clone's cached commit. If the branch is gone, use live HEAD.
func fallbackStartTip(git func(args ...string) (string, error), missingRef string) (base, at string, err error) {
	const trackingPrefix = "refs/remotes/origin/"
	recorded, err := git("for-each-ref", "--format=%(symref)", trackingPrefix+"HEAD")
	if err != nil {
		return "", "", fmt.Errorf("read the recorded default branch: %w", err)
	}
	args := []string{"ls-remote", "--symref", "origin", "HEAD"}
	branch, isTrackingBranch := strings.CutPrefix(recorded, trackingPrefix)
	recordedRef := "refs/heads/" + branch
	if isTrackingBranch && branch != "" && recordedRef != missingRef {
		args = append(args, recordedRef)
	} else {
		recordedRef = ""
	}
	refs, err := git(args...)
	if err != nil {
		return "", "", fmt.Errorf("read the default branch on origin: %w", err)
	}
	for line := range strings.SplitSeq(refs, "\n") {
		value, ref, ok := strings.Cut(line, "\t")
		if !ok || (ref != "HEAD" && ref != recordedRef) {
			continue
		}
		if ref == "HEAD" {
			if target, symbolic := strings.CutPrefix(value, "ref: "); symbolic {
				if name, isBranch := strings.CutPrefix(target, "refs/heads/"); isBranch {
					base = name
				}
				continue
			}
		}
		if !commitID.MatchString(value) {
			return "", "", fmt.Errorf("git ls-remote returned an invalid ref record for %s", ref)
		}
		if ref == recordedRef {
			return branch, value, nil
		}
		at = value
	}
	return base, at, nil
}

func checkBranchOrigin(git func(args ...string) (string, error), issue Workspace, gitDir string) error {
	// An insteadOf rewrite changes the transport, not the repository named in the GitHub call.
	configured, err := git("config", "--get", "remote.origin.url")
	if err != nil {
		return err
	}
	if strings.TrimSuffix(configured, ".git") == GitHubURL(issue.Repo) {
		return nil
	}
	marker, err := os.ReadFile(filepath.Join(gitDir, originBaseName))
	if err != nil {
		return fmt.Errorf("origin does not name the GitHub repository %s", issue.Repo)
	}
	base, err := ParseGitBaseURL(strings.TrimSpace(string(marker)))
	if err != nil || configured != (GitOrigin{Base: base}).URL(issue.Repo) {
		return fmt.Errorf("origin does not name the GitHub repository %s or its configured Git origin", issue.Repo)
	}
	return nil
}

func mergedBranchTip(git func(args ...string) (string, error), old, mergedHead string) (bool, error) {
	if old == mergedHead {
		return true, nil
	}
	for _, id := range []string{old, mergedHead} {
		if err := needOriginCommit(git, id); err != nil {
			return false, err
		}
	}
	descendant, err := git("--no-replace-objects", "rev-list", "-1", "--ancestry-path="+old, old+".."+mergedHead)
	if err != nil {
		return false, fmt.Errorf("read whether %s is in the ancestry of %s: %w", old, mergedHead, err)
	}
	return descendant != "", nil
}

func moveOriginBranch(git func(args ...string) (string, error), ref, old, at string) error {
	if err := needOriginCommit(git, at); err != nil {
		return err
	}
	fetchURL, err := git("remote", "get-url", "origin")
	if err != nil {
		return err
	}
	pushURL, err := git("remote", "get-url", "--push", "--all", "origin")
	if err != nil {
		return err
	}
	if fetchURL != pushURL {
		return fmt.Errorf("cannot move %s: origin pushes to a different destination than it reads", ref)
	}
	// A push may have moved origin since the ancestry read.
	if _, err := git("push", "--no-follow-tags", "--recurse-submodules=no", "--force-with-lease="+ref+":"+old, "origin", at+":"+ref); err != nil {
		return fmt.Errorf("move %s from %s to %s on origin: %w", ref, old, at, err)
	}
	return nil
}

// Fetch an object without changing the bookmarks read by the working-copy safety check.
func needOriginCommit(git func(args ...string) (string, error), id string) error {
	if _, err := git("cat-file", "-e", id+"^{commit}"); err == nil {
		return nil
	}
	if _, err := git("fetch", "--no-tags", "--no-write-fetch-head", "origin", id); err != nil {
		return fmt.Errorf("fetch commit %s from origin: %w", id, err)
	}
	return nil
}

// startedAtTemplate prints the working copy's commit and its parents' commits, "<commit>|<parent>,…".
const startedAtTemplate = `commit_id ++ "|" ++ parents.map(|c| c.commit_id()).join(",")`

// refusedCommitsShown is how many commits a refusal of the work a move would leave behind names;
// it counts the rest (fewCommits).
const refusedCommitsShown = 3

// StartedAt records the working copy's previous commit, whether it moved, the branch tip it
// started at, and whether the base has commits the branch does not.
type StartedAt struct {
	Moved      bool
	From       string
	At         string
	BehindBase bool
	// Base is the branch Prepare used for a next change, including a default fallback.
	Base string
}

// startFetchKeeps is the setting the start's fetch names on its command line: keep the commits the
// fetch leaves unreachable, as provisioning sets on the clone (ensureFetchConfiguration). The fetch
// takes no snapshot, and with jj's default a fetch that moves the branch off the merged head
// abandons it and rebases the working-copy commit off it, which would leave the working copy stale
// for `jj new`. The clone's configuration is the roles' to change, so the start does not rely on it.
const startFetchKeeps = "--config=git.abandon-unreachable-commits=false"

// StartAtBranch starts the issue workspace on its prepared branch. mergedHead is the pull
// request's head, not the merge or squash commit that GitHub writes. A squash leaves the
// head unreachable from the base, so the work check must subtract its ancestry separately.
// A start can refuse without moving the working copy even if the fetch moves its bookmark.
//
//  1. It reads the working copy's commit and its parents, which snapshots the working copy, and then
//     without a snapshot the work a move would leave behind (leftBehindRevset). leftBehindRevset
//     subtracts mergedHead's ancestry, so the merged head — a squash merge's head, a commit the
//     branch no longer reaches and no bookmark holds once a fetch has moved the branch off it — is
//     not named as work left behind whatever a fetch did to the branch before this read. The
//     left-behind read runs with --ignore-working-copy, so it takes no snapshot of its own and
//     reads the working copy as step 1's first read snapshotted it, before the fetch.
//  2. It fetches bookmark and base from origin, without a snapshot, with the environment jj runs in,
//     which is the role's own, so the fetch uses the role's git credential as the role's own fetch
//     does. A tracked local bookmark that did not move since its last push moves to origin's commit.
//  3. It reads the bookmark's rows as readBookmark does. A local bookmark in conflict moved locally
//     and was never pushed, while origin's moved too: it is refused with its sides and its ways out.
//     A present origin row the clone does not track, beside a local row, is refused whatever that
//     row, since the next push to it fails ("Non-tracking remote bookmark … exists"), with the way
//     out to track it. If the issue branch returns on origin with no local bookmark, the start
//     tracks it as provisioning does and reads the rows again. A bookmark the role deleted locally while origin's
//     row stays tracked at its commit is refused with the way out to restore the local bookmark
//     there, and a bookmark nowhere after its fetch is refused with the way out to create the branch
//     on origin first; and so is a commit origin does not hold: a bookmark origin has no row of,
//     which the fetch finds nothing of and still exits 0, and a local bookmark on another commit
//     than origin's, a move never pushed.
//  4. Where the working copy's one parent is already the bookmark's commit, it changes nothing. That
//     is a fresh workspace, which provisioning starts at the bookmark, and a second call.
//  5. Where step 1 read any work, it is refused with those commits and its ways out. After a move
//     the old working copy is a side head that no working copy and no bookmark reaches, where a
//     role no longer sees its work. The idle release and the pod update round count it only through
//     the operation that made it (ReadWork, ownSideHeads).
//  6. It reads the work a move would leave behind again, right before the move, with a snapshot of
//     its own, less the ancestry of the parents step 1 read, and refuses as step 5 does where it
//     names any. Another process can write in the working copy while a start runs: a job of the
//     role's own, or another role that works in the same workspace. Its edit after step 1's
//     snapshot is in no read before this one, and `jj new`'s own snapshot would take it into the
//     working copy the move leaves: a change no working copy and no bookmark reaches once `jj new`
//     has moved the working copy to the branch, whose tree does not hold the edit. Step 1 read that
//     ancestry, before the fetch: what the fetch then left no bookmark holding there is the merged
//     branch, whose head the clone may lack, so this read leaves it out. An edit written after this
//     read is not in it.
//  7. Else it runs `jj new` on that commit. An old working copy that holds work a local bookmark
//     holds stays as it was. jj itself abandons one that holds no change and no description, which
//     holds nothing to lose.
//
// Only step 1's first read, step 6's read and step 7's `jj new` snapshot the working copy: the
// reads so that the work they name holds the working copy's edits, and `jj new` because it writes
// the working copy. A start that moves nothing takes step 1's snapshot alone.
// Every other command runs with --ignore-working-copy. A snapshot reads every file of the working
// copy, which on the checkout of a large repository under a slow filesystem takes about a minute,
// so a fetch or a track that snapshotted would spend the budget before the move began, and could
// fail on a stale working copy while another role's jj command ran beside it. Neither rewrites the
// working-copy commit, the fetch since it keeps the commits it leaves unreachable
// (startFetchKeeps), so the working copy is still current for `jj new`.
//
// A refusal leaves the working copy where it was, though the fetch may have moved the bookmark, and
// a refusal after the track step leaves a new local bookmark tracked at origin's commit.
// BehindBase is read from origin's base after the fetch, before anything moves. A base GitHub no
// longer has answers false: there is nothing of it to merge.
func StartAtBranch(run func(args ...string) (string, error), jj, workspace, bookmark, base, mergedHead string) (StartedAt, error) {
	if err := checkStartMergedHead(workspace, bookmark, mergedHead); err != nil {
		return StartedAt{}, err
	}
	return startAtBranch(run, jj, workspace, bookmark, base, mergedHead, "", nil)
}

func checkStartMergedHead(workspace, bookmark, mergedHead string) error {
	if mergedHead == "" {
		return fmt.Errorf("The start of %s in %s was given no merged head: without the merged pull request's final head the start cannot tell that pull request's commits from work only %s holds. The working copy did not move. Start again with the final head of the pull request whose merge the next change starts from.", bookmark, workspace, workspace)
	}
	if !commitID.MatchString(mergedHead) {
		return fmt.Errorf("The start of %s in %s was given %q as the merged head, not a commit id: a merged head subtracts its ancestry from the work a move would leave behind. The working copy did not move. Start again with the final head of the pull request whose merge the next change starts from.", bookmark, workspace, mergedHead)
	}
	return nil
}

func startAtBranch(run func(args ...string) (string, error), jj, workspace, bookmark, base, keptHead, target string, prepare func() error) (StartedAt, error) {
	before, err := run(jj, "log", "-r", "@", "--no-graph", "-T", startedAtTemplate, "--color=never", "-R", workspace)
	if err != nil {
		return StartedAt{}, err
	}
	from, parents, ok := strings.Cut(before, "|")
	if !ok || !commitID.MatchString(from) {
		return StartedAt{}, fmt.Errorf("jj answered %q for the working copy of %s, not its commit and its parents. The working copy did not move.", before, workspace)
	}
	left, err := run(jj, "log", "-r", leftBehindRevset(keptHead), "--no-graph", "-T", `commit_id ++ "\n"`, "--ignore-working-copy", "--color=never", "-R", workspace)
	if err != nil {
		return StartedAt{}, err
	}
	if prepare != nil {
		if work := OutputLines(left); parents != target && len(work) > 0 {
			return StartedAt{}, leftBehind(workspace, work)
		}
		if err := prepare(); err != nil {
			return StartedAt{}, err
		}
	}
	fetch := []string{jj, "git", "fetch", "--remote", "origin", "--branch", exactName(bookmark)}
	if base != "" && base != bookmark {
		fetch = append(fetch, "--branch", exactName(base))
	}
	if _, err := run(append(fetch, "--ignore-working-copy", startFetchKeeps, "-R", workspace)...); err != nil {
		return StartedAt{}, err
	}
	printed, err := run(jj, "bookmark", "list", "--all-remotes", exactName(bookmark), "-T", bookmarkRowTemplate, "--ignore-working-copy", "--color=never", "-R", workspace)
	if err != nil {
		return StartedAt{}, err
	}
	rows, bad, ok := parseBookmarkRows(printed)
	if !ok {
		return StartedAt{}, fmt.Errorf("Bookmark %s's row %q is not the shape jj bookmark list prints. The working copy of %s did not move.", bookmark, bad, workspace)
	}
	// With no local bookmark, tracking the recreated branch cannot displace any local work.
	if rows.origin.present && !rows.origin.tracked && !rows.origin.conflict && !rows.local.present {
		if _, err := run(jj, "bookmark", "track", originRow(bookmark), "--ignore-working-copy", "--color=never", "-R", workspace); err != nil {
			return StartedAt{}, err
		}
		printed, err = run(jj, "bookmark", "list", "--all-remotes", exactName(bookmark), "-T", bookmarkRowTemplate, "--ignore-working-copy", "--color=never", "-R", workspace)
		if err != nil {
			return StartedAt{}, err
		}
		if rows, bad, ok = parseBookmarkRows(printed); !ok {
			return StartedAt{}, fmt.Errorf("Bookmark %s's row %q is not the shape jj bookmark list prints. The working copy of %s did not move.", bookmark, bad, workspace)
		}
	}
	switch local, origin := rows.local, rows.origin; {
	case origin.conflict:
		return StartedAt{}, originConflictAtBranch(workspace, bookmark, origin)
	case local.conflict:
		return StartedAt{}, conflictAtBranch(workspace, bookmark, local)
	case origin.present && !origin.tracked:
		// An untracked origin row beside a local row, whose next push fails: a row with no local
		// bookmark was tracked above and is not reached here.
		return StartedAt{}, fmt.Errorf("Bookmark %s is not tracked in %s. The working copy did not move. Track origin's branch with %s.",
			bookmark, workspace, wayOut(workspace, "bookmark", "track", originRow(bookmark)))
	case origin.present && !local.present:
		// The role deleted the local bookmark with jj bookmark delete, and origin's row stays
		// tracked at its commit. Restore the local bookmark there.
		return StartedAt{}, fmt.Errorf("Bookmark %s is not in %s, though %s is tracked at %s: the local bookmark was deleted. The working copy did not move. Restore it with %s, then start again.",
			bookmark, workspace, originRow(bookmark), origin.added[0], wayOut(workspace, "bookmark", "set", jjString(bookmark), "-r", jjrevset.Origin(bookmark)))
	case !local.present:
		return StartedAt{}, fmt.Errorf("Bookmark %s is not in %s, and origin has no branch of that name: the fetch found no branch to start at. The working copy did not move. Run legion working-copy to prepare the branch on origin, then start again.", bookmark, workspace)
	case !origin.present:
		return StartedAt{}, fmt.Errorf("Bookmark %s is not on origin: the fetch found no branch of that name, so origin does not hold %s, where the bookmark stands. "+
			"The working copy of %s did not move. Push the bookmark, then start again.", bookmark, local.added[0], workspace)
	case len(origin.added) != 1 || origin.added[0] != local.added[0]:
		return StartedAt{}, fmt.Errorf("Bookmark %s is at %s, and origin's at %s. Its move there was never pushed, so origin does not hold the commit. "+
			"The working copy of %s did not move. Push the bookmark, or set it back to origin's with %s, then start again.",
			bookmark, local.added[0], listed(origin.added), workspace,
			wayOut(workspace, "bookmark", "set", jjString(bookmark), "-r", jjrevset.Origin(bookmark), "--allow-backwards"))
	}
	at := rows.local.added[0]

	started := StartedAt{From: from, At: at}
	if base != "" {
		ahead, err := run(jj, "log", "-r", "remote_bookmarks("+exactName(base)+", "+exactName("origin")+") ~ ::"+byCommitID(at),
			"--limit", "1", "--no-graph", "-T", `commit_id ++ "\n"`, "--ignore-working-copy", "--color=never", "-R", workspace)
		if err != nil {
			return StartedAt{}, err
		}
		started.BehindBase = ahead != ""
	}
	if parents == at {
		return started, nil
	}
	if work := OutputLines(left); len(work) > 0 {
		return StartedAt{}, leftBehind(workspace, work)
	}
	again, err := run(jj, "log", "-r", sinceFirstRead(keptHead, parents), "--no-graph", "-T", `commit_id ++ "\n"`, "--color=never", "-R", workspace)
	if err != nil {
		return StartedAt{}, err
	}
	if work := OutputLines(again); len(work) > 0 {
		return StartedAt{}, leftBehind(workspace, work)
	}
	if _, err := run(jj, "new", byCommitID(at), "--color=never", "-R", workspace); err != nil {
		return StartedAt{}, err
	}
	started.Moved = true
	return started, nil
}

// sinceFirstRead is the work a move would leave behind (leftBehindRevset) less the ancestry of
// parents, the working copy's parents as StartAtBranch's first read named them, commit ids joined
// by commas. That read refused any work in that ancestry, and a fetch since can only have moved a
// bookmark off it that held pushed work: what is left is work written after it. Each parent is
// named as present(commit_id(…)), as mergedAncestry names a head, so a parent a job has since
// rewritten subtracts nothing.
func sinceFirstRead(mergedHead, parents string) string {
	if parents == "" {
		return leftBehindRevset(mergedHead)
	}
	return "(" + leftBehindRevset(mergedHead) + ") ~ " + mergedAncestry(strings.Split(parents, ","))
}

// leftBehind refuses a start whose move would leave work, the commits work, that no bookmark, no
// tag and no other working copy holds, with those commits and its ways out.
func leftBehind(workspace string, work []string) error {
	return fmt.Errorf("The working copy of %s reaches work that no bookmark and no tag holds: %s. The working copy did not move. "+
		"Push that work, or put a bookmark on it with %s, then start again.",
		workspace, fewCommits(work), wayOut(workspace, "bookmark", "create", "<name>", "-r", "@"))
}

// conflictAtBranch refuses a bookmark in conflict after the fetch: it moved locally and was never
// pushed, and origin's moved too. It names the sides and two ways out, to start at origin's branch
// or to keep a local commit, as conflictRefusal does for a workspace provisioning would create.
func conflictAtBranch(workspace, bookmark string, local bookmarkRow) error {
	return fmt.Errorf("Bookmark %s is conflicted. It adds %s and removes %s. The working copy of %s did not move. "+
		"To start at origin's branch, run %s. To keep a local commit instead, run %s with that commit.",
		bookmark, listed(local.added), listed(local.removed), workspace,
		wayOut(workspace, "bookmark", "set", jjString(bookmark), "-r", jjrevset.Origin(bookmark), "--allow-backwards"),
		wayOut(workspace, "bookmark", "set", jjString(bookmark), "-r", "<commit>"))
}

// originConflictAtBranch refuses a conflicted origin row after the fetch: only concurrent fetches
// leave one, and parseBookmarkRow would accept it with one added commit and one removed, so without
// this the switch could start at origin's added commit though origin's branch no longer holds it. It
// names the sides and the way out, as conflictAtBranch does for the local row.
func originConflictAtBranch(workspace, bookmark string, origin bookmarkRow) error {
	return fmt.Errorf("Remote bookmark %s@origin is conflicted. It adds %s and removes %s. The working copy of %s did not move. "+
		"Only concurrent fetches leave the row conflicted; start again, and a later fetch settles it to origin's branch as it is then.",
		bookmark, listed(origin.added), listed(origin.removed), workspace)
}

// fewCommits is the commits a refusal names, newest first: their count and the first
// refusedCommitsShown of them, with how many more there are.
func fewCommits(commits []string) string {
	shown := commits[:min(len(commits), refusedCommitsShown)]
	named := strings.Join(shown, ", ")
	if more := len(commits) - len(shown); more > 0 {
		named += fmt.Sprintf(" and %d more", more)
	}
	if len(commits) == 1 {
		return "1 commit, " + named
	}
	return fmt.Sprintf("%d commits, %s", len(commits), named)
}
