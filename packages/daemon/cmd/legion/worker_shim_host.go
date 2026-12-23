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
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// hostOps is every op this helper makes from the request the daemon writes on its standard
// input, each with the function that makes it: the names an operator's sudo rule may give this
// command and the dispatch of those names are one thing, so no op is answered that is not
// named, and none named that is not answered. The detached codegraph build
// (warm-codegraph-run) has no entry: it reads no request at all, and takes the workspace it
// builds in its argv (hostOp).
var hostOps = map[string]func(*hostSession, context.Context, paneuser.Request) error{
	paneuser.OpSelfTest:            (*hostSession).selfTest,
	paneuser.OpCanRead:             (*hostSession).canRead,
	paneuser.OpRun:                 (*hostSession).run,
	paneuser.OpWorkspace:           (*hostSession).workspace,
	paneuser.OpConfigureCredential: (*hostSession).configureCredential,
	paneuser.OpGate:                (*hostSession).gate,
	paneuser.OpWarmCodegraph:       (*hostSession).warmCodegraph,
	paneuser.OpFindSession:         (*hostSession).findSession,
	paneuser.OpCarrySession:        (*hostSession).carrySession,
	paneuser.OpEnd:                 (*hostSession).end,
}

// hostOpNames is every op this command makes, in name order, as its usage names them: the ops of
// hostOps and the two detached codegraph builds.
func hostOpNames() []string {
	names := append(slices.Collect(maps.Keys(hostOps)), paneuser.OpWarmCodegraphRun, shimwire.OpWarmCodegraphPodRun)
	slices.Sort(names)
	return names
}

// newWorkerShimHostCommand is `legion worker-shim host <op>`, the one entry an operator's sudo
// rule admits: a deployment that names `runtime.tmux.pane_user` lets the daemon's user run this
// command, and nothing else, as the pane user (docs/deployment.md). The daemon never runs it for
// itself — a daemon with no pane user makes every one of these acts in its own process — and no
// person runs it at all.
//
// It reads one JSON request on its standard input (paneuser.Request), writes one JSON line per
// answer on its standard output, and refuses on its standard error with the exit status 1. The
// answers are a protocol and not a report: they go to the writer as they are, since the daemon
// parses them, and the daemon's own log applies its rules to what it then prints.
//
// The first thing it does with the request is set PATH from it: sudo replaces the environment's
// PATH with its own secure_path, so without this the omp, the mise and the codegraph this helper
// and its children find would not be the ones a pane finds. Every child runs in a process group
// of its own, which this command ends when the request's deadline passes, when the daemon
// closes its input, or when it is sent SIGTERM. That close is how a helper is stopped: the daemon
// runs as another user and may signal no process of the pane user's. A helper that does not stop
// — one a process of the pane user's stopped with SIGSTOP — is ended by another helper of this
// command, the end op, which the daemon runs as the same user (end).
func newWorkerShimHostCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "host <op>",
		Short:  "make one act of the daemon as the pane's own Unix user (the daemon runs it through the operator's sudo rule)",
		Hidden: true,
		Args:   hostWords,
	}
	cmd.RunE = runs(func(ctx context.Context, args []string) int {
		if err := hostOp(ctx, args, os.Stdin, stdout); err != nil {
			printRefusal(stderr, "legion worker-shim host "+args[0], err)
			return 1
		}
		return 0
	})
	return cmd
}

