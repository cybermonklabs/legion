package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/core/jjrevset"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// WorkingCopyStart names the initial revision of a branch or the merge a next change starts from.
type WorkingCopyStart struct {
	Branch, From, Base, MergedHead string
	AuthorizedRepository           ghrepo.Repository
	AuthorizedOrigin               string
	Clock                          Clock
	Log                            func(line string)
	Deadline                       time.Time
}

func CheckedWorkingCopy(issueDir, dir string) (Workspace, error) {
	issue, err := layoutWorkspace(issueDir)
	if err != nil {
		return Workspace{}, err
	}
	copy := issue
	if dir != issue.Dir {
		suffix, ok := strings.CutPrefix(dir, issue.Dir+".")
		if !ok {
			return Workspace{}, fmt.Errorf("the Codex workspace is outside the retained issue and its tasks")
		}
		copy, err = taskLocation(issue, Bookmark(strings.ToUpper(filepath.Base(issue.Dir)))+"."+suffix)
		if err != nil {
			return Workspace{}, err
		}
		if copy.Dir != dir {
			return Workspace{}, fmt.Errorf("the Codex workspace is not the retained task working copy")
		}
	}
	if _, err := guardWorkspace(copy.Dir, copy.Clone, true); err != nil {
		return Workspace{}, err
	}
	return copy, nil
}

// Prepare ensures the branch exists on origin. For the issue's first or next change it also
// starts the issue workspace; task workspaces are provisioned separately. A next change's task
// branch (Base set) starts on origin alone: a missing one at the base's head, one at or behind
// the merged head moves there, and one with later commits keeps them. Where origin no longer
// holds the base, the start is the recorded default branch, and an existing branch moves there
// only when the default branch holds the existing branch's tip.
// A failed create reports whether the server said the ref already exists.
func (s WorkingCopyStart) Prepare(ctx context.Context, run func(args ...string) (string, error), create func(repo, ref, commit string) (alreadyExists bool, err error), git, jj, dir string) (StartedAt, error) {
	if s.Clock == nil || s.Log == nil || s.Deadline.IsZero() {
		return StartedAt{}, errors.New("the working copy start needs a clock, a log and a deadline for its fetch retries")
	}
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
	retries := transientRetries{clock: s.Clock, log: s.Log, deadline: s.Deadline}
	repository := s.AuthorizedRepository
	checkOrigin := func() error { return checkBranchOrigin(inGit, issue, gitDir) }
	if repository.IsZero() {
		repository = issue.Repo
	} else {
		effective, err := inGit("remote", "get-url", "origin")
		if err != nil {
			return StartedAt{}, err
		}
		if effective != s.AuthorizedOrigin {
			return StartedAt{}, fmt.Errorf("the managed Git origin does not name the authorized repository %s", repository)
		}
		checkOrigin = func() error { return nil }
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
		if !commitid.Valid(at) {
			at, err = inGit("rev-parse", "--verify", "--end-of-options", s.From+"^{commit}")
			if err != nil {
				return StartedAt{}, fmt.Errorf("resolve --from %q: %w", s.From, err)
			}
		}
	}
	base := s.Base
	fallback := at == "" && base != ""
	if fallback {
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
			if err := checkOrigin(); err != nil {
				return err
			}
			alreadyExists, err := create(repository.String(), ref, at)
			if err == nil {
				return nil
			}
			refusal := fmt.Errorf("create %s at %s on %s: %w", ref, at, repository, err)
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
			if s.Base == "" && winner != at {
				return fmt.Errorf("%w\nOrigin has %s at %s instead of the start revision %s.", refusal, ref, winner, at)
			}
			return nil
		}
	} else if old != at {
		move, err := mergedBranchTip(ctx, inGit, retries, old, s.MergedHead)
		if err != nil {
			return StartedAt{}, err
		}
		if move && fallback {
			if move, err = startHolds(ctx, inGit, retries, at, old); err != nil {
				return StartedAt{}, err
			}
			if !move {
				s.Log(fmt.Sprintf("Branch %s stays at %s: origin no longer holds %s, and the recorded default branch %s, at %s, does not hold that commit.", s.Branch, old, s.Base, base, at))
			}
		}
		if move {
			prepare = func() error {
				if err := checkOrigin(); err != nil {
					return err
				}
				return moveOriginBranch(ctx, inGit, retries, ref, old, at)
			}
		}
	}
	if s.Base == "" {
		if task.Dir != issue.Dir {
			return StartedAt{}, prepare()
		}
		return startAtBranch(run, jj, dir, s.Branch, "", at, at, prepare)
	}
	if task.Dir != issue.Dir {
		return startTaskBranch(ctx, inGit, retries, old, at, base, prepare)
	}
	started, err := startAtBranch(run, jj, dir, s.Branch, base, s.MergedHead, at, prepare)
	if err == nil {
		started.Base = base
	}
	return started, err
}

