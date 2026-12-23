package paneuser

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// The ops a daemon sends through a Switch. Each is one act the daemon may no longer make in its
// own process under a pane user, and one case of `legion worker-shim host` (cmd/legion's
// worker_shim_host.go), which is the one command the operator's sudo rule admits.
const (
	// OpSelfTest answers who the helper is: its uid, its gid, its groups, its pid and the names
	// of the environment it received (SelfTestAnswer), and then holds until the daemon's one
	// reply, the end of its input or its deadline, so that the daemon reads the helper's own
	// /proc/<pid>/stat while that helper still runs (HostOneHeld). Boot runs it to prove the sudo
	// rule works, that sudo dropped none of the pane environment and that this host shows the
	// daemon that user's processes.
	OpSelfTest = "self-test"
	// OpCanRead answers, for each path of a CanReadRequest, whether the pane user may read it
	// (CanReadAnswer). Boot runs it over the daemon's own keys, each of which must be unreadable.
	OpCanRead = "can-read"
	// OpRun runs one program as the pane user and answers its two streams and its status
	// (RunRequest, RunAnswer): the Oh My Pi runs of the capability reads and the role overlays.
	OpRun = "run"
	// OpWorkspace makes one act on a workspace as the pane user (WorkspaceRequest): a provision,
	// a removal, the read of why a workspace needs provisioning, or the preparation of a
	// reviewer's launch commits in the issue's shared clone. The daemon keeps the store lock, the
	// checkout place and the GitHub token, which the helper asks it for while the act runs
	// (ActLine, ActReply).
	OpWorkspace = "workspace"
	// OpConfigureCredential brings every shared clone under the state directory to the git
	// credential helper every clone gets now, as the pane user, which owns them
	// (ConfigureCredentialRequest). It asks the daemon nothing and answers each clone it rewrote
	// and each entry there it passed over without configuring it.
	OpConfigureCredential = "configure-credential"
	// OpGate runs the daemon's whole boot gate on the plugins every pane loads as the pane user
	// (GateRequest): the manifest reads, the link resolution and the Oh My Pi runs, which are a
	// pane's own and no longer the daemon's to make. It answers what it logged and then the
	// gate's refusal, or none (ActLine).
	OpGate = "gate"
	// OpWarmCodegraph starts the build of a freshly provisioned workspace's codegraph index as
	// the pane user, that workspace's owner (WarmCodegraphRequest), and answers once the build
	// has started: the build itself outlives the helper, in a process of its own
	// (OpWarmCodegraphRun), because no launch waits on an index build.
	OpWarmCodegraph = "warm-codegraph"
	// OpWarmCodegraphRun is that build. The daemon sends it through no switch: the warm-codegraph
	// helper starts it, as the same user, in a session and process group of its own with its
	// input on /dev/null and its output in a log file, and it runs the whole build and exits.
	// It reads no request, so the workspace it builds is the word after it in its own argv, and
	// the daemon the request named (WarmCodegraphRequest.Repairer) the word after that.
	OpWarmCodegraphRun = "warm-codegraph-run"
	// OpFindSession searches the sessions directories of a launch for the session it resumes, as
	// the pane user (FindSessionRequest, FindSessionAnswer): those directories are that user's
	// to read, and what that user cannot read holds no session the pane's harness could resume.
	OpFindSession = "find-session"
	// OpCarrySession writes a session the daemon can read, and the pane user's search did not
	// find, into the pane user's own sessions directory as that user (CarrySessionRequest): the
	// file a claim recorded before the deployment named a pane user. The daemon streams its
	// bytes on the helper's own input, part by part, and the helper answers the path it wrote
	// (ActLine).
	OpCarrySession = "carry-session"
	// OpEnd ends the helper of another op that the daemon told to stop and that did not stop by
	// itself, with every process of the pane user's in that helper's session (EndRequest,
	// EndSession): the daemon may signal no process of that user's, so it asks that user, through
	// the same rule. It answers one done line (ActLine), whose error says what it could not end.
	OpEnd = "end"
)

