package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The launcher's workspace save: a move to backlog cuts every role's turn and stops its process,
// and then the issue workspace's unsaved work is pushed to origin before the pod goes. No role's
// shim is left to push through, so the pod's launcher pushes, in its own process and namespaces as
// it reads (`legion launcher workspace-save`, WorkspaceSaveSubcommand, under the cover the read is
// made under), with a token the daemon minted for that one save. Nothing the clone's configuration
// names may run with that token, and no URL rewrite in it may send the push elsewhere: jj runs as
// the read runs it, and the push goes from a repository of the save's own to origin's URL as the
// daemon named it (workspace.IsolatedOrigin, workspace.IsolatedGitEnv), behind a check that refuses
// a clone whose configuration names any key that could reach a push (workspace.CheckCloneConfig).

// WorkspaceSaveSubcommand is `legion launcher`'s hidden subcommand for the launcher's save of the
// issue workspace in a namespace of its own (WorkspaceSave).
const WorkspaceSaveSubcommand = "workspace-save"

// PushURLFlag is the flag of `legion launcher workspace-save` that names origin's URL.
const PushURLFlag = "push-url"

// SaveTokenVariable carries the save's token to the save's own process, which reads it and takes it
// out of its environment before it runs anything: a token is never on a command line.
const SaveTokenVariable = "LEGION_WORKSPACE_SAVE_TOKEN"

// workspaceSaveAnswer is what the save's own process writes on its standard output, one JSON
// object: the working-copy commit and the refs it pushed, or why it pushed nothing.
type workspaceSaveAnswer struct {
	Head  string              `json:"head"`
	Saved []shimwire.SavedRef `json:"saved"`
	Error string              `json:"error,omitempty"`
}

// saveWorkspace answers one shimwire.WorkspaceWork that asks the launcher's save, on this role's
// connection, as a role's shim answers its own save (shimwire.AnswerWorkspaceSave). It runs on a
// goroutine of its own, as the read does (readWorkspace).
func (m *manager) saveWorkspace(ctx context.Context, writer *shimwire.Writer, request shimwire.WorkspaceWork) {
	result, refused := shimwire.AnswerWorkspaceSave(request, func() (string, []shimwire.SavedRef, error) {
		return m.workspaceSave(ctx, request)
	})
	if refused != nil {
		m.logf("launcher: refusing a workspace-work save frame: %v", refused)
		return
	}
	if err := writer.WriteFrame(result); err != nil {
		m.logf("launcher: answer the workspace save %s: %v", request.ID, err)
	}
}

// workspaceSave makes the save in its own process and namespaces, over the cover a role's
// namespace is built over. Only an issue pod's launcher, which runs a roles directory, saves: its
// hello says so (SavesWorkspace), and a launcher in its single-role form refuses.
func (m *manager) workspaceSave(ctx context.Context, request shimwire.WorkspaceWork) (string, []shimwire.SavedRef, error) {
	if m.cfg.RolesDir == "" {
		return "", nil, errors.New("launcher: a launcher in its single-role form makes no workspace save")
	}
	dir := m.cfg.Workspace
	if dir == "" {
		var err error
		if dir, err = os.Getwd(); err != nil {
			return "", nil, fmt.Errorf("launcher: the launcher's working directory, which is the issue's workspace, cannot be read: %w", err)
		}
	}
	budget := time.Duration(request.TimeoutMs) * time.Millisecond
	argv, extra, err := workspaceSaveLaunch(roleCoverFor(m.cfg.RolesDir), m.cfg.MicroVM, dir, request.Issue, request.PushURL, budget, request.MergedHeads)
	if err != nil {
		return "", nil, fmt.Errorf("launcher: the workspace save's own process: %w", err)
	}
	extra = append(extra, SaveTokenVariable+"="+request.Token)
	out, err := runOwnNamespace(ctx, m.guard, m.cfg.MicroVM, argv, extra, budget, "workspace save")
	if err != nil {
		return "", nil, err
	}
	var answer workspaceSaveAnswer
	if err := json.Unmarshal(out.answer, &answer); err != nil {
		return "", nil, fmt.Errorf("launcher: the workspace save's answer cannot be read: %w: %s", err, out.said)
	}
	if answer.Error != "" {
		return "", nil, errors.New(answer.Error)
	}
	return answer.Head, answer.Saved, nil
}

