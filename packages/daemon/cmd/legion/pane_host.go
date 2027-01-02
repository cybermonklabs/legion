package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/daemon"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/tmux"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

var hostOps = map[string]func(*hostSession, context.Context, paneuser.Request) error{
	paneuser.OpSelfTest:            (*hostSession).selfTest,
	paneuser.OpCanRead:             (*hostSession).canRead,
	paneuser.OpRun:                 (*hostSession).run,
	paneuser.OpWorkspace:           (*hostSession).workspace,
	paneuser.OpConfigureCredential: (*hostSession).configureCredential,
	paneuser.OpGate:                (*hostSession).gate,
	paneuser.OpWarmCodegraph:       (*hostSession).warmCodegraph,
	paneuser.OpFindSession:         (*hostSession).findSession,
	paneuser.OpVerifyCodexThread:   (*hostSession).verifyCodexThread,
	paneuser.OpCarrySession:        (*hostSession).carrySession,
	paneuser.OpEnd:                 (*hostSession).end,
}

func hostOpNames() []string {
	names := append(slices.Collect(maps.Keys(hostOps)), paneuser.OpWarmCodegraphRun, shimwire.OpWarmCodegraphPodRun)
	slices.Sort(names)
	return names
}

func newPaneHostCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "pane-host <op>",
		Short:  "make one act of the daemon as the pane's own Unix user, or run a pane's launcher (the daemon runs it, through the operator's sudo rule where there is a pane user)",
		Hidden: true,
		Args:   hostWords,
	}
	cmd.RunE = clicmd.Runs(func(ctx context.Context, args []string) int {
		if err := hostOp(ctx, args, os.Stdin, stdout); err != nil {
			redact.PrintRefusal(stderr, "legion pane-host "+args[0], err)
			return 1
		}
		return 0
	})
	cmd.AddCommand(newLauncherCommand(stdout, stderr))
	return cmd
}

func hostWords(_ *cobra.Command, args []string) error {
	switch {
	case (len(args) == 2 || len(args) == 3) && args[0] == paneuser.OpWarmCodegraphRun:
		return nil
	case len(args) == 2 && args[0] == shimwire.OpWarmCodegraphPodRun:
		return nil
	case len(args) != 1:
		return clicmd.UsageError{Err: fmt.Errorf("name one op: %s", strings.Join(hostOpNames(), ", "))}
	case args[0] == paneuser.OpWarmCodegraphRun:
		return clicmd.UsageError{Err: fmt.Errorf("name the workspace to build an index of: %s <workspace> [<daemon>]", paneuser.OpWarmCodegraphRun)}
	case args[0] == shimwire.OpWarmCodegraphPodRun:
		return clicmd.UsageError{Err: fmt.Errorf("name the working copy to build an index of: %s <workspace>", shimwire.OpWarmCodegraphPodRun)}
	}
	return nil
}

func hostOp(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	op := args[0]
	switch op {
	case paneuser.OpWarmCodegraphRun:
		repairer := ""
		if len(args) == 3 {
			repairer = args[2]
		}
		return warmCodegraphRun(ctx, args[1], repairer)
	case shimwire.OpWarmCodegraphPodRun:
		return warmCodegraphPodRun(ctx, args[1])
	}
	reading := json.NewDecoder(stdin)
	var asked paneuser.Request
	if err := reading.Decode(&asked); err != nil {
		return fmt.Errorf("read the request on standard input: %w", err)
	}
	switch {
	case asked.Op != op:
		return fmt.Errorf("the request asks for the op %q, and this helper was started for %q", asked.Op, op)
	case asked.Path == "":
		return errors.New("the request names no PATH: every request carries the PATH a pane gets, since sudo replaced the one this process inherited with its secure_path")
	}
	if err := os.Setenv("PATH", asked.Path); err != nil {
		return fmt.Errorf("set the pane's PATH: %w", err)
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	if !asked.Deadline.IsZero() {
		var passed context.CancelFunc
		ctx, passed = context.WithDeadline(ctx, asked.Deadline)
		defer passed()
	}
	act, makes := hostOps[op]
	if !makes {
		return fmt.Errorf("this helper makes no op %q", op)
	}
	session := &hostSession{out: stdout, replies: watchTheDaemon(ctx, stop, reading), stop: stop}
	return act(session, ctx, asked)
}

type hostSession struct {
	out     io.Writer
	replies <-chan json.RawMessage
	stop    context.CancelFunc
}

func watchTheDaemon(ctx context.Context, stop context.CancelFunc, reading *json.Decoder) <-chan json.RawMessage {
	replies := make(chan json.RawMessage)
	go func() {
		defer stop()
		for {
			var line json.RawMessage
			if err := reading.Decode(&line); err != nil {
				return
			}
			select {
			case replies <- line:
			case <-ctx.Done():
				return
			}
		}
	}()
	return replies
}

func (s *hostSession) say(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("the answer: %w", err)
	}
	if _, err := s.out.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("write the answer: %w", err)
	}
	return nil
}

