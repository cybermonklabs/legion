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

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// LatticeServerEnv names the Lattice endpoint in the roles container. An operator can set it in a
// pod that uses no Lattice (runtime.kubernetes.pod.env), as before Lattice, so it turns on nothing:
// LatticeWorkspaceEnv does.
const LatticeServerEnv = "LEGION_LATTICE_SERVER"

// LatticeWorkspaceEnv names the Lattice issue workspace of the pod. The launcher alone sets it, in
// its own environment and in each role start, when the issue workspace on disk is a Lattice issue
// workspace and the roles container names a Lattice server, and removes any other value. Every
// Lattice behavior of the pod starts only where it is set.
const LatticeWorkspaceEnv = "LEGION_LATTICE_WORKSPACE"

// LatticeVwsd is the worker image's Lattice workspace save and restore tool.
const LatticeVwsd = "/opt/lattice/bin/vwsd"

const latticeCAFile = "/etc/lattice/ca.crt"
const latticeTokenFile = "/var/run/secrets/lattice/token"

const latticeRestoreNoSave = 3

// LatticeScratchDir locates the pod's shared scratch on the issue volume.
func (ws Workspace) LatticeScratchDir() string {
	return filepath.Join(stateDirOf(ws.Dir), "scratch")
}

// LatticeSaveArgs gives vwsd the workspace name, path and pod credentials for one save.
func LatticeSaveArgs(ws Workspace, server string) []string {
	state := filepath.Join(stateDirOf(ws.Dir), "lattice-saves", ws.Repo.Owner(), ws.Repo.Name(), filepath.Base(ws.Dir))
	scratch := ""
	if !ws.TaskCopy {
		scratch = ws.LatticeScratchDir()
	}
	return append(latticeVwsdArgs("save", ws, server), "--scratch-dir", scratch, "--state-dir", state, "--wait", "30s")
}

func latticeVwsdArgs(verb string, ws Workspace, server string, options ...string) []string {
	args := append([]string{LatticeVwsd, verb, "--repo", ws.Repo.String(), "--workspace", filepath.Base(ws.Dir), "--workspace-path", ws.Dir}, options...)
	return append(args, "--lattice-server", server, "--lattice-ca-file", latticeCAFile, "--lattice-token-file", latticeTokenFile)
}

// ProvisionLattice restores or creates the issue's standalone Lattice repository.
func ProvisionLattice(ctx context.Context, run Runner, request Request, server string) (Workspace, error) {
	ws, err := Location(request.StateDir, request.Repo, request.Issue)
	if err != nil {
		return Workspace{}, OutsideVolume(err)
	}
	ws.Clone, ws.Lattice, ws.DefaultBranch = ws.Dir, true, request.DefaultBranch
	if _, err := guardWorkspace(ws.Dir, ws.Dir, false); err != nil {
		return Workspace{}, err
	}
	exists, err := pathExists(ws.Dir)
	if err != nil {
		return Workspace{}, err
	}
	if exists {
		if err := requireLatticeWorkspace(ws); err != nil {
			return Workspace{}, err
		}
		request.Steps.Begin("update-stale")
		if _, err := RunCheckedIn(ctx, run, ws, []string{"jj", "workspace", "update-stale"}); err != nil {
			return Workspace{}, err
		}
		request.Steps.Begin("lattice-fetch")
		_, err := RunCheckedIn(ctx, run, ws, []string{"jj", "lattice", "fetch"})
		return ws, err
	}
	parent := filepath.Dir(ws.Dir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return Workspace{}, err
	}
	request.Steps.Begin("lattice-restore")
	restore := latticeVwsdArgs("restore", ws, server, "--working-copy", "--replace")
	scratch := ws.LatticeScratchDir()
	if _, err := os.Lstat(scratch); errors.Is(err, fs.ErrNotExist) {
		restore = append(restore, "--scratch-dir", scratch)
	} else if err != nil {
		return Workspace{}, err
	}
	result, err := runCommand(ctx, run, restore, nil, parent)
	if err != nil || result.TimedOut || result.ExitCode != latticeRestoreNoSave {
		if _, err := checkedResult(restore, result, err); err != nil {
			return Workspace{}, err
		}
		return ws, requireLatticeWorkspace(ws)
	}
	request.Steps.Begin("lattice-init")
	return ws, initLatticeWorkspace(ctx, run, request, ws, server)
}

