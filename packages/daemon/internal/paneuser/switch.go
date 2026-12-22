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
	// A minute each: the self-test answered in 0.13 s, and the can-read of two files in 0.21 s.
	// The boot's probe holds the two to slow_command_timeout_seconds as well, where that is less.
	OpSelfTest: new(time.Minute),
	OpCanRead:  new(time.Minute),
	// Two minutes: every caller of the run, a capability read or a role overlay's check, gives
	// its command a minute of its own (internal/capabilities' commandTimeout), which ends the
	// command first and names it; this holds that minute and the helper's stop of the command's
	// group after it. A program that printed two lines ran in 0.21 s.
	OpRun: new(2 * time.Minute),
	// Four hours: the daemon's own process lets the first provision of a repository run about
	// 3 h 20 min — 22 commands under the slow-command budget (workspace.CommandTimeout, five
	// minutes each), its clone under workspace.CloneTimeout (30 minutes) and its checkout under
	// workspace.CheckoutTimeout (an hour), counted with a recording runner over
	// workspace.Provision on the host's path — and the rest is the act's waits for the store lock,
	// the lock of the shared clone (the helper's wait for the clone's flock, cmd/legion's
	// storeAndCloneLock) and a checkout place, which it spends under the same bound. A later
	// provision of the repository runs 21 or 18 commands and no clone, a removal three, and a
	// review preparation a few git commands and at most two fetches, each fetch under
	// workspace.CloneTimeout.
	// The provision of the round-trip's one-commit repository took 1.60 s and a removal 0.19 s.
	OpWorkspace: new(4 * time.Hour),
	// Ten minutes: the fix-up of two clones took 1.34 s, and each clone costs it three git
	// configuration reads and, where one is stale, six writes. The boot waits on it.
	OpConfigureCredential: new(10 * time.Minute),
	// An hour, a cap on the helper of one run of the gate: every run the daemon sends, the boot's
	// and each launch's, makes one attempt of the load probe under a deadline of its own sized
	// from that attempt (internal/daemon's launchProbeBound: slow_command_timeout_seconds and a
	// minute, six minutes at the default), which comes first wherever that budget is under 59
	// minutes; a longer budget's run is ended here. The round-trip's gate, over a stand-in Oh My
	// Pi, passed in 0.51 s.
	OpGate: new(time.Hour),
	// A minute: the warm-up answers once the detached build has started, which took 0.84 s. The
	// build runs in a session of its own and is bound by nothing here.
	OpWarmCodegraph: new(time.Minute),
	// Two minutes: the search of the round-trip's sessions directories took 0.63 s, and a launch
	// waits on it.
	OpFindSession: new(2 * time.Minute),
	// Ten minutes: the round-trip carried its session in 0.42 s, 256 KiB a part (the tmux
	// runtime's carriedPart). A session is an agent's whole transcript, and ten minutes carries a
	// gigabyte of one at under 2 MB/s.
	OpCarrySession: new(10 * time.Minute),
	// A minute: the end of a helper gives it the time an orderly stop takes (procgroup's
	// StopGrace and WaitDelay, two seconds), then stops and kills what is left, which takes a few
	// scans of /proc.
	OpEnd: new(time.Minute),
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

