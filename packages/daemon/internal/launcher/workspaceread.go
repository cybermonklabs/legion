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

// WorkspaceReadSubcommand is `legion launcher`'s third hidden subcommand: the launcher's
// workspace read in a namespace of its own (WorkspaceRead), which the launcher runs itself, as it
// runs role-init and the trimmer's deleter.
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
	result.AllHeads = request.AllHeads && result.OK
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
		return workspaceReadInNamespace(ctx, m.guard, m.cfg.MicroVM, m.cfg.cover(), dir, request.Issue, budget, request.AllHeads, request.MergedHeads)
	}
	home, err := os.MkdirTemp("", "legion-workspace-read-")
	if err != nil {
		return "", false, nil, fmt.Errorf("launcher: make the read's own home: %w", err)
	}
	defer func() { _ = os.RemoveAll(home) }()
	return readWith(ctx, m.guard.starter(), dir, request.Issue, home, budget, request.AllHeads, request.MergedHeads)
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

// MergedHeadFlag is the flag of `legion launcher workspace-read` that names one merged head the
// read leaves out, given once for each (workspaceReadLaunch); the command registers it under this
// name (cmd/legion).
const MergedHeadFlag = "merged-head"

// WorkspaceReadArgv is the command line workspaceReadLaunch runs one read with, which the test of
// `legion launcher workspace-read` runs through that command (cmd/legion): a flag written here that
// the command does not register would end every read with its usage.
func WorkspaceReadArgv(cover RoleCover, microVM bool, dir, issue string, budget time.Duration, allHeads bool, mergedHeads []string) ([]string, error) {
	argv, _, err := workspaceReadLaunch(cover, microVM, dir, issue, budget, allHeads, mergedHeads)
	return argv, err
}

type workspaceReadAnswer struct {
	Head     string   `json:"head"`
	Changed  bool     `json:"changed"`
	Work     []string `json:"work"`
	AllHeads bool     `json:"allHeads,omitempty"`
	Error    string   `json:"error,omitempty"`
}

func workspaceReadInNamespace(ctx context.Context, guard *pidGuard, microVM bool, cover RoleCover, dir, issue string, budget time.Duration, allHeads bool, mergedHeads []string) (string, bool, []string, error) {
	attr, err := roleNamespaceAttr(microVM)
	if err != nil {
		return "", false, nil, fmt.Errorf("launcher: the workspace read's own namespace: %w", err)
	}
	argv, extra, err := workspaceReadLaunch(cover, microVM, dir, issue, budget, allHeads, mergedHeads)
	if err != nil {
		return "", false, nil, fmt.Errorf("launcher: the workspace read's own process: %w", err)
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
		return "", false, nil, fmt.Errorf("launcher: start the workspace read in a namespace of its own: %w", err)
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
			return "", false, nil, refusal
		}
		defer func() { _ = user.Close() }()
	}
	waited := cmd.Wait()
	guard.done(cmd.Process.Pid)
	if user != nil {
		if err := sweepUserNamespace(user); err != nil {
			return "", false, nil, fmt.Errorf("launcher: end the processes the workspace read left: %w", err)
		}
	}
	said := strings.TrimSpace(redact.Read(stderr.buf.String(), true))
	if waited != nil {
		return "", false, nil, fmt.Errorf("launcher: the workspace read's own process ended: %w: %s", waited, said)
	}
	if stdout.over() {
		return "", false, nil, fmt.Errorf("launcher: the workspace read answered %d bytes, more than the %d an answer holds", stdout.written, workspaceReadAnswerBytes)
	}
	var answer workspaceReadAnswer
	if err := json.Unmarshal(stdout.buf.Bytes(), &answer); err != nil {
		return "", false, nil, fmt.Errorf("launcher: the workspace read's answer cannot be read: %w: %s", err, said)
	}
	if answer.Error != "" {
		return "", false, nil, errors.New(answer.Error)
	}
	if answer.AllHeads != allHeads {
		return "", false, nil, fmt.Errorf("launcher: the workspace read answered the read of scope allHeads=%t, not the allHeads=%t this read asked for", answer.AllHeads, allHeads)
	}
	return answer.Head, answer.Changed, answer.Work, nil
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

// WorkspaceRead is `legion launcher workspace-read`'s body: the read's namespace, then the read of
// dir, with the working copies of issue's tasks, within budget, in the scope allHeads names and
// less mergedHeads, the final heads of the issue's merged pull requests, and their ancestors
// (readWith), whose answer it writes to out as one workspaceReadAnswer, the scope it read in among
// it, which the launcher holds to the scope it asked for (workspaceReadInNamespace). It refuses a
// merged head that is not a commit id (workspace.CheckMergedHeads), as it refuses a workspace that
// is no absolute path, before it reads anything. It refuses to run anywhere but where the launcher
// starts it (requireLaunched, told it runs in a microVM pod by microVM): the init of a PID
// namespace of its own, or in a microVM pod a process of the one-uid user namespace the launcher's
// clone makes. Run by hand it would read the workspace with nothing covered. A read that could not
// be made is an answer, the refusal in its Error; a returned error is a process that made no read.
func WorkspaceRead(cover RoleCover, microVM bool, dir, issue string, budget time.Duration, allHeads bool, mergedHeads []string, out io.Writer) error {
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
	answer := workspaceReadAnswer{AllHeads: allHeads}
	answer.Head, answer.Changed, answer.Work, err = readWith(context.Background(), nestedReadStarter, dir, issue, home, budget, allHeads, mergedHeads)
	if err != nil {
		answer = workspaceReadAnswer{Error: err.Error()}
	}
	return json.NewEncoder(out).Encode(answer)
}

func readWith(ctx context.Context, start procgroup.Starter, dir, issue, home string, budget time.Duration, allHeads bool, mergedHeads []string) (string, bool, []string, error) {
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
	if allHeads {
		return workspace.ReadAllWork(run, jj, dir, home, mergedHeads, launcherReadConfig...)
	}
	return workspace.ReadWork(run, jj, dir, home, mergedHeads, launcherReadConfig...)
}

func guardRead(dir string) error {
	if err := workspace.GuardJJ(dir); err != nil {
		return fmt.Errorf("launcher: the workspace guards refuse the read: %w", err)
	}
	return nil
}
