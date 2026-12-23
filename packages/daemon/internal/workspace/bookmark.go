package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/jjrevset"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

var (
	registeredWorkspace = regexp.MustCompile(`(?i)already (?:registered|exists)`)
	commitID            = regexp.MustCompile(`^[0-9a-f]{40}$`)
	operationID         = regexp.MustCompile(`^[0-9a-f]+$`)
)

func createWorkspace(ctx context.Context, run Runner, workspace Workspace, log func(string)) error {
	return addWorkspace(ctx, run, workspace, log, nil)
}

type virtualCopy struct {
	base, record string
	env          []string
}

func addWorkspace(ctx context.Context, run Runner, workspace Workspace, log func(string), virtual *virtualCopy) error {
	cloneDir := workspace.Clone
	remote := workspace.Bookmark + "@origin"
	rows, err := readBookmark(ctx, run, workspace, workspace.Bookmark)
	if err != nil {
		return err
	}
	local, origin := rows.local, rows.origin
	var revision string
	var setAside []string
	switch {
	case local.conflict:
		if local.hasDeletedSide() && origin.tracked && !origin.present && !workspace.TaskCopy {
			if setAside, err = undescribedMove(ctx, run, workspace, local); err != nil {
				return err
			}
		}
		if len(setAside) == 0 {
			return conflictRefusal(workspace, local, origin)
		}
	case local.present:
		revision = local.added[0]
	case origin.conflict:
		return fmt.Errorf("Remote bookmark %s is conflicted %s, which concurrent fetches leave; workspace %s was not created. Provision again: the next provisioning's fetch sets the row to origin's branch as it is then",
			remote, origin.sides(), workspace.Dir)
	case origin.present && origin.tracked:
		refusal := fmt.Sprintf("Bookmark %s was deleted in the shared clone %s and the deletion never pushed, while %s is tracked at %s; workspace %s was not created. "+
			"Restore it: %s. "+
			"Cancel the deletion, and the next provisioning adopts origin's branch: %s",
			workspace.Bookmark, cloneDir, remote, origin.added[0], workspace.Dir,
			wayOut(cloneDir, "bookmark", "set", jjString(workspace.Bookmark), "-r", jjrevset.Origin(workspace.Bookmark)),
			wayOut(cloneDir, "bookmark", "forget", exactName(workspace.Bookmark)))
		if !workspace.TaskCopy {
			refusal += fmt.Sprintf(". Start from %s instead: delete the branch on GitHub (the pull request's Delete branch button, or %s), and the next provisioning starts at %s",
				workspace.DefaultBranch, deleteOnGitHub(workspace), workspace.DefaultBranch)
		}
		return errors.New(refusal)
	case origin.present:
		if _, err := runCheckedOnClone(ctx, run, cloneDir, "bookmark", "track", originRow(workspace.Bookmark)); err != nil {
			return err
		}
		revision = origin.added[0]
		tracked, err := readBookmark(ctx, run, workspace, workspace.Bookmark)
		if err != nil {
			return err
		}
		if now := tracked.local; !now.present || now.conflict || now.added[0] != revision {
			return fmt.Errorf("Bookmark %s moved from %s to %s while it was being tracked; workspace %s was not created. Provision again: the next provisioning starts at origin's branch as it is then",
				remote, revision, listed(now.added), workspace.Dir)
		}
	}
	if revision == "" {
		if workspace.TaskCopy {
			return fmt.Errorf("Branch %s is neither in the shared clone %s nor on its origin; workspace %s was not created. A task's working copy starts at the task's branch, which the daemon makes on GitHub when the task starts",
				workspace.Bookmark, cloneDir, workspace.Dir)
		}
		if revision, err = baseCommit(ctx, run, workspace); err != nil {
			return err
		}
		if len(setAside) > 0 {
			if _, err := runCheckedOnClone(ctx, run, cloneDir, "bookmark", "delete", exactName(workspace.Bookmark)); err != nil {
				return err
			}
			log(fmt.Sprintf("Bookmark %s was moved after its last push onto commits nobody described (%s), and GitHub deleted its branch: workspace %s starts at %s. Those commits stay visible in the shared clone %s (git.abandon-unreachable-commits is false), recoverable by id",
				workspace.Bookmark, listed(setAside), workspace.Dir, workspace.DefaultBranch, cloneDir))
		}
	}
	return registerWorkspace(ctx, run, workspace, revision, virtual)
}