// Bounds is each op's bound: the longest the daemon lets one helper of that op run (Host). At the
// bound the helper is told to stop, ended with every process of its session where it does not
// (OpEnd), and the act fails with a BoundError naming the op and the bound, so nothing the daemon
// holds for the act — the store lock, a checkout place — outlives it. A caller's own deadline
// that comes first ends the op first. Each is a variable registered with programbound, so a test
// that reads an op's end sets a short one of its own.
//
// Each bound is chosen from the act's own time. "Took" is a run through the real helper in a
// development pod, cmd/legion's TestTheRealSwitchRoundTripsEachOpWithTheHost, whose rows took the
// times given; the rest of each bound is for what that run does not show: sudo's own start, which
// a PAM module or a directory lookup can stretch to seconds, a loaded host, and, for an act whose
// time follows a repository's size, the bounds the daemon's own process gives the same work.
var Bounds = map[string]*time.Duration{
	OpSelfTest:            new(time.Minute),
	OpCanRead:             new(time.Minute),
	OpRun:                 new(2 * time.Minute),
	OpWorkspace:           new(4 * time.Hour),
	OpConfigureCredential: new(10 * time.Minute),
	OpGate:                new(time.Hour),
	OpWarmCodegraph:       new(time.Minute),
	OpFindSession:         new(2 * time.Minute),
	OpCarrySession:        new(10 * time.Minute),
	OpEnd:                 new(time.Minute),
}

func init() {
	for _, bound := range Bounds {
		programbound.Register(bound)
	}
}

// Bound is op's bound as an op that starts now takes it (programbound.Of), and 0 for an op that
// Bounds does not name, which no helper runs (Host).
func Bound(op string) time.Duration {
	bound, ok := Bounds[op]
	if !ok {
		return 0
	}
	return programbound.Of(bound)
}

// WithBound is ctx ended at op's bound where that comes before ctx's own end, with a BoundError as
// its cause (WithBoundOf). Host runs every op under it, and a caller whose answer function waits
// on something of the daemon's own — PaneAct's wait for the store lock — runs that wait under it
// too, so the wait ends with the op and never holds the helper's answer past it.
func WithBound(ctx context.Context, op string) (context.Context, context.CancelFunc) {
	return WithBoundOf(ctx, op, Bound(op))
}

// WithBoundOf is ctx ended once bound has passed where that comes before ctx's own end, with a
// BoundError naming op and bound as its cause: the bound of op itself (WithBound), or a deadline a
// caller of op holds a step to that is its own, such as the boot probe's or the boot's credential
// fix-up's, whose end names op and that deadline as the end of op's own bound does.
func WithBoundOf(ctx context.Context, op string, bound time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, bound, &BoundError{Op: op, Bound: bound})
}

// BoundError is the end of an op that reached its bound (Bounds) rather than an answer: which op,
// and the bound, which every failure of the act carries. It is a deadline, so errors.Is reads it as
// context.DeadlineExceeded, as it reads the end of a caller's own deadline.
type BoundError struct {
	Op    string
	Bound time.Duration
}

func (e *BoundError) Error() string {
	return fmt.Sprintf("the %s helper had not finished when its bound of %s passed", e.Op, e.Bound)
}

func (e *BoundError) Unwrap() error { return context.DeadlineExceeded }

