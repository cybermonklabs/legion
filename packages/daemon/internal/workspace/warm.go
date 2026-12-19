package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

// WarmIssue is the issue key of the warm workspace: the workspace a warm fill provisions at the
// default branch, for no issue, on a volume that is then saved as a snapshot each issue pod's new
// volume is made from (`legion workspace-init provision --issue LEGIONWARM-0`). No Dispatch issue
// has number 0, so no issue's workspace, branch or bookmark is ever this one's.
const WarmIssue = "LEGIONWARM-0"

// adoptMarkerFile is the marker adoptWarmWorkspace writes in the issue's new workspace the moment
// its `jj workspace add` has made it, and removes once the workspace holds the warm workspace's
// files, checked out at the issue's start. A workspace that carries it was cut short somewhere in
// that adoption, so the next provision resets it (prepareCheckoutMarker) and adds the issue's
// workspace again: from the warm workspace where that is still there, whole and holding files
// (warmWorkspace), and otherwise by a checkout of every file. Its sparse patterns cannot say it was
// cut short: they are the warm workspace's whole tree from the moment its state is copied in.
const adoptMarkerFile = "legion-adopting"

// warmStampFile is the file in the warm workspace's `.jj` that a warm fill writes last
// (StampWarmWorkspace): the version line of the jj that wrote the workspace's working-copy state.
// adoptWarmWorkspace copies that state into the issue's workspace as jj wrote it, so a volume whose
// state another jj wrote is not adopted.
const warmStampFile = "legion-warm"

// StampWarmWorkspace marks the warm workspace a warm fill just provisioned as one an issue may
// adopt (warmStampFile), with the version of the jj that wrote it.
func StampWarmWorkspace(ctx context.Context, run Runner, warm Workspace) error {
	version, err := jjVersion(ctx, run, warm)
	if err != nil {
		return err
	}
	return writeFileIn(filepath.Join(warm.Dir, ".jj", warmStampFile), []byte(version+"\n"))
}

// jjVersion is the version line of the jj provisioning runs, read in the directory of warm's
// workspaces, which no Jujutsu repository holds: the runner refuses a jj command with no -R in a
// clone, whose repository such a command would read.
func jjVersion(ctx context.Context, run Runner, warm Workspace) (string, error) {
	result, err := RunChecked(ctx, run, []string{"jj", "--version"}, nil, filepath.Dir(warm.Dir))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(result.Stdout), nil
}

// jjUpdateStaleSkipsSnapshot is whether the jj provisioning runs offers `jj workspace update-stale
// --no-snapshot`, read from that command's help in dir, which no Jujutsu repository holds. A jj
// without it, or a help that does not read, answers false, and the adoption's update takes jj's two
// snapshots, as every jj before the flag does.
func jjUpdateStaleSkipsSnapshot(ctx context.Context, run Runner, dir string) bool {
	result, err := RunChecked(ctx, run, []string{"jj", "workspace", "update-stale", "--help"}, nil, dir)
	return err == nil && strings.Contains(result.Stdout, "--no-snapshot")
}

// warmWorkspace is the warm workspace on workspace's volume (WarmIssue's, beside the issue's), the
// commit its files are, and whether provisioning may hand it to workspace's issue: it is there and
// whole (Unprovisioned answers ""), its warm fill stamped it with the jj that runs here
// (warmStampFile), and its working-copy commit is empty with one parent, the commit its files are.
// The warm workspace itself and a task's working copy take none.
//
// A warm workspace that is there but fails any of those, or whose state cannot be read, is logged
// with the reason, removed (discardWarmWorkspace) and not adopted: the issue's workspace is then
// added and checked out whole, as on a volume that holds no warm workspace, so a fault of the warm
// volume costs time and never the provision, and the volume does not hold two copies of the tree.
// Only Location's refusal of the issue's own layout is an error.
func warmWorkspace(ctx context.Context, run Runner, stateDir string, workspace Workspace, log func(string)) (Workspace, string, bool, error) {
	if workspace.TaskCopy || workspace.Bookmark == Bookmark(WarmIssue) {
		return Workspace{}, "", false, nil
	}
	warm, err := Location(stateDir, workspace.Repo, WarmIssue)
	if err != nil {
		return Workspace{}, "", false, err
	}
	exists, err := pathExists(warm.Dir)
	if err == nil && !exists {
		return Workspace{}, "", false, nil
	}
	pass := func(why string) (Workspace, string, bool, error) {
		log(fmt.Sprintf("The volume holds the warm workspace %s; it is not adopted (%s), so it is removed and workspace %s is checked out whole", warm.Dir, why, workspace.Dir))
		discardWarmWorkspace(ctx, run, warm, log)
		return Workspace{}, "", false, nil
	}
	if err != nil {
		return pass(err.Error())
	}
	if why, err := Unprovisioned(ctx, run, warm); err != nil {
		return pass(err.Error())
	} else if why != "" {
		return pass(why)
	}
	entries, err := os.ReadDir(warm.Dir)
	if err != nil {
		return pass(err.Error())
	}
	if !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() != ".jj" && e.Name() != ".git" }) {
		return pass("it holds no file: an adoption moved them out and stopped before it forgot the warm workspace")
	}
	stamp, err := os.ReadFile(filepath.Join(warm.Dir, ".jj", warmStampFile))
	if errors.Is(err, fs.ErrNotExist) {
		return pass("no warm fill stamped it")
	}
	if err != nil {
		return pass(err.Error())
	}
	version, err := jjVersion(ctx, run, warm)
	if err != nil {
		return pass(err.Error())
	}
	if got := strings.TrimSpace(string(stamp)); got != version {
		return pass(fmt.Sprintf("%s wrote its working-copy state, and %s runs here", got, version))
	}
	name := filepath.Base(warm.Dir)
	parents, err := runCheckedOnClone(ctx, run, warm.Clone, "log", "--no-graph", "-r", name+"@ & empty()", "-T", `parents.map(|c| c.commit_id()).join(" ") ++ "\n"`)
	if err != nil {
		return pass(err.Error())
	}
	lines := nonEmptyLines(parents.Stdout)
	if len(lines) != 1 || !commitID.MatchString(lines[0]) {
		return pass(fmt.Sprintf("its working-copy commit is not an empty commit with one parent: %q", parents.Stdout))
	}
	warm.DefaultBranch = workspace.DefaultBranch
	return warm, lines[0], true, nil
}