func registerWorkspace(ctx context.Context, run Runner, workspace Workspace, revision string, virtual *virtualCopy) error {
	cloneDir := workspace.Clone
	workspaceName := filepath.Base(workspace.Dir)
	if err := os.MkdirAll(filepath.Dir(workspace.Dir), 0o700); err != nil {
		return fmt.Errorf("create workspace parent: %w", err)
	}
	if virtual == nil {
		if err := removeGitWorktree(cloneDir, workspace.Dir); err != nil {
			return err
		}
	}

	add := []string{
		"jj", "workspace", "add", workspace.Dir, "--name", workspaceName, "--revision", byCommitID(revision), "--sparse-patterns", "empty", "-R", cloneDir,
	}
	var env []string
	if virtual != nil {
		add = []string{
			"jj", "workspace", "add", "--working-copy", "vws", "--vws-base", virtual.base, "--vws-record", virtual.record,
			"--name", workspaceName, "--revision", byCommitID(revision), "--no-colocate", workspace.Dir, "-R", cloneDir,
		}
		env = virtual.env
	}
	result, err := runCommand(ctx, run, add, env, cloneDir)
	if err != nil {
		return runFailure(add, result, err)
	}
	forgotten := result.ExitCode != 0
	if forgotten {
		if !registeredWorkspace.MatchString(result.Stderr) {
			return commandFailure(add, result)
		}
		if _, err := runCheckedOnClone(ctx, run, cloneDir, "workspace", "forget", workspaceName); err != nil {
			return err
		}
		if _, err := RunChecked(ctx, run, add, env, cloneDir); err != nil {
			return err
		}
	}
	if virtual == nil {
		if err := writeCheckoutMarker(workspace.Dir); err != nil {
			return err
		}
	}
	return RecordCreated(workspace.Dir, time.Now())
}

func undescribedMove(ctx context.Context, run Runner, workspace Workspace, local bookmarkRow) ([]string, error) {
	revset := "(" + byCommitID(local.removed...) + ")..(" + byCommitID(local.added...) + ")"
	result, err := runCheckedOnClone(ctx, run, workspace.Clone, "log", "-r", revset, "--reversed", "--no-graph", "-T", `commit_id ++ "|" ++ if(description, "1", "0") ++ "\n"`)
	if err != nil {
		return nil, err
	}
	var commits []string
	for _, line := range nonEmptyLines(result.Stdout) {
		id, described, ok := strings.Cut(line, "|")
		if !ok || !commitID.MatchString(id) || described != "0" && described != "1" {
			return nil, fmt.Errorf("Bookmark %s's move %s printed %q, not a commit id and 0 or 1; workspace %s was not created", workspace.Bookmark, revset, line, workspace.Dir)
		}
		if described == "1" {
			return nil, nil
		}
		commits = append(commits, id)
	}
	return commits, nil
}

func conflictRefusal(workspace Workspace, local, origin bookmarkRow) error {
	keep, commit := "its added commit", byCommitID(local.added[0])
	if len(local.added) > 1 {
		keep, commit = "one of its added commits", "<commit>"
	}
	refusal := fmt.Sprintf("Bookmark %s is conflicted %s; workspace %s was not created. Keep %s: %s",
		workspace.Bookmark, local.sides(), workspace.Dir, keep, wayOut(workspace.Clone, "bookmark", "set", jjString(workspace.Bookmark), "-r", commit))
	if workspace.TaskCopy {
		return errors.New(refusal)
	}
	startAtBase := wayOut(workspace.Clone, "bookmark", "delete", exactName(workspace.Bookmark))
	if origin.present {
		startAtBase = "delete the branch on GitHub (the pull request's Delete branch button, or " + deleteOnGitHub(workspace) + ") and run " + startAtBase
	}
	return fmt.Errorf("%s. Start from %s instead: %s, and the next provisioning starts at %s", refusal, workspace.DefaultBranch, startAtBase, workspace.DefaultBranch)
}