// Switch is how the daemon makes an act as the pane user: it sends one op with its request and
// reads the helper's answer lines, one JSON object a line, in the order the helper wrote them.
// A deployment with no pane user has no switch at all, and every such act stays in the daemon's
// own process.
//
// answer is called with each line, without its newline and valid only for the length of the
// call, and an error it returns ends the op: the helper's input is closed, which is how it is
// told to stop, and Host returns that error.
//
// An op that asks the daemon questions while it runs — the `workspace` op asks for its lock, its
// slot and its token — writes them as answer lines too, and the caller replies on the helper's
// own standard input through a Replies it put in ctx (WithReplies), from inside answer. That is
// the one way back: the answer function cannot return a reply, since a line that asks nothing
// expects none.
//
// Every op runs under a bound the daemon sets, the tighter of its caller's deadline and the op's
// own (Bounds, WithBound), which rides in the request too, so the helper ends itself, and every
// child it started, when it passes. At that end Host closes the helper's input, which is how a
// helper is told to stop, and reads what it answers in the time an orderly stop takes. A helper
// that has not exited by then — one the pane user stopped with SIGSTOP, or one writing a line
// with no end — is ended with every process below it (OpEnd), and Host answers the end's cause:
// for the op's own bound a BoundError, which names the op and the bound. So nothing the pane user
// holds open or keeps running holds an act of the daemon's past that bound.
type Switch interface {
	Host(ctx context.Context, op string, request any, answer func(line []byte) error) error
}

type commandSwitch struct {
	account      Account
	environ      []string
	path         string
	sudo         string
	legion       string
	grace, delay time.Duration
}

