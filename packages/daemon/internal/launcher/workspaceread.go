package launcher

import (
	"bytes"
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
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const WorkspaceReadSubcommand = "workspace-read"

const workspaceReadSetup = 15 * time.Second

const workspaceReadAnswerBytes = 1 << 20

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
		"GIT_GRAFT_FILE=" + filepath.Join(home, readNoGrafts),
	}
}

const readUserConfig = "jj-config.toml"

const readNoGrafts = "no-grafts"

var launcherReadConfig = []string{"--config=git.abandon-unreachable-commits=false"}

func (m *manager) readWorkspace(ctx context.Context, writer *shimwire.Writer, request shimwire.WorkspaceWork) {
	result, refused := shimwire.AnswerWorkspaceWork(request, func() (string, bool, []string, error) {
		return m.workspaceWork(ctx, request)
	})
	if refused != nil {
		m.logf("launcher: refusing a workspace-work frame: %v", refused)
		return
	}
	if err := writer.WriteFrame(result); err != nil {
		m.logf("launcher: answer the workspace read %s: %v", request.ID, err)
	}
}

func (m *manager) workspaceWork(ctx context.Context, request shimwire.WorkspaceWork) (head string, changed bool, work []string, err error) {
	dir := m.cfg.Workspace
	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			return "", false, nil, fmt.Errorf("launcher: the launcher's working directory, which is the issue's workspace, cannot be read: %w", err)
		}
	}
	budget := time.Duration(request.TimeoutMs) * time.Millisecond
	if m.cfg.RolesDir != "" {
		return workspaceReadInNamespace(ctx, m.guard, m.cfg.MicroVM, m.cfg.workspaceReadLaunch, m.cfg.cover(), dir, request.Issue, budget,
			request.MergedHeads)
	}
	home, err := os.MkdirTemp("", "legion-workspace-read-")
	if err != nil {
		return "", false, nil, fmt.Errorf("launcher: make the read's own home: %w", err)
	}
	defer func() { _ = os.RemoveAll(home) }()
	return readWith(ctx, m.guard.starter(), dir, request.Issue, home, budget, request.MergedHeads)
}

type workspaceReadLauncher func(cover RoleCover, microVM bool, dir, issue string, budget time.Duration, mergedHeads []string) (argv, env []string, err error)

var workspaceReadLaunch = func(cover RoleCover, microVM bool, dir, issue string, budget time.Duration, mergedHeads []string) (argv, env []string, err error) {
	self, err := os.Executable()
	if err != nil {
		return nil, nil, fmt.Errorf("find this binary: %w", err)
	}
	argv = append([]string{self, "launcher", WorkspaceReadSubcommand}, cover.flags()...)
	if microVM {
		argv = append(argv, "--"+MicroVMFlag)
	}
	for _, head := range mergedHeads {
		argv = append(argv, "--"+MergedHeadFlag, head)
	}
	return append(argv, "--issue", issue, "--workspace", dir, "--budget-ms", strconv.FormatInt(budget.Milliseconds(), 10)), nil, nil
}

const MergedHeadFlag = "merged-head"

func WorkspaceReadArgv(cover RoleCover, microVM bool, dir, issue string, budget time.Duration, mergedHeads []string) ([]string, error) {
	argv, _, err := workspaceReadLaunch(cover, microVM, dir, issue, budget, mergedHeads)
	return argv, err
}

type workspaceReadAnswer struct {
	Head    string   `json:"head"`
	Changed bool     `json:"changed"`
	Work    []string `json:"work"`
	Error   string   `json:"error,omitempty"`
}

func workspaceReadInNamespace(ctx context.Context, guard *pidGuard, microVM bool, launch workspaceReadLauncher, cover RoleCover, dir, issue string, budget time.Duration, mergedHeads []string) (string, bool, []string, error) {
	if launch == nil {
		launch = workspaceReadLaunch
	}
	argv, extra, err := launch(cover, microVM, dir, issue, budget, mergedHeads)
	if err != nil {
		return "", false, nil, fmt.Errorf("launcher: the workspace read's own process: %w", err)
	}
	stdout, said, err := containedWorkspaceCommand(ctx, guard, microVM, "the workspace read", argv, extra, budget)
	if err != nil {
		return "", false, nil, err
	}
	var answer workspaceReadAnswer
	if err := json.Unmarshal(stdout, &answer); err != nil {
		return "", false, nil, fmt.Errorf("launcher: the workspace read's answer cannot be read: %w: %s", err, said)
	}
	if answer.Error != "" {
		return "", false, nil, errors.New(answer.Error)
	}
	return answer.Head, answer.Changed, answer.Work, nil
}