func baseCommit(ctx context.Context, run Runner, workspace Workspace) (string, error) {
	branch := workspace.DefaultBranch
	remote := branch + "@origin"
	rows, err := readBookmark(ctx, run, workspace, branch)
	if err != nil {
		return "", err
	}
	switch base, origin := rows.local, rows.origin; {
	case base.conflict:
		return "", fmt.Errorf("Bookmark %s is conflicted %s; workspace %s was not created. Keep origin's: %s, and the next provisioning starts there",
			branch, base.sides(), workspace.Dir, wayOut(workspace.Clone, "bookmark", "set", jjString(branch), "-r", jjrevset.Origin(branch), "--allow-backwards"))
	case base.present:
		return base.added[0], nil
	case origin.conflict:
		return "", fmt.Errorf("Remote bookmark %s is conflicted %s, which concurrent fetches leave, and %s is not in the shared clone %s; workspace %s was not created. Provision again: the next provisioning's fetch sets the row to origin's %s as it is then",
			remote, origin.sides(), branch, workspace.Clone, workspace.Dir, branch)
	case origin.present && origin.tracked:
		return "", fmt.Errorf("Bookmark %s was deleted in the shared clone %s while %s is tracked at %s; workspace %s was not created. Restore it: %s, and the next provisioning starts there",
			branch, workspace.Clone, remote, origin.added[0], workspace.Dir, wayOut(workspace.Clone, "bookmark", "set", jjString(branch), "-r", jjrevset.Origin(branch)))
	case origin.present:
		return "", fmt.Errorf("Bookmark %s is not tracked in the shared clone %s, where %s is at %s untracked; workspace %s was not created. Track it: %s, and the next provisioning starts there",
			branch, workspace.Clone, remote, origin.added[0], workspace.Dir, wayOut(workspace.Clone, "bookmark", "track", originRow(branch)))
	default:
		return "", fmt.Errorf("Bookmark %s is not in the shared clone %s; workspace %s was not created. An issue with no branch starts at the repository's default branch, which GitHub names %s",
			branch, workspace.Clone, workspace.Dir, branch)
	}
}

func wayOut(cloneDir string, args ...string) string {
	argv, err := onClone(cloneDir, args...)
	if err != nil {
		return "`<invalid workspace clone directory>`"
	}
	return "`" + shellprefix.Command(argv) + "`"
}

func exactName(name string) string { return "exact:" + jjString(name) }

func originRow(name string) string { return jjString(name) + "@origin" }

func deleteOnGitHub(workspace Workspace) string {
	return "`" + shellprefix.Command([]string{"gh", "api", "-X", "DELETE", "repos/" + workspace.Repo.String() + "/git/refs/heads/" + workspace.Bookmark}) + "`"
}

type bookmarkRow struct {
	present, conflict, tracked bool
	added, removed             []string
}

func (r bookmarkRow) sides() string {
	sides := fmt.Sprintf("(adds %s; removes %s)", listed(r.added), listed(r.removed))
	if r.hasDeletedSide() {
		sides += ", one side a deletion"
	}
	return sides
}

func (r bookmarkRow) hasDeletedSide() bool {
	return len(r.added) <= len(r.removed)
}

type bookmarkRows struct {
	local, origin bookmarkRow
}

const bookmarkRowTemplate = `if(remote, remote, "local") ++ "|" ++ if(present, "1", "0") ++ "|" ++ if(conflict, "1", "0") ++ "|" ++ if(tracked, "1", "0") ++ "|" ++ added_targets.map(|c| c.commit_id()).join(",") ++ "|" ++ removed_targets.map(|c| c.commit_id()).join(",") ++ "\n"`

