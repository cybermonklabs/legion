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
	var answer workspaceReadAnswer
	result, refused := shimwire.AnswerWorkspaceWork(request, func() (string, bool, []string, error) {
		var err error
		answer, err = m.workspaceWork(ctx, request)
		return answer.Head, answer.Changed, answer.Work, err
	})
	if refused != nil {
		m.logf("launcher: refusing a workspace-work frame: %v", refused)
		return
	}
	if result.OK {
		result.AllHeads, result.Count = answer.AllHeads, answer.Count
		result.OriginCompared, result.OriginHeld = answer.OriginCompared, answer.OriginHeld
	}
	if err := writer.WriteFrame(result); err != nil {
		m.logf("launcher: answer the workspace read %s: %v", request.ID, err)
	}
}

func (m *manager) workspaceWork(ctx context.Context, request shimwire.WorkspaceWork) (workspaceReadAnswer, error) {
	dir := m.cfg.Workspace
	var err error
	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			return workspaceReadAnswer{}, fmt.Errorf("launcher: the launcher's working directory, which is the issue's workspace, cannot be read: %w", err)
		}
	}
	budget := time.Duration(request.TimeoutMs) * time.Millisecond
	if m.cfg.RolesDir != "" {
		return workspaceReadInNamespace(ctx, m.guard, m.cfg.MicroVM, m.cfg.cover(), dir, request, budget)
	}
	home, err := os.MkdirTemp("", "legion-workspace-read-")
	if err != nil {
		return workspaceReadAnswer{}, fmt.Errorf("launcher: make the read's own home: %w", err)
	}
	defer func() { _ = os.RemoveAll(home) }()
	return readWithOrigin(ctx, m.guard.starter(), dir, home, budget, request)
}

var workspaceReadLaunch = func(cover RoleCover, microVM bool, dir, issue string, budget time.Duration, allHeads bool, mergedHeads []string) (argv, env []string, err error) {
	self, err := os.Executable()
	if err != nil {
		return nil, nil, fmt.Errorf("find this binary: %w", err)
	}
	argv = append([]string{self, "launcher", WorkspaceReadSubcommand}, cover.flags()...)
	if microVM {
		argv = append(argv, "--"+MicroVMFlag)
	}
	if allHeads {
		argv = append(argv, "--all-heads")
	}
	for _, head := range mergedHeads {
		argv = append(argv, "--"+MergedHeadFlag, head)
	}
	return append(argv, "--issue", issue, "--workspace", dir, "--budget-ms", strconv.FormatInt(budget.Milliseconds(), 10)), nil, nil
}

const MergedHeadFlag = "merged-head"

func WorkspaceReadArgv(cover RoleCover, microVM bool, dir, issue string, budget time.Duration, allHeads bool, mergedHeads []string) ([]string, error) {
	argv, _, err := workspaceReadLaunch(cover, microVM, dir, issue, budget, allHeads, mergedHeads)
	return argv, err
}

type workspaceReadAnswer struct {
	Head           string   `json:"head"`
	Changed        bool     `json:"changed"`
	Work           []string `json:"work"`
	Count          int      `json:"count"`
	AllHeads       bool     `json:"allHeads,omitempty"`
	OriginCompared bool     `json:"originCompared,omitempty"`
	OriginHeld     []string `json:"originHeld,omitempty"`
	Error          string   `json:"error,omitempty"`
}

