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
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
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
	// OpWorkspace makes one act on a workspace as the pane user (WorkspaceRequest): a provision,
	// a removal, the read of why a workspace needs provisioning, or the reviewer's own clone of
	// an issue. The daemon keeps the store lock, the checkout place and the GitHub token, which
	// the helper asks it for while the act runs (ActLine, ActReply).
	OpWorkspace = "workspace"
	// OpConfigureCredential brings every shared clone under the state directory to the git
	// credential helper every clone gets now, as the pane user, which owns them
	// (ConfigureCredentialRequest). It asks the daemon nothing and answers the clone it rewrote.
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
	// It reads no request, so the workspace it builds is the word after it in its own argv.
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
)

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
// The context's end stops the op, not the helper: the daemon runs as another user and may signal
// none of the pane user's processes, so a helper is told to stop by the close of its input,
// which is what it watches, and one that does not stop is left behind. Host then reads no more
// of its output, waits for none of it and answers the context's error, so nothing the pane user
// holds open holds an act of the daemon's. The deadline of ctx rides in the request as well, so
// a helper whose daemon is gone ends itself, and every child it started, when that passes.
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

// The acts of the workspace op (WorkspaceRequest.Act), one per thing the daemon does to a
// workspace of its own host: internal/workspace's Provision and Remove, the read of why a
// workspace needs provisioning (Unprovisioned), which a launch makes before it starts a pane,
// and the reviewer's own clone of an issue, which every reviewer launch makes or brings to the
// head under review (ProvisionReviewClone) and the issue's workspace removal takes with it
// (RemoveReviewClone).
const (
	ActProvision    = "provision"
	ActRemove       = "remove"
	ActState        = "state"
	ActReview       = "review"
	ActRemoveReview = "remove-review"
)

// WorkspaceRequest is the workspace op: which act, on which workspace, with which tools. The
// tools are the git and jj boot resolved, each by its absolute path, because the PATH a pane
// gets leads with the launcher directory, whose git and jj are wrappers for the agents and not
// the programs provisioning runs.
//
// A provision is named by StateDir, Repo, Issue and DefaultBranch, which is what the daemon's own
// provision names (internal/workspace's Request), and the helper locates the workspace itself.
// Every other act names the workspace the daemon located (Workspace). CredentialDir is where the
// provision's one-shot credential is made, `<state_dir>/panes/credentials`, the pane user's own.
//
// A review is named by Repo, Issue and DefaultBranch as a provision is, by the shared clone it
// is made from (Workspace.Clone, the one field of the located workspace a review clone reads),
// and by its own three: Review, the review clone's directory (internal/workspace's
// ReviewLocation), Head, the commit under review, and OriginURL, the repository on GitHub a head
// the shared clone lacks is fetched from, whose one-shot credential is made under CredentialDir
// as a provision's is. A removal of a review clone names Review alone.
type WorkspaceRequest struct {
	Act              string            `json:"act"`
	Tools            map[string]string `json:"tools"`
	StateDir         string            `json:"state_dir,omitempty"`
	Repo             string            `json:"repo,omitempty"`
	Issue            string            `json:"issue,omitempty"`
	DefaultBranch    string            `json:"default_branch,omitempty"`
	CredentialHelper string            `json:"credential_helper,omitempty"`
	CredentialDir    string            `json:"credential_dir,omitempty"`
	Workspace        WorkspaceAt       `json:"workspace,omitempty"`
	Review           string            `json:"review,omitempty"`
	Head             string            `json:"head,omitempty"`
	OriginURL        string            `json:"origin_url,omitempty"`
}

// WorkspaceAt is one workspace as the daemon located it (internal/workspace's Workspace): the
// issue's own directory, the bookmark of its branch, the shared clone it is a jj workspace of,
// the repository as `owner/name`, and that repository's default branch. The helper builds the
// package's own value from it, so that neither end locates a workspace the other did not name.
type WorkspaceAt struct {
	Dir           string `json:"dir,omitempty"`
	Bookmark      string `json:"bookmark,omitempty"`
	Clone         string `json:"clone,omitempty"`
	Repo          string `json:"repo,omitempty"`
	DefaultBranch string `json:"default_branch,omitempty"`
}