// hostWords refuses a call that does not name exactly one op, and takes the workspace beside the
// op of a detached codegraph build (warm-codegraph-run, warm-codegraph-pod-run), the ops that read
// no request: their input is /dev/null, so what they build is in their argv, followed, for
// warm-codegraph-run, by the daemon process the warm-up named (paneuser.WarmCodegraphRequest.Repairer)
// where it named one.
func hostWords(_ *cobra.Command, args []string) error {
	switch {
	case (len(args) == 2 || len(args) == 3) && args[0] == paneuser.OpWarmCodegraphRun:
		return nil
	case len(args) == 2 && args[0] == shimwire.OpWarmCodegraphPodRun:
		return nil
	case len(args) != 1:
		return usageError{fmt.Errorf("name one op: %s", strings.Join(hostOpNames(), ", "))}
	case args[0] == paneuser.OpWarmCodegraphRun:
		return usageError{fmt.Errorf("name the workspace to build an index of: %s <workspace> [<daemon>]", paneuser.OpWarmCodegraphRun)}
	case args[0] == shimwire.OpWarmCodegraphPodRun:
		return usageError{fmt.Errorf("name the working copy to build an index of: %s <workspace>", shimwire.OpWarmCodegraphPodRun)}
	}
	return nil
}

// hostOp reads the request, applies the PATH and the deadline it carries, and makes the op.
// The op's name is in the argv as well as the request, because the sudo rule may name it: a
// request for another op than the command was started for is refused rather than made.
//
// The detached codegraph builds (warm-codegraph-run, warm-codegraph-pod-run) read no request: each
// is started by the warm-codegraph helper or by `legion working-copy` with its input on /dev/null
// and the workspace in its argv, and it inherits its starter's environment, the pane's or the
// role's PATH included (warmCodegraph, warmTaskCopy).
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

// hostSession is the one helper's run: where its answers go, what the daemon says back, and how
// this helper ends itself.
type hostSession struct {
	// out is this helper's standard output, where each answer is one JSON line.
	out io.Writer
	// replies is each line the daemon wrote after its request. An op that asks the daemon a
	// question while it runs reads its answer here: the `workspace` op asks the daemon for the
	// repository's store lock, for a checkout place and for a GitHub token, writing each question
	// as an answer line of its own. The self-test reads one line here, whatever it holds, as the
	// daemon's release of it once the daemon has read its /proc entry (selfTest). An op that asks
	// nothing and waits for no release never reads this, so a line written to a helper running
	// one of those waits until that op is over.
	replies <-chan json.RawMessage
	// stop ends this helper's context, and with it the process group of every child an op
	// started: an act whose exchange with the daemon broke — a reply that never came, a question
	// the daemon refused — ends every command it still has running rather than let it run on
	// without the lock or the token the act was holding.
	stop context.CancelFunc
}

// watchTheDaemon reads what the daemon writes after its request: each reply line, which the op
// that asked for it reads from the channel, and the end of the input, which is how the daemon
// stops a helper it may not signal. The end cancels ctx, and with it the process group of every
// child an op started (procgroup.Configure).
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

// say writes v as one answer line.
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

// finish answers the act's done line and ends the act: broke is the first exchange with the
// daemon that failed, which is the act's error rather than the error the act then failed with —
// a command killed because this helper's context ended says so, and what the daemon refused
// says why — and err the act's own, which the daemon gives back to its caller. An act that asks
// the daemon nothing has no exchange to break and passes none.
func (s *hostSession) finish(done paneuser.ActLine, broke, err error) error {
	if broke != nil {
		err = broke
	}
	if err != nil {
		done.Error = err.Error()
	}
	return s.say(done)
}

// selfTest answers who this helper is: the ids and groups the sudo rule gave it, its pid, and the
// names of the environment it received, so boot sees which names sudo's env_delete or env_check
// dropped. It answers the names alone and never a value: the pane environment carries the
// operator's own variables.
//
// It then holds, answering nothing more, until the daemon's one reply line, the end of its input
// or the request's deadline, and exits 0 on whichever comes first: the daemon reads
// /proc/<pid>/stat of the pid it answered while this helper still runs (paneuser.HostOneHeld),
// the read supervision makes of every pane, and a helper that exited at its answer would leave
// the daemon a pid that is gone.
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

// canRead answers, for each path of the request and in its order, whether a read of it as this
// user would be allowed. It asks the kernel with real ids, after checking they match the
// effective ids: faccessat with flags 0 counts ACLs even on kernels without faccessat2.
// It never opens the file: the daemon asks about its own keys, and a helper that opened one
// would hold the secret it is proving the pane user cannot reach.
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