func readBookmark(ctx context.Context, run Runner, workspace Workspace, name string) (bookmarkRows, error) {
	list, err := onClone(workspace.Clone, "bookmark", "list", "--all-remotes", exactName(name), "-T", bookmarkRowTemplate)
	if err != nil {
		return bookmarkRows{}, err
	}
	result, err := runCommand(ctx, run, list, nil, workspace.Clone)
	if err != nil {
		return bookmarkRows{}, runFailure(list, result, err)
	}
	if result.ExitCode != 0 {
		return bookmarkRows{}, fmt.Errorf("Bookmark %s could not be resolved; workspace %s was not created: %w", name, workspace.Dir, commandFailure(list, result))
	}
	rows, bad, ok := parseBookmarkRows(result.Stdout)
	if !ok {
		return bookmarkRows{}, fmt.Errorf("Bookmark %s's row %q is not the shape %s prints; workspace %s was not created", name, bad, strings.Join(list, " "), workspace.Dir)
	}
	return rows, nil
}

func parseBookmarkRows(out string) (rows bookmarkRows, bad string, ok bool) {
	seen := map[string]bool{}
	for _, line := range nonEmptyLines(out) {
		where, row, valid := parseBookmarkRow(line)
		if !valid || seen[where] {
			return bookmarkRows{}, line, false
		}
		seen[where] = true
		switch where {
		case "local":
			rows.local = row
		case "origin":
			rows.origin = row
		}
	}
	return rows, "", true
}

func parseBookmarkRow(line string) (string, bookmarkRow, bool) {
	fields := strings.Split(line, "|")
	if len(fields) != 6 {
		return "", bookmarkRow{}, false
	}
	var flags [3]bool
	for i, field := range fields[1:4] {
		switch field {
		case "1":
			flags[i] = true
		case "0":
		default:
			return "", bookmarkRow{}, false
		}
	}
	row := bookmarkRow{present: flags[0], conflict: flags[1], tracked: flags[2], added: commitList(fields[4]), removed: commitList(fields[5])}
	for _, id := range slices.Concat(row.added, row.removed) {
		if !commitID.MatchString(id) {
			return "", bookmarkRow{}, false
		}
	}
	switch {
	case row.conflict && len(row.added) == 0:
		return "", bookmarkRow{}, false
	case row.present && !row.conflict && (len(row.added) != 1 || len(row.removed) != 0):
		return "", bookmarkRow{}, false
	}
	return fields[0], row, true
}

func commitList(field string) []string {
	if field == "" {
		return nil
	}
	return strings.Split(field, ",")
}

func listed(commits []string) string {
	if len(commits) == 0 {
		return "nothing"
	}
	return strings.Join(commits, ", ")
}