func (s *hostSession) finish(done paneuser.ActLine, broke, err error) error {
	if broke != nil {
		err = broke
	}
	if err != nil {
		done.Error = err.Error()
	}
	return s.say(done)
}

func (s *hostSession) selfTest(ctx context.Context, _ paneuser.Request) error {
	groups, err := os.Getgroups()
	if err != nil {
		return fmt.Errorf("read this process's groups: %w", err)
	}
	environ := os.Environ()
	names := make([]string, 0, len(environ))
	for _, entry := range environ {
		if name, _, ok := strings.Cut(entry, "="); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	if err := s.say(paneuser.SelfTestAnswer{UID: os.Getuid(), GID: os.Getgid(), Groups: groups, PID: os.Getpid(), Names: names}); err != nil {
		return err
	}
	select {
	case <-s.replies:
	case <-ctx.Done():
	}
	return nil
}

func (s *hostSession) canRead(_ context.Context, asked paneuser.Request) error {
	var wanted paneuser.CanReadRequest
	if err := json.Unmarshal(asked.Body, &wanted); err != nil {
		return fmt.Errorf("read the can-read request: %w", err)
	}
	if len(wanted.Paths) == 0 {
		return errors.New("the can-read request names no path")
	}
	if os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() {
		return errors.New("the can-read helper runs with real ids other than its effective ids, so the kernel's answer would be another user's")
	}
	for _, path := range wanted.Paths {
		answer := paneuser.CanReadAnswer{Path: path, Readable: true}
		if err := unix.Faccessat(unix.AT_FDCWD, path, unix.R_OK, 0); err != nil {
			if !deniedRead(err) {
				return fmt.Errorf("check whether this user may read %s: %w", path, err)
			}
			answer.Readable, answer.Why = false, err.Error()
		}
		if err := s.say(answer); err != nil {
			return err
		}
	}
	return nil
}

func deniedRead(err error) bool {
	return errors.Is(err, unix.EACCES) || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP)
}

func (s *hostSession) run(ctx context.Context, asked paneuser.Request) error {
	var wanted paneuser.RunRequest
	if err := json.Unmarshal(asked.Body, &wanted); err != nil {
		return fmt.Errorf("read the run request: %w", err)
	}
	switch {
	case len(wanted.Argv) == 0:
		return errors.New("the run request names no command")
	case wanted.Dir == "":
		return errors.New("the run request names no working directory: the daemon names the directory this user may enter, since the one a helper inherits is the daemon's own")
	}
	cmd := exec.CommandContext(ctx, wanted.Argv[0], wanted.Argv[1:]...)
	cmd.Dir = wanted.Dir
	cmd.Env = environmentWith(wanted.Env)
	output := &keptOutput{room: paneuser.LineBound + 1}
	stdout, stderr := &keptStream{of: output}, &keptStream{of: output}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	killed := procgroup.Configure(cmd)
	err := cmd.Run()
	answer := paneuser.RunAnswer{Stdout: stdout.kept.String(), Stderr: stderr.kept.String(), Exit: -1}
	switch {
	case killed() && errors.Is(ctx.Err(), context.DeadlineExceeded):
		answer.Error = "the request's deadline passed, and the program's whole process group was ended"
	case killed():
		answer.Error = "the daemon closed this helper's input, and the program's whole process group was ended"
	case procgroup.Err(err) != nil:
		answer.Error = procgroup.Err(err).Error()
	default:
		answer.Exit = cmd.ProcessState.ExitCode()
	}
	return s.say(answer)
}