func workspaceReadInNamespace(ctx context.Context, guard *pidGuard, microVM bool, cover RoleCover, dir string, request shimwire.WorkspaceWork, budget time.Duration) (workspaceReadAnswer, error) {
	attr, err := roleNamespaceAttr(microVM)
	if err != nil {
		return workspaceReadAnswer{}, fmt.Errorf("launcher: the workspace read's own namespace: %w", err)
	}
	argv, extra, err := workspaceReadLaunch(cover, microVM, dir, request.Issue, budget, request.AllHeads, request.MergedHeads)
	if err != nil {
		return workspaceReadAnswer{}, fmt.Errorf("launcher: the workspace read's own process: %w", err)
	}
	bounded, cancel := context.WithTimeout(ctx, budget+workspaceReadSetup)
	defer cancel()
	cmd := exec.CommandContext(bounded, argv[0], argv[1:]...)
	cmd.Env = mergeEnv(os.Environ(), extra)
	cmd.SysProcAttr = attr
	cmd.WaitDelay = workspaceReadSetup
	if len(request.OriginTips) > 0 {
		input, err := json.Marshal(request.OriginTips)
		if err != nil {
			return workspaceReadAnswer{}, fmt.Errorf("launcher: encode the origin tips for the workspace read: %w", err)
		}
		cmd.Stdin = bytes.NewReader(input)
	}
	stdout, stderr := newAnswerBuffer(workspaceReadAnswerBytes), newAnswerBuffer(workspaceReadAnswerBytes)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if _, err := guard.start(cmd); err != nil {
		return workspaceReadAnswer{}, fmt.Errorf("launcher: start the workspace read in a namespace of its own: %w", err)
	}
	var user *os.File
	if microVM {
		if user, err = holdRoleNamespace(cmd.Process.Pid); err != nil {
			refusal := fmt.Errorf("launcher: hold the workspace read's user namespace, which the launcher ends the read's processes by: %w", err)
			if ended := endUnheldRoleInit(cmd.Process.Pid); ended != nil {
				refusal = fmt.Errorf("%w; end the read and the processes it started: %w", refusal, ended)
			}
			_ = cmd.Wait()
			guard.done(cmd.Process.Pid)
			return workspaceReadAnswer{}, refusal
		}
		defer func() { _ = user.Close() }()
	}
	waited := cmd.Wait()
	guard.done(cmd.Process.Pid)
	if user != nil {
		if err := sweepUserNamespace(user); err != nil {
			return workspaceReadAnswer{}, fmt.Errorf("launcher: end the processes the workspace read left: %w", err)
		}
	}
	said := strings.TrimSpace(redact.Read(stderr.buf.String(), true))
	if waited != nil {
		return workspaceReadAnswer{}, fmt.Errorf("launcher: the workspace read's own process ended: %w: %s", waited, said)
	}
	if stdout.over() {
		return workspaceReadAnswer{}, fmt.Errorf("launcher: the workspace read answered %d bytes, more than the %d an answer holds", stdout.written, workspaceReadAnswerBytes)
	}
	var answer workspaceReadAnswer
	if err := json.Unmarshal(stdout.buf.Bytes(), &answer); err != nil {
		return workspaceReadAnswer{}, fmt.Errorf("launcher: the workspace read's answer cannot be read: %w: %s", err, said)
	}
	if answer.Error != "" {
		return workspaceReadAnswer{}, errors.New(answer.Error)
	}
	if answer.AllHeads != request.AllHeads {
		return workspaceReadAnswer{}, fmt.Errorf("launcher: the workspace read answered the read of scope allHeads=%t, not the allHeads=%t this read asked for", answer.AllHeads, request.AllHeads)
	}
	if answer.OriginCompared != (len(request.OriginTips) > 0) {
		return workspaceReadAnswer{}, errors.New("launcher: the workspace read's answer does not match the requested origin comparison")
	}
	return answer, nil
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

func WorkspaceRead(cover RoleCover, microVM bool, dir, issue string, budget time.Duration, allHeads bool, mergedHeads []string, in io.Reader, out io.Writer) error {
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
	input, err := io.ReadAll(io.LimitReader(in, shimwire.MaxReassembledBytes+1))
	if err != nil {
		return fmt.Errorf("workspace-read: read the origin snapshot: %w", err)
	}
	if len(input) > shimwire.MaxReassembledBytes {
		return fmt.Errorf("workspace-read: read the origin snapshot: %w", shimwire.ErrFrameTooLarge)
	}
	request := shimwire.WorkspaceWork{Issue: issue, AllHeads: allHeads, MergedHeads: mergedHeads}
	if len(input) > 0 {
		if err := json.Unmarshal(input, &request.OriginTips); err != nil {
			return fmt.Errorf("workspace-read: decode the origin snapshot: %w", err)
		}
		if err := shimwire.ValidateOriginTips(request.OriginTips); err != nil {
			return fmt.Errorf("workspace-read: %w", err)
		}
	}
	home, release, err := containWorkspaceRead(cover, dir, microVM)
	if err != nil {
		return fmt.Errorf("workspace-read: %w", err)
	}
	defer release()
	answer, err := readWithOrigin(context.Background(), nestedReadStarter, dir, home, budget, request)
	if err != nil {
		answer = workspaceReadAnswer{Error: err.Error()}
	}
	return json.NewEncoder(out).Encode(answer)
}

func readWithOrigin(ctx context.Context, start procgroup.Starter, dir, home string, budget time.Duration, request shimwire.WorkspaceWork) (workspaceReadAnswer, error) {
	jj, err := exec.LookPath("jj")
	if err != nil {
		return workspaceReadAnswer{}, fmt.Errorf("launcher: jj is not on PATH (%s); no jj to read the workspace with", os.Getenv("PATH"))
	}
	if err := guardRead(fallbackCheckout(dir)); err != nil {
		return workspaceReadAnswer{}, err
	}
	if err := os.WriteFile(filepath.Join(home, readUserConfig), nil, 0o600); err != nil {
		return workspaceReadAnswer{}, fmt.Errorf("launcher: write the read's empty jj configuration: %w", err)
	}
	bounded, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	started, env := time.Now(), launcherReadEnv(home)
	runIn := func(at string, args ...string) (string, error) {
		return workspace.RunCommand(bounded, start, budget, started, env, at, nil, args)
	}
	if err := workspace.SnapshotTaskWorkingCopies(runIn, jj, dir, request.Issue, guardRead, launcherReadConfig...); err != nil {
		return workspaceReadAnswer{}, err
	}
	run := func(args ...string) (string, error) { return runIn(dir, args...) }
	read := workspace.ReadWork
	if request.AllHeads {
		read = workspace.ReadAllWork
	}
	head, changed, work, err := read(run, jj, dir, home, request.MergedHeads, launcherReadConfig...)
	if err != nil {
		return workspaceReadAnswer{}, err
	}
	changed, work, held, err := workspace.ExcludeOriginHeld(func(input []byte, args ...string) (string, error) {
		return workspace.RunCommand(bounded, start, budget, started, env, dir, input, args)
	}, dir, head, changed, work, request.OriginTips)
	if err != nil {
		return workspaceReadAnswer{}, err
	}
	return workspaceReadAnswer{
		Head: head, Changed: changed, Work: work[:min(len(work), shimwire.MaxWorkspaceWorkCommits)], Count: len(work),
		AllHeads: request.AllHeads, OriginCompared: len(request.OriginTips) > 0, OriginHeld: held[:min(len(held), shimwire.MaxWorkspaceWorkCommits)],
	}, nil
}

func guardRead(dir string) error {
	if err := workspace.GuardJJ(dir); err != nil {
		return fmt.Errorf("launcher: the workspace guards refuse the read: %w", err)
	}
	return nil
}