func nonEmptyLines(value string) []string {
	var lines []string
	for _, line := range strings.Split(value, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines
}

func ownCommitsRevset(workspaceName string) string {
	return "::" + workspaceName + "@ ~ ::(working_copies() ~ " + workspaceName + "@) ~ ::(bookmarks() | remote_bookmarks() | tags())"
}

const removingSuffix = ".removing"

func removingPath(dir string) string { return dir + removingSuffix }

// RemoveIssue removes every task working copy before the issue's own, including copies of
// earlier generations and interrupted removals. Discovery runs as the same owner as Remove:
// under a pane user the daemon may not read the directory holding those copies.
func RemoveIssue(ctx context.Context, run Runner, issue Workspace, store sync.Locker) error {
	return removeIssue(ctx, run, issue, store, false)
}

func removeIssue(ctx context.Context, run Runner, issue Workspace, store sync.Locker, discard bool) error {
	copies, err := issueCopies(issue, true)
	if err != nil {
		return err
	}
	for _, copy := range copies {
		part := strings.TrimPrefix(copy.Dir, issue.Dir+".")
		if err := remove(ctx, run, copy, store, discard || isSessionCopyPart(part)); err != nil {
			return fmt.Errorf("remove working copy %s of %s: %w", copy.Dir, issue.Bookmark, err)
		}
	}
	return remove(ctx, run, issue, store, discard)
}

// Remove ports workspace.ts's removeIssueWorkspace, with one addition: the workspace directory is
// renamed aside (removingSuffix) before the slower recursive delete that actually frees the
// space, so a kill partway through that delete leaves the renamed-aside name rather than a
// half-deleted tree at the original one. The rename goes first so a crash leaves the
// registered-but-missing state that Provision repairs with forget and add. jj's forget leaves the
// colocated worktree of a directory already gone, so Remove deletes that entry itself, also when
// the workspace is neither registered nor present (a crash after the forget). workspace is
// Location's, which names the clone; any other is refused before anything is removed.
//
// store is the repository's store lock, the one a provision is handed as Request.StoreLock (nil
// holds nothing). Remove holds it for every command on the shared clone, the rename aside and the
// git worktree entry's removal, and lets it go before it deletes the aside directory: that delete's
// time follows the workspace's size, and it touches nothing of the clone's, so the provisions of the
// repository's other issues do not wait for it. An aside directory a crash left before its delete
// is cleared by the issue's next provision or Remove, before either takes the lock.
func Remove(ctx context.Context, run Runner, workspace Workspace, store sync.Locker) error {
	return remove(ctx, run, workspace, store, false)
}

func remove(ctx context.Context, run Runner, workspace Workspace, store sync.Locker, discard bool) error {
	if !located(workspace) {
		return fmt.Errorf("workspace to remove (%#v) is not a workspace Location names", workspace)
	}
	if _, err := guardWorkspace(workspace.Dir, workspace.Clone, false); err != nil {
		return err
	}
	aside := removingPath(workspace.Dir)
	if err := rolefile.RemoveTree(aside); err != nil {
		return fmt.Errorf("clear a stale removal-in-progress directory: %w", err)
	}
	held := &storeLock{locker: store}
	held.lock()
	defer held.unlock()
	cloneDir, workspaceName := workspace.Clone, filepath.Base(workspace.Dir)
	cloneExists, err := pathExists(filepath.Join(cloneDir, ".jj"))
	if err != nil {
		return err
	}
	registered := false
	var commits []string
	if cloneExists {
		registered, err = workspaceRegistered(ctx, run, cloneDir, workspaceName)
		if err != nil {
			return err
		}
	}
	if registered && !discard {
		own, err := runCheckedOnClone(ctx, run, cloneDir, "log", "-r", ownCommitsRevset(workspaceName), "--no-graph", "-T", `commit_id ++ "\n"`)
		if err != nil {
			return err
		}
		commits = nonEmptyLines(own.Stdout)
	}
	if present, err := pathExists(workspace.Dir); err != nil {
		return err
	} else if present {
		if err := os.Rename(workspace.Dir, aside); err != nil {
			return fmt.Errorf("rename workspace directory aside before removing it: %w", err)
		}
	}
	if registered {
		if len(commits) > 0 {
			if _, err := runCheckedOnClone(ctx, run, cloneDir, "abandon", "-r", byCommitID(commits...)); err != nil {
				return err
			}
		}
		if _, err := runCheckedOnClone(ctx, run, cloneDir, "workspace", "forget", workspaceName); err != nil {
			return err
		}
	}
	if cloneExists {
		if err := removeGitWorktree(cloneDir, workspace.Dir); err != nil {
			return err
		}
	}
	held.unlock()
	if err := rolefile.RemoveTree(aside); err != nil {
		return fmt.Errorf("remove workspace directory: %w", err)
	}
	return nil
}

func workspaceRegistered(ctx context.Context, run Runner, cloneDir, workspaceName string) (bool, error) {
	out, err := runCheckedOnClone(ctx, run, cloneDir, "workspace", "list", "-T", `name ++ "\n"`)
	if err != nil {
		return false, err
	}
	names := nonEmptyLines(out.Stdout)
	return slices.Contains(names, workspaceName) || slices.Contains(names, jjString(workspaceName)), nil
}