type keptOutput struct {
	mu   sync.Mutex
	room int
}

type keptStream struct {
	of   *keptOutput
	kept bytes.Buffer
}

func (s *keptStream) Write(p []byte) (int, error) {
	s.of.mu.Lock()
	defer s.of.mu.Unlock()
	n := min(s.of.room, len(p))
	s.kept.Write(p[:n])
	s.of.room -= n
	return len(p), nil
}

func environmentWith(additions map[string]string) []string {
	env := os.Environ()
	for _, name := range slices.Sorted(maps.Keys(additions)) {
		env = append(env, name+"="+additions[name])
	}
	return env
}

func (s *hostSession) workspace(ctx context.Context, asked paneuser.Request) error {
	var wanted paneuser.WorkspaceRequest
	if err := json.Unmarshal(asked.Body, &wanted); err != nil {
		return fmt.Errorf("read the workspace request: %w", err)
	}
	if len(wanted.Tools) == 0 {
		return errors.New("the workspace request names no tool: it carries the git and jj the daemon resolved at boot, each by its absolute path, because the PATH a pane gets leads with the launcher directory's wrappers")
	}
	daemons := &theDaemonsOwn{session: s, op: paneuser.OpWorkspace, ctx: ctx}
	run := workspace.NewRunner(procgroup.NoReaper, workspace.CommandTimeout, wanted.Tools)
	done := paneuser.ActLine{Kind: paneuser.LineDone}
	origin, removeOrigin, err := workspaceOrigin(wanted)
	if err != nil {
		return s.finish(done, nil, err)
	}
	defer removeOrigin()
	switch wanted.Act {
	case paneuser.ActProvision:
		var request workspace.Request
		if request, err = provisionRequestOf(wanted, origin, daemons); err == nil {
			var made workspace.Workspace
			if made, err = workspace.Provision(ctx, run, request); err == nil {
				done.Workspace, err = daemon.WorkspaceAt(made), shareWithTheDaemon(made)
			}
		}
	case paneuser.ActProvisionTask:
		var located workspace.Workspace
		if located, err = workspaceOf(wanted.Workspace); err == nil {
			store := storeAndCloneLockOf(daemons, located.Clone)
			var fetch workspace.ReviewOrigin
			if wanted.OriginURL != "" {
				fetch = workspace.OriginWithToken(wanted.OriginURL, daemons.token, wanted.CredentialDir).Trusting(origin)
			}
			var made workspace.Workspace
			if made, err = workspace.ProvisionTaskAt(ctx, run, located, wanted.TaskWorkspace, wanted.Head, daemons.log, store, fetch); err == nil {
				done.Workspace, err = daemon.WorkspaceAt(made), shareWithTheDaemon(made)
			}
		}
	case paneuser.ActRemoveIssue:
		var located workspace.Workspace
		if located, err = workspaceOf(wanted.Workspace); err == nil {
			err = workspace.RemoveIssue(ctx, run, located, storeAndCloneLockOf(daemons, located.Clone))
		}
	case paneuser.ActState:
		var located workspace.Workspace
		if located, err = workspaceOf(wanted.Workspace); err == nil {
			done.Reason, err = workspace.Unprovisioned(ctx, run, located)
		}
	case paneuser.ActPrepareReview:
		var located workspace.Workspace
		if located, err = workspaceOf(wanted.Workspace); err == nil {
			err = prepareReview(ctx, run, wanted, located, origin, daemons)
		}
	default:
		return fmt.Errorf("the workspace request asks for the act %q, and this helper makes provision, provision-task, remove-issue, state and prepare-review", wanted.Act)
	}
	broke := daemons.broke()
	var mismatch runtime.MissingCheckout
	if broke == nil && ctx.Err() == nil && errors.As(err, &mismatch) {
		done.MissingHead = new(mismatch.CheckoutMismatchRevision())
	}
	return s.finish(done, broke, err)
}