// commandSwitch is the Switch a daemon under a pane user runs: one process per op.
type commandSwitch struct {
	account Account
	environ []string
	path    string
	sudo    string
	legion  string
	// grace and delay are the stop this switch's ops give a helper that has not stopped once it
	// is told to (stop): this switch's own where NewSwitchStopping built it, and zero, which takes
	// procgroup's, for every switch NewSwitch builds, a boot's among them.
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

// newCommandSwitch is the switch NewSwitch builds, with procgroup's stop.
func newCommandSwitch(account Account, environ []string, sudo, legion string) (*commandSwitch, error) {
	switch {
	case account == (Account{}):
		return nil, errors.New("a pane user switch needs the pane user's account")
	case sudo != "" && !filepath.IsAbs(sudo):
		return nil, fmt.Errorf("the sudo of a pane user switch is %q, which is no absolute path", sudo)
	case !filepath.IsAbs(legion):
		return nil, fmt.Errorf("the legion of a pane user switch is %q, which is no absolute path", legion)
	}
	// The last entry of PATH wins (shimwire.EnvValue), as it does for a process started with
	// environ: a caller that appends a variable to a copy of its environment means the one it
	// appended.
	path := shimwire.EnvValue(environ, "PATH")
	if path == "" {
		return nil, errors.New("the pane user's environment names no PATH: every helper is told the PATH a pane gets, since sudo's secure_path replaces the one it inherits")
	}
	return &commandSwitch{account: account, environ: environ, path: path, sudo: sudo, legion: legion}, nil
}

// stop is the grace and the delay this switch's ops give a helper that has not stopped once it is
// told to: this switch's own where it has one (NewSwitchStopping), and otherwise procgroup's as
// they stand now (StopGraceNow, WaitDelayNow).
func (s *commandSwitch) stop() (grace, delay time.Duration) {
	if s.grace > 0 {
		return s.grace, s.delay
	}
	return procgroup.StopGraceNow(), procgroup.WaitDelayNow()
}

// argv is the command one op runs: the helper through sudo, or the helper itself where this
// switch has no sudo.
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

	// The stop's grace and the delay a child holding a pipe gets (stop: this switch's own, or
	// procgroup's) are read once, here, before any goroutine of this call starts, and every wait
	// of the call takes them from here: the watch of the context's end and the watch of the
	// helper's exit below can each run after this call has answered, and a test that gave either
	// of procgroup's spans a value of its own puts the old one back once the act it ran has
	// answered (paneusertest.Bound), so no goroutine of this call reads a bound after the call is
	// done.
	grace, delay := s.stop()
	argv := s.argv(op)
	// The command takes no context of os/exec's: that Cancel would kill a process of the pane
	// user, which this daemon may not signal, and a kill that fails EPERM would leave the wait
	// with nothing to stop. WaitDelay is what the wait below gives a child of the helper's that
	// holds a pipe of os/exec's own open after the helper has exited.
	//
	// The process this call starts — sudo, or the helper where this switch has no sudo — leads a
	// session of its own, whose id is its pid, which this call knows of its own child: the helper
	// and everything it starts are in that session unless they leave it, and no process joins a
	// session it was not started in. That is how the end of a helper that will not stop (end)
	// tells the processes started for this op from every other process of the pane user's,
	// reading no pid a helper wrote.
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = s.environ
	cmd.WaitDelay = delay
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	said := &head{bound: stderrKept}
	cmd.Stderr = said
	// The helper's output is a pipe of this call's own, rather than one os/exec makes and closes
	// in Wait: this call reads it after the wait it does not block on, and sets the deadlines
	// that end that read. It is made before the input, so a failure to make the input closes
	// both of its ends here; StdinPipe makes nothing when it fails, and Start closes the input's
	// ends when it does.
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
	// The context's end — the op's bound, or the caller's own end where that comes first —
	// closes the input, which is how a helper of another user is told to stop, and bounds this
	// call's read of its output by what an orderly stop takes: a helper told to stop ends the
	// group of every child it started — the grace such a group gets between its signals, and
	// the delay after it — and answers what it was going to answer, as a run ended at the
	// request's own deadline answers that its group was ended. Past that span the read takes
	// what the pipe holds when the read finds the span passed, and nothing written after it
	// (outputOf), so neither a helper that will not stop nor a process of the pane user's
	// holding its output open holds this call. The bound is set before the input closes, so
	// it is in place before anything the helper does once told to stop.
	// toldToStop is when the context's end told the helper to stop, in Unix nanoseconds, or zero:
	// from then the read gives the helper an orderly stop's whole span, which finish does not give
	// it a second time.
	var toldToStop atomic.Int64
	stopWatching := context.AfterFunc(ctx, func() {
		toldToStop.Store(time.Now().UnixNano())
		_ = answers.SetReadDeadline(time.Now().Add(grace + delay))
		closeInput()
	})
	defer stopWatching()
	if err := cmd.Start(); err != nil {
		_ = toTheDaemon.Close()
		return fmt.Errorf("start %s for the pane user %s: %w", op, s.account.Name, err)
	}
	// This end keeps no writer of the pipe, so the read ends as soon as the helper and everything
	// it started have closed theirs.
	_ = toTheDaemon.Close()
	exited, reap := watchExit(cmd)
	var gone atomic.Bool
	go func() {
		<-exited
		gone.Store(true)
		_ = answers.SetReadDeadline(time.Now().Add(delay))
	}()

	var answerErr error
	// wentEarly is a helper that went before it read its request, its input closed so that the
	// write failed, or in the middle of a line, its output ending with no newline. How it went —
	// sudo refusing to run it, or a signal that ended it — is then the answer, which the failed
	// write or what the cut line made the answer function say only follows from.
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
			// The helper itself has gone, and something it started holds its output open: what
			// is left of that output is read a line at a time, each read given the delay such
			// a child always gets to close a pipe and no more.
			_ = answers.SetReadDeadline(time.Now().Add(delay))
		}
		given, err := readLine(read)
		// What a read this call gave up on part-way holds no whole line of the protocol, so it
		// reaches the caller as nothing.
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
	// The caller is done with this op, however it ended: the helper is told to stop by the close
	// of its input, and ended where it does not (finish). Whatever the caller holds for the act,
	// a repository's store lock among them, it lets go of once this call has answered.
	closeInput()
	// A helper whose request was written and whose every line was taken (answerErr == nil) exits
	// on its own time, which a loaded machine can make longer than the stop's delay: this call
	// waits for that exit until its context ends — the op's bound, or the caller's own end where
	// that comes first — and finish then gives it the wait below. Any other helper gets that wait
	// alone.
	if answerErr == nil {
		select {
		case <-exited:
		case <-ctx.Done():
		}
	}
	// The wait for the helper's exit is the delay a child holding a pipe gets, and where the
	// context's end told the helper to stop, no longer than what is left of the orderly stop's
	// span from then: a read the helper held to its deadline has spent that span already.
	wait := delay
	if at := toldToStop.Load(); at != 0 {
		wait = min(delay, max(0, time.Until(time.Unix(0, at).Add(grace+delay))))
	}
	ended := s.finish(op, cmd, exited, reap, said, grace, delay, wait)
	var cause error
	switch {
	case ended == nil && answerErr == nil:
		return nil
	case ctx.Err() != nil:
		// The bound, or the caller's own end where that came first, cut the op short: that is
		// what ended it, whatever the cut then made the answer function or the read say.
		cause = fmt.Errorf("%s as the pane user %s: %w", op, s.account.Name, context.Cause(ctx))
	case answerErr != nil && (ended == nil || !wentEarly):
		cause = answerErr
	default:
		return fmt.Errorf("%s as the pane user %s: %w", op, s.account.Name, ended)
	}
	// A helper that could not be ended is said after what ended the op, since a helper of that
	// user's may then outlive it.
	var unended *unendedError
	if errors.As(ended, &unended) {
		return fmt.Errorf("%w; %v", cause, unended)
	}
	return cause
}