// NewSwitch is the switch of a deployment whose panes run as account: every op runs
// `<sudo> -n -E -H -u <account> -- <legion> worker-shim host <op>`, with the request on its
// standard input and its answers on its standard output.
//
// environ is the environment the daemon computed for that user, the one a pane of it gets — the
// daemon's own less what Legion owns and less the daemon's own account's names, with the pane
// user's HOME, USER and LOGNAME (tmux.PaneUserEnvironment), and the operator's
// `runtime.tmux.pane_env` over it, its PATH among them (internal/daemon's
// paneUserHelperEnvironment) — and it is what every helper runs under: cmd.Env is set
// for every op, so no helper is ever handed this process's own environment with the daemon's
// database URL, its PG* variables and its NATS seed in it. sudo keeps it (`-E`), and the pane
// user's own home is its HOME (`-H`), which is also what the account says.
//
// sudo is the sudo boot resolved (LEGION_SUDO_PATH, else the first sudo past the launcher
// directory), and legion is this daemon's own binary (os.Executable), which is the path the
// operator's sudo rule names. An empty sudo runs the helper as this process's own user, which no
// boot does and which is what the round-trip test of cmd/legion uses to run the real protocol as
// one user.
func NewSwitch(account Account, environ []string, sudo, legion string) (Switch, error) {
	s, err := newCommandSwitch(account, environ, sudo, legion)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// NewSwitchStopping is NewSwitch whose every op gives a helper that has not stopped once it is
// told to the grace and the delay given here, each of which must be positive, rather than
// procgroup's (StopGraceNow, WaitDelayNow), which are variables of the whole process: a test
// whose rows run beside each other gives each row's switch a short stop of its own
// (paneusertest.StandInStopping) where it may not shorten procgroup's for every test at once. No
// boot builds one.
func NewSwitchStopping(account Account, environ []string, sudo, legion string, grace, delay time.Duration) (Switch, error) {
	if grace <= 0 || delay <= 0 {
		return nil, fmt.Errorf("a pane user switch's own stop needs a positive grace and delay, not %s and %s", grace, delay)
	}
	s, err := newCommandSwitch(account, environ, sudo, legion)
	if err != nil {
		return nil, err
	}
	s.grace, s.delay = grace, delay
	return s, nil
}

func newCommandSwitch(account Account, environ []string, sudo, legion string) (*commandSwitch, error) {
	switch {
	case account == (Account{}):
		return nil, errors.New("a pane user switch needs the pane user's account")
	case sudo != "" && !filepath.IsAbs(sudo):
		return nil, fmt.Errorf("the sudo of a pane user switch is %q, which is no absolute path", sudo)
	case !filepath.IsAbs(legion):
		return nil, fmt.Errorf("the legion of a pane user switch is %q, which is no absolute path", legion)
	}
	path := shimwire.EnvValue(environ, "PATH")
	if path == "" {
		return nil, errors.New("the pane user's environment names no PATH: every helper is told the PATH a pane gets, since sudo's secure_path replaces the one it inherits")
	}
	return &commandSwitch{account: account, environ: environ, path: path, sudo: sudo, legion: legion}, nil
}

func (s *commandSwitch) stop() (grace, delay time.Duration) {
	if s.grace > 0 {
		return s.grace, s.delay
	}
	return procgroup.StopGraceNow(), procgroup.WaitDelayNow()
}

func (s *commandSwitch) argv(op string) []string {
	helper := []string{s.legion, "worker-shim", "host", op}
	if s.sudo == "" {
		return helper
	}
	return append([]string{s.sudo, "-n", "-E", "-H", "-u", s.account.Name, "--"}, helper...)
}

// Host runs one op in a helper of its own and hands every line the helper writes to answer.
//
// Everything the helper does is the pane user's to choose: how long it takes, how long anything
// it started holds its output open, and how long a line of that output is. So this call holds
// to the op's bound (WithBound) and to LineBound, and a helper still there once this call is
// done with it is ended with every process of its session (end): the daemon may signal no
// process of that user's itself, so the end is an op of its own, run as that user. The one
// process this call started, its own child, it signals and reaps itself however the end went
// (finish), before it answers.
func (s *commandSwitch) Host(ctx context.Context, op string, request any, answer func(line []byte) error) error {
	if _, bounded := Bounds[op]; !bounded {
		return fmt.Errorf("this daemon sends no op %q to the pane user %s: every op it sends has a bound (paneuser.Bounds)", op, s.account.Name)
	}
	ctx, unbound := WithBound(ctx, op)
	defer unbound()
	body, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("the %s request for the pane user %s: %w", op, s.account.Name, err)
	}
	deadline, _ := ctx.Deadline()
	line, err := json.Marshal(Request{Op: op, Path: s.path, Deadline: deadline, Body: body})
	if err != nil {
		return fmt.Errorf("the %s request for the pane user %s: %w", op, s.account.Name, err)
	}

	grace, delay := s.stop()
	argv := s.argv(op)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = s.environ
	cmd.WaitDelay = delay
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	said := &head{bound: stderrKept}
	cmd.Stderr = said
	answers, toTheDaemon, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("the %s helper's output: %w", op, err)
	}
	defer answers.Close()
	cmd.Stdout = toTheDaemon
	input, err := cmd.StdinPipe()
	if err != nil {
		_ = toTheDaemon.Close()
		return fmt.Errorf("the %s helper's input: %w", op, err)
	}
	var once sync.Once
	closeInput := func() { once.Do(func() { _ = input.Close() }) }
	defer closeInput()
	stopWatching := context.AfterFunc(ctx, func() {
		_ = answers.SetReadDeadline(time.Now().Add(grace + delay))
		closeInput()
	})
	defer stopWatching()
	if err := cmd.Start(); err != nil {
		_ = toTheDaemon.Close()
		return fmt.Errorf("start %s for the pane user %s: %w", op, s.account.Name, err)
	}
	_ = toTheDaemon.Close()
	exited, reap := watchExit(cmd)
	var gone atomic.Bool
	go func() {
		<-exited
		gone.Store(true)
		_ = answers.SetReadDeadline(time.Now().Add(delay))
	}()

	var answerErr error
	wentEarly := false
	if _, err := input.Write(append(line, '\n')); err != nil {
		answerErr = fmt.Errorf("write the %s request to the helper: %w", op, err)
		wentEarly = true
		closeInput()
	}
	if replies := repliesFrom(ctx); replies != nil && answerErr == nil {
		replies.bind(input)
		defer replies.unbind()
	}
	read := outputOf(answers)
	for answerErr == nil {
		if gone.Load() && ctx.Err() == nil {
			_ = answers.SetReadDeadline(time.Now().Add(delay))
		}
		given, err := readLine(read)
		switch {
		case errors.Is(err, errLongLine):
			answerErr = fmt.Errorf("the %s helper wrote a line of more than %d bytes, which this daemon does not read", op, LineBound)
		case len(given) > 0 && (err == nil || errors.Is(err, io.EOF)):
			answerErr = answer(given)
			wentEarly = err != nil
		}
		if err != nil {
			break
		}
	}
	closeInput()
	if answerErr == nil {
		select {
		case <-exited:
		case <-ctx.Done():
		}
	}
	ended := s.finish(op, cmd, exited, reap, said, grace, delay)
	var cause error
	switch {
	case ended == nil && answerErr == nil:
		return nil
	case ctx.Err() != nil:
		cause = fmt.Errorf("%s as the pane user %s: %w", op, s.account.Name, context.Cause(ctx))
	case answerErr != nil && (ended == nil || !wentEarly):
		cause = answerErr
	default:
		return fmt.Errorf("%s as the pane user %s: %w", op, s.account.Name, ended)
	}
	var unended *unendedError
	if errors.As(ended, &unended) {
		return fmt.Errorf("%w; %v", cause, unended)
	}
	return cause
}