// deniedRead is whether err, faccessat's answer for a path, says this user may not read it:
// permission denied, or a path that does not resolve for this user. Any other error is a check
// that could not be made, which the probe fails on rather than read as a refusal.
func deniedRead(err error) bool {
	return errors.Is(err, unix.EACCES) || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP)
}

// run runs the request's one program as this user and answers its two streams and its status.
// The program runs in a process group of its own, which the request's deadline, or the daemon's
// close of this helper's input, ends whole (procgroup.Configure): what a capability read or a
// boot gate starts is a tree of processes, and a stop of the one this helper holds would leave
// the rest of it running as the pane user, where the daemon can signal nothing. The two streams
// are kept as keptOutput keeps them, within the line the daemon reads.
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
	if wanted.CleanEnv {
		cmd.Env = make([]string, 0, len(wanted.Env))
		for name, value := range wanted.Env {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	} else {
		cmd.Env = environmentWith(wanted.Env)
	}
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

// keptOutput is what a run keeps of its program's two streams together: their first bytes, up to
// room between them, each stream's in its own order. A run's room is one byte past the longest
// line the daemon reads (paneuser.LineBound). Streams that fit in it are kept whole, so every
// answer the daemon reads is the one it read before; streams that do not keep LineBound+1 bytes,
// and the answer that carries them encodes to a line longer than LineBound, which the daemon
// refuses as it refuses any longer line. Every byte past the room is read and dropped, so the
// program never waits on a full pipe, and this helper holds no more of a flood than the room,
// although a program may print at a pipe's speed for the whole of the request's bound.
type keptOutput struct {
	mu   sync.Mutex
	room int
}

// keptStream is one stream of a keptOutput: what it kept of what was written to it. Its Write
// never fails, since a stream that refused a write would end the program with EPIPE.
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

// environmentWith is what a run's child is told: this helper's own environment, the PATH the
// request carried included, and the request's additions after it, in name order. A name in both
// takes the addition's value, since os/exec keeps the last of a repeated name.
func environmentWith(additions map[string]string) []string {
	env := os.Environ()
	for _, name := range slices.Sorted(maps.Keys(additions)) {
		env = append(env, name+"="+additions[name])
	}
	return env
}

// workspace makes one act on a workspace as this user: the provision, the removal, the read of
// why a workspace needs provisioning, or the preparation of the commits a reviewer's launch reads
// in the issue's shared clone (internal/workspace). Under a pane user the clones and the
// workspaces belong to this user and the daemon writes none of them, so the whole act runs here,
// while what stays the daemon's — the repository's store lock, the place it bounds checkouts by
// and the GitHub App token — is asked for on this helper's own output and answered on its input
// (theDaemonsOwn). The lock of the shared clone across processes is this user's, on a git
// directory of its own, so the act takes it here, after the daemon's store lock
// (storeAndCloneLock).
//
// A request this helper cannot read at all is refused on standard error; an act that ran and
// failed answers its own words on its done line, which is the daemon's error for it.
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
			if c := wanted.Checkout; c != nil {
				target := workspace.Checkout(*c)
				copy, err := (workspace.Runtime{Runner: run, Request: request}).Provision(ctx, target)
				if err == nil {
					done.Workspace = daemon.WorkspaceAt(copy.Workspace)
					done.Checkout = &paneuser.CheckoutResult{Head: copy.Head, Base: copy.Base}
					err = shareWithTheDaemon(copy.Workspace)
				}
				done.CheckoutMismatch = errors.Is(err, runtime.ErrCheckoutMismatch)
				return s.finish(done, daemons.broke(), err)
			}
			var made workspace.Workspace
			if made, err = workspace.Provision(ctx, run, request); err == nil {
				done.Workspace, err = daemon.WorkspaceAt(made), shareWithTheDaemon(made)
			}
		}
	case paneuser.ActRemove:
		var located workspace.Workspace
		if located, err = workspaceOf(wanted.Workspace); err == nil {
			err = workspace.Remove(ctx, run, located, storeAndCloneLockOf(daemons, located.Clone))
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
		return fmt.Errorf("the workspace request asks for the act %q, and this helper makes provision, remove, remove-issue, state and prepare-review", wanted.Act)
	}
	return s.finish(done, daemons.broke(), err)
}