// discardWarmWorkspace removes a warm workspace provisioning does not adopt: its registration in
// the clone, its git worktree entry, its bookmark and then its directory, so a stop leaves no
// bookmark behind a directory that is gone. Each step that fails is logged and the next one runs:
// what is left costs only room on the volume.
func discardWarmWorkspace(ctx context.Context, run Runner, warm Workspace, log func(string)) {
	if _, err := runCheckedOnClone(ctx, run, warm.Clone, "workspace", "forget", filepath.Base(warm.Dir)); err != nil {
		log(fmt.Sprintf("Forget the warm workspace %s: %v", warm.Dir, err))
	}
	if err := removeGitWorktree(warm.Clone, warm.Dir); err != nil {
		log(fmt.Sprintf("Remove the git worktree entry of the warm workspace %s: %v", warm.Dir, err))
	}
	if err := deleteWarmBookmark(ctx, run, warm); err != nil {
		log(fmt.Sprintf("Delete the bookmark %s: %v", warm.Bookmark, err))
	}
	if err := rolefile.RemoveTree(warm.Dir); err != nil {
		log(fmt.Sprintf("Remove the warm workspace %s: %v", warm.Dir, err))
	}
}

// deleteWarmBookmark deletes the warm workspace's bookmark from the clone where it is there.
func deleteWarmBookmark(ctx context.Context, run Runner, warm Workspace) error {
	rows, err := readBookmark(ctx, run, warm, warm.Bookmark)
	if err != nil {
		return err
	}
	if !rows.local.present && !rows.local.conflict {
		return nil
	}
	_, err = runCheckedOnClone(ctx, run, warm.Clone, "bookmark", "delete", exactName(warm.Bookmark))
	return err
}