// workspaceSaveLaunch is the command line and the extra environment that run one save in its own
// namespace, as workspaceReadLaunch is the read's: this binary's hidden subcommand, the cover, the
// microVM flag, each merged head, the issue, the workspace, origin's URL and the budget. The token
// crosses in the environment (SaveTokenVariable), never here. A test replaces it.
var workspaceSaveLaunch = func(cover RoleCover, microVM bool, dir, issue, pushURL string, budget time.Duration, mergedHeads []string) (argv, env []string, err error) {
	self, err := os.Executable()
	if err != nil {
		return nil, nil, fmt.Errorf("find this binary: %w", err)
	}
	argv = append([]string{self, "launcher", WorkspaceSaveSubcommand}, cover.flags()...)
	if microVM {
		argv = append(argv, "--"+MicroVMFlag)
	}
	for _, head := range mergedHeads {
		argv = append(argv, "--"+MergedHeadFlag, head)
	}
	return append(argv, "--issue", issue, "--workspace", dir, "--"+PushURLFlag, pushURL,
		"--budget-ms", strconv.FormatInt(budget.Milliseconds(), 10)), nil, nil
}

// WorkspaceSaveArgv is the command line workspaceSaveLaunch runs one save with, which the test of
// `legion launcher workspace-save` runs through that command (cmd/legion).
func WorkspaceSaveArgv(cover RoleCover, microVM bool, dir, issue, pushURL string, budget time.Duration, mergedHeads []string) ([]string, error) {
	argv, _, err := workspaceSaveLaunch(cover, microVM, dir, issue, pushURL, budget, mergedHeads)
	return argv, err
}

// WorkspaceSave is `legion launcher workspace-save`'s body: the save's namespace, as the read's
// (containWorkspaceRead), then the save of dir for issue to pushURL within budget (saveWith), whose
// answer it writes to out as one workspaceSaveAnswer. It takes the token out of its environment
// first (SaveTokenVariable). It refuses a URL that is not https, a workspace that is no absolute
// path and a merged head that is not a commit id before it saves anything, and to run anywhere
// but where the launcher starts it (requireLaunched). A save that could not be made is an answer,
// the refusal in its Error; a returned error is a process that made no save.
func WorkspaceSave(cover RoleCover, microVM bool, dir, issue, pushURL string, budget time.Duration, mergedHeads []string, out io.Writer) error {
	token := os.Getenv(SaveTokenVariable)
	if err := os.Unsetenv(SaveTokenVariable); err != nil {
		return fmt.Errorf("workspace-save: take the token out of the environment: %w", err)
	}
	if err := cover.validate("workspace-save"); err != nil {
		return err
	}
	switch {
	case !filepath.IsAbs(dir):
		return fmt.Errorf("workspace-save: the workspace %q is no absolute path", dir)
	case budget <= 0:
		return fmt.Errorf("workspace-save: the budget %s is no budget", budget)
	case !strings.HasPrefix(pushURL, "https://"):
		return fmt.Errorf("workspace-save: origin's URL %q is not an https URL", pushURL)
	case token == "":
		return errors.New("workspace-save: no token was given for the push")
	}
	if err := workspace.CheckMergedHeads(mergedHeads); err != nil {
		return fmt.Errorf("workspace-save: %w", err)
	}
	if err := requireLaunched("workspace-save", microVM); err != nil {
		return err
	}
	home, err := containWorkspaceRead(cover, dir, microVM)
	if err != nil {
		return fmt.Errorf("workspace-save: %w", err)
	}
	var answer workspaceSaveAnswer
	answer.Head, answer.Saved, err = saveWith(context.Background(), nestedReadStarter, dir, issue, home, budget, mergedHeads, pushURL, token)
	if err != nil {
		answer = workspaceSaveAnswer{Error: err.Error()}
	}
	return json.NewEncoder(out).Encode(answer)
}