var errEnded = errors.New("the helper's output ended and the helper did not, so it was ended with every process of its session")

type unendedError struct{ why error }

func (e *unendedError) Error() string {
	return "the helper did not stop, and it could not be ended: " + e.why.Error()
}

const refusedStatus = 1

// Unanswered is whether err, the error of a Host call, is one a process of the pane user's can
// cause by ending or stopping the op's helper before it answered, or after it answered and before
// it finished, rather than a refusal of the run: the op's bound or its caller's end cut it short
// (context.DeadlineExceeded, a BoundError, context.Canceled); the helper did not exit when told to
// stop and was ended (errEnded), or could not be (unendedError); the process this daemon started
// died of a signal; or it exited with a status other than refusedStatus. The self-test's helper
// still runs after its answer, until the daemon's reply (HostOneHeld), so a pane can end it there
// too.
//
// A pane runs as the pane user, so it may signal, stop or kill that user's helper at any moment,
// and every end it can make is one of these. The process this daemon starts is sudo, which no
// process of the pane user's may signal, since its real and saved uids are root's or the daemon's
// user's and never the pane user's (kill(2)). Sudo answers the helper's end as its own: the
// helper's status where it exited, and where a signal ended it, that same signal, which sudo sends
// itself (sudo(8), "EXIT VALUE"). So a helper a pane killed, or sent SIGHUP, is a process this
// daemon started that died of a signal; a helper a pane stopped runs to the op's bound; and one
// it sent a signal on which the Go runtime prints its stack and ends the program (SIGQUIT,
// SIGABRT, a SIGSEGV sent by kill and their kind) exits 2. SIGINT and SIGTERM the helper catches
// (cmd/legion's main) and answers all the same, and every other signal stops it, as SIGSTOP
// does, or is ignored. The helper exits 1 only where it refuses its own request, which it reads
// from this daemon's own pipe and which no pane writes.
//
// What stays a refusal is sudo's refusal before any process of the pane user's runs, which no
// pane can reach, and an answer the helper wrote that is no answer: no line at all from a run
// that exited 0, a second line, or a line that does not decode. The self-test and the can-read
// start no process of their own (cmd/legion's worker_shim_host.go), and a helper's output is a
// pipe this daemon's user made, which the kernel opens for no other user through
// /proc/<pid>/fd/1, so no process of the pane user's but one that may trace the helper can put a
// line on what those two ops answer. A pane that may trace the helper (ptrace, where
// kernel.yama.ptrace_scope lets a process trace another of its user's) can make it write or exit
// as it likes, as it can make it answer a fault: that is no case a read of how the helper ended
// can tell apart, and the hardening of such a host is the operator's.
func Unanswered(err error) bool {
	var exit *exec.ExitError
	var unended *unendedError
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
		errors.Is(err, errEnded), errors.As(err, &unended):
		return true
	case errors.As(err, &exit):
		status, ok := exit.Sys().(syscall.WaitStatus)
		return ok && (status.Signaled() || status.ExitStatus() != refusedStatus)
	}
	return false
}