// ConfigureCredentialRequest is the configure-credential op: every shared clone under StateDir,
// which the helper finds itself, run through the git the tools name.
type ConfigureCredentialRequest struct {
	StateDir string            `json:"state_dir"`
	Tools    map[string]string `json:"tools"`
}

// GateRequest is the gate op: the whole of the daemon's boot gate on the plugins every pane
// loads, as the pane user runs it. The daemon reads no plugin manifest and runs no Oh My Pi of
// its own under a pane user: the profile, the plugins and the sessions they resolve are that
// user's, so the gate is built again from this request in the helper (internal/daemon's
// VerifyBootGate) and run there.
//
// Env is the environment a pane's Oh My Pi starts with, which the gate probes under
// (internal/daemon's gateEnvironment: the pane environment, the operator's `runtime.tmux` pane
// variables and overlays, and each provider key the pane's shim exports). WorkDir is where the
// probes run, `<state_dir>/panes`, the one directory under the state directory that the pane
// user writes. Invocation is the Oh My Pi launch as a shell fragment and Prefix the operator's
// `omp_launch_prefix` before it; Timeout is each probe attempt's budget
// (`slow_command_timeout_seconds`), Contract the daemon API version the plugin must declare,
// and RoleReferences the task agents and skills the role prompts name, as promptrefs.Names
// encodes them.
//
// Every probe the helper runs reads /dev/null: a launch prefix that would ask for something at
// a terminal is answered by nobody — the helper's own input carries this request and the
// daemon's replies — so such a prefix fails its attempt with its own words inside the gate's
// budget, and the boot is refused rather than held.
type GateRequest struct {
	Env            map[string]string `json:"env"`
	WorkDir        string            `json:"work_dir"`
	Invocation     string            `json:"invocation"`
	Prefix         []string          `json:"prefix,omitempty"`
	Timeout        time.Duration     `json:"timeout"`
	Contract       int               `json:"contract"`
	RoleReferences string            `json:"role_references,omitempty"`
}

// WarmCodegraphRequest is the warm-codegraph op: the workspace whose codegraph index is built,
// which the pane user owns, and the directory the detached build's log file is written in,
// `<state_dir>/panes`. Both are absolute paths. The build outlives the helper, so its output can
// go to no pipe of the helper's, which closes when the helper exits.
type WarmCodegraphRequest struct {
	Dir    string `json:"dir"`
	LogDir string `json:"log_dir"`
}

// SearchedDir is one sessions directory a search for a session looks in, and what stands before
// its path where a refusal that found nothing names it (`the pane's sessions directory
// /home/…`): the two the launch and the helper read a directory by, which travel together so
// that a refusal the daemon writes names the directory the pane user searched in that user's own
// words. What is empty for the directory of a recorded path, which a refusal names by that path.
type SearchedDir struct {
	Dir  string `json:"dir"`
	What string `json:"what,omitempty"`
}

// FindSessionRequest is the find-session op: the session a launch resumes, named by the path the
// claim recorded (Recorded) or, for a claim that recorded no path of it, by its id alone (ID),
// and the sessions directories the launch searches, in the order searched (Dirs, which the
// daemon resolved: the pane's own, and, for a deployment that names no pane user, the one this
// daemon's panes used before this release). A request names exactly one of Recorded and ID.
//
// DirsOnly holds the search to Dirs: neither a recorded path nor its own sessions directory,
// which the search adds itself, is read. The daemon sets it for a recorded path standing under
// none of the directories the pane keeps its own data in (runtime.UnderPaneData), which the
// claim recorded before the deployment named a pane user: that path's own sessions directory is
// then one of the daemon's, and the daemon has already judged the file itself, carrying it over
// where its own rule allows and refusing it where it does not. So the pane user searches only
// its own directories, and a directory it may not read is never a search result (D16 of the
// plan of dispatch://INFRA-3930).
type FindSessionRequest struct {
	Recorded string        `json:"recorded,omitempty"`
	ID       string        `json:"id,omitempty"`
	Dirs     []SearchedDir `json:"dirs,omitempty"`
	DirsOnly bool          `json:"dirsOnly,omitempty"`
}