// saveWith is the save itself: the workspace guards and the record of each task's working copy, as
// the read makes them (readWith), jj run with the read's environment (launcherReadEnv) and the
// read's one setting on every command, then the check of the clone's own configuration
// (workspace.CheckCloneConfig) and the save of each working copy (workspace.SaveWork) through a
// repository of the save's own in home (workspace.OpenIsolatedOrigin) to pushURL, git run with the
// isolated environment and token (workspace.IsolatedGitEnv), every command started by start within
// budget. It answers the working-copy commit of dir and the refs it pushed.
func saveWith(ctx context.Context, start procgroup.Starter, dir, issue, home string, budget time.Duration, mergedHeads []string, pushURL, token string) (string, []shimwire.SavedRef, error) {
	jj, err := exec.LookPath("jj")
	if err != nil {
		return "", nil, fmt.Errorf("launcher: jj is not on PATH (%s); no jj to save the workspace with", os.Getenv("PATH"))
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return "", nil, fmt.Errorf("launcher: git is not on PATH (%s); no git to save the workspace with", os.Getenv("PATH"))
	}
	if err := guardRead(dir); err != nil {
		return "", nil, err
	}
	if err := os.WriteFile(filepath.Join(home, readUserConfig), nil, 0o600); err != nil {
		return "", nil, fmt.Errorf("launcher: write the save's empty jj configuration: %w", err)
	}
	global := filepath.Join(home, "gitconfig")
	if err := os.WriteFile(global, nil, 0o600); err != nil {
		return "", nil, fmt.Errorf("launcher: write the save's empty git configuration: %w", err)
	}
	bounded, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	started, env := time.Now(), launcherReadEnv(home)
	plain := func(at string, args ...string) (string, error) {
		return workspace.RunCommand(bounded, start, budget, started, env, at, nil, args)
	}
	if err := workspace.SnapshotTaskWorkingCopies(plain, jj, dir, issue, guardRead, launcherReadConfig...); err != nil {
		return "", nil, err
	}
	runJJ := func(at string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == jj {
			args = append(append([]string{jj}, launcherReadConfig...), args[1:]...)
		}
		return plain(at, args...)
	}
	gitDir, err := workspace.CloneGitDir(runJJ, jj, dir)
	if err != nil {
		return "", nil, err
	}
	gitRun := func(env []string) func(args ...string) (string, error) {
		return func(args ...string) (string, error) {
			return workspace.RunCommand(bounded, start, budget, started, env, home, nil, args)
		}
	}
	path := os.Getenv("PATH")
	if err := workspace.CheckCloneConfig(gitRun(workspace.IsolatedGitEnv(path, home, global, "")), git, gitDir); err != nil {
		return "", nil, err
	}
	origin, err := workspace.OpenIsolatedOrigin(gitRun(workspace.IsolatedGitEnv(path, home, global, token)), git, filepath.Join(home, "save.git"), gitDir, pushURL)
	if err != nil {
		return "", nil, err
	}
	copies, err := workspace.SaveWork(runJJ, jj, dir, issue, mergedHeads, origin)
	if err != nil {
		return "", nil, err
	}
	head, err := runJJ(dir, jj, "log", "-R", dir, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "commit_id")
	if err != nil {
		return "", nil, err
	}
	saved := make([]shimwire.SavedRef, len(copies))
	for i, copy := range copies {
		saved[i] = shimwire.SavedRef{Ref: copy.Ref, Commit: copy.Commit}
	}
	return head, saved, nil
}