// configureCredential brings every shared clone under the request's state directory to the git
// credential helper every clone gets now, as this user, which owns them
// (daemon.ConfigurePaneUsersCloneCredentials). It asks the daemon nothing: it names each clone it
// rewrote and each entry it passed over without configuring it, which the daemon logs, and then
// answers.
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

// gate runs the daemon's whole boot gate as this user (daemon.VerifyBootGate): the installed
// pi-legion manifest, the links the profile holds it by and the Oh My Pi runs of its probes are
// all this user's, so the daemon sends the gate itself rather than any answer of its own. It
// asks the daemon nothing; it sends what the gate logged, which the daemon logs as its own, and
// then answers the gate's refusal or none.
//
// Every probe the gate runs reads /dev/null (internal/daemon's pluginGate has no stdin here):
// this helper's own input carries the daemon's request, which nothing of a probe's may read, and
// no terminal of the operator's reaches this process. A launch prefix that would ask for
// something therefore fails its attempt with its own words, inside the gate's budget, and the
// gate refuses rather than holds.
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

// sendsEachLine is the logger the gate writes to in this helper: each record becomes one log
// line to the daemon, which logs it as its own, so a boot under a pane user logs what a boot
// without one logs. The message comes first and each attribute after it, as a text handler
// writes them; nothing goes to this helper's own output, which carries the protocol alone.
//
// The daemon logs every such line at its own info level, so a record of any other level — the
// retry's warnings (internal/bootprobe's RunOn) — says its level first, and an operator reads
// in the daemon's log what the gate said and how loudly it said it.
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

// warmCodegraph starts the build of a freshly provisioned workspace's codegraph index as this
// user, which owns that workspace, and answers once it has started: the build itself runs in a
// second process of this user's, `legion worker-shim host warm-codegraph-run`, in a session and
// process group of its own with its input on /dev/null and its output in a log file under the
// directory the request names, `<state_dir>/panes`. It holds nothing of this helper's, which
// ends with the act, and no launch waits on an index build.
//
// It asks the daemon nothing, and a build that could not be started is its done line's error:
// the daemon logs it and the provision stands, since an agent whose index was not built reads
// the source instead.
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

// startTheCodegraphBuild starts the detached build of the workspace the request names
// (detachCodegraphBuild), naming the daemon process that asked for it where the request names one.
func startTheCodegraphBuild(wanted paneuser.WarmCodegraphRequest) error {
	argv := []string{"worker-shim", "host", paneuser.OpWarmCodegraphRun, wanted.Dir}
	if wanted.Repairer != "" {
		argv = append(argv, wanted.Repairer)
	}
	return detachCodegraphBuild(wanted.Dir, wanted.LogDir, argv)
}

// detachCodegraphBuild starts this binary with argv, a detached codegraph build of the workspace
// dir, and returns once it is running. Its output goes to a log file of the workspace's own name
// under logDir, appended to rather than truncated: a second build of the same workspace, days
// later, leaves what the first said. Its input is /dev/null and it leads a session of its own
// (Setsid), so the end of the process that started it — this helper, whose input the daemon's
// close ends the group of every other child of, or a role's `legion working-copy` — reaches
// neither it nor the codegraph it runs.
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
	// No context and no process group of the starter's: the build outlives it. Its environment is
	// the starter's own, which carries the pane's PATH (hostOp set it) or the role's, so the
	// codegraph it finds is the one the pane or the role finds.
	build := exec.Command(self, argv...)
	build.Dir = dir
	build.Stdin, build.Stdout, build.Stderr = nothing, said, said
	build.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := build.Start(); err != nil {
		return fmt.Errorf("start the codegraph warm-up of %s: %w", dir, err)
	}
	// Nothing waits for it: this process is about to exit, and init takes it over.
	return build.Process.Release()
}

