package workspace

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/core/jjrevset"
)

const startedAtTemplate = `commit_id ++ "|" ++ parents.map(|c| c.commit_id()).join(",")`

const refusedCommitsShown = 3

type StartedAt struct {
	Moved      bool
	From       string
	At         string
	BehindBase bool
}

const startFetchKeeps = "--config=git.abandon-unreachable-commits=false"

func StartAtBranch(run func(args ...string) (string, error), jj, workspace, bookmark, base, mergedHead string) (StartedAt, error) {
	if mergedHead == "" {
		return StartedAt{}, fmt.Errorf("The start of %s in %s was given no merged head: without the merged pull request's final head the start cannot tell that pull request's commits from work only %s holds. The working copy did not move. Start again with the final head of the pull request whose merge the next change starts from.", bookmark, workspace, workspace)
	}
	if !commitid.Valid(mergedHead) {
		return StartedAt{}, fmt.Errorf("The start of %s in %s was given %q as the merged head, not a commit id: a merged head subtracts its ancestry from the work a move would leave behind. The working copy did not move. Start again with the final head of the pull request whose merge the next change starts from.", bookmark, workspace, mergedHead)
	}
	before, err := run(jj, "log", "-r", "@", "--no-graph", "-T", startedAtTemplate, "--color=never", "-R", workspace)
	if err != nil {
		return StartedAt{}, err
	}
	from, parents, ok := strings.Cut(before, "|")
	if !ok || !commitid.Valid(from) {
		return StartedAt{}, fmt.Errorf("jj answered %q for the working copy of %s, not its commit and its parents. The working copy did not move.", before, workspace)
	}
	left, err := run(jj, "log", "-r", leftBehindRevset(mergedHead), "--no-graph", "-T", `commit_id ++ "\n"`, "--ignore-working-copy", "--color=never", "-R", workspace)
	if err != nil {
		return StartedAt{}, err
	}
	if _, err := run(jj, "git", "fetch", "--remote", "origin", "--branch", exactName(bookmark), "--branch", exactName(base), "--ignore-working-copy", startFetchKeeps, "-R", workspace); err != nil {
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
		return StartedAt{}, fmt.Errorf("Bookmark %s is not tracked in %s. The working copy did not move. Track origin's branch with %s.",
			bookmark, workspace, wayOut(workspace, "bookmark", "track", originRow(bookmark)))
	case origin.present && !local.present:
		return StartedAt{}, fmt.Errorf("Bookmark %s is not in %s, though %s is tracked at %s: the local bookmark was deleted. The working copy did not move. Restore it with %s, then start again.",
			bookmark, workspace, originRow(bookmark), origin.added[0], wayOut(workspace, "bookmark", "set", jjString(bookmark), "-r", jjrevset.Origin(bookmark)))
	case !local.present:
		return StartedAt{}, fmt.Errorf("Bookmark %s is not in %s, and origin has no branch of that name: the fetch found no branch to start at. The working copy did not move. Create the branch on origin first, as the daemon's issue branch row does, then start again.", bookmark, workspace)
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

	ahead, err := run(jj, "log", "-r", "remote_bookmarks("+exactName(base)+", "+exactName("origin")+") ~ ::"+byCommitID(at),
		"--limit", "1", "--no-graph", "-T", `commit_id ++ "\n"`, "--ignore-working-copy", "--color=never", "-R", workspace)
	if err != nil {
		return StartedAt{}, err
	}
	started := StartedAt{From: from, At: at, BehindBase: strings.TrimSpace(ahead) != ""}
	if parents == at {
		return started, nil
	}
	if work := OutputLines(left); len(work) > 0 {
		return StartedAt{}, leftBehind(workspace, work)
	}
	again, err := run(jj, "log", "-r", sinceFirstRead(mergedHead, parents), "--no-graph", "-T", `commit_id ++ "\n"`, "--color=never", "-R", workspace)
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

func mergedAncestry(mergedHeads []string) string {
	named := make([]string, len(mergedHeads))
	for i, head := range mergedHeads {
		named[i] = "present(commit_id(" + head + "))"
	}
	return "::(" + strings.Join(named, " | ") + ")"
}

func leftBehindRevset(mergedHead string) string {
	return fmt.Sprintf(`(::@ ~ (::(bookmarks() | remote_bookmarks() | tags() | (working_copies() ~ @)) | %s)) ~ (empty() & description(exact:""))`, mergedAncestry([]string{mergedHead}))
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
