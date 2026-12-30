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

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// LatticeServerEnv names the Lattice endpoint in the roles container.
const LatticeServerEnv = "LEGION_LATTICE_SERVER"

// LatticeVwsd is the worker image's Lattice workspace save and restore tool.
const LatticeVwsd = "/opt/lattice/bin/vwsd"

const latticeCAFile = "/etc/lattice/ca.crt"
const latticeTokenFile = "/var/run/secrets/lattice/token"

const latticeRestoreNoSave = 3

// LatticeSaveArgs gives vwsd the workspace name, path and pod credentials for one save.
func LatticeSaveArgs(ws Workspace, server string) []string {
	state := filepath.Join(stateDirOf(ws.Dir), "lattice-saves", ws.Repo.Owner(), ws.Repo.Name(), filepath.Base(ws.Dir))
	return append(latticeVwsdArgs("save", ws, server), "--scratch-dir", "", "--state-dir", state, "--wait", "30s")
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
	if err := provisionLatticeGit(ctx, run, request, staged); err != nil {
		return err
	}
	if err := RecordCreated(stage, time.Now()); err != nil {
		return err
	}
	return os.Rename(stage, ws.Dir)
}

func provisionLatticeGit(ctx context.Context, run Runner, request Request, ws Workspace) (err error) {
	url := GitHubURL(ws.Repo)
	add := []string{"jj", "git", "remote", "add", "origin", url, "-R", ws.Dir}
	result, err := run.Run(ctx, Command{Argv: add, Dir: ws.Dir, Clone: ws.Clone, Timeout: run.Timeout(), migrateFreshRepoConfig: true})
	if _, err := checkedResult(add, result, err); err != nil {
		return err
	}
	credential, err := request.Source.open(ws.Repo, ws.Bookmark, ws.DefaultBranch)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, OutsideVolume(credential.remove())) }()
	run = taskRestoreRunner{Runner: run, credential: credential, env: merge(credential.env, isolatedGitConfig)}
	found, err := latticeHasOriginBranch(ctx, run, ws, ws.Bookmark)
	if err != nil || !found {
		return err
	}
	if err := fetchLatticeBranch(ctx, run, ws, ws.Bookmark); err != nil {
		return err
	}
	if _, err := RunCheckedIn(ctx, run, ws, []string{"jj", "bookmark", "track", originRow(ws.Bookmark)}); err != nil {
		return err
	}
	_, err = RunCheckedIn(ctx, run, ws, []string{"jj", "new", jjString(ws.Bookmark)})
	return err
}

func latticeHasOriginBranch(ctx context.Context, run Runner, ws Workspace, bookmark string) (bool, error) {
	tip, _, err := originStartTips(func(args ...string) (string, error) {
		args[1] = GitHubURL(ws.Repo)
		result, err := RunChecked(ctx, run, append([]string{"git"}, args...), nil, ws.Clone)
		return result.Stdout, err
	}, "refs/heads/"+bookmark, "")
	return tip != "", err
}

func fetchLatticeBranch(ctx context.Context, run Runner, ws Workspace, bookmark string) error {
	_, err := RunChecked(ctx, run, []string{"jj", "git", "fetch", "--remote", "origin", "--branch", exactName(bookmark), "-R", ws.Clone}, nil, ws.Clone)
	return err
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
		if len(fields) != 2 || fields[0] != ids[i] || (fields[1] != "-" && (len(fields[1]) != wantLength || !commitID.MatchString(fields[1]))) {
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
	mapped, err := r.mapLatticeIDs("git", git)
	if err != nil {
		return nil, err
	}
	return append(native, slices.DeleteFunc(mapped, func(id string) bool { return id == "" })...), nil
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

func provisionLatticeTask(ctx, checkout context.Context, run Runner, issue, task Workspace, log func(string), restore bool) (Workspace, error) {
	unlock, err := lockTaskCopy(ctx, task.Dir, log)
	if err != nil {
		return Workspace{}, err
	}
	defer unlock()
	exists, err := pathExists(task.Dir)
	if err != nil {
		return Workspace{}, err
	}
	if restore {
		recovered, err := recoverLatticeTask(ctx, checkout, run, issue, task, exists)
		if err != nil || recovered {
			return task, err
		}
	}
	if exists {
		if _, err := RunCheckedIn(ctx, run, task, []string{"jj", "workspace", "update-stale"}); err != nil {
			return Workspace{}, err
		}
		whole, err := CheckedOut(ctx, run, task)
		if err != nil {
			return Workspace{}, err
		}
		if whole {
			return task, removeCheckoutMarker(task.Dir)
		}
	} else {
		if restore {
			found, err := latticeHasOriginBranch(ctx, run, issue, task.Bookmark)
			if err != nil || !found {
				return Workspace{}, err
			}
		}
		if err := fetchLatticeBranch(ctx, run, issue, task.Bookmark); err != nil {
			return Workspace{}, err
		}
		if err := createWorkspace(ctx, run, task, log); err != nil {
			return Workspace{}, err
		}
	}
	return task, finishCheckout(checkout, run, task, CheckoutTimeout, nil)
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
		if !commitID.MatchString(saved) {
			return false, fmt.Errorf("jj answered %q for the saved working copy of %s, not a commit id", saved, task.Dir)
		}
		if err := createFile(marker, saved); err != nil {
			return false, err
		}
	} else if err != nil {
		return false, err
	}
	if !commitID.MatchString(saved) {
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