func (s *hostSession) configureCredential(ctx context.Context, asked paneuser.Request) error {
	var wanted paneuser.ConfigureCredentialRequest
	if err := json.Unmarshal(asked.Body, &wanted); err != nil {
		return fmt.Errorf("read the configure-credential request: %w", err)
	}
	switch {
	case wanted.StateDir == "":
		return errors.New("the configure-credential request names no state directory, which is where every shared clone of this host stands")
	case len(wanted.Tools) == 0:
		return errors.New("the configure-credential request names no tool: it carries the git the daemon resolved at boot, by its absolute path")
	}
	daemons := &theDaemonsOwn{session: s, op: paneuser.OpConfigureCredential, ctx: ctx}
	run := workspace.NewRunner(procgroup.NoReaper, workspace.CommandTimeout, wanted.Tools)
	done := paneuser.ActLine{Kind: paneuser.LineDone}
	err := daemon.ConfigurePaneUsersCloneCredentials(ctx, run, wanted.StateDir, daemons.wrote, daemons.passed)
	return s.finish(done, daemons.broke(), err)
}

func (s *hostSession) gate(ctx context.Context, asked paneuser.Request) error {
	var wanted paneuser.GateRequest
	if err := json.Unmarshal(asked.Body, &wanted); err != nil {
		return fmt.Errorf("read the gate request: %w", err)
	}
	daemons := &theDaemonsOwn{session: s, op: paneuser.OpGate, ctx: ctx}
	done := paneuser.ActLine{Kind: paneuser.LineDone}
	err := daemon.VerifyBootGate(ctx, wanted, slog.New(sendsEachLine{say: daemons.log}))
	return s.finish(done, daemons.broke(), err)
}

type sendsEachLine struct{ say func(line string) }

func (h sendsEachLine) Enabled(context.Context, slog.Level) bool { return true }

func (h sendsEachLine) Handle(_ context.Context, record slog.Record) error {
	line := record.Message
	if record.Level != slog.LevelInfo {
		line = record.Level.String() + ": " + line
	}
	record.Attrs(func(a slog.Attr) bool {
		line += fmt.Sprintf(" %s=%v", a.Key, a.Value)
		return true
	})
	h.say(line)
	return nil
}

func (h sendsEachLine) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h sendsEachLine) WithGroup(string) slog.Handler { return h }

func (s *hostSession) warmCodegraph(_ context.Context, asked paneuser.Request) error {
	var wanted paneuser.WarmCodegraphRequest
	if err := json.Unmarshal(asked.Body, &wanted); err != nil {
		return fmt.Errorf("read the warm-codegraph request: %w", err)
	}
	switch {
	case !filepath.IsAbs(wanted.Dir):
		return fmt.Errorf("the warm-codegraph request names the workspace %q, which is no absolute path", wanted.Dir)
	case !filepath.IsAbs(wanted.LogDir):
		return fmt.Errorf("the warm-codegraph request names the log directory %q, which is no absolute path", wanted.LogDir)
	}
	return s.finish(paneuser.ActLine{Kind: paneuser.LineDone}, nil, startTheCodegraphBuild(wanted))
}

func startTheCodegraphBuild(wanted paneuser.WarmCodegraphRequest) error {
	argv := []string{"pane-host", paneuser.OpWarmCodegraphRun, wanted.Dir}
	if wanted.Repairer != "" {
		argv = append(argv, wanted.Repairer)
	}
	return detachCodegraphBuild(wanted.Dir, wanted.LogDir, argv)
}

func detachCodegraphBuild(dir, logDir string, argv []string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("read this helper's own path: %w", err)
	}
	logFile := filepath.Join(logDir, "codegraph-warm-"+fileWord(filepath.Base(dir))+".log")
	said, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open the codegraph warm-up's log file: %w", err)
	}
	defer said.Close()
	nothing, err := os.Open(os.DevNull)
	if err != nil {
		return fmt.Errorf("open %s for the codegraph warm-up: %w", os.DevNull, err)
	}
	defer nothing.Close()
	build := exec.Command(self, argv...)
	build.Dir = dir
	build.Stdin, build.Stdout, build.Stderr = nothing, said, said
	build.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := build.Start(); err != nil {
		return fmt.Errorf("start the codegraph warm-up of %s: %w", dir, err)
	}
	return build.Process.Release()
}

