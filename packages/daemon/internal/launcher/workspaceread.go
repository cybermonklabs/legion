package launcher

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The launcher's workspace read (R6 of #5285): the daemon releases a pod no claim
// owns, or closes a left pod with no live claim, only after a read of the issue workspace found
// nothing that origin does not hold. No role process runs in such a pod, so no role's shim can
// read it; the launcher runs there for the pod's whole life, and its working directory is the
// issue's workspace (internal/runtime/sandbox's rolesDirLauncher, WorkingDir). It makes the read a
// shim makes (workspace.ReadWork), or, when the request asks for AllHeads, the read of a disk a
// project's pause holds unused (workspace.ReadAllWork): every visible jj commit, every commit Git
// reaches from a ref other than refs/jj/* or from a Git worktree's HEAD, and every entry of
// refs/stash's reflog, less what origin's branches and tags reach; jj's hidden commits and
// refs/jj/* are not read. Its hello says it answers (shimwire.LauncherHello.ReadsWorkspace); an
// older launcher may answer only the ordinary read, so a reply to AllHeads must affirm it.

// The read's first command snapshots the working copy, which writes a commit, and every jj command
// reads the user's, the repository's and the workspace's configuration, which a role can write: a
// signing program for that write, a file monitor, a template or revset alias that calls a
// signature's verifier or changes what the read counts. The launcher holds every role's launcher
// token, which no role may read, so its read runs no program that any configuration names, and
// counts what the read's own revset says, whichever jj the image carries. So it isolates the
// configuration rather than switching known keys off one by one: jj runs with an environment of
// the read's own (launcherReadEnv), whose home is an empty directory made for the one read. jj
// reads the user's configuration from JJ_CONFIG, an empty file there, and keeps each repository's
// and each workspace's configuration under that home's config directory, keyed by the ids the
// repository and the workspace record, so it finds none of either. jj loads a configuration file
// inside the repository's own directories too (`config.toml` of the repository,
// `.jj/workspace-config.toml` of the workspace) where the id file beside it is missing, migrating
// it into the configuration it reads. So before jj runs, the read runs the guards the daemon's own
// jj commands run (workspace.GuardJJ): the workspace and the shared clone that the layout puts
// beside it, and each such legacy file removed. The image's jj keeps a repository's configuration
// by id (0.38 and later), so after the guards no file a role wrote loads. A workspace the guards
// refuse, or whose legacy file cannot be removed, is not read, and the daemon keeps its pod as it
// keeps one whose read cannot be made. The snapshot still runs, so a change in the working copy is
// counted (R5).

// The read of a pause-held disk runs git too (workspace.ReadAllWork), over the Git directory of the
// shared clone the guards hold to the layout, never a .git a role wrote in the workspace. Git reads
// no system and no user configuration (launcherReadEnv), but it reads the clone's own .git/config
// and every file that configuration includes, which a role can write. That configuration can name
// programs: a pager (core.pager, pager.<command>), the signature verifier that log.showSignature
// has `git log` and `git show` run (gpg.program, gpg.ssh.program, gpg.x509.program), a file
// monitor (core.fsmonitor), and, for a lazy fetch of an object a partial clone lacks from its
// promisor remote, the transport's programs (core.sshCommand, remote.<name>.uploadpack) and
// credential helpers. None of them runs: the read runs plumbing alone (for-each-ref, rev-list,
// cat-file and diff-tree --raw), which verifies no signature; with --no-pager; with
// log.showSignature and core.fsmonitor set false on the command line, above the clone's
// configuration; and with GIT_NO_LAZY_FETCH=1, so an object the clone lacks fails the read instead
// of being fetched. git 2.45.0 and later honour that variable, as do the 2024 security releases
// 2.39.4, 2.40.2, 2.41.1, 2.42.2, 2.43.4 and 2.44.1; the worker image's git is Debian trixie's
// 2.47.3. A read that fails keeps the pod, as a read that cannot be made does.

// launcherReadEnv is the whole environment of the read's jj and git: the launcher's PATH; a home of
// the read's own, home, for every place jj reads a configuration or a state from; no system and
// no user Git configuration (GIT_CONFIG_NOSYSTEM, GIT_CONFIG_GLOBAL=/dev/null), so Git reads the
// clone's repository configuration alone; and GIT_NO_LAZY_FETCH=1, so no git of the read fetches
// an object the clone lacks from a promisor remote, which would run the transport program that
// configuration names. No other variable of the launcher's reaches jj or git.
func launcherReadEnv(home string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"JJ_CONFIG=" + filepath.Join(home, readUserConfig),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_NO_LAZY_FETCH=1",
	}
}