func (s *commandSwitch) finish(op string, cmd *exec.Cmd, exited <-chan struct{}, reap func() error, said *head, grace, delay time.Duration) error {
	if within(exited, delay) {
		err := reap()
		if err == nil || errors.Is(err, exec.ErrWaitDelay) {
			return nil
		}
		return fmt.Errorf("%w%s", err, said.firstLine())
	}
	endErr := s.end(op, cmd.Process.Pid)
	_ = cmd.Process.Signal(syscall.SIGCONT)
	gone := within(exited, grace+delay)
	if !gone {
		_ = cmd.Process.Kill()
		gone = within(exited, delay)
	}
	if gone {
		_ = reap()
	} else {
		go func() { _ = reap() }()
	}
	switch {
	case endErr != nil:
		return &unendedError{why: endErr}
	case !gone:
		return &unendedError{why: errors.New("every process of its session was ended, and the process this daemon started for it is still there though it was killed")}
	}
	return errEnded
}

func within(done <-chan struct{}, span time.Duration) bool {
	timer := time.NewTimer(span)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
}

func (s *commandSwitch) end(op string, session int) error {
	if op == OpEnd {
		return errors.New("it is the end of another helper, which no end ends in turn")
	}
	answer, err := HostOne[ActLine](context.Background(), s, OpEnd, EndRequest{Session: session})
	if err == nil && answer.Kind != LineDone {
		return fmt.Errorf("the %s helper %w", OpEnd, ErrNoAnswer)
	}
	return err
}

// ErrNoAnswer is HostOne's error where the op's helper ended with no line, and ErrSecondAnswer
// where it wrote a second: each op HostOne reads answers exactly one line.
var (
	ErrNoAnswer     = errors.New("ended before it answered")
	ErrSecondAnswer = errors.New("answered more than once")
)

type failure interface{ failure() string }

func (a RunAnswer) failure() string         { return a.Error }
func (a FindSessionAnswer) failure() string { return a.Error }
func (a ActLine) failure() string           { return a.Error }

// AnsweredError is an error an op's helper answered of its own (failure), as HostOne answers it:
// cut as CutError cuts it. It is the op's error only where the run itself went with no failure of
// its own, so errors.As tells an op whose helper answered that it failed from one whose run
// failed — its helper ended, sudo refused it, a line was no answer — whatever line it read.
type AnsweredError struct{ text string }

func (e *AnsweredError) Error() string { return e.text }

// HostOne runs op through sw with request, as Host does, and reads the one line the op answers as
// a T: the run, find-session and end ops each answer exactly one. A second line ends the op
// (ErrSecondAnswer), as a line that is no T does with the decode's error, and an op that ended
// with no line is ErrNoAnswer, each naming the op. An answer that carries an error of its
// helper's own (failure) is the op's error, an AnsweredError. The helper is the pane user's,
// which writes as much as it likes, so that error and the decode's, which quotes what the helper
// wrote, are cut (CutError) here, the one place every such read goes through. It answers the T it
// read, the zero T where it read none, beside the error, so a caller still reads what an answer
// that failed carried.
func HostOne[T any](ctx context.Context, sw Switch, op string, request any) (T, error) {
	return hostOne[T](ctx, sw, op, request, nil)
}

// HostOneHeld is HostOne for an op whose helper holds after its one answer until the daemon
// replies, the self-test (OpSelfTest): it runs held on the T it decoded, inside the answer
// function and so while the helper still runs, and then sends the one reply line, `{}`, that
// releases the helper, through a Replies it binds to the op (WithReplies). Everything else is
// HostOne's: a second line, a line that is no T, no line at all, and an answered failure each
// end the op as they do there. A reply it cannot write is a helper that has gone, which the
// helper's end reports, or a switch that binds no Replies, a test's stand-in that runs no helper,
// so the send's error is not the op's error.
func HostOneHeld[T any](ctx context.Context, sw Switch, op string, request any, held func(T)) (T, error) {
	release := &Replies{}
	return hostOne(WithReplies(ctx, release), sw, op, request, func(answer T) {
		held(answer)
		_ = release.Send(struct{}{})
	})
}