func requireLatticeWorkspace(ws Workspace) error {
	found, err := withLatticeLayout(Workspace{Dir: ws.Dir})
	if err != nil {
		return err
	}
	if !found.Lattice || found.Clone != ws.Dir {
		return fmt.Errorf("the workspace %s does not hold a standalone Lattice repository", ws.Dir)
	}
	return nil
}

func initLatticeWorkspace(ctx context.Context, run Runner, request Request, ws Workspace, server string) error {
	stage, err := os.MkdirTemp(filepath.Dir(ws.Dir), "."+filepath.Base(ws.Dir)+".lattice-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	init := []string{"jj", "lattice", "init", "--server", server, "--repo", ws.Repo.String(), "--ca-file", latticeCAFile, "--token-file", latticeTokenFile, stage}
	if _, err := RunChecked(ctx, run, init, nil, filepath.Dir(stage)); err != nil {
		return err
	}
	staged := ws
	staged.Dir, staged.Clone = stage, stage
	if err := startLatticeWorkspace(ctx, run, request, staged); err != nil {
		return err
	}
	if err := RecordCreated(stage, time.Now()); err != nil {
		return err
	}
	return os.Rename(stage, ws.Dir)
}

func startLatticeWorkspace(ctx context.Context, run Runner, request Request, ws Workspace) error {
	fetch := []string{"jj", "lattice", "fetch", "-R", ws.Dir}
	result, err := run.Run(ctx, Command{Argv: fetch, Dir: ws.Dir, Clone: ws.Clone, Timeout: run.Timeout(), migrateFreshRepoConfig: true})
	if _, err := checkedResult(fetch, result, err); err != nil {
		return err
	}
	rows, err := readBookmark(ctx, run, ws, ws.Bookmark)
	if err != nil {
		return err
	}
	row := rows.lattice
	if row.conflict {
		return fmt.Errorf("remote bookmark %s@lattice is conflicted %s", ws.Bookmark, row.sides())
	}
	if row.present {
		if _, err := RunCheckedIn(ctx, run, ws, []string{"jj", "bookmark", "track", latticeRow(ws.Bookmark)}); err != nil {
			return err
		}
		_, err := RunCheckedIn(ctx, run, ws, []string{"jj", "new", byCommitID(row.added[0])})
		return err
	}
	if err := checkLatticeBranchImport(ctx, run, request, ws); err != nil {
		return err
	}
	_, err = RunCheckedIn(ctx, run, ws, []string{"jj", "new", latticeRow(ws.DefaultBranch)})
	return err
}

func checkLatticeBranchImport(ctx context.Context, run Runner, request Request, ws Workspace) (err error) {
	credential, err := request.Source.open(ws.Repo, ws.Bookmark, ws.DefaultBranch)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, OutsideVolume(credential.remove())) }()
	run = taskRestoreRunner{Runner: run, credential: credential, env: merge(credential.env, isolatedGitConfig)}
	head, err := latticeOriginHead(ctx, run, ws, ws.Bookmark)
	if err == nil && head != "" {
		return latticeBranchNotImported(ws.Bookmark)
	}
	return err
}

func latticeOriginHead(ctx context.Context, run Runner, ws Workspace, bookmark string) (string, error) {
	tip, _, err := originStartTips(func(args ...string) (string, error) {
		args[1] = GitHubURL(ws.Repo)
		result, err := RunChecked(ctx, run, append([]string{"git"}, args...), nil, ws.Clone)
		return result.Stdout, err
	}, "refs/heads/"+bookmark, "")
	return tip, err
}

func latticeBranchNotImported(branch string) error {
	return fmt.Errorf("GitHub branch %s exists. A Lattice workspace starts from that branch only after the server imports it", branch)
}

func latticeRow(name string) string {
	return jjString(name) + "@lattice"
}

