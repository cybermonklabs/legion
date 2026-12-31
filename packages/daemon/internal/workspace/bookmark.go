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

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/core/jjrevset"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

var (
	registeredWorkspace = regexp.MustCompile(`(?i)already (?:registered|exists)`)
	operationID         = regexp.MustCompile(`^[0-9a-f]+$`)
)

func createWorkspace(ctx context.Context, run Runner, workspace Workspace, log func(string)) error {
	return addWorkspace(ctx, run, workspace, log, nil)
}

type virtualCopy struct {
	base, record string
	held         *fetchCredential
}

func addWorkspace(ctx context.Context, run Runner, workspace Workspace, log func(string), virtual *virtualCopy) error {
	cloneDir := workspace.Clone
	remote, tracking := workspace.Bookmark+"@origin", originRow(workspace.Bookmark)
	rows, err := readBookmark(ctx, run, workspace, workspace.Bookmark)
	if err != nil {
		return err
	}
	local, origin := rows.local, rows.origin
	if workspace.Lattice && !origin.present && !origin.conflict {
		origin = rows.lattice
		remote, tracking = workspace.Bookmark+"@lattice", latticeRow(workspace.Bookmark)
	}
	var setAside []string
	if local.conflict && local.hasDeletedSide() && origin.tracked && !origin.present && !workspace.TaskCopy {
		if setAside, err = undescribedMove(ctx, run, workspace, local); err != nil {
			return err
		}
	}
	if len(setAside) == 0 {
		if err := workspaceBookmarkRefusal(workspace, rows); err != nil {
			return err
		}
	}
	var revision string
	switch {
	case local.present && !local.conflict:
		revision = local.added[0]
	case origin.present:
		if _, err := runCheckedOnClone(ctx, run, cloneDir, "bookmark", "track", tracking); err != nil {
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
			if workspace.Lattice {
				return fmt.Errorf("Branch %s has no local, published or imported bookmark. Prepare the branch with the working-copy command in the task brief", workspace.Bookmark)
			}
			return fmt.Errorf("Branch %s is neither in the shared clone %s nor on its origin. Could not create workspace %s. Use the working-copy instructions in the task brief to prepare the branch on origin",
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
	cloneDir, workspaceName := workspace.Clone, filepath.Base(workspace.Dir)
	if err := os.MkdirAll(filepath.Dir(workspace.Dir), 0o700); err != nil {
		return fmt.Errorf("create workspace parent: %w", err)
	}
	if virtual == nil && !workspace.Lattice {
		if err := removeGitWorktree(cloneDir, workspace.Dir); err != nil {
			return err
		}
	}

	add := []string{
		"jj", "workspace", "add", workspace.Dir, "--name", workspaceName, "--revision", byCommitID(revision), "--sparse-patterns", "empty", "-R", cloneDir,
	}
	if workspace.Lattice {
		add = append(add, "--no-colocate")
	}
	var env []string
	if virtual != nil {
		add = []string{
			"jj", "workspace", "add", "--working-copy", "vws", "--vws-base", virtual.base, "--vws-record", virtual.record,
			"--name", workspaceName, "--revision", byCommitID(revision), "--no-colocate", workspace.Dir, "-R", cloneDir,
		}
		env = virtual.held.remote.env
	}
	register := func() (Result, error) {
		result, err := runCommand(ctx, run, add, env, cloneDir)
		if virtual != nil {
			result.Stderr = virtual.held.scrub(result.Stderr)
		}
		return result, err
	}
	result, err := register()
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
		result, err := register()
		if _, err := checkedResult(add, result, err); err != nil {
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
		if !ok || !commitid.Valid(id) || described != "0" && described != "1" {
			return nil, fmt.Errorf("Bookmark %s's move %s printed %q, not a commit id and 0 or 1; workspace %s was not created", workspace.Bookmark, revset, line, workspace.Dir)
		}
		if described == "1" {
			return nil, nil
		}
		commits = append(commits, id)
	}
	return commits, nil
}

func workspaceBookmarkRefusal(workspace Workspace, rows bookmarkRows) error {
	local, origin := rows.local, rows.origin
	remote := workspace.Bookmark + "@origin"
	switch {
	case local.conflict:
		return conflictRefusal(workspace, local, origin)
	case local.present:
		return nil
	case origin.conflict:
		return fmt.Errorf("Remote bookmark %s is conflicted %s, which concurrent fetches leave; workspace %s was not created. Provision again: the next provisioning's fetch sets the row to origin's branch as it is then",
			remote, origin.sides(), workspace.Dir)
	case origin.present && origin.tracked:
		refusal := fmt.Sprintf("Bookmark %s was deleted in the shared clone %s and the deletion never pushed, while %s is tracked at %s; workspace %s was not created. "+
			"Restore it: %s. "+
			"Cancel the deletion, and the next provisioning adopts origin's branch: %s",
			workspace.Bookmark, workspace.Clone, remote, origin.added[0], workspace.Dir,
			wayOut(workspace.Clone, "bookmark", "set", jjString(workspace.Bookmark), "-r", jjrevset.Origin(workspace.Bookmark)),
			wayOut(workspace.Clone, "bookmark", "forget", exactName(workspace.Bookmark)))
		if !workspace.TaskCopy {
			refusal += fmt.Sprintf(". Start from %s instead: delete the branch on GitHub (the pull request's Delete branch button, or %s), and the next provisioning starts at %s",
				workspace.DefaultBranch, deleteOnGitHub(workspace), workspace.DefaultBranch)
		}
		return errors.New(refusal)
	default:
		return nil
	}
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
	local, origin, lattice bookmarkRow
}

// bookmarkRowTemplates print one row per side of a bookmark, its added and removed targets the
// present commits alone. From jj 0.48 on (jj-vcs/jj#7722) `added_targets` and `removed_targets` are
// `List<Option<Commit>>` and hold an absent entry for a deleted side, whose `commit_id()` jj prints
// as `<Error: No value set to Option<Commit>>`, so the first template drops each absent entry
// (`filter(|c| c)`) and a deleted side shows as one target fewer (hasDeletedSide). A jj before
// 0.48, which the daemon still runs from its PATH (minimumJJ), lists only present commits and
// refuses that filter as a type error (bookmarkTemplateRefusal); the second template is the one it
// reads, and prints the same rows there.
var bookmarkRowTemplates = [2]string{
	`if(remote, remote, "local") ++ "|" ++ if(present, "1", "0") ++ "|" ++ if(conflict, "1", "0") ++ "|" ++ if(tracked, "1", "0") ++ "|" ++ added_targets.filter(|c| c).map(|c| c.commit_id()).join(",") ++ "|" ++ removed_targets.filter(|c| c).map(|c| c.commit_id()).join(",") ++ "\n"`,
	`if(remote, remote, "local") ++ "|" ++ if(present, "1", "0") ++ "|" ++ if(conflict, "1", "0") ++ "|" ++ if(tracked, "1", "0") ++ "|" ++ added_targets.map(|c| c.commit_id()).join(",") ++ "|" ++ removed_targets.map(|c| c.commit_id()).join(",") ++ "\n"`,
}

// bookmarkTemplateRefusal is what a jj before 0.48 prints for the first of bookmarkRowTemplates.
const bookmarkTemplateRefusal = "Expected expression of type `Boolean`, but actual type is `Commit`"

// listBookmarkRows runs list with the first of bookmarkRowTemplates, and with the second where jj
// refuses the first's filter as a type error. list answers the rows jj printed, and its error
// carries jj's stderr.
func listBookmarkRows(list func(template string) (string, error)) (string, error) {
	printed, err := list(bookmarkRowTemplates[0])
	if err != nil && strings.Contains(err.Error(), bookmarkTemplateRefusal) {
		return list(bookmarkRowTemplates[1])
	}
	return printed, err
}

func readBookmark(ctx context.Context, run Runner, workspace Workspace, name string) (bookmarkRows, error) {
	var listed []string
	printed, err := listBookmarkRows(func(template string) (string, error) {
		list, err := onClone(workspace.Clone, "bookmark", "list", "--all-remotes", exactName(name), "-T", template)
		if err != nil {
			return "", err
		}
		listed = list
		result, err := runCommand(ctx, run, list, nil, workspace.Clone)
		if err != nil {
			return "", runFailure(list, result, err)
		}
		if result.ExitCode != 0 {
			return "", fmt.Errorf("Bookmark %s could not be resolved; workspace %s was not created: %w", name, workspace.Dir, commandFailure(list, result))
		}
		return result.Stdout, nil
	})
	if err != nil {
		return bookmarkRows{}, err
	}
	rows, bad, ok := parseBookmarkRows(printed)
	if !ok {
		return bookmarkRows{}, fmt.Errorf("Bookmark %s's row %q is not the shape %s prints; workspace %s was not created", name, bad, strings.Join(listed, " "), workspace.Dir)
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
		case "lattice":
			rows.lattice = row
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
		if !commitid.Valid(id) {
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

func RemoveIssue(ctx context.Context, run Runner, issue Workspace, store sync.Locker) error {
	copies, err := TaskCopies(issue)
	if err != nil {
		return err
	}
	for _, task := range copies {
		if err := Remove(ctx, run, task, store); err != nil {
			return fmt.Errorf("remove the working copy %s of a task of %s: %w", task.Dir, issue.Bookmark, err)
		}
	}
	return Remove(ctx, run, issue, store)
}

func Remove(ctx context.Context, run Runner, workspace Workspace, store sync.Locker) error {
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
	if registered {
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
	return slices.Contains(nonEmptyLines(out.Stdout), workspaceName), nil
}
