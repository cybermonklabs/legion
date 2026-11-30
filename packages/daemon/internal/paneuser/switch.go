package paneuser

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The ops a daemon sends through a Switch. Each is one act the daemon may no longer make in its
// own process under a pane user, and one case of `legion worker-shim host` (cmd/legion's
// worker_shim_host.go), which is the one command the operator's sudo rule admits.
const (
	// OpSelfTest answers who the helper is: its uid, its gid, its groups, its pid and the names
	// of the environment it received (SelfTestAnswer). Boot runs it to prove the sudo rule works
	// and that sudo dropped none of the pane environment.
	OpSelfTest = "self-test"
	// OpCanRead answers, for each path of a CanReadRequest, whether the pane user may read it
	// (CanReadAnswer). Boot runs it over the daemon's own keys, each of which must be unreadable.
	OpCanRead = "can-read"
	// OpRun runs one program as the pane user and answers its two streams and its status
	// (RunRequest, RunAnswer): the Oh My Pi runs of the capability reads and the role overlays.
	OpRun = "run"
)

// Switch is how the daemon makes an act as the pane user: it sends one op with its request and
// reads the helper's answer lines, one JSON object a line, in the order the helper wrote them.
// A deployment with no pane user has no switch at all, and every such act stays in the daemon's
// own process.
//
// answer is called with each line, without its newline and valid only for the length of the
// call, and an error it returns ends the op: the helper's input is closed, which ends it and
// every child it started, and Host returns that error.
//
// An op that asks the daemon questions while it runs — the `workspace` op asks for its lock, its
// slot and its token — writes them as answer lines too, and the caller replies on the helper's
// own standard input through a Replies it put in ctx (WithReplies), from inside answer. That is
// the one way back: the answer function cannot return a reply, since a line that asks nothing
// expects none.
//
// The context's end ends the helper: the daemon runs as another user and may signal none of the
// pane user's processes, so a helper is stopped by closing its input, which is what it watches
// (D13 of the plan of dispatch://INFRA-3930). The deadline of ctx rides in the request as well,
// so a helper whose daemon is gone ends itself, and every child it started, when that passes.
type Switch interface {
	Host(ctx context.Context, op string, request any, answer func(line []byte) error) error
}

// Request is the one JSON object the daemon writes on a helper's standard input, as one line,
// before it reads anything: the op, the PATH a pane gets, when the helper must be done, and the
// op's own request as that op's type (Body). The helper reads it whole before it acts.
type Request struct {
	// Op is which act this is, one of the Op constants. It is the word in the helper's argv too,
	// which the operator's sudo rule may name, and the helper refuses a request whose op is not
	// the one it was started for.
	Op string `json:"op"`
	// Path is the PATH a pane of this deployment gets, which the helper sets before it does
	// anything else: sudo replaces the PATH it is given with its own secure_path, so the omp,
	// mise and codegraph a pane finds are not the ones the helper would find without this.
	Path string `json:"path"`
	// Deadline is when the helper ends itself and the process group of every child it started,
	// zero for none. It is the deadline of the context the daemon called Host with, so a helper
	// outlives neither its op nor the daemon that asked for it.
	Deadline time.Time `json:"deadline"`
	// Body is the op's own request, as that op's own type: a CanReadRequest, a RunRequest, or
	// nothing at all for an op that asks for one thing (self-test).
	Body json.RawMessage `json:"body,omitempty"`
}

// SelfTestAnswer is the one line the self-test op answers: who the helper turned out to be, and
// which names reached it. It carries the names of the environment and never a value, so a
// deployment whose pane environment holds the operator's own variables prints none of them.
type SelfTestAnswer struct {
	UID    int      `json:"uid"`
	GID    int      `json:"gid"`
	Groups []int    `json:"groups"`
	PID    int      `json:"pid"`
	Names  []string `json:"names"`
}

// CanReadRequest is the can-read op: the paths to try, which are files the daemon has already
// read itself, so no secret ever stands where a path goes.
type CanReadRequest struct {
	Paths []string `json:"paths"`
}

// CanReadAnswer is one line per path of the request, in the request's order: whether a read of
// it as the pane user would be allowed, and, where it would not, what the kernel said. Why
// carries the refusal's own words (`permission denied`, `no such file or directory`) and never
// the file's content.
type CanReadAnswer struct {
	Path     string `json:"path"`
	Readable bool   `json:"readable"`
	Why      string `json:"why,omitempty"`
}

// RunRequest is the run op: one program with its arguments, the directory it runs in, and what
// it is told beyond the helper's own environment (Env, which outranks the helper's where it
// names the same variable). The program runs in a process group of its own, which the helper
// ends at the request's deadline.
type RunRequest struct {
	Argv []string          `json:"argv"`
	Dir  string            `json:"dir"`
	Env  map[string]string `json:"env,omitempty"`
}

// RunAnswer is the one line the run op answers: what the program printed on each stream and the
// status it exited with. Exit is -1 and Error says what happened where the program never
// finished — a deadline that ended its group, or a program that could not be started at all.
type RunAnswer struct {
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
	Exit   int    `json:"exit"`
	Error  string `json:"error,omitempty"`
}

// Replies is the daemon's end of an op that asks it questions while it runs: the helper's own
// standard input, which stays open for the length of the op. The caller makes one, puts it in
// the context it calls Host with (WithReplies), and sends from inside its answer function; Host
// binds it to that helper's input while the op runs and unbinds it after, so a Send outside a
// run writes to nothing and is refused rather than reaching another helper.
//
// The two directions are one connection: the helper's question is an answer line like any other,
// and the reply is the only thing the daemon writes after the request.
type Replies struct {
	mu sync.Mutex
	to io.Writer
}