func containedWorkspaceCommand(ctx context.Context, guard *pidGuard, microVM bool, what string, argv, extra []string, budget time.Duration) ([]byte, string, error) {
	attr, err := roleNamespaceAttr(microVM)
	if err != nil {
		return nil, "", fmt.Errorf("launcher: %s's own namespace: %w", what, err)
	}
	bounded, cancel := context.WithTimeout(ctx, budget+workspaceReadSetup)
	defer cancel()
	cmd := exec.CommandContext(bounded, argv[0], argv[1:]...)
	cmd.Env = mergeEnv(os.Environ(), extra)
	cmd.SysProcAttr = attr
	cmd.WaitDelay = workspaceReadSetup
	stdout, stderr := newAnswerBuffer(workspaceReadAnswerBytes), newAnswerBuffer(workspaceReadAnswerBytes)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if _, err := guard.start(cmd); err != nil {
		return nil, "", fmt.Errorf("launcher: start %s in a namespace of its own: %w", what, err)
	}
	var user *os.File
	if microVM {
		if user, err = holdRoleNamespace(cmd.Process.Pid); err != nil {
			refusal := fmt.Errorf("launcher: hold %s's user namespace, which the launcher ends its processes by: %w", what, err)
			if ended := endUnheldRoleInit(cmd.Process.Pid); ended != nil {
				refusal = fmt.Errorf("%w; end the process and the processes it started: %w", refusal, ended)
			}
			_ = cmd.Wait()
			guard.done(cmd.Process.Pid)
			return nil, "", refusal
		}
		defer func() { _ = user.Close() }()
	}
	waited := cmd.Wait()
	guard.done(cmd.Process.Pid)
	if user != nil {
		if err := guard.endNamespace(user); err != nil {
			return nil, "", fmt.Errorf("launcher: end the processes %s left: %w", what, err)
		}
	}
	said := strings.TrimSpace(redact.Read(stderr.buf.String(), true))
	if waited != nil {
		return nil, said, fmt.Errorf("launcher: %s's own process ended: %w: %s", what, waited, said)
	}
	if stdout.over() {
		return nil, said, fmt.Errorf("launcher: %s answered %d bytes, more than the %d an answer holds", what, stdout.written, workspaceReadAnswerBytes)
	}
	return stdout.buf.Bytes(), said, nil
}

type answerBuffer struct {
	buf     bytes.Buffer
	limit   int
	written int
}

func newAnswerBuffer(limit int) *answerBuffer { return &answerBuffer{limit: limit} }

func (b *answerBuffer) Write(p []byte) (int, error) {
	b.written += len(p)
	if room := b.limit + 1 - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *answerBuffer) over() bool { return b.written > b.limit }

func WorkspaceRead(cover RoleCover, microVM bool, dir, issue string, budget time.Duration, mergedHeads []string, out io.Writer) error {
	if err := cover.validate("workspace-read"); err != nil {
		return err
	}
	switch {
	case !filepath.IsAbs(dir):
		return fmt.Errorf("workspace-read: the workspace %q is no absolute path", dir)
	case budget <= 0:
		return fmt.Errorf("workspace-read: the budget %s is no budget", budget)
	}
	if err := workspace.CheckMergedHeads(mergedHeads); err != nil {
		return fmt.Errorf("workspace-read: %w", err)
	}
	if err := requireLaunched("workspace-read", microVM); err != nil {
		return err
	}
	home, release, err := containWorkspaceRead(cover, dir, microVM)
	if err != nil {
		return fmt.Errorf("workspace-read: %w", err)
	}
	defer release()
	var answer workspaceReadAnswer
	answer.Head, answer.Changed, answer.Work, err = readWith(context.Background(), nestedReadStarter, dir, issue, home, budget, mergedHeads)
	if err != nil {
		answer = workspaceReadAnswer{Error: err.Error()}
	}
	return json.NewEncoder(out).Encode(answer)
}

func readWith(ctx context.Context, start procgroup.Starter, dir, issue, home string, budget time.Duration, mergedHeads []string) (string, bool, []string, error) {
	jj, err := exec.LookPath("jj")
	if err != nil {
		return "", false, nil, fmt.Errorf("launcher: jj is not on PATH (%s); no jj to read the workspace with", os.Getenv("PATH"))
	}
	if err := guardRead(fallbackCheckout(dir)); err != nil {
		return "", false, nil, err
	}
	if err := os.WriteFile(filepath.Join(home, readUserConfig), nil, 0o600); err != nil {
		return "", false, nil, fmt.Errorf("launcher: write the read's empty jj configuration: %w", err)
	}
	bounded, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	started, env := time.Now(), launcherReadEnv(home)
	runIn := func(at string, args ...string) (string, error) {
		return workspace.RunCommand(bounded, start, budget, started, env, at, nil, args)
	}
	if err := workspace.SnapshotTaskWorkingCopies(runIn, jj, dir, issue, guardRead, launcherReadConfig...); err != nil {
		return "", false, nil, err
	}
	run := func(args ...string) (string, error) { return runIn(dir, args...) }
	return workspace.ReadWork(run, jj, dir, home, mergedHeads, launcherReadConfig...)
}

func guardRead(dir string) error {
	if err := workspace.GuardJJ(dir); err != nil {
		return fmt.Errorf("launcher: the workspace guards refuse the read: %w", err)
	}
	return nil
}