func hostOne[T any](ctx context.Context, sw Switch, op string, request any, then func(T)) (T, error) {
	var answer T
	answered := false
	err := sw.Host(ctx, op, request, func(line []byte) error {
		if answered {
			return fmt.Errorf("the %s helper %w, and the %s op answers one line", op, ErrSecondAnswer, op)
		}
		answered = true
		if err := json.Unmarshal(line, &answer); err != nil {
			return fmt.Errorf("read what the %s helper answered: %w", op, CutError(err.Error()))
		}
		if then != nil {
			then(answer)
		}
		return nil
	})
	switch {
	case err != nil:
		return answer, err
	case !answered:
		return answer, fmt.Errorf("the %s helper %w", op, ErrNoAnswer)
	}
	if failed, ok := any(answer).(failure); ok && failed.failure() != "" {
		return answer, &AnsweredError{text: CutText(failed.failure())}
	}
	return answer, nil
}

// LineBound is the longest answer line this daemon reads from a helper, and lineRead how much of
// one it reads at a time. Every line is one JSON object, and the longest of them carry what a
// program the helper ran printed — a run's two streams, the boot gate's refusal — so the bound
// holds those many times over while a line past it, which a helper of the pane user's may write
// with no newline in it at all, is refused rather than held in the daemon's memory. The helper
// keeps no more of a run's two streams than one byte past it (cmd/legion's run), which encodes to
// a line this read refuses as it refuses a longer one.
const (
	LineBound = 4 << 20
	lineRead  = 64 << 10
)

var errLongLine = errors.New("the helper's line is longer than this daemon reads")

func readLine(read *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := read.ReadSlice('\n')
		if len(line)+len(part) > LineBound {
			return bytes.TrimRight(line, "\r\n"), errLongLine
		}
		whole := !errors.Is(err, bufio.ErrBufferFull)
		if whole && line == nil {
			return bytes.TrimRight(part, "\r\n"), err
		}
		line = append(line, part...)
		if whole {
			return bytes.TrimRight(line, "\r\n"), err
		}
	}
}

func outputOf(pipe *os.File) *bufio.Reader {
	return bufio.NewReaderSize(&heldOutput{pipe: pipe}, lineRead)
}

type heldOutput struct {
	pipe *os.File
	raw  syscall.RawConn
	left int
	end  error
}

func (o *heldOutput) Read(b []byte) (int, error) {
	if o.raw == nil {
		n, err := o.pipe.Read(b)
		if n > 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
			return n, err
		}
		if o.raw, err = o.pipe.SyscallConn(); err != nil {
			return 0, err
		}
		_ = o.raw.Control(func(fd uintptr) {
			if held, err := unix.IoctlGetInt(int(fd), fionread); err == nil {
				o.left = held
			}
		})
	}
	if o.left > 0 {
		if n, _ := o.readNow(b[:min(len(b), o.left)]); n > 0 {
			o.left -= n
			return n, nil
		}
		o.left = 0
	}
	if o.end == nil {
		o.end = os.ErrDeadlineExceeded
		if n, err := o.readNow(b[:1]); n == 0 && err == nil {
			o.end = io.EOF
		}
	}
	return 0, o.end
}

func (o *heldOutput) readNow(b []byte) (n int, err error) {
	if controlErr := o.raw.Control(func(fd uintptr) { n, err = unix.Read(int(fd), b) }); controlErr != nil {
		return 0, controlErr
	}
	return max(n, 0), err
}

const stderrKept = 4 << 10

type head struct {
	bound int
	kept  []byte
}

func (h *head) Write(p []byte) (int, error) {
	if room := h.bound - len(h.kept); room > 0 {
		h.kept = append(h.kept, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (h *head) firstLine() string {
	first, _, _ := strings.Cut(string(h.kept), "\n")
	if first = strings.TrimSpace(first); first == "" {
		return ""
	}
	return ": " + first
}