func startTaskBranch(ctx context.Context, git func(args ...string) (string, error), retries transientRetries, old, at, base string, prepare func() error) (StartedAt, error) {
	started := StartedAt{From: old, At: at, Base: base}
	switch {
	case old == "":
		return started, prepare()
	case prepare != nil:
		started.Moved = true
		return started, prepare()
	case old == at:
		return started, nil
	}
	started.At = old
	if err := needOriginCommit(ctx, git, retries, at); err != nil {
		return StartedAt{}, err
	}
	ahead, err := git("--no-replace-objects", "rev-list", "-1", old+".."+at)
	if err != nil {
		return StartedAt{}, fmt.Errorf("read whether %s holds commits that %s does not hold: %w", at, old, err)
	}
	started.BehindBase = ahead != ""
	return started, nil
}

func startHolds(ctx context.Context, git func(args ...string) (string, error), retries transientRetries, start, tip string) (bool, error) {
	for _, id := range []string{start, tip} {
		if err := needOriginCommit(ctx, git, retries, id); err != nil {
			return false, err
		}
	}
	missing, err := git("--no-replace-objects", "rev-list", "-1", start+".."+tip)
	if err != nil {
		return false, fmt.Errorf("read whether %s holds %s: %w", start, tip, err)
	}
	return missing == "", nil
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
		if !ok || !commitid.Valid(id) {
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
		if !commitid.Valid(value) {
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

func mergedBranchTip(ctx context.Context, git func(args ...string) (string, error), retries transientRetries, old, mergedHead string) (bool, error) {
	if old == mergedHead {
		return true, nil
	}
	for _, id := range []string{old, mergedHead} {
		if err := needOriginCommit(ctx, git, retries, id); err != nil {
			return false, err
		}
	}
	descendant, err := git("--no-replace-objects", "rev-list", "-1", "--ancestry-path="+old, old+".."+mergedHead)
	if err != nil {
		return false, fmt.Errorf("read whether %s is in the ancestry of %s: %w", old, mergedHead, err)
	}
	return descendant != "", nil
}

func moveOriginBranch(ctx context.Context, git func(args ...string) (string, error), retries transientRetries, ref, old, at string) error {
	if err := needOriginCommit(ctx, git, retries, at); err != nil {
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
	if _, err := git("push", "--no-follow-tags", "--recurse-submodules=no", "--force-with-lease="+ref+":"+old, "origin", at+":"+ref); err != nil {
		return fmt.Errorf("move %s from %s to %s on origin: %w", ref, old, at, err)
	}
	return nil
}

func needOriginCommit(ctx context.Context, git func(args ...string) (string, error), retries transientRetries, id string) error {
	if _, err := git("cat-file", "-e", id+"^{commit}"); err == nil {
		return nil
	}
	retries.verb = "fetch of " + id
	err := retries.run(ctx, func() (Result, error) {
		_, err := git("fetch", "--no-tags", "--no-write-fetch-head", "origin", id)
		return exitOf(err), err
	})
	if err != nil {
		return fmt.Errorf("fetch commit %s from origin: %w", id, err)
	}
	return nil
}

const startedAtTemplate = `commit_id ++ "|" ++ parents.map(|c| c.commit_id()).join(",")`

const refusedCommitsShown = 3

type StartedAt struct {
	Moved      bool
	From       string
	At         string
	BehindBase bool

	Base string
}

const startFetchKeeps = "--config=git.abandon-unreachable-commits=false"

func checkStartMergedHead(workspace, bookmark, mergedHead string) error {
	if mergedHead == "" {
		return fmt.Errorf("The start of %s in %s was given no merged head: without the merged pull request's final head the start cannot tell that pull request's commits from work only %s holds. The working copy did not move. Start again with the final head of the pull request whose merge the next change starts from.", bookmark, workspace, workspace)
	}
	if !commitid.Valid(mergedHead) {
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
	if !ok || !commitid.Valid(from) {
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
	listRows := func() (string, error) {
		return listBookmarkRows(func(template string) (string, error) {
			return run(jj, "bookmark", "list", "--all-remotes", exactName(bookmark), "-T", template, "--ignore-working-copy", "--color=never", "-R", workspace)
		})
	}
	printed, err := listRows()
	if err != nil {
		return StartedAt{}, err
	}
	rows, bad, ok := parseBookmarkRows(printed)
	if !ok {
		return StartedAt{}, fmt.Errorf("Bookmark %s's row %q is not the shape jj bookmark list prints. The working copy of %s did not move.", bookmark, bad, workspace)
	}
	if rows.origin.present && !rows.origin.tracked && !rows.origin.conflict && !rows.local.present {
		if _, err := run(jj, "bookmark", "track", originRow(bookmark), "--ignore-working-copy", "--color=never", "-R", workspace); err != nil {
			return StartedAt{}, err
		}
		printed, err = listRows()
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
		return StartedAt{}, fmt.Errorf("Bookmark %s is not tracked in %s. The working copy did not move. Track origin's branch with %s.",
			bookmark, workspace, wayOut(workspace, "bookmark", "track", originRow(bookmark)))
	case origin.present && !local.present:
		return StartedAt{}, fmt.Errorf("Bookmark %s is not in %s, though %s is tracked at %s: the local bookmark was deleted. The working copy did not move. Restore it with %s, then start again.",
			bookmark, workspace, originRow(bookmark), origin.added[0], wayOut(workspace, "bookmark", "set", jjString(bookmark), "-r", jjrevset.Origin(bookmark)))
	case !local.present:
		return StartedAt{}, fmt.Errorf("Bookmark %s is not in %s, and origin has no branch of that name. The working copy did not move. Use your brief's working-copy command to prepare the branch, then start again.", bookmark, workspace)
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

func sinceFirstRead(mergedHead, parents string) string {
	if parents == "" {
		return leftBehindRevset(mergedHead)
	}
	return "(" + leftBehindRevset(mergedHead) + ") ~ " + mergedAncestry(strings.Split(parents, ","))
}

func leftBehind(workspace string, work []string) error {
	return fmt.Errorf("The working copy of %s reaches work that no bookmark and no tag holds: %s. The working copy did not move. "+
		"Push that work, or put a bookmark on it with %s, then start again.",
		workspace, fewCommits(work), wayOut(workspace, "bookmark", "create", "<name>", "-r", "@"))
}

func conflictAtBranch(workspace, bookmark string, local bookmarkRow) error {
	return fmt.Errorf("Bookmark %s is conflicted. It adds %s and removes %s. The working copy of %s did not move. "+
		"To start at origin's branch, run %s. To keep a local commit instead, run %s with that commit.",
		bookmark, listed(local.added), listed(local.removed), workspace,
		wayOut(workspace, "bookmark", "set", jjString(bookmark), "-r", jjrevset.Origin(bookmark), "--allow-backwards"),
		wayOut(workspace, "bookmark", "set", jjString(bookmark), "-r", "<commit>"))
}

func originConflictAtBranch(workspace, bookmark string, origin bookmarkRow) error {
	return fmt.Errorf("Remote bookmark %s@origin is conflicted. It adds %s and removes %s. The working copy of %s did not move. "+
		"Only concurrent fetches leave the row conflicted; start again, and a later fetch settles it to origin's branch as it is then.",
		bookmark, listed(origin.added), listed(origin.removed), workspace)
}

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