func fileWord(name string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		}
		return '-'
	}, name)
}

func warmCodegraphRun(ctx context.Context, dir, repairer string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("the workspace to build an index of is %q, which is no absolute path", dir)
	}
	workspace.WarmCodegraphIndexNow(ctx, procgroup.NoReaper, dir, repairer)
	return nil
}

func warmCodegraphPodRun(ctx context.Context, dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("the working copy to build an index of is %q, which is no absolute path", dir)
	}
	workspace.WarmCodegraphIndexUnder(ctx, procgroup.NoReaper, dir, os.Getenv(shimwire.AgentRunEnv))
	return nil
}

func (s *hostSession) findSession(_ context.Context, asked paneuser.Request) error {
	var wanted paneuser.FindSessionRequest
	if err := json.Unmarshal(asked.Body, &wanted); err != nil {
		return fmt.Errorf("read the find-session request: %w", err)
	}
	switch {
	case wanted.Recorded == "" && wanted.ID == "":
		return errors.New("the find-session request names neither a recorded session file nor a session id, and a search is for one session")
	case wanted.Recorded != "" && wanted.ID != "":
		return fmt.Errorf("the find-session request names both the session file %s and a session id, and a resume continues one session", wanted.Recorded)
	}
	return s.say(tmux.FindSession(wanted))
}

func (s *hostSession) verifyCodexThread(_ context.Context, asked paneuser.Request) error {
	var wanted paneuser.VerifyCodexThreadRequest
	if err := json.Unmarshal(asked.Body, &wanted); err != nil {
		return fmt.Errorf("read the verify-codex-thread request: %w", err)
	}
	return s.finish(paneuser.ActLine{Kind: paneuser.LineDone}, nil, tmux.VerifyCodexThread(wanted))
}

func (s *hostSession) carrySession(ctx context.Context, asked paneuser.Request) error {
	var wanted paneuser.CarrySessionRequest
	if err := json.Unmarshal(asked.Body, &wanted); err != nil {
		return fmt.Errorf("read the carry-session request: %w", err)
	}
	daemons := &theDaemonsOwn{session: s, op: paneuser.OpCarrySession, ctx: ctx}
	done := paneuser.ActLine{Kind: paneuser.LineDone}
	path, err := tmux.CarrySession(wanted, &theSessionsBytes{daemons: daemons})
	broke := daemons.broke()
	if err == nil && broke == nil {
		done.Path = path
	}
	return s.finish(done, broke, err)
}

func (s *hostSession) end(ctx context.Context, asked paneuser.Request) error {
	var wanted paneuser.EndRequest
	if err := json.Unmarshal(asked.Body, &wanted); err != nil {
		return fmt.Errorf("read the end request: %w", err)
	}
	return s.finish(paneuser.ActLine{Kind: paneuser.LineDone}, nil, paneuser.EndSession(ctx, wanted.Session))
}

type theSessionsBytes struct {
	daemons *theDaemonsOwn
	rest    []byte
	last    bool
}

func (b *theSessionsBytes) Read(p []byte) (int, error) {
	for len(b.rest) == 0 {
		if b.last {
			return 0, io.EOF
		}
		part, last, err := b.daemons.nextPart()
		if err != nil {
			return 0, err
		}
		b.rest, b.last = part, last
	}
	read := copy(p, b.rest)
	b.rest = b.rest[read:]
	return read, nil
}

