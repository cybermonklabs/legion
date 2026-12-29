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

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/programbound"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

const (
	OpSelfTest            = "self-test"
	OpCanRead             = "can-read"
	OpRun                 = "run"
	OpWorkspace           = "workspace"
	OpConfigureCredential = "configure-credential"
	OpGate                = "gate"
	OpWarmCodegraph       = "warm-codegraph"
	OpWarmCodegraphRun    = "warm-codegraph-run"
	OpFindSession         = "find-session"
	OpVerifyCodexThread   = "verify-codex-thread"
	OpCarrySession        = "carry-session"
	OpEnd                 = "end"
)

var Bounds = map[string]*time.Duration{
	OpSelfTest:            new(time.Minute),
	OpCanRead:             new(time.Minute),
	OpRun:                 new(2 * time.Minute),
	OpWorkspace:           new(4 * time.Hour),
	OpConfigureCredential: new(10 * time.Minute),
	OpGate:                new(time.Hour),
	OpWarmCodegraph:       new(time.Minute),
	OpFindSession:         new(2 * time.Minute),
	OpVerifyCodexThread:   new(15 * time.Second),
	OpCarrySession:        new(10 * time.Minute),
	OpEnd:                 new(time.Minute),
}

func init() {
	for _, bound := range Bounds {
		programbound.Register(bound)
	}
}

func Bound(op string) time.Duration {
	bound, ok := Bounds[op]
	if !ok {
		return 0
	}
	return programbound.Of(bound)
}

func WithBound(ctx context.Context, op string) (context.Context, context.CancelFunc) {
	return WithBoundOf(ctx, op, Bound(op))
}

func WithBoundOf(ctx context.Context, op string, bound time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, bound, &BoundError{Op: op, Bound: bound})
}

type BoundError struct {
	Op    string
	Bound time.Duration
}

func (e *BoundError) Error() string {
	return fmt.Sprintf("the %s helper had not finished when its bound of %s passed", e.Op, e.Bound)
}

func (e *BoundError) Unwrap() error { return context.DeadlineExceeded }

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

func NewSwitch(account Account, environ []string, sudo, legion string) (Switch, error) {
	s, err := newCommandSwitch(account, environ, sudo, legion)
	if err != nil {
		return nil, err
	}
	return s, nil
}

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

func (s *commandSwitch) finish(op string, cmd *exec.Cmd, exited <-chan struct{}, reap func() error, said *head, grace, delay, wait time.Duration) error {
	if within(exited, wait) {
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

var (
	ErrNoAnswer     = errors.New("ended before it answered")
	ErrSecondAnswer = errors.New("answered more than once")
)

type failure interface{ failure() string }

func (a RunAnswer) failure() string         { return a.Error }
func (a FindSessionAnswer) failure() string { return a.Error }
func (a ActLine) failure() string           { return a.Error }

type AnsweredError struct{ text string }

func (e *AnsweredError) Error() string { return e.text }

func HostOne[T any](ctx context.Context, sw Switch, op string, request any) (T, error) {
	return hostOne[T](ctx, sw, op, request, nil)
}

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