// LatticeRepositoryDir locates the shared .jj/repo from a Lattice working copy.
func LatticeRepositoryDir(dir string) (string, error) {
	repo, err := workspaceRepository(filepath.Join(dir, ".jj"))
	if err != nil {
		return "", err
	}
	marker := filepath.Join(repo, "store", "lattice.toml")
	info, err := os.Lstat(marker)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("the Lattice store marker %s is not a regular file", marker)
	}
	return filepath.Clean(repo), nil
}

const latticePublished = "legion-published"

// RecordLatticePublish keeps the GitHub head paired with the native commit in the saved repository.
func RecordLatticePublish(repo, git, native string) error {
	if len(git) != 40 || !commitid.Valid(git) || len(native) != 64 || !commitid.Valid(native) {
		return errors.New("Lattice publish did not yield a pair of full Git and native commit ids")
	}
	root, err := os.OpenRoot(repo)
	if err != nil {
		return err
	}
	defer root.Close()
	dir := filepath.Join(latticePublished, git)
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := root.OpenFile(filepath.Join(dir, native), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return file.Close()
}

// LatticePublishedCommits reads the native commits recorded for an exact GitHub head.
func LatticePublishedCommits(repo, git string) ([]string, error) {
	if len(git) != 40 || !commitid.Valid(git) {
		return nil, fmt.Errorf("%q is not a full GitHub commit id", git)
	}
	root, err := os.OpenRoot(repo)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir, err := root.Open(filepath.Join(latticePublished, git))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, entry := range entries {
		id := entry.Name()
		if !entry.Type().IsRegular() || len(id) != 64 || !commitid.Valid(id) {
			return nil, fmt.Errorf("invalid published Lattice commit entry %q for %s", id, git)
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}

func hasLatticeStore(dir string) (bool, error) {
	for _, part := range []string{".jj", "repo", "store"} {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.IsDir()) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	marker := filepath.Join(dir, "lattice.toml")
	info, err := os.Lstat(marker)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("the Lattice store marker %s is not a regular file", marker)
	}
	return true, nil
}

func withLatticeLayout(ws Workspace) (Workspace, error) {
	key, part, _ := strings.Cut(filepath.Base(ws.Dir), ".")
	branch := claim.TaskBranch(strings.ToUpper(key), part)
	if _, _, ok := claim.BranchTask(branch); !ok {
		return ws, nil
	}
	issue := filepath.Join(filepath.Dir(ws.Dir), key)
	lattice, err := hasLatticeStore(issue)
	if err != nil || !lattice {
		return ws, err
	}
	if err := refuseSymlinkedLayout(ws.Dir, issue); err != nil {
		return Workspace{}, err
	}
	if _, err := os.Lstat(filepath.Join(issue, ".git")); !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return Workspace{}, err
		}
		return Workspace{}, fmt.Errorf("the Lattice workspace %s also contains .git", issue)
	}
	ws.Clone, ws.Lattice = issue, true
	ws.Bookmark, ws.TaskCopy = branch, part != ""
	return ws, nil
}

const latticeUnmappedIDs = 4

func (r jjRead) mapLatticeIDs(from string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	argv := r.command("lattice", "map-ids", "--from", from, "-R", r.dir)
	out, err := r.run(append(argv, ids...)...)
	if err != nil {
		var exit *commandExit
		if !errors.As(err, &exit) || exit.result.ExitCode != latticeUnmappedIDs {
			return nil, err
		}
		out = exit.result.Stdout
	}
	lines := OutputLines(out)
	if len(lines) != len(ids) {
		return nil, fmt.Errorf("Lattice mapped %d of %d %s commit identifiers", len(lines), len(ids), from)
	}
	mapped := make([]string, len(ids))
	wantLength := 40
	if from == "git" {
		wantLength = 64
	}
	for i, line := range lines {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != ids[i] || (fields[1] != "-" && (len(fields[1]) != wantLength || !commitid.Valid(fields[1]))) {
			return nil, fmt.Errorf("invalid Lattice identifier mapping for %s: %q", ids[i], line)
		}
		if fields[1] != "-" {
			mapped[i] = fields[1]
		}
	}
	return mapped, nil
}

