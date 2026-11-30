package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// hostOps is every op this helper runs, which is every case of hostOp below. A later work item
// adds the ops that act on a workspace, run the boot gate and search a recorded session; each is
// one more constant of internal/paneuser and one more case there.
var hostOps = []string{paneuser.OpSelfTest, paneuser.OpCanRead, paneuser.OpRun}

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
// of its own, which this command ends when the request's deadline passes or when the daemon
// closes its input. That close is how a helper is stopped: the daemon runs as another user and
// may signal no process of the pane user's.
func newWorkerShimHostCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "host <op>",
		Short:  "make one act of the daemon as the pane's own Unix user (the daemon runs it through the operator's sudo rule)",
		Hidden: true,
		Args:   oneOp,
	}
	cmd.RunE = runs(func(ctx context.Context, args []string) int {
		if err := hostOp(ctx, args[0], os.Stdin, stdout); err != nil {
			printRefusal(stderr, "legion worker-shim host "+args[0], err)
			return 1
		}
		return 0
	})
	return cmd
}

// oneOp refuses a call that does not name exactly one op.
func oneOp(_ *cobra.Command, args []string) error {
	if len(args) != 1 {
		return usageError{fmt.Errorf("name one op: %s", strings.Join(hostOps, ", "))}
	}
	return nil
}

// hostOp reads the request, applies the PATH and the deadline it carries, and makes the op.
// The op's name is in the argv as well as the request, because the sudo rule may name it: a
// request for another op than the command was started for is refused rather than made.
func hostOp(ctx context.Context, op string, stdin io.Reader, stdout io.Writer) error {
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
	session := &hostSession{out: stdout, replies: watchTheDaemon(ctx, stop, reading)}
	switch op {
	case paneuser.OpSelfTest:
		return session.selfTest()
	case paneuser.OpCanRead:
		return session.canRead(asked)
	case paneuser.OpRun:
		return session.run(ctx, asked)
	}
	return fmt.Errorf("this helper makes no op %q", op)
}

// hostSession is the one helper's run: where its answers go, and what the daemon says back.
type hostSession struct {
	// out is this helper's standard output, where each answer is one JSON line.
	out io.Writer
	// replies is each line the daemon wrote after its request. An op that asks the daemon a
	// question while it runs reads its answer here: the `workspace` op of a later work item asks
	// the daemon for the provisioning lock, for a slot and for a token, writing each question as
	// an answer line of its own (D13 of the plan of dispatch://INFRA-3930). The ops below ask
	// nothing, so a line written to a helper running one of them waits until that op is over.
	replies <-chan json.RawMessage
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

// selfTest answers who this helper is: the ids and groups the sudo rule gave it, its pid, which
// the daemon reads /proc/<pid>/stat of to prove hidepid is off, and the names of the environment
// it received, so boot sees which names sudo's env_delete or env_check dropped. It answers the
// names alone and never a value: the pane environment carries the operator's own variables.
func (s *hostSession) selfTest() error {
	groups, err := os.Getgroups()
	if err != nil {
		return fmt.Errorf("read this process's groups: %w", err)
	}
	names := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		if name, _, ok := strings.Cut(entry, "="); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return s.say(paneuser.SelfTestAnswer{UID: os.Getuid(), GID: os.Getgid(), Groups: groups, PID: os.Getpid(), Names: names})
}

// canRead answers, for each path of the request and in its order, whether a read of it as this
// user would be allowed. It asks the kernel (faccessat with AT_EACCESS, which reads this
// process's effective ids and counts the ACLs a mode does not show) rather than reading the
// file: the daemon asks about its own keys, and a helper that opened one would hold the secret
// it is proving the pane user cannot reach.
func (s *hostSession) canRead(asked paneuser.Request) error {
	var wanted paneuser.CanReadRequest
	if err := json.Unmarshal(asked.Body, &wanted); err != nil {
		return fmt.Errorf("read the can-read request: %w", err)
	}
	if len(wanted.Paths) == 0 {
		return errors.New("the can-read request names no path")
	}
	for _, path := range wanted.Paths {
		answer := paneuser.CanReadAnswer{Path: path, Readable: true}
		if err := unix.Faccessat(unix.AT_FDCWD, path, unix.R_OK, unix.AT_EACCESS); err != nil {
			answer.Readable, answer.Why = false, err.Error()
		}
		if err := s.say(answer); err != nil {
			return err
		}
	}
	return nil
}

// run runs the request's one program as this user and answers its two streams and its status.
// The program runs in a process group of its own, which the request's deadline, or the daemon's
// close of this helper's input, ends whole (procgroup.Configure): what a capability read or a
// boot gate starts is a tree of processes, and a stop of the one this helper holds would leave
// the rest of it running as the pane user, where the daemon can signal nothing.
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
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	killed := procgroup.Configure(cmd)
	err := cmd.Run()
	answer := paneuser.RunAnswer{Stdout: stdout.String(), Stderr: stderr.String(), Exit: -1}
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