// FindSessionAnswer is the one line the find-session op answers: the file the search found (""
// for none), every sessions directory it looked in — the request's, and, for a recorded path
// the request did not hold to them (FindSessionRequest.DirsOnly), that path's own, which the
// search adds itself — and what it passed over because this user could not read it, each with
// why. Error is a failure to look, never the session's absence: the launch keeps the session and
// tries again, where a session found nowhere starts a fresh agent.
type FindSessionAnswer struct {
	Found    string        `json:"found,omitempty"`
	Searched []SearchedDir `json:"searched,omitempty"`
	Skipped  []string      `json:"skipped,omitempty"`
	Error    string        `json:"error,omitempty"`
}

// CarrySessionRequest is the carry-session op: the folder of the pane user's own sessions
// directory the session is written into (Dir, an absolute path the helper makes), the file's
// name there (Name, one name and no separator), and the modification time it keeps, which is the
// one the daemon read of the file it carries — a resume takes the newest file of a session, so a
// copy stamped with the hour it was carried would outrank the sessions beside it. The bytes
// travel on the helper's own input, part by part (LineBytes), and the helper answers the path
// it wrote (ActLine.Path), or the path of the file that already stood there, which it never
// overwrites.
type CarrySessionRequest struct {
	Dir      string    `json:"dir"`
	Name     string    `json:"name"`
	Modified time.Time `json:"modified"`
}

// The kinds of line an act writes (ActLine.Kind). The first six are questions, each answered by
// an ActReply of the same kind on the helper's own standard input, and the exchange is ordered:
// the helper writes one question and waits for its answer, and each end refuses a line it does
// not expect by naming the op and the kind, never a token. Only the workspace op's acts ask the
// first five; the sixth is the carry of a session, which asks for the bytes it writes.
const (
	// LineLock and LineUnlock take and let go of the repository's store lock, which the daemon
	// holds for every act on the shared clone of one repository.
	LineLock   = "lock"
	LineUnlock = "unlock"
	// LineSlot and LineRelease take and let go of one of the places the daemon bounds its
	// checkouts by.
	LineSlot    = "slot"
	LineRelease = "release"
	// LineToken asks for a GitHub App token, which the daemon mints and sends on this pipe
	// alone: it is in no argv and no environment of the helper or of anything it starts.
	LineToken = "token"
	// LineBytes asks for the next part of the file a carry-session act writes, which the daemon
	// reads as itself: it answers the part and whether it is the last (ActReply.Bytes, Last).
	LineBytes = "bytes"
	// LineLog is a line the act logged, which the daemon hands to the request's own Log — the
	// provision's, and the boot gate's own log — and LineStep the name of a step it began,
	// which the daemon begins on the request's own Steps.
	LineLog  = "log"
	LineStep = "step"
	// LineClone is one shared clone the configure-credential act rewrote.
	LineClone = "clone"
	// LineDone is the act's own answer, and the last line of every act that ran at all: the
	// workspace a provision made, why a workspace needs provisioning, the gate's refusal, the
	// path a carry wrote, or the act's error. A helper that ends without one ended mid-act,
	// which is the act's error.
	LineDone = "done"
)

