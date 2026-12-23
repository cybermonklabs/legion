package paneuser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// The protocol between the daemon and `legion worker-shim host`: the request the daemon writes on
// a helper's standard input, each op's own request and answer, the lines an act writes and the
// daemon's replies to its questions. The switch (switch.go) runs a helper and frames its lines;
// what those lines hold is written here.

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
	// zero for none. It is the op's bound or the deadline of the context the daemon called Host
	// with, whichever comes first (WithBound), so a helper outlives neither its op nor the daemon
	// that asked for it.
	Deadline time.Time `json:"deadline"`
	// Body is the op's own request, as that op's own type: a CanReadRequest, a RunRequest, or
	// nothing at all for an op that asks for one thing (self-test).
	Body json.RawMessage `json:"body,omitempty"`
}

// EndRequest is the end op (OpEnd): the session of the helper to end, which is the pid of the
// process the daemon started for that helper's op — sudo, or the helper itself where a switch has
// no sudo — and which leads a session of its own (Host). The daemon has not reaped that process
// when it asks, so no other session holds the id.
type EndRequest struct {
	Session int `json:"session"`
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
	// CleanEnv runs with only the variables the caller supplied.
	CleanEnv bool `json:"clean_env,omitempty"`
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
// workspace of its own host as the pane user: internal/workspace's Provision and Remove, the read
// of why a workspace needs provisioning (Unprovisioned), which a launch makes before it starts a
// pane, and the preparation of the two commits a reviewer's launch reads in the issue's shared
// clone, which every reviewer launch makes (PrepareReviewObjects).
const (
	ActProvision     = "provision"
	ActRemove        = "remove"
	ActRemoveIssue   = "remove-issue"
	ActState         = "state"
	ActPrepareReview = "prepare-review"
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
// GitBase is the deployment's git base URL, empty for GitHub, and GitCA its public certificate
// bundle, empty for the system's trust. The daemon reads the bundle: the pane user may not read
// its original file. The helper writes a private copy for this act, and uses the workspace
// package's GitOrigin for the base and its scoped trust.
//
// A review preparation names the workspace the daemon located (Workspace), whose shared clone's
// object store takes the commits, its own two, Base and Head, the commits the reviewer's launch
// reads, and OriginURL, the repository a commit the shared clone lacks is fetched from,
// whose one-shot credential is made under CredentialDir as a provision's is; its one tool is the
// compiled git the reviewer reads with.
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
	Base             string            `json:"base,omitempty"`
	Head             string            `json:"head,omitempty"`
	OriginURL        string            `json:"origin_url,omitempty"`
	GitBase          string            `json:"git_base,omitempty"`
	GitCA            string            `json:"git_ca,omitempty"`
	Checkout         *SessionCheckout  `json:"checkout,omitempty"`
}

type SessionCheckout struct {
	Ref       string `json:"ref"`
	Commit    string `json:"commit,omitempty"`
	Base      string `json:"base,omitempty"`
	CopyKey   string `json:"copy_key,omitempty"`
	RequestID string `json:"request_id"`
}

type CheckoutResult struct {
	Head string `json:"head"`
	Base string `json:"base,omitempty"`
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
// (`slow_command_timeout_seconds`), Attempts the attempts the load probe makes before a transient
// failure fails it — one in every run the daemon sends, the boot's and each launch's, which waits
// nothing out (internal/daemon's verifyBeforeLaunch), and zero for no limit, which waits every
// such failure out (bootprobe.Daemon) — Contract the daemon API version the plugin must
// declare, and RoleReferences the task agents and skills the role prompts name, as
// promptrefs.Names encodes them.
//
// Every probe the helper runs reads /dev/null: a launch prefix that would ask for something at
// a terminal is answered by nobody — the helper's own input carries this request and the
// daemon's replies — so such a prefix fails its attempt with its own words inside the gate's
// budget, and the gate refuses rather than holds.
type GateRequest struct {
	Env            map[string]string `json:"env"`
	WorkDir        string            `json:"work_dir"`
	Invocation     string            `json:"invocation"`
	Prefix         []string          `json:"prefix,omitempty"`
	Timeout        time.Duration     `json:"timeout"`
	Attempts       int               `json:"attempts,omitempty"`
	Contract       int               `json:"contract"`
	RoleReferences string            `json:"role_references,omitempty"`
}

// WarmCodegraphRequest is the warm-codegraph op: the workspace whose codegraph index is built,
// which the pane user owns, and the directory the detached build's log file is written in,
// `<state_dir>/panes`. Both are absolute paths. The build outlives the helper, so its output can
// go to no pipe of the helper's, which closes when the helper exits.
//
// Repairer names the daemon process that asked, one word of letters and digits that is the same
// for every request of that process (internal/daemon's paneUserActs.WarmCodegraphIndex): each
// build runs in a process of its own, whose own guard on repairing an index that is not current
// (internal/workspace's indexed) holds nothing, so the build keeps that guard for the daemon it
// names, on the workspace's disk (workspace.WarmCodegraphIndexNow). It is no secret.
type WarmCodegraphRequest struct {
	Dir      string `json:"dir"`
	LogDir   string `json:"log_dir"`
	Repairer string `json:"repairer,omitempty"`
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
// daemon resolved: the pane's own, and, for a deployment that names no pane user, the one under
// `<state_dir>/home/.local/share/omp`). A request names exactly one of Recorded and ID.
//
// DirsOnly holds the search to Dirs: neither a recorded path nor its own sessions directory,
// which the search adds itself, is read. The daemon sets it for a recorded path standing under
// none of the directories the pane keeps its own data in (runtime.UnderPaneData), which the
// claim recorded before the deployment named a pane user: that path's own sessions directory is
// then one of the daemon's, and the daemon has already judged the file itself, carrying it over
// where its own rule allows and refusing it where it does not. So the pane user searches only
// its own directories, and a directory it may not read is never a search result.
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
	// LineClone is one shared clone the configure-credential act rewrote, and LinePassed one
	// entry below the shared clones that act passed over without configuring it, with why
	// (ActLine.Error): a symlink, a file, a directory that is no clone, a name that is no
	// repository's, or a clone git could not configure; or the shared clones' root itself, where
	// the act could not read its names (SharedClones).
	LineClone  = "clone"
	LinePassed = "passed"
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
	// Text is what a log, step, clone or passed line carries: the line the act logged, the name
	// of the step it began, the clone it rewrote, or the entry it passed over.
	Text string `json:"text,omitempty"`
	// Workspace is the workspace a finished provision made, Reason why a workspace needs
	// provisioning ("" where it needs none), and Path the file a carry-session act wrote: the
	// answer of the act the request named, on its done line.
	Workspace WorkspaceAt `json:"workspace,omitempty"`
	Reason    string      `json:"reason,omitempty"`
	Path      string      `json:"path,omitempty"`
	// Error is why the act failed, on its done line, and "" where it did not, and why the entry
	// of a passed line was passed over. It is the act's own words, which the daemon gives back to
	// its caller or logs.
	Error            string          `json:"error,omitempty"`
	Checkout         *CheckoutResult `json:"checkout,omitempty"`
	CheckoutMismatch bool            `json:"checkout_mismatch,omitempty"`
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