// Send writes v on the helper's standard input as one JSON line, the reply to the question the
// helper's last line asked. It is safe to call from more than one goroutine: each line is
// written whole.
func (r *Replies) Send(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("the reply to the pane user's helper: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.to == nil {
		return errors.New("no helper is running: a reply is sent from inside the answer function of the Host call this Replies was given to")
	}
	if _, err := r.to.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("write a reply to the pane user's helper: %w", err)
	}
	return nil
}

// bind makes to the helper's input Send writes to, and unbind takes it away again once the op is
// over.
func (r *Replies) bind(to io.Writer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.to = to
}

func (r *Replies) unbind() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.to = nil
}

// repliesContextKey is the context key Replies travels under.
type repliesContextKey struct{}

// WithReplies is ctx carrying replies, so that the Host call made with it writes every Send of
// that Replies on the helper's standard input.
func WithReplies(ctx context.Context, replies *Replies) context.Context {
	return context.WithValue(ctx, repliesContextKey{}, replies)
}

// repliesFrom is the Replies ctx carries, nil for a context that carries none, which is every op
// that asks the daemon nothing.
func repliesFrom(ctx context.Context) *Replies {
	replies, _ := ctx.Value(repliesContextKey{}).(*Replies)
	return replies
}

// commandSwitch is the Switch a daemon under a pane user runs: one process per op.
type commandSwitch struct {
	account Account
	environ []string
	path    string
	sudo    string
	legion  string
}

// NewSwitch is the switch of a deployment whose panes run as account: every op runs
// `<sudo> -n -E -H -u <account> -- <legion> worker-shim host <op>`, with the request on its
// standard input and its answers on its standard output.
//
// environ is the environment the daemon computed for that user — the daemon's own less what
// Legion owns and less the daemon's own account's names, with the pane user's HOME, USER and
// LOGNAME (tmux.PaneUserEnvironment) — and it is what every helper runs under: cmd.Env is set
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
	switch {
	case account == (Account{}):
		return nil, errors.New("a pane user switch needs the pane user's account")
	case sudo != "" && !filepath.IsAbs(sudo):
		return nil, fmt.Errorf("the sudo of a pane user switch is %q, which is no absolute path", sudo)
	case !filepath.IsAbs(legion):
		return nil, fmt.Errorf("the legion of a pane user switch is %q, which is no absolute path", legion)
	}
	path, ok := valueOf(environ, "PATH")
	if !ok || path == "" {
		return nil, errors.New("the pane user's environment names no PATH: every helper is told the PATH a pane gets, since sudo's secure_path replaces the one it inherits")
	}
	return &commandSwitch{account: account, environ: environ, path: path, sudo: sudo, legion: legion}, nil
}

// valueOf is the value of name in environ, the os.Environ() form, and whether it is there at all.
func valueOf(environ []string, name string) (string, bool) {
	for _, entry := range environ {
		if found, value, ok := strings.Cut(entry, "="); ok && found == name {
			return value, true
		}
	}
	return "", false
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
func (s *commandSwitch) Host(ctx context.Context, op string, request any, answer func(line []byte) error) error {
	body, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("the %s request for the pane user %s: %w", op, s.account.Name, err)
	}
	asked := Request{Op: op, Path: s.path, Body: body}
	if deadline, ok := ctx.Deadline(); ok {
		asked.Deadline = deadline
	}
	line, err := json.Marshal(asked)
	if err != nil {
		return fmt.Errorf("the %s request for the pane user %s: %w", op, s.account.Name, err)
	}

	argv := s.argv(op)
	// The command takes no context: its Cancel would kill a process of the pane user, which this
	// daemon may not signal, and a kill that fails EPERM would leave the wait with nothing to
	// stop. Closing the helper's input is what ends it and the group of every child it started.
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = s.environ
	said := &head{bound: stderrKept}
	cmd.Stderr = said
	input, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("the %s helper's input: %w", op, err)
	}
	answers, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("the %s helper's output: %w", op, err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s for the pane user %s: %w", op, s.account.Name, err)
	}
	var once sync.Once
	closeInput := func() { once.Do(func() { _ = input.Close() }) }
	defer closeInput()
	// The context's end closes the input, which is how a helper of another user is stopped.
	stopWatching := context.AfterFunc(ctx, closeInput)
	defer stopWatching()

	var answerErr error
	if _, err := input.Write(append(line, '\n')); err != nil {
		answerErr = fmt.Errorf("write the %s request to the helper: %w", op, err)
		closeInput()
	}
	if replies := repliesFrom(ctx); replies != nil && answerErr == nil {
		replies.bind(input)
		defer replies.unbind()
	}
	read := bufio.NewReader(answers)
	for {
		raw, err := read.ReadBytes('\n')
		if given := bytes.TrimRight(raw, "\r\n"); len(given) > 0 && answerErr == nil {
			if answerErr = answer(given); answerErr != nil {
				// The caller is done with this op: end the helper, and read the rest of what it
				// has already written so that it is never blocked on a full pipe.
				closeInput()
			}
		}
		if err != nil {
			break
		}
	}
	closeInput()
	waitErr := cmd.Wait()
	switch {
	case answerErr != nil:
		return answerErr
	case waitErr != nil && ctx.Err() != nil:
		return fmt.Errorf("%s as the pane user %s: %w", op, s.account.Name, ctx.Err())
	case waitErr != nil:
		return fmt.Errorf("%s as the pane user %s: %w%s", op, s.account.Name, waitErr, said.firstLine())
	}
	return nil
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