// fileWord is name as one word of a file name: every rune that is not a letter, a digit, a dot,
// an underscore or a dash becomes a dash, so the log file of a workspace stands where the
// request said whatever an issue is called.
func fileWord(name string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		}
		return '-'
	}, name)
}

// warmCodegraphRun is the detached build itself, this process's whole work: it builds the
// workspace's codegraph index as this user — the lease, the `status`, then the `init` or the
// `index` (workspace.WarmCodegraphIndexNow) — and exits when the build ends. repairer is the
// daemon process that asked for it, whose one repair of the workspace's index the build keeps
// count of on the workspace's disk, since this process's own count holds nothing. It reaps no
// child it did not start itself (procgroup.NoReaper). Its output is the log file the helper that
// started it opened; what it prints is the warm-up's own lines.
func warmCodegraphRun(ctx context.Context, dir, repairer string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("the workspace to build an index of is %q, which is no absolute path", dir)
	}
	workspace.WarmCodegraphIndexNow(ctx, procgroup.NoReaper, dir, repairer)
	return nil
}

// warmCodegraphPodRun is the detached build of a task's working copy dir in an issue pod, this
// process's whole work: the build the role's shim runs for the issue's workspace
// (workspace.WarmCodegraphIndex), under the issue pod's guard — its memory cap and the record of
// its last build — and it exits when the build ends, or when a signal ends this process, which
// ends the build and lets go of its lease first. It reaps no child it did not start itself
// (procgroup.NoReaper). Its output is the log file `legion working-copy` opened (warmTaskCopy).
func warmCodegraphPodRun(ctx context.Context, dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("the working copy to build an index of is %q, which is no absolute path", dir)
	}
	workspace.WarmCodegraphIndex(ctx, procgroup.NoReaper, dir, time.Now())
	return nil
}

// findSession searches the sessions directories of a launch for the session it resumes, as this
// user (tmux.FindSession): the harness of a pane keeps its sessions under this user's home, and
// what this user cannot read holds no session that harness could resume, so the daemon asks
// about them rather than read them. It asks the daemon nothing and answers one line: the file
// found, every directory searched, and what the search passed over because it could not read
// it.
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

// carrySession writes a session the daemon can read, and this user's search did not find, into
// this user's own sessions directory (tmux.CarrySession), and answers the path it wrote. The
// file is the daemon's to read and this user's to keep, so its bytes travel on the one pipe
// between them: this helper asks for each part of it and the daemon answers with what it read
// (theSessionsBytes).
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

// end ends the helper of another op that the daemon told to stop and that did not stop, with every
// process of this user's in that helper's session (paneuser.EndSession): the daemon runs as
// another user and may signal none of them, so it asks this user to. The session is the one the
// daemon's own child leads, named by that child's pid, which the daemon read of its own child
// and not of anything a helper wrote. It asks the daemon nothing and answers its done line, whose
// error says what it could not end.
func (s *hostSession) end(ctx context.Context, asked paneuser.Request) error {
	var wanted paneuser.EndRequest
	if err := json.Unmarshal(asked.Body, &wanted); err != nil {
		return fmt.Errorf("read the end request: %w", err)
	}
	return s.finish(paneuser.ActLine{Kind: paneuser.LineDone}, nil, paneuser.EndSession(ctx, wanted.Session))
}

// theSessionsBytes is the session a carry writes, as this helper reads it: each Read answers
// what is left of the part the daemon last sent, and asks for the next part once that is
// written out. The part the daemon marks as the last ends the stream.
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