// adoptWarmWorkspace makes the files of the warm workspace on the volume the issue's own, in place
// of the checkout of every file: the warm workspace holds every file of base, the commit of the
// default branch the warm fill found, so only the files that differ between base and the issue's
// start are written. The issue's workspace starts where createWorkspace would start it
// (workspaceStart), and its bookmark is set on its working-copy commit where that start is the
// default branch, as createWorkspace sets it.
//
// No step snapshots a working copy, which reads every file's metadata: the issue's workspace is
// added at base with no file (addWorkspace), as createWorkspace adds one; the warm workspace's
// files move into it, one rename for each entry at its top; jj's record of them (the warm
// workspace's `.jj/working_copy/tree_state`, its sparse patterns and the state of each file) is
// copied over the new workspace's, which then reads as base's whole tree, checked out; the warm
// workspace is forgotten, its bookmark deleted and its directory removed, in that order, so a stop
// leaves no bookmark behind a directory that is gone; the working-copy commit moves onto the
// issue's start without a snapshot (`jj new --ignore-working-copy`), and `jj workspace
// update-stale` writes the files that differ. A stop anywhere from the add to the end leaves the
// issue's workspace marked (adoptMarkerFile), which the next provision resets.
func adoptWarmWorkspace(ctx context.Context, run Runner, workspace, warm Workspace, base string, bound time.Duration, log func(string)) error {
	revision, fromBase, err := workspaceStart(ctx, run, workspace, log)
	if err != nil {
		return err
	}
	if err := addWorkspace(ctx, run, workspace, base); err != nil {
		return err
	}
	if err := writeMarker(workspace.Dir, adoptMarkerFile, "adoption marker"); err != nil {
		return err
	}
	if err := RecordCreated(workspace.Dir, time.Now()); err != nil {
		return err
	}
	entries, err := os.ReadDir(warm.Dir)
	if err != nil {
		return fmt.Errorf("adopt warm workspace %s: %w", warm.Dir, err)
	}
	for _, entry := range entries {
		if name := entry.Name(); name != ".jj" && name != ".git" {
			if err := os.Rename(filepath.Join(warm.Dir, name), filepath.Join(workspace.Dir, name)); err != nil {
				return fmt.Errorf("adopt warm workspace %s: %w", warm.Dir, err)
			}
		}
	}
	state, err := os.ReadFile(filepath.Join(warm.Dir, ".jj", "working_copy", "tree_state"))
	if err != nil {
		return fmt.Errorf("adopt warm workspace %s: %w", warm.Dir, err)
	}
	if err := writeFileIn(filepath.Join(workspace.Dir, ".jj", "working_copy", "tree_state"), state); err != nil {
		return fmt.Errorf("adopt warm workspace %s: %w", warm.Dir, err)
	}
	if _, err := runCheckedOnClone(ctx, run, workspace.Clone, "workspace", "forget", filepath.Base(warm.Dir)); err != nil {
		return err
	}
	if err := removeGitWorktree(workspace.Clone, warm.Dir); err != nil {
		return err
	}
	if err := deleteWarmBookmark(ctx, run, warm); err != nil {
		return err
	}
	if err := rolefile.RemoveTree(warm.Dir); err != nil {
		return fmt.Errorf("remove warm workspace %s: %w", warm.Dir, err)
	}
	if _, err := RunCheckedIn(ctx, run, workspace, []string{"jj", "new", byCommitID(revision), "--ignore-working-copy"}); err != nil {
		return err
	}
	updateStale := []string{"jj", "workspace", "update-stale"}
	if jjUpdateStaleSkipsSnapshot(ctx, run, filepath.Dir(workspace.Dir)) {
		// The working copy is the warm fill's, unchanged since jj recorded it, so the two snapshots
		// `update-stale` takes, each a read of every file's metadata (46 s and 28 s of a 75 s update
		// for 452,000 files on a gVisor pod's disk made from an image), would find nothing.
		updateStale = append(updateStale, "--no-snapshot")
	}
	if _, err := runCheckedInWithin(ctx, run, workspace, bound, updateStale); err != nil {
		return fmt.Errorf("check out workspace %s: %w", workspace.Dir, err)
	}
	if fromBase {
		if _, err := RunCheckedIn(ctx, run, workspace, []string{"jj", "bookmark", "set", jjString(workspace.Bookmark), "-r", "@", "--ignore-working-copy"}); err != nil {
			return err
		}
	}
	log(fmt.Sprintf("Workspace %s holds the files of the warm workspace the volume held at %s (%s), moved onto %s", workspace.Dir, warm.Dir, base, revision))
	return removeMarker(workspace.Dir, adoptMarkerFile, "adoption marker")
}

// writeFileIn writes body to path through a temporary sibling renamed into place, so a stop leaves
// the old file or the new one whole.
func writeFileIn(path string, body []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// writeMarker, hasMarker and removeMarker write, read and remove the marker file name in dir's
// `.jj` (what names it in an error): the checkout marker (checkoutMarkerFile) and the adoption
// marker (adoptMarkerFile). Each opens `.jj` without following a link (openJJ) and the marker
// under that descriptor (rolefile), since a role can write the workspace.
func writeMarker(dir, name, what string) error {
	jj, err := openJJ(dir, nil)
	if err != nil {
		return fmt.Errorf("write %s of workspace %s: %w", what, dir, err)
	}
	defer jj.Close()
	file, err := rolefile.OpenRegular(int(jj.Fd()), name, filepath.Join(jj.Name(), name), unix.O_WRONLY|unix.O_CREAT|unix.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("write %s of workspace %s: %w", what, dir, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("write %s of workspace %s: %w", what, dir, err)
	}
	return nil
}

func hasMarker(dir, name, what string) (bool, error) {
	jj, err := openJJ(dir, nil)
	if err != nil {
		return false, fmt.Errorf("read %s of workspace %s: %w", what, dir, err)
	}
	defer jj.Close()
	file, err := rolefile.OpenRegular(int(jj.Fd()), name, filepath.Join(jj.Name(), name), unix.O_RDONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s of workspace %s: %w", what, dir, err)
	}
	file.Close()
	return true, nil
}

func removeMarker(dir, name, what string) error {
	jj, err := openJJ(dir, nil)
	if err != nil {
		return fmt.Errorf("remove %s of workspace %s: %w", what, dir, err)
	}
	defer jj.Close()
	if err := rolefile.Unlinkat(int(jj.Fd()), name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("remove %s of workspace %s: %w", what, dir, &fs.PathError{
			Op:   "unlinkat",
			Path: filepath.Join(jj.Name(), name),
			Err:  err,
		})
	}
	return nil
}