// ActLine is one line an act of the workspace, configure-credential, gate or warm-codegraph op
// writes: a question for the daemon, something it logged, or its own answer (the Line
// constants).
type ActLine struct {
	Kind string `json:"kind"`
	// Text is what a log, step or clone line carries: the line the act logged, the name of the
	// step it began, or the clone it rewrote.
	Text string `json:"text,omitempty"`
	// Workspace is the workspace a finished provision made, Reason why a workspace needs
	// provisioning ("" where it needs none), and Path the file a carry-session act wrote: the
	// answer of the act the request named, on its done line.
	Workspace WorkspaceAt `json:"workspace,omitempty"`
	Reason    string      `json:"reason,omitempty"`
	Path      string      `json:"path,omitempty"`
	// Error is why the act failed, on its done line, and "" where it did not. It is the act's own
	// words, which the daemon gives back to its caller.
	Error string `json:"error,omitempty"`
}

// ActReply is the daemon's answer to one question of an act's, written on the helper's own
// standard input (Replies): the kind it answers, the token a token question asked for, the part
// of a file a bytes question asked for, and the reason the daemon could not answer it, which the
// act then fails with.
type ActReply struct {
	Kind  string `json:"kind"`
	Token string `json:"token,omitempty"`
	// Bytes is the part of the file the daemon read for a bytes question, and Last whether it
	// is the last part: the stream ends with the first part marked last, which is the empty
	// part where the file's length is a whole number of parts.
	Bytes []byte `json:"bytes,omitempty"`
	Last  bool   `json:"last,omitempty"`
	Error string `json:"error,omitempty"`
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

// valueOf is the value of name in environ, the os.Environ() form, and whether it is there at
// all. The last entry of a name wins, as it does everywhere this repository reads such a list
// (the daemon's envValue, the tmux runtime's environValue): a caller that appends a variable to
// a copy of its environment means the one it appended.
func valueOf(environ []string, name string) (string, bool) {
	for i := len(environ) - 1; i >= 0; i-- {
		if found, value, ok := strings.Cut(environ[i], "="); ok && found == name {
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
//
// Everything the helper does is the pane user's to choose: how long it takes, how long anything
// it started holds its output open, and how long a line of that output is. So this call holds
// to its own context and to lineBound, and a helper that outlives either is left behind rather
// than waited for — the daemon may signal no process of that user's, so there is nothing else
// to do with one.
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
	// The command takes no context of os/exec's: that Cancel would kill a process of the pane
	// user, which this daemon may not signal, and a kill that fails EPERM would leave the wait
	// with nothing to stop. WaitDelay is what the wait below gives a child of the helper's that
	// holds a pipe of os/exec's own open after the helper has exited.
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = s.environ
	cmd.WaitDelay = procgroup.WaitDelayNow()
	said := &head{bound: stderrKept}
	cmd.Stderr = said
	input, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("the %s helper's input: %w", op, err)
	}
	// The helper's output is a pipe of this call's own, rather than one os/exec makes and closes
	// in Wait: this call reads it after the wait it does not block on, and sets the deadlines
	// that end that read.
	answers, toTheDaemon, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("the %s helper's output: %w", op, err)
	}
	defer answers.Close()
	cmd.Stdout = toTheDaemon
	var once sync.Once
	closeInput := func() { once.Do(func() { _ = input.Close() }) }
	defer closeInput()
	// The context's end closes the input, which is how a helper of another user is told to stop,
	// and bounds this call's read of its output by what an orderly stop takes: a helper told to
	// stop ends the group of every child it started — the grace such a group gets between its
	// signals, and the delay after it — and answers what it was going to answer, as a run ended
	// at the request's own deadline answers that its group was ended. Nothing it writes past
	// that is read, so neither a helper that will not stop nor a process of the pane user's
	// holding its output open holds this call.
	stopWatching := context.AfterFunc(ctx, func() {
		closeInput()
		_ = answers.SetReadDeadline(time.Now().Add(procgroup.StopGraceNow() + procgroup.WaitDelayNow()))
	})
	defer stopWatching()
	if err := cmd.Start(); err != nil {
		_ = toTheDaemon.Close()
		return fmt.Errorf("start %s for the pane user %s: %w", op, s.account.Name, err)
	}
	// This end keeps no writer of the pipe, so the read ends as soon as the helper and everything
	// it started have closed theirs.
	_ = toTheDaemon.Close()
	waited := make(chan error, 1)
	var gone atomic.Bool
	go func() {
		err := cmd.Wait()
		if errors.Is(err, exec.ErrWaitDelay) {
			// The helper exited and something it started held its standard error open past the
			// delay, which os/exec then closed. That is no failure of the act: the answers came
			// on this call's own pipe, and only what the helper said on its standard error,
			// which a failed run quotes from, can have been cut short.
			err = nil
		}
		gone.Store(true)
		_ = answers.SetReadDeadline(time.Now().Add(procgroup.WaitDelayNow()))
		waited <- err
	}()

	var answerErr error
	if _, err := input.Write(append(line, '\n')); err != nil {
		answerErr = fmt.Errorf("write the %s request to the helper: %w", op, err)
		closeInput()
	}
	if replies := repliesFrom(ctx); replies != nil && answerErr == nil {
		replies.bind(input)
		defer replies.unbind()
	}
	read := bufio.NewReaderSize(answers, lineRead)
	for answerErr == nil {
		if gone.Load() && ctx.Err() == nil {
			// The helper itself has gone, and something it started holds its output open: what
			// is left of that output is read a line at a time, each read given the delay such
			// a child always gets to close a pipe and no more.
			_ = answers.SetReadDeadline(time.Now().Add(procgroup.WaitDelayNow()))
		}
		given, err := readLine(read)
		// What a read this call gave up on part-way holds no whole line of the protocol, so it
		// reaches the caller as nothing.
		switch {
		case errors.Is(err, errLongLine):
			answerErr = fmt.Errorf("the %s helper wrote a line of more than %d bytes, which this daemon does not read", op, lineBound)
		case len(given) > 0 && (err == nil || errors.Is(err, io.EOF)):
			answerErr = answer(given)
		}
		if err != nil {
			break
		}
	}
	// The caller is done with this op, however it ended: the helper is told to stop by the close
	// of its input, and is waited for no longer than whatever still holds a pipe of its own
	// gets. A helper that answered and went as its own deadline passed is a helper that ended,
	// so what the wait says outranks the end of that span wherever the two come together.
	closeInput()
	ending := time.NewTimer(procgroup.WaitDelayNow())
	defer ending.Stop()
	var waitErr error
	ended := false
	select {
	case waitErr = <-waited:
		ended = true
	case <-ending.C:
		select {
		case waitErr = <-waited:
			ended = true
		default:
		}
	}
	switch {
	case answerErr != nil:
		return answerErr
	case ended && waitErr == nil:
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("%s as the pane user %s: %w", op, s.account.Name, ctx.Err())
	case !ended:
		return fmt.Errorf("%s as the pane user %s: the helper's output ended and the helper did not", op, s.account.Name)
	}
	return fmt.Errorf("%s as the pane user %s: %w%s", op, s.account.Name, waitErr, said.firstLine())
}

// lineBound is the longest answer line this daemon reads from a helper, and lineRead how much of
// one it reads at a time. Every line is one JSON object, and the longest of them carry what a
// program the helper ran printed — a run's two streams, the boot gate's refusal — so the bound
// holds those many times over while a line past it, which a helper of the pane user's may write
// with no newline in it at all, is refused rather than held in the daemon's memory.
const (
	lineBound = 4 << 20
	lineRead  = 64 << 10
)

// errLongLine is a line past lineBound, which the read gives up on: what the helper wrote after
// it is no longer the protocol, since nothing says where the next line begins.
var errLongLine = errors.New("the helper's line is longer than this daemon reads")

// readLine reads one line of a helper's output, without its newline, and the error that ended
// the read: the end of the output, this call's own read deadline, or errLongLine. What a helper
// wrote before ending without a newline is a line.
func readLine(read *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := read.ReadSlice('\n')
		if len(line)+len(part) > lineBound {
			return bytes.TrimRight(line, "\r\n"), errLongLine
		}
		line = append(line, part...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return bytes.TrimRight(line, "\r\n"), err
		}
	}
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