// workspaceOrigin reads the deployment's origin through the workspace package's parser
// (workspace.GitOriginFrom). The daemon sends the public CA bytes, not its original file's path,
// which this user may not read. This helper writes them to a 0600 file of its own under the
// request's credential directory, created with O_EXCL so no link at that name is followed, and
// the returned function removes that copy once the act is over. A clone keeps its own copy
// (workspace's configureOrigin), so later fetches do not read this one.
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

// provisionRequestOf is the provision the daemon asked for, with everything that stays the
// daemon's taken from it while the provision runs: its store lock, its checkout place, the token
// its one-shot credential is written with, the lines it logs and the steps it begins. The store
// lock takes the lock of the shared clone the provision locates (workspace.Location) after it
// (storeAndCloneLock).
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

// prepareReview fills the shared object store of located with the two commits the daemon asked
// for, base and head, where it lacks them (workspace.PrepareReviewObjects), holding the shared
// clone's store lock, after which the lock of that clone is taken (storeAndCloneLock), for every
// command of it, as the daemon's own preparation holds its store lock. A request that names no
// way to origin (OriginURL) asks for no token, and a commit the shared clone lacks is then refused
// rather than fetched.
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
	return workspace.PrepareReviewObjects(ctx, run, located.Dir, wanted.Base, wanted.Head, origin)
}

// workspaceOf is the workspace the daemon named in its request, and the one place a request's
// workspace is read: a request that names no directory, or no repository the two ends spell the
// same way (`owner/name`), is refused rather than acted on, since an act on a workspace one end
// located and the other did not is an act on a directory nobody named. daemon.WorkspaceAt is
// the way back, a workspace as this helper answers it, which the daemon holds to the one it
// located itself.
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

// shareWithTheDaemon gives the clone and the workspace this act made the mode the daemon reads
// them by: paneuser.DirMode, 02750, so the daemon, a member of this user's group, still stats the
// workspace and the clone's .git, and no other user of the host enters either. The group is the
// one the layout directory above them holds, which every directory made under a setgid directory
// takes, and this user's own; the files below them stay as jj and git wrote them, which no other
// user reaches through a directory closed to it.
func shareWithTheDaemon(made workspace.Workspace) error {
	for _, dir := range []string{made.Clone, made.Dir} {
		if err := os.Chmod(dir, paneuser.DirMode); err != nil {
			return fmt.Errorf("give %s the mode the daemon reads it by: %w", dir, err)
		}
	}
	return nil
}

// storeAndCloneLock is the lock an act on one repository's shared clone holds for every step on
// that clone: the daemon's store lock of the repository (theDaemonsOwn), and then the clone's
// own lock across processes (workspace.CloneLock), which a pane's shim holds while it adds a
// task's working copy to the same clone. With no pane user the daemon takes both itself, in that
// order (internal/daemon's cloneLocks). This helper runs under a pane user, where the clone's git
// directory, whose flock that lock is, is this user's, and a pane may hold that flock as long as
// it likes: so the daemon takes no lock on it, and this helper takes it as the clone's owner, in
// the same order. Its wait is spent within the act's own bound: it tries the lock at once, logs
// one line where another holder has it, and then waits for it only until this helper's context
// ends (CloneLocker.LockContext), at the act's bound or once the daemon closes this helper's
// input. A wait that ends so breaks the act, whose answer then names the clone's git directory
// and its flock.
type storeAndCloneLock struct {
	daemons *theDaemonsOwn
	clone   string
	lock    *workspace.CloneLocker
	// held is whether Lock took the clone's lock, which Unlock lets go only then: a Lock whose
	// exchange with the daemon broke takes nothing more, and a wait that ended took nothing.
	held bool
}

// storeAndCloneLockOf is the store lock of an act on the shared clone at clone.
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