func workspaceOrigin(wanted paneuser.WorkspaceRequest) (workspace.GitOrigin, func(), error) {
	caFile := ""
	remove := func() {}
	if wanted.GitCA != "" {
		if !filepath.IsAbs(wanted.CredentialDir) {
			return workspace.GitOrigin{}, nil, errors.New("the workspace request carries a git origin's CA bundle and names no absolute credential directory for its copy")
		}
		file, err := os.CreateTemp(wanted.CredentialDir, "git-origin-ca-*.pem")
		if err != nil {
			return workspace.GitOrigin{}, nil, fmt.Errorf("create the git origin's CA copy: %w", err)
		}
		caFile = file.Name()
		remove = func() { _ = os.Remove(caFile) }
		_, writeErr := file.WriteString(wanted.GitCA)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			remove()
			return workspace.GitOrigin{}, nil, fmt.Errorf("write the git origin's CA copy %s: %w", caFile, err)
		}
	}
	origin, err := workspace.GitOriginFrom(func(name string) (string, bool) {
		switch name {
		case workspace.GitBaseURLVariable:
			return wanted.GitBase, wanted.GitBase != ""
		case workspace.GitOriginCAFileVariable:
			return caFile, caFile != ""
		}
		return "", false
	})
	if err != nil {
		remove()
		return workspace.GitOrigin{}, nil, err
	}
	return origin, remove, nil
}

func provisionRequestOf(wanted paneuser.WorkspaceRequest, origin workspace.GitOrigin, daemons *theDaemonsOwn) (workspace.Request, error) {
	repo, err := ghrepo.Parse("the workspace request's repository", wanted.Repo)
	if err != nil {
		return workspace.Request{}, err
	}
	located, err := workspace.Location(wanted.StateDir, repo, wanted.Issue)
	if err != nil {
		return workspace.Request{}, err
	}
	return workspace.Request{
		StateDir: wanted.StateDir, Repo: repo, Issue: wanted.Issue, DefaultBranch: wanted.DefaultBranch,
		CredentialHelper: wanted.CredentialHelper,
		Source:           workspace.FromGitHub(daemons.token, wanted.CredentialDir),
		Origin:           origin,
		Log:              daemons.log,
		StoreLock:        storeAndCloneLockOf(daemons, located.Clone),
		CheckoutSlot:     daemons.slot,
		Steps:            workspace.NewStepsReportedTo(daemons.step),
	}, nil
}

func prepareReview(ctx context.Context, run workspace.Runner, wanted paneuser.WorkspaceRequest, located workspace.Workspace, gitOrigin workspace.GitOrigin, daemons *theDaemonsOwn) error {
	store := storeAndCloneLockOf(daemons, located.Clone)
	store.Lock()
	defer store.Unlock()
	if err := daemons.broke(); err != nil {
		return err
	}
	var origin workspace.ReviewOrigin
	if wanted.OriginURL != "" {
		origin = workspace.OriginWithToken(wanted.OriginURL, daemons.token, wanted.CredentialDir).Trusting(gitOrigin)
	}
	return workspace.PrepareReviewSnapshots(ctx, run, located.Dir, wanted.Base, wanted.Head, origin)
}

func workspaceOf(at paneuser.WorkspaceAt) (workspace.Workspace, error) {
	if at.Dir == "" {
		return workspace.Workspace{}, errors.New("the workspace request names no workspace directory")
	}
	repo, err := ghrepo.Parse("the workspace request's repository", at.Repo)
	if err != nil {
		return workspace.Workspace{}, err
	}
	return workspace.Workspace{Dir: at.Dir, Bookmark: at.Bookmark, Clone: at.Clone, Repo: repo, DefaultBranch: at.DefaultBranch}, nil
}

func shareWithTheDaemon(made workspace.Workspace) error {
	for _, dir := range []string{made.Clone, made.Dir} {
		if err := os.Chmod(dir, paneuser.DirMode); err != nil {
			return fmt.Errorf("give %s the mode the daemon reads it by: %w", dir, err)
		}
	}
	return nil
}

type storeAndCloneLock struct {
	daemons *theDaemonsOwn
	clone   string
	lock    *workspace.CloneLocker
	held    bool
}

func storeAndCloneLockOf(daemons *theDaemonsOwn, clone string) *storeAndCloneLock {
	return &storeAndCloneLock{daemons: daemons, clone: clone, lock: workspace.CloneLock(clone)}
}