// readUserConfig is the empty file in the read's home that JJ_CONFIG names.
const readUserConfig = "jj-config.toml"

// launcherReadConfig is the one setting the read names on the command line, the daemon's own and
// not any configuration's: the pod's clones keep the commits a fetch leaves unreachable
// (git.abandon-unreachable-commits false, workspace's ensureFetchConfiguration), and the read's
// first command imports git refs, which with jj's default would abandon those commits.
var launcherReadConfig = []string{"--config=git.abandon-unreachable-commits=false"}

// readWorkspace answers one shimwire.WorkspaceWork on this role's connection, writer, as a role's
// shim answers the same read (shimwire.AnswerWorkspaceWork: a refusal's reason cut to one line,
// its end, which names a stale git lock, kept). It runs on a goroutine of its own (serve), so the
// role's start and stop commands do not wait behind jj; the writer has a mutex of its own, so its
// answer and the command loop's never interleave. A request with no id names nothing to answer,
// and is logged and dropped.
func (m *manager) readWorkspace(ctx context.Context, writer *shimwire.Writer, request shimwire.WorkspaceWork) {
	result, refused := shimwire.AnswerWorkspaceWork(request, func() (string, bool, []string, error) {
		return m.workspaceWork(ctx, request)
	})
	if refused != nil {
		m.logf("launcher: refusing a workspace-work frame: %v", refused)
		return
	}
	result.AllHeads = request.AllHeads && result.OK
	if err := writer.WriteFrame(result); err != nil {
		m.logf("launcher: answer the workspace read %s: %v", request.ID, err)
	}
}

// workspaceWork runs the read in the issue workspace, within the request's budget and the
// container's context: Config.Workspace where a test names one, and otherwise the launcher's own
// working directory, which the pod sets to the issue's workspace. The jj and the git are PATH's,
// the image's own, and each command starts through the launcher's pid guard, so PID 1's reaper
// leaves its exit to the command's own wait (pidGuard.starter). jj runs with no configuration of
// anyone's and git with the shared clone's repository configuration alone, under GIT_NO_LAZY_FETCH
// (launcherReadEnv), in a home made for the one read and removed after it, and only after the
// workspace guards hold the workspace to the layout and remove each legacy configuration file
// (workspace.GuardJJ); a workspace they refuse is not read.
func (m *manager) workspaceWork(ctx context.Context, request shimwire.WorkspaceWork) (head string, changed bool, work []string, err error) {
	dir := m.cfg.Workspace
	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			return "", false, nil, fmt.Errorf("launcher: the launcher's working directory, which is the issue's workspace, cannot be read: %w", err)
		}
	}
	jj, err := exec.LookPath("jj")
	if err != nil {
		return "", false, nil, fmt.Errorf("launcher: jj is not on PATH (%s); no jj to read the workspace with", os.Getenv("PATH"))
	}
	if err := workspace.GuardJJ(dir); err != nil {
		return "", false, nil, fmt.Errorf("launcher: the workspace guards refuse the read: %w", err)
	}
	home, err := os.MkdirTemp("", "legion-workspace-read-")
	if err != nil {
		return "", false, nil, fmt.Errorf("launcher: make the read's own home: %w", err)
	}
	defer func() { _ = os.RemoveAll(home) }()
	if err := os.WriteFile(filepath.Join(home, readUserConfig), nil, 0o600); err != nil {
		return "", false, nil, fmt.Errorf("launcher: write the read's empty jj configuration: %w", err)
	}
	start := m.guard.starter()
	budget := time.Duration(request.TimeoutMs) * time.Millisecond
	bounded, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	started, env := time.Now(), launcherReadEnv(home)
	run := func(args ...string) (string, error) {
		return workspace.RunCommand(bounded, start, budget, started, env, dir, nil, args)
	}
	if request.AllHeads {
		return workspace.ReadAllWork(run, jj, dir, launcherReadConfig...)
	}
	return workspace.ReadWork(run, jj, dir, launcherReadConfig...)
}