// theDaemonsOwn is what the daemon keeps while an act runs as this user: the repository's store
// lock, the place it bounds its checkouts by, and the GitHub App token, which reaches this
// process on its standard input alone and is written from there into the act's own 0700
// credential directory — it is in no argv and no environment, here or in anything this helper
// starts. It is also how the act's own lines reach the daemon: what it logged, and the name of
// each step it began.
//
// Each question is one line, and this helper then waits for the daemon's answer to that question:
// one act runs at a time in one helper, so the exchange is in order, and an answer of another
// kind ends the act, naming the op and the kind it asked about and nothing the answer carried.
type theDaemonsOwn struct {
	session *hostSession
	op      string
	ctx     context.Context
	// broken is the first exchange that failed, which the act answers with. The store lock is a
	// sync.Locker, whose Lock and Unlock can return nothing, so a failure there is kept here and
	// ends this helper's context, which ends every command the act still has running.
	mu     sync.Mutex
	broken error
}

// Lock and Unlock take and let go of the repository's store lock, which the daemon holds for
// every act on one repository's shared clone.
func (d *theDaemonsOwn) Lock() { d.takeOrBreak(paneuser.LineLock) }

func (d *theDaemonsOwn) Unlock() { d.takeOrBreak(paneuser.LineUnlock) }

// slot waits for one of the places the daemon bounds its checkouts by and answers the release of
// the place it took, which the provision calls once the checkout is over.
func (d *theDaemonsOwn) slot(ctx context.Context) (func(), error) {
	if _, err := d.ask(ctx, paneuser.LineSlot); err != nil {
		return nil, err
	}
	return func() { d.takeOrBreak(paneuser.LineRelease) }, nil
}

// token is the GitHub App token the act presents, minted by the daemon when the act asks for it.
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

// nextPart is the next part of the file a carry writes, and whether it is the last, as the
// daemon that reads that file answers it. An exchange that failed breaks the act, so that the
// act's error is what the daemon said and not the write that then had nothing to write.
func (d *theDaemonsOwn) nextPart() (part []byte, last bool, err error) {
	reply, err := d.ask(d.ctx, paneuser.LineBytes)
	if err != nil {
		d.breakAct(err)
		return nil, false, err
	}
	return reply.Bytes, reply.Last, nil
}

// log, step, wrote and passed are the lines an act sends the daemon as it runs: what it logged,
// the name of each step it began, each shared clone it rewrote, and each entry below the shared
// clones it passed over, with why. None is a question, so none waits.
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

// ask writes one question and waits for the daemon's answer to it. An act whose exchange broke
// asks nothing more, and the error that broke it is the answer: the act's context has ended, and
// the daemon lets go of what the act holds once the act ends (internal/daemon's PaneAct). A
// question written after the daemon closed this helper's input at the act's bound is one the
// daemon can no longer answer, and its failed reply would end the daemon's read of this helper
// before the act's done line, which says why the act broke: a wait for the lock of the shared
// clone that a pane held (storeAndCloneLock), after which the act still lets go of the store lock
// and a provision still asks for its token.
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

// takeOrBreak asks for something whose answer its caller cannot be given — the store lock's Lock
// and Unlock, and a checkout place's release, which all answer nothing — and breaks the act where
// the exchange fails.
func (d *theDaemonsOwn) takeOrBreak(kind string) {
	if _, err := d.ask(d.ctx, kind); err != nil {
		d.breakAct(err)
	}
}

// sayOrBreak writes one line that asks nothing, and breaks the act where the daemon is no longer
// reading: an act whose lines no longer arrive is one whose daemon has gone.
func (d *theDaemonsOwn) sayOrBreak(line paneuser.ActLine) {
	if err := d.session.say(line); err != nil {
		d.breakAct(err)
	}
}

// breakAct keeps the first failed exchange and ends this helper's context, so every command the
// act still has running stops rather than run on without the lock, the place or the token it was
// holding.
func (d *theDaemonsOwn) breakAct(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.broken == nil {
		d.broken = err
	}
	d.session.stop()
}

// broke is the first exchange that failed, and nil where none did.
func (d *theDaemonsOwn) broke() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.broken
}