// errEnded is how a helper went that exited only once every process of its session was ended
// (finish).
var errEnded = errors.New("the helper's output ended and the helper did not, so it was ended with every process of its session")

// unendedError is how a helper went that did not stop and could not be ended (finish), with why.
type unendedError struct{ why error }

func (e *unendedError) Error() string {
	return "the helper did not stop, and it could not be ended: " + e.why.Error()
}

// refusedStatus is the exit status of a sudo that refused to run its command: a rule it does not
// have, a password it requires of a call with no terminal (`-n`), an environment the rule may not
// keep (`-E` with no SETENV), or a command it could not start (sudo(8), "EXIT VALUE"). The
// helper exits with it too where it refuses its own request (cmd/legion's `worker-shim host`).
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

// finish is the stop, the end and the reap of the helper of op that Host started as cmd, once
// Host has told it to stop by the close of its input, under the stop's grace and delay Host read
// as it started (stop). It waits for the helper to exit for wait, no longer than whatever still
// holds a pipe of its own gets (delay), and less where the helper's orderly stop has already had
// most of its span (Host): a helper that answered and went as its own deadline passed is a helper
// that ended, so what the wait says outranks the end of that span wherever the two come together.
// A helper still there then is ended with every process of its session (end). It answers nil for
// a helper that exited when told to, with status 0, and otherwise how the helper went: the status
// it exited with, followed by the first line of what it said on its standard error, the end of its
// session (errEnded), or why it could not be ended (unendedError).
//
// The process Host started — sudo, or the helper where this switch has no sudo — is the daemon's
// own child, which the daemon's user may signal, unlike the pane user's processes under it. So
// however the end went, that child is sent SIGCONT, killed where it has not exited within the
// time an orderly stop takes, and reaped before finish answers: a pane that stopped or killed
// the end's own helper, as it may since that helper is the pane user's too, leaves no process of
// the daemon's stopped for good and no wait of the daemon's on one. What the pane user started
// under that child, and the end did not reach, may outlive the act.
func (s *commandSwitch) finish(op string, cmd *exec.Cmd, exited <-chan struct{}, reap func() error, said *head, grace, delay, wait time.Duration) error {
	if within(exited, wait) {
		err := reap()
		if err == nil || errors.Is(err, exec.ErrWaitDelay) {
			// ErrWaitDelay: the helper exited and something it started held its standard error
			// open past the delay, which os/exec then closed. That is no failure of the act: the
			// answers came on Host's own pipe, and only what the helper said on its standard
			// error, which a failed run quotes from, can have been cut short.
			return nil
		}
		return fmt.Errorf("%w%s", err, said.firstLine())
	}
	endErr := s.end(op, cmd.Process.Pid)
	// A sudo that runs its command with no terminal stops itself whenever that command stops, as
	// job control would, and waits for its command again only once it is continued: so a helper
	// the end killed stays sudo's unreaped child, and sudo stays there, until sudo is sent
	// SIGCONT. Where the end failed, sudo's command may still be there, stopped, and sudo with
	// it, so sudo is killed: it has no command of its own to end. Without sudo the child is the
	// helper, which the end has ended, or which the kill ends where the end failed.
	_ = cmd.Process.Signal(syscall.SIGCONT)
	gone := within(exited, grace+delay)
	if !gone {
		_ = cmd.Process.Kill()
		gone = within(exited, delay)
	}
	if gone {
		_ = reap()
	} else {
		// A process a kill does not end at once — one in an uninterruptible wait of the
		// kernel's — is reaped whenever it does end.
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

// within is whether done closes within span.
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

// end ends the helper of op that this switch started as session, which did not stop when it was
// told to, with every process of the pane user's in that session: the end op (OpEnd), run as the
// pane user through this same switch, under its own bound. session is the pid of the process
// Host started, the session's leader, which Host has not reaped, so no other session can have
// taken its id. An end helper that does not stop is ended by no end in turn: its own bound ends
// the wait for it, Host kills and reaps the process it started for the end (finish), and the
// error says the end did not answer. What the end helper answers it could not end is that
// user's to write, so it is cut as every error a helper answers is (HostOne).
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

// failure is an answer that carries an error of its helper's own, the Error field the run,
// find-session and end ops answer it in (RunAnswer, FindSessionAnswer, ActLine), which HostOne
// cuts and answers as the op's error (AnsweredError).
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

// hostOne is the one body of HostOne and HostOneHeld: then, where it is not nil, runs on the T
// the line decoded into, inside the answer function, before the helper's output has ended.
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

// errLongLine is a line past LineBound, which the read gives up on: what the helper wrote after
// it is no longer the protocol, since nothing says where the next line begins.
var errLongLine = errors.New("the helper's line is longer than this daemon reads")

// readLine reads one line of a helper's output, without its newline, and the error that ended
// the read: the end of the output, this call's own read deadline, or errLongLine. What a helper
// wrote before ending without a newline is a line. A line the reader's buffer holds whole is
// answered where it stands in that buffer, valid until the next read, as the answer function's
// line is (Switch); only a longer one is gathered into a slice of its own.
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

// outputOf is the reader Host reads the helper's output pipe through. A read deadline is how Host
// stops waiting on that pipe, and Go's poller answers a deadline that has passed without reading
// the pipe, also where the pipe already holds bytes: a daemon stalled as a whole for the
// deadline's delay, right after the helper wrote its last line and exited, would lose that line.
// So once a deadline cuts a read short, the reader takes what the pipe holds at that moment, and
// nothing written after it, which could be written for ever. That is at most the pipe's size,
// which a process holding its write end may raise to fs.pipe-max-size, 1 MiB by default.
func outputOf(pipe *os.File) *bufio.Reader {
	return bufio.NewReaderSize(&heldOutput{pipe: pipe}, lineRead)
}

// heldOutput is the pipe as outputOf reads it. Once a deadline has cut a read short, each read is
// one read(2) of the pipe's descriptor into the caller's buffer, around the poller, which would
// answer that deadline, or a later one Host sets, without reading. Go's poller keeps the pipe's
// read end non-blocking, as every deadline of Host's needs, so no such read waits.
type heldOutput struct {
	pipe *os.File
	raw  syscall.RawConn // the pipe's descriptor, from the cut on
	left int             // of what the pipe held at the cut (fionread), the bytes not yet read
	end  error           // what every read answers once those are read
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
		// One read more tells the end of the output, which answers no byte and no error, from a
		// writer still there. A byte it takes was written after the cut, and is dropped.
		o.end = os.ErrDeadlineExceeded
		if n, err := o.readNow(b[:1]); n == 0 && err == nil {
			o.end = io.EOF
		}
	}
	return 0, o.end
}

// readNow is one read(2) of the pipe's descriptor into b, which takes no wait (heldOutput).
func (o *heldOutput) readNow(b []byte) (n int, err error) {
	if controlErr := o.raw.Control(func(fd uintptr) { n, err = unix.Read(int(fd), b) }); controlErr != nil {
		return 0, controlErr
	}
	return max(n, 0), err
}

// stderrKept is how much of a helper's standard error a failed run quotes from: sudo's refusal is
// one line, and the helper's own is one line, so this holds both whole and bounds what a helper
// that printed a flood can make the daemon hold.
const stderrKept = 4 << 10

// head is a writer that keeps the first bound bytes written to it and drops the rest.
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

// firstLine is the first line of what was written, as a failure quotes it after its own words
// (`: sudo: a password is required`), and "" where nothing was written.
func (h *head) firstLine() string {
	first, _, _ := strings.Cut(string(h.kept), "\n")
	if first = strings.TrimSpace(first); first == "" {
		return ""
	}
	return ": " + first
}