func (r jjRead) nativeMergedHeads(heads []string) ([]string, error) {
	if err := CheckMergedHeads(heads); err != nil {
		return nil, err
	}
	var git, native []string
	for _, head := range heads {
		if len(head) == 40 {
			git = append(git, head)
		} else {
			native = append(native, head)
		}
	}
	if len(git) == 0 {
		return native, nil
	}
	mapped, err := r.mapLatticeIDs("git", git)
	if err != nil {
		return nil, err
	}
	repo, err := LatticeRepositoryDir(r.dir)
	if err != nil {
		return nil, err
	}
	for i, id := range git {
		if mapped[i] != "" {
			native = append(native, mapped[i])
		}
		published, err := LatticePublishedCommits(repo, id)
		if err != nil {
			return nil, err
		}
		native = append(native, published...)
	}
	return native, nil
}

func (r jjRead) gitWorkIDs(head string, changed bool, work []string) (string, bool, []string, error) {
	ids := append([]string{head}, work...)
	mapped, err := r.mapLatticeIDs("native", ids)
	if err != nil {
		return "", false, nil, err
	}
	for i, id := range mapped {
		if id != "" {
			ids[i] = id
		}
	}
	return ids[0], changed, ids[1:], nil
}

// provisionLatticeTask opens or makes a Lattice task copy. It follows the Git path's rules for a
// requested checkout: an existing copy reopens with its own head and uncommitted edits whatever
// revision is asked for, a missing copy is made at the requested revision, and a missing copy with
// no revision to make it at is refused as an unavailable checkout.
func provisionLatticeTask(ctx, checkout context.Context, run Runner, issue, task Workspace, log func(string), start taskCheckout) (Workspace, error) {
	unlock, err := lockTaskCopy(ctx, task.Dir, log)
	if err != nil {
		return Workspace{}, err
	}
	defer unlock()
	exists, err := pathExists(task.Dir)
	if err != nil {
		return Workspace{}, err
	}
	if !exists && start.existingOnly {
		return Workspace{}, start.openError(ctx, workspaceLayoutError{fmt.Errorf("task workspace %s does not exist and has no recorded revision", task.Dir)})
	}
	if start.restore {
		recovered, err := recoverLatticeTask(ctx, checkout, run, issue, task, exists)
		if err != nil || recovered {
			return task, err
		}
	}
	if exists {
		if _, err := RunCheckedIn(ctx, run, task, []string{"jj", "workspace", "update-stale"}); err != nil {
			return Workspace{}, start.openError(ctx, err)
		}
		whole, err := CheckedOut(ctx, run, task)
		if err != nil {
			return Workspace{}, start.openError(ctx, err)
		}
		if whole {
			return task, removeCheckoutMarker(task.Dir)
		}
	} else if start.revision != "" {
		if err := registerLatticeTaskAt(ctx, run, issue, task, start); err != nil {
			return Workspace{}, err
		}
	} else {
		if _, err := RunCheckedIn(ctx, run, issue, []string{"jj", "lattice", "fetch"}); err != nil {
			return Workspace{}, err
		}
		rows, err := readBookmark(ctx, run, task, task.Bookmark)
		if err != nil {
			return Workspace{}, err
		}
		if !rows.origin.present && !rows.lattice.present && !rows.local.present {
			head, err := latticeOriginHead(ctx, run, issue, task.Bookmark)
			if err != nil || start.restore && head == "" {
				return Workspace{}, err
			}
			if head != "" {
				published, err := LatticePublishedCommits(filepath.Join(issue.Clone, ".jj", "repo"), head)
				if err != nil {
					return Workspace{}, err
				}
				if len(published) == 0 {
					return Workspace{}, latticeBranchNotImported(task.Bookmark)
				}
				if _, err := runCheckedOnClone(ctx, run, issue.Clone, "bookmark", "create", task.Bookmark, "-r", byCommitID(published[0])); err != nil {
					return Workspace{}, err
				}
			}
		}
		if err := createWorkspace(ctx, run, task, log); err != nil {
			return Workspace{}, err
		}
	}
	return task, finishCheckout(checkout, run, task, CheckoutTimeout, nil)
}