func (l *storeAndCloneLock) Lock() {
	l.daemons.Lock()
	if l.daemons.broke() != nil {
		return
	}
	if !l.lock.TryLock() {
		l.daemons.log(fmt.Sprintf("The shared clone %s is locked by another holder adding or removing a working copy; this act waits for its lock no longer than the act's bound", l.clone))
		if err := l.lock.LockContext(l.daemons.ctx); err != nil {
			l.daemons.breakAct(err)
			return
		}
	}
	l.held = true
}

func (l *storeAndCloneLock) Unlock() {
	if l.held {
		l.lock.Unlock()
		l.held = false
	}
	l.daemons.Unlock()
}

type theDaemonsOwn struct {
	session *hostSession
	op      string
	ctx     context.Context
	mu      sync.Mutex
	broken  error
}

func (d *theDaemonsOwn) Lock() { d.takeOrBreak(paneuser.LineLock) }

func (d *theDaemonsOwn) Unlock() { d.takeOrBreak(paneuser.LineUnlock) }

func (d *theDaemonsOwn) slot(ctx context.Context) (func(), error) {
	if _, err := d.ask(ctx, paneuser.LineSlot); err != nil {
		return nil, err
	}
	return func() { d.takeOrBreak(paneuser.LineRelease) }, nil
}

func (d *theDaemonsOwn) token() (string, error) {
	reply, err := d.ask(d.ctx, paneuser.LineToken)
	if err != nil {
		return "", err
	}
	if reply.Token == "" {
		return "", fmt.Errorf("the daemon answered the %s act's token with no token", d.op)
	}
	return reply.Token, nil
}

func (d *theDaemonsOwn) nextPart() (part []byte, last bool, err error) {
	reply, err := d.ask(d.ctx, paneuser.LineBytes)
	if err != nil {
		d.breakAct(err)
		return nil, false, err
	}
	return reply.Bytes, reply.Last, nil
}

func (d *theDaemonsOwn) log(line string) {
	d.sayOrBreak(paneuser.ActLine{Kind: paneuser.LineLog, Text: line})
}

func (d *theDaemonsOwn) step(name string) {
	d.sayOrBreak(paneuser.ActLine{Kind: paneuser.LineStep, Text: name})
}

func (d *theDaemonsOwn) wrote(clone string) {
	d.sayOrBreak(paneuser.ActLine{Kind: paneuser.LineClone, Text: clone})
}

func (d *theDaemonsOwn) passed(path, why string) {
	d.sayOrBreak(paneuser.ActLine{Kind: paneuser.LinePassed, Text: path, Error: why})
}

func (d *theDaemonsOwn) ask(ctx context.Context, kind string) (paneuser.ActReply, error) {
	var reply paneuser.ActReply
	if broke := d.broke(); broke != nil {
		return reply, broke
	}
	if err := d.session.say(paneuser.ActLine{Kind: kind}); err != nil {
		return reply, err
	}
	select {
	case raw, open := <-d.session.replies:
		if !open {
			return reply, fmt.Errorf("the daemon ended this helper's input before it answered the %s act's %s", d.op, kind)
		}
		if err := json.Unmarshal(raw, &reply); err != nil {
			return reply, fmt.Errorf("read the daemon's answer to the %s act's %s: %w", d.op, kind, err)
		}
		switch {
		case reply.Kind != kind:
			return reply, fmt.Errorf("the %s act asked the daemon for the %s and was answered a %s", d.op, kind, reply.Kind)
		case reply.Error != "":
			return reply, fmt.Errorf("the daemon refused the %s act's %s: %s", d.op, kind, reply.Error)
		}
		return reply, nil
	case <-ctx.Done():
		return reply, fmt.Errorf("wait for the daemon's answer to the %s act's %s: %w", d.op, kind, ctx.Err())
	}
}

func (d *theDaemonsOwn) takeOrBreak(kind string) {
	if _, err := d.ask(d.ctx, kind); err != nil {
		d.breakAct(err)
	}
}

func (d *theDaemonsOwn) sayOrBreak(line paneuser.ActLine) {
	if err := d.session.say(line); err != nil {
		d.breakAct(err)
	}
}

func (d *theDaemonsOwn) breakAct(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.broken == nil {
		d.broken = err
	}
	d.session.stop()
}

func (d *theDaemonsOwn) broke() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.broken
}