// registerLatticeTaskAt makes the missing task copy at the requested revision: a native Lattice
// commit id, or a GitHub commit id that the issue repository maps to one. A revision the
// repository holds no Lattice commit for, after a fetch, is an unavailable checkout, so the daemon
// records the missing head; a failed fetch or read keeps its own error.
func registerLatticeTaskAt(ctx context.Context, run Runner, issue, task Workspace, start taskCheckout) error {
	if _, err := RunCheckedIn(ctx, run, issue, []string{"jj", "lattice", "fetch"}); err != nil {
		return err
	}
	r := jjRead{jj: "jj", dir: issue.Dir, lattice: true, run: func(args ...string) (string, error) {
		result, err := runCommand(ctx, run, args, nil, issue.Dir)
		if err := answered(args, result, err); err != nil {
			return "", err
		}
		if result.ExitCode != 0 {
			return "", &commandExit{result, commandFailure(args, result).Error()}
		}
		return strings.TrimSpace(result.Stdout), nil
	}}
	candidates := []string{start.revision}
	if len(start.revision) == 40 {
		mapped, err := r.nativeMergedHeads(candidates)
		if err != nil {
			return err
		}
		candidates = mapped
	}
	missing := &TaskCheckoutUnavailable{Revision: start.revision,
		Err: fmt.Errorf("task workspace %s: the issue repository holds no Lattice commit for %s", task.Dir, start.revision)}
	if len(candidates) == 0 {
		return missing
	}
	revision := candidates[len(candidates)-1]
	found, err := r.latticeRun("log", "-r", "present("+byCommitID(revision)+")", "-T", "commit_id", "--no-graph")
	switch {
	case err != nil:
		return err
	case found == "":
		return missing
	case found != revision:
		return fmt.Errorf("jj answered %q for the Lattice commit %s", found, revision)
	}
	if start.locker != nil {
		start.locker.Lock()
		defer start.locker.Unlock()
	}
	return registerWorkspace(ctx, run, task, revision, nil)
}

func recoverLatticeTask(ctx, checkout context.Context, run Runner, issue, task Workspace, exists bool) (bool, error) {
	marker := task.Dir + ".lattice-recover"
	saved, err := readGitdir(marker)
	if errors.Is(err, fs.ErrNotExist) {
		if exists {
			return false, nil
		}
		name := filepath.Base(task.Dir)
		result, err := runCheckedOnClone(ctx, run, issue.Dir, "log", "-r", "present("+jjString(name)+"@)", "--no-graph", "-T", "commit_id")
		if err != nil {
			return false, err
		}
		saved = strings.TrimSpace(result.Stdout)
		if saved == "" {
			return false, nil
		}
		if !commitid.Valid(saved) {
			return false, fmt.Errorf("jj answered %q for the saved working copy of %s, not a commit id", saved, task.Dir)
		}
		if err := createFile(marker, saved); err != nil {
			return false, err
		}
	} else if err != nil {
		return false, err
	}
	if !commitid.Valid(saved) {
		return false, fmt.Errorf("the saved working copy marker %s does not name a commit id", marker)
	}
	revision := byCommitID(saved)
	if !exists {
		name := filepath.Base(task.Dir)
		registered, err := runCheckedOnClone(ctx, run, issue.Dir, "log", "-r", "present("+jjString(name)+"@)", "--no-graph", "-T", "commit_id")
		if err != nil {
			return false, err
		}
		if strings.TrimSpace(registered.Stdout) != "" {
			if _, err := runCheckedOnClone(ctx, run, issue.Dir, "workspace", "forget", name); err != nil {
				return false, err
			}
		}
		add := []string{"jj", "workspace", "add", task.Dir, "--name", name, "--revision", revision, "--sparse-patterns", "empty", "--no-colocate", "-R", issue.Dir}
		if _, err := RunChecked(ctx, run, add, nil, issue.Dir); err != nil {
			return false, err
		}
		if err := RecordCreated(task.Dir, time.Now()); err != nil {
			return false, err
		}
	}
	if _, err := RunCheckedIn(ctx, run, task, []string{"jj", "edit", revision}); err != nil {
		return false, err
	}
	if err := finishCheckout(checkout, run, task, CheckoutTimeout, nil); err != nil {
		return false, err
	}
	return true, os.Remove(marker)
}
