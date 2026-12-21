// Package answer is the daemon's answer engine: it answers one question to an agent that is not
// running, as that agent, by running the pinned Oh My Pi in RPC mode on the agent's own session
// (internal/omprpc), one process per answer, and returns the agent's reply in its form and what
// the answer cost.
//
// The process resumes the session from the store the agent uses (Store): a files store's by its
// full id among the files of the store's session directory, a database store's by the session
// table's key of the newest row of its id (Store.SessionFile). It runs with Oh My Pi's own tools,
// skills, rules, context files, extensions and language servers off, under
// OMP_SESSION_EXCLUSIVE=1, in a configuration directory of the engine's own that holds the model
// routes and settings that load no project's MCP servers, and nothing else of the engine's, with
// settings of the answer's own that carry the asking agent's configured fallback chains and
// raw merged modelRoles record, both in order (Request.FallbackChains), in an empty working
// directory, under an environment the engine builds from nothing (command.go). It starts
// on the session's own model and thinking level: the engine gives no --model, --max-cost or
// --max-time. A failed model call follows those chains as the agent's own run does, and the engine
// prices each model call at the price of the model that made it
// (run.count). The engine offers the model its tools with set_host_tools (reply, and gh, dispatch
// and web_search where the request offers each) and refuses to ask anything when get_state lists
// any other tool (tools.go); it sends one prompt, the loop's short system prompt, what changed on
// the issue and the question, opened by a line naming the question's id (prompt.go); it runs each
// tool call Oh My Pi hands it and takes the first reply in form as the answer, then aborts and
// ends the process (run.go). It keeps the answer's bounds itself: its own timer and abort for the
// answer's time, the model calls it counts from the process's events, and the per-call output
// bound written into the routes as each model's output limit. It reads and writes no Oh My Pi
// conversation in Go and makes no model call of its own; only web_search keeps its own call.
//
// A session has one writer. A process that cannot take the session's lease stops, as
// OMP_SESSION_EXCLUSIVE=1 makes it, and the answer posts nothing (Lease). The daemon ends an
// answer at once before it starts the session's agent (Engine.End), and every answer as it stops
// (Engine.Close, or the end of the context it gave Answer); such an answer posts nothing (Ended).
// A question an earlier run began and did not finish is answered again from what the session
// holds of it (restart.go): its reply when the earlier run's model made one, with no model call;
// else the turn it was in, finished, with every gh, dispatch and web_search call the daemon
// recorded of the earlier runs and what it recorded of each (recordedCallsText).
//
// The engine also checks the daemon's host (host.go): an Oh My Pi to run, of the agents' release.
package answer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatchtool"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/websearch"
)

// Kind is what the agent's reply is.
type Kind string

const (
	// Answered is an answer to the question.
	Answered Kind = "answered"
	// NotAnswered is a reply that the agent could not answer from its conversation and what its
	// tools read, with what it would need. It is also the kind of every reply with a Fault, which
	// carries no text of the agent's.
	NotAnswered Kind = "not_answered"
	// NeedsWork is a reply that the message asks for work the agent's tools cannot do, such as work
	// needing its working copy or a run of its phase; nothing starts.
	NeedsWork Kind = "needs_work"
	// None is a reply that the message asks nothing of the agent. Only a decision message, a reply
	// in a comment thread and an agent's Envoy message may get it (Request.MayAskNothing).
	None Kind = "none"
)

// Fault is why a question got no answer from the model: a bound it passed, or what was wrong. A
// reply with a Fault has Kind NotAnswered and carries no text of the model's.
type Fault string

const (
	// AnswerSeconds is the answer_seconds bound: the answer ran to its time, at which the engine's
	// own timer aborted it.
	AnswerSeconds Fault = "answer_seconds"
	// ModelCalls is the model_calls bound: the answer's last allowed model call ended with no reply
	// in form, or Oh My Pi started a model call past it. Where every call of that last call's message
	// was one Oh My Pi refused itself, Oh My Pi can start one more model request before the engine's
	// abort lands (run.handle), a request past the bound, which only a bound Oh My Pi enforces itself
	// would stop.
	ModelCalls Fault = "model_calls"
	// Length is a run whose last model call was cut at the output_tokens bound, with no reply in
	// form before it; the engine ends the answer at that call's message_end (run.handle). Oh My Pi
	// answers a tool call cut at the bound itself and starts its next model call by itself, so that
	// call's request can reach the provider before the engine's abort lands. The answer posts
	// nothing; the engine counts no model call of that request, and counts the tokens Oh My Pi
	// reports of it before its answer to the abort (run.afterAbort). Where the cut call was the last
	// allowed one, that request is past the bound, which only a bound Oh My Pi enforces itself would
	// stop.
	Length Fault = "length"
	// Malformed is a run that ended after a reply out of form and before any reply in form. On the
	// last allowed model call, a reply call that reaches the engine out of form is left pending, so
	// Oh My Pi makes no further model request; a reply call Oh My Pi refused itself, for arguments it
	// cannot read as a JSON object, ends it too (run.refusedReply), and where no other call of the
	// turn is left pending, the engine having answered it with its last-call refusal or the turn
	// holding none, Oh My Pi then starts its next model call by itself, so that call's request can
	// reach the provider before the engine's abort lands. The answer posts nothing; the engine counts
	// no model call of that request, and counts the tokens Oh My Pi reports of it before its answer
	// to the abort. That request is past the bound, which only a bound Oh My Pi enforces itself would
	// stop.
	Malformed Fault = "malformed"
	// NoReply is a run that ended with no reply call at all.
	NoReply Fault = "no_reply"
	// ProviderError is a run that ended on a model call that failed: at the prompt's result
	// (prompt_result's error), once Oh My Pi has made the tries again it makes of a failure it holds
	// transient and the moves to the next model of the request's fallback chains
	// (Request.FallbackChains), each a model call the bounds count, or at the failed call's
	// message_end on the answer's last allowed model call (run.handle), whatever calls it completed,
	// a reply call among them, which Oh My Pi answers itself as not run and which is no reply out of
	// form (run.refusedReply). There Oh My Pi can start its try again, or its call on the next model
	// of a chain, before the engine's abort lands, a request past the bound, which only a bound Oh My
	// Pi enforces itself would stop: the answer posts nothing, the engine counts no model call of
	// that request, and counts the tokens Oh My Pi reports of it before its answer to the abort. A
	// model call whose provider's key command printed no key (keyCommand) is one, and so is a call
	// the provider refuses where the request carries no chain to move to.
	ProviderError Fault = "provider_error"
	// NoProvider is a session whose model is on a provider answers.providers does not name, or whose
	// route the engine could not bound (its output limit is not output_tokens); no prompt is sent.
	NoProvider Fault = "no_provider"
	// NoPrice is a model answers.prices does not price, which leaves the answer's cost unknown: the
	// session's model, read before any prompt is sent (run.checkModel), which ends the answer with no
	// model call; the model a model call names, at its message_start, where Oh My Pi starts a call on
	// the next model of a fallback chain, or at its message_end, where it names another model than
	// its start did (run.handle); or the model of a call of the `auto` thinking classifier
	// (run.countJudge). The answer posts nothing.
	NoPrice Fault = "no_price"
	// ToolList is a process whose tools, as get_state lists them, are not exactly the ones the
	// engine offered, such as one an extension or an MCP server in the configuration directory
	// added; no prompt is sent.
	ToolList Fault = "tool_list"
	// Unmetered is a run every model call of which reported zero tokens: the answer cannot be priced
	// and would cost the project's daily bound nothing, so its reply is dropped.
	Unmetered Fault = "unmetered"
	// OmpFailed is an Oh My Pi process that could not start, exited before the answer ended, or
	// refused a command the engine sent.
	OmpFailed Fault = "omp_failed"
	// Lease is an Oh My Pi process that stopped because another process writes the session: one
	// held the session's lease when this one opened it, past the wait Oh My Pi gives a holder that
	// is ending, or one changed the session's file meanwhile. Under OMP_SESSION_EXCLUSIVE=1 it wrote
	// nothing more and exited, so the session keeps its id and holds nothing of this answer. The
	// daemon posts nothing for it, not even its own reply: the other writer is most likely the
	// agent itself, running again.
	Lease Fault = "lease"
	// Ended is an answer the daemon ended: before it starts the session's agent (Engine.End), or as
	// it stops (Engine.Close, or the end of the context it gave Answer). Its process was aborted and
	// ended; the daemon posts nothing for it, not even its own reply: the question goes to the agent
	// it starts, or to its own next run, which answers it again (Request.Again).
	Ended Fault = "ended"
	// RunnerExitUnknown means the daemon has no post-Wait evidence for the remote child.
	RunnerExitUnknown Fault = "runner_exit_unknown"
)

// ErrRunnerExitUnknown keeps this claim stopped and sends its question to the controller.
var ErrRunnerExitUnknown = errors.New("the answer runner did not prove its Oh My Pi child exited")

// GH runs one gh call the model makes (GHCall). The daemon's is GHTool.
type GH interface {
	Run(ctx context.Context, call GHCall) ghtool.Result
}

// GHCall is one gh call the model makes in an answer: its seq among the answer's calls of every
// tool, from 1, which its record is kept under; its number among the answer's gh calls alone, from
// 1, an earlier run's counted; and its arguments, a JSON array of strings, gh's arguments without
// `gh`.
type GHCall struct {
	Seq  int
	N    int
	Args string
}

// GHTool is the gh tool as the daemon gives it: ghtool.Run, on the answer's gh environment
// (ghtool.Open's) with the answers' bounds, which refuses a gh call past the gh_calls bound.
type GHTool struct {
	Answer *ghtool.Answer
	Bounds config.AnswerBounds
}

// Run runs call with ghtool.Run.
func (t GHTool) Run(ctx context.Context, call GHCall) ghtool.Result {
	return ghtool.Run(ctx, ghtool.Call{Answer: t.Answer, Seq: call.Seq, N: call.N, Args: call.Args, Bounds: t.Bounds})
}

// Dispatch runs one dispatch call the model makes (dispatchtool.Call). The daemon's is the
// answer's *dispatchtool.Answer, which refuses a dispatch call past the gh_calls bound.
type Dispatch interface {
	Run(ctx context.Context, call dispatchtool.Call) dispatchtool.Result
}

// WebSearch runs one web_search call the model makes (websearch.Call) and answers what the model
// reads of it and what it cost. The daemon's is the answer's *websearch.Answer, which refuses a
// search past websearch.MaxSearches.
type WebSearch interface {
	Run(ctx context.Context, call websearch.Call) websearch.Result
}

// Agent is the stopped agent that answers: its role, its issue, its session's full id and the
// phase the daemon has it in; and GHUsage, how it calls the gh tool (its issue's repository and,
// where the daemon's record holds one, the issue's pull request), which the gh tool's description
// and the system prompt name in the words the tool's own refusals use.
type Agent struct {
	// Token names the exact claim, including a numbered agent, independently of its base Role.
	Token   claim.Token
	Role    claim.Role
	Issue   string
	Session string
	Phase   string
	GHUsage ghtool.Usage
}

// Store is where the agent's session lives, the store the agent itself uses: exactly one of
// SessionDir, the files store's session directory the agent's Oh My Pi writes its session files
// in, and DSNFile, the file holding the session database's connection URL. A database store also
// names SessionFile, the session table's key the session is resumed from: the path of the newest
// row of the session's id, as ompsessions.FindByID finds it, whose last element ends in
// `_<the session's id>.jsonl`. That row lies in the folder of the agent's own working directory,
// never of the answer's (Engine.workDir), so the answer's Oh My Pi is handed the key itself
// (Engine.process). The key is absolute, as Oh My Pi resolves a relative `--resume=` path against
// its own working directory, the answer's empty one, where no row lies (Request.validate). A files
// store names no SessionFile.
type Store struct {
	SessionDir  string
	DSNFile     string
	SessionFile string
}

// Question is what the agent is asked: its id (which the log line names), its text, who asked and
// where.
type Question struct {
	ID    string
	Text  string
	Asker string
	Where string
}

// Request is one question to answer.
type Request struct {
	Agent Agent
	Store Store
	// ChangeNote is what has changed on the agent's issue since it stopped (its Dispatch status,
	// its phase, its pull request's state and head), as the daemon writes it.
	ChangeNote string
	Question   Question
	// MayAskNothing is a decision message, a reply in a comment thread or an agent's Envoy message,
	// which may carry a question or not: only then may the agent reply None.
	MayAskNothing bool
	// Again has the engine read, before anything is asked of the model, what the session holds of
	// the question from earlier runs (the restart read, restart.go): the reply an earlier run's
	// model made, which answers with no model call, else the turn a run was cut off in, which the
	// model finishes. The loop sets it on every answer, reading the session first each time, since
	// the question's row alone does not say whether a run began it; the read finds nothing of a
	// question no run began, which is then asked as a first question is.
	Again bool
	// Earlier are the tool calls the earlier runs of this question already made (Again), in seq
	// order, each with its tool and its result as the daemon recorded them. New calls are numbered
	// after them, and each tool's bound counts its own among them; the next prompt gives the model
	// every one of them, with what the daemon recorded of it (recordedCallsText).
	Earlier []store.AnswerToolCall
	// FallbackChains are the asking agent's configured retry.fallbackChains and raw merged
	// modelRoles record, as omp config list --json prints both from one settings snapshot,
	// parsed by ParseFallbackChains from two ordered JSON objects. A chain key is a role, model
	// selector (`<provider>/<model>`) or provider wildcard (`<provider>/*`); its values are the
	// fallback selectors. The engine writes both objects into the answer's own settings in key
	// order, each role entry unchanged, null included (settings). The answering Oh My Pi
	// normalizes roles (Settings.getModelRoles and modelRoleValueFromUnknown in config/settings.ts
	// at the pin): it keeps a string, joins an all-string array with commas and drops other values.
	// A dropped value still replaces the same project-layer key below the answer's overlay, as
	// in the agent's run. Oh My Pi expands default chains onto assigned roles without their own
	// chain (getRetryFallbackChains in session/retry-fallback-chains.ts at the pin). Callers need
	// not expand chains or normalize roles in Go. Each chain keeps its selector order.
	// The engine's judge assignment replaces the request's, and judge's chain stays empty.
	// The answer starts on the session's recorded model. The daemon's wiring fills these objects
	// at each question from one read by the pinned Oh My Pi under the asking agent's whole
	// PI_CONFIG_FILES (internal/daemon's answerWithChains). The zero value carries neither. A
	// project chain whose key the overlay does not name can still apply when Oh My Pi resumes into
	// the agent's working copy; with no applicable chain, a refused call ends the answer
	// (ProviderError).
	FallbackChains FallbackChains
	// GH runs the gh tool's calls.
	GH GH
	// Dispatch runs the dispatch tool's calls; nil is a daemon that found no dispatch command,
	// whose model is offered no dispatch tool.
	Dispatch Dispatch
	// WebSearch runs the web_search tool's calls; nil is a daemon whose answers configures no
	// web_search tool (config.Answers.WebSearchOff), whose model is offered none.
	WebSearch WebSearch
	// Paused says whether the project is paused; nil is never paused. It is read before each gh
	// and dispatch call: while the project is paused a call that writes does not run, and answers
	// a refusal naming the pause (pausedRefusal). The system prompt says the project is paused when
	// it is as the answer starts.
	Paused func() bool
	// Log takes the answer's `answers: answered` line and the engine's warnings; the engine's own
	// logger when nil.
	Log *slog.Logger
}

// paused is whether req's project is paused (Request.Paused).
func (req Request) paused() bool { return req.Paused != nil && req.Paused() }

// Usage is what an answer's model calls used, summed from each assistant message the process
// wrote and each call of the `auto` thinking classifier it recorded: input read fresh, output,
// input written to and read from the provider's cache, and the reasoning tokens among the output
// where the provider counts them apart.
type Usage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheWriteTokens int64
	CacheReadTokens  int64
	ReasoningTokens  int64
}

// plus is u with v added.
func (u Usage) plus(v Usage) Usage {
	return Usage{
		InputTokens: u.InputTokens + v.InputTokens, OutputTokens: u.OutputTokens + v.OutputTokens,
		CacheWriteTokens: u.CacheWriteTokens + v.CacheWriteTokens, CacheReadTokens: u.CacheReadTokens + v.CacheReadTokens,
		ReasoningTokens: u.ReasoningTokens + v.ReasoningTokens,
	}
}

// Reply is the agent's reply to a question and what it cost.
type Reply struct {
	// Kind, Text and Needs are the agent's reply in its form: Needs is what the agent would need,
	// for NotAnswered and NeedsWork. A reply with a Fault has Kind NotAnswered and no text.
	Kind  Kind
	Text  string
	Needs string
	// Fault is why the model gave no answer, "" when it replied in the form; Detail says more (the
	// provider's error, the reply's refusal, the process's stderr), for the daemon's log.
	Fault  Fault
	Detail string
	// Model is the session's model, `<provider>/<model>`, as answers.prices keys it, which the answer
	// starts on; "" where the answer ended before get_state named it.
	Model string
	// Calls is how many model calls the answer made, its assistant messages, on any model; Usage
	// their tokens summed with those of the calls the `auto` thinking classifier made for its prompt
	// (run.judge); WebSearches the searches its web_search calls made and WebSearchUSD what those
	// cost; and CostUSD every cost: each model call's at the answers.prices price of the model that
	// made it (run.count), the classifier's at its model's, and the web searches'.
	Calls        int
	Usage        Usage
	WebSearches  int
	WebSearchUSD float64
	CostUSD      float64
}

// Config is what the engine runs with. OMP is the host's Oh My Pi (CheckHost or ReadHostOMP). Dir
// is the engine's own directory, absolute, which it keeps between answers: its home, under which
// the routes, the settings and Oh My Pi's own caches live, the empty working directory of each
// answer with the answer's own settings file beside it, and the empty directory every provider's
// key command runs in (keyCommand). Answers is the `answers` block, of which the engine reads
// RoutesFile, Providers, Prices and Bounds. Environ is the daemon's environment (os.Environ()
// form), of which an answer's Oh My Pi gets the few names command.go lists; nil is this process's
// own. Start is the start the daemon's children run under (procgroup.Starter). Log takes the
// engine's lines; slog.Default() when nil.
type Config struct {
	OMP     HostOMP
	Dir     string
	Answers config.Answers
	Environ []string
	Start   procgroup.Starter
	Log     *slog.Logger
}

// Engine answers questions, one Oh My Pi process per answer. It is safe for concurrent use.
type Engine struct {
	omp     HostOMP
	home    string
	work    string
	answers config.Answers
	environ []string
	start   procgroup.Starter
	log     *slog.Logger
	// keyDir is the empty directory every provider's key command runs in (keyCommand), kept between
	// answers; the engine writes nothing into it.
	keyDir string

	// configMu holds one write of the configuration directory at a time.
	configMu sync.Mutex
	// mu guards running, the answer running now on each session, so one session has one answer at
	// a time, and closed, set once Close began, after which no answer starts.
	mu      sync.Mutex
	running map[string]*answering
	closed  bool
}

// answering is one answer running: end ends it, with its cause (errEnded, errClosed), and done is
// closed once it has returned, its process reaped.
type answering struct {
	end  context.CancelCauseFunc
	done chan struct{}
}

// New builds the engine: it checks cfg, makes its directory's home, work and key directories
// (0700), and writes its configuration directory (Engine.writeConfiguration). It refuses a
// configuration it could not answer with.
func New(cfg Config) (*Engine, error) {
	switch {
	case cfg.OMP.Invocation == "":
		return nil, errors.New("answer: the engine has no Oh My Pi to run (CheckHost)")
	case !filepath.IsAbs(cfg.Dir):
		return nil, fmt.Errorf("answer: the engine's directory %q is not absolute", cfg.Dir)
	case cfg.Start == nil:
		return nil, errors.New("answer: the engine names no start")
	case cfg.Answers.RoutesFile == "":
		return nil, errors.New("answer: answers names no routes_file")
	case len(cfg.Answers.Providers) == 0:
		return nil, errors.New("answer: answers names no provider")
	case cfg.Answers.Bounds.Answer <= 0 || cfg.Answers.Bounds.ModelCalls <= 0 || cfg.Answers.Bounds.OutputTokens <= 0:
		return nil, errors.New("answer: answers has no answer_seconds, model_calls or output_tokens bound")
	}
	e := &Engine{
		omp: cfg.OMP, home: filepath.Join(cfg.Dir, "home"), work: WorkDirectory(cfg.Dir), keyDir: filepath.Join(cfg.Dir, "keys-cwd"),
		answers: cfg.Answers, environ: cfg.Environ, start: cfg.Start, log: cfg.Log, running: map[string]*answering{},
	}
	if e.log == nil {
		e.log = slog.Default()
	}
	if e.environ == nil {
		e.environ = os.Environ()
	}
	for _, dir := range []string{cfg.Dir, e.home, e.agentDir(), e.work, e.keyDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("answer: %w", err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, fmt.Errorf("answer: %w", err)
		}
	}
	if err := e.writeConfiguration(); err != nil {
		return nil, err
	}
	return e, nil
}

// WorkDirectory is the work directory of the engine whose directory is dir (Config.Dir), in which
// the engine makes each answer's working directory (Engine.workDir).
func WorkDirectory(dir string) string { return filepath.Join(dir, "work") }

// agentDir is Oh My Pi's agent directory under the engine's home, which holds the routes and the
// settings.
func (e *Engine) agentDir() string { return filepath.Join(e.home, ".omp", "agent") }

// Answer answers req's question. Every outcome the question has is a Reply: an answer, the agent's
// reply that it cannot answer, or no answer with its Fault, which carries no text of the model's;
// one the daemon ended, by End, by Close or by ending ctx, is Ended. The error is for a request
// the engine cannot run at all: no question, no gh tool, no session, a store it cannot name, a
// session another answer is running on, or an engine that is closed.
func (e *Engine) Answer(ctx context.Context, req Request) (Reply, error) {
	if err := req.validate(); err != nil {
		return Reply{}, err
	}
	log := req.Log
	if log == nil {
		log = e.log
	}
	ctx, running, err := e.claim(ctx, req.Agent.Session)
	if err != nil {
		return Reply{}, err
	}
	defer e.release(req.Agent.Session, running)
	r := &run{e: e, req: req, log: log}
	reply := r.answer(ctx)
	if reply.Fault != "" {
		reply.Kind, reply.Text, reply.Needs = NotAnswered, "", ""
	}
	attrs := []any{
		"question", req.Question.ID, "issue", req.Agent.Issue, "role", req.Agent.Role, "session", req.Agent.Session,
		"again", req.Again, "model", reply.Model, "kind", reply.Kind, "fault", reply.Fault, "calls", reply.Calls,
		"inputTokens", reply.Usage.InputTokens, "outputTokens", reply.Usage.OutputTokens,
		"cacheWriteTokens", reply.Usage.CacheWriteTokens, "cacheReadTokens", reply.Usage.CacheReadTokens,
		"reasoningTokens", reply.Usage.ReasoningTokens, "webSearches", reply.WebSearches, "webSearchUSD", reply.WebSearchUSD,
		"costUSD", reply.CostUSD,
	}
	if reply.Detail != "" {
		attrs = append(attrs, "detail", reply.Detail)
	}
	log.Info("answers: answered", attrs...)
	if reply.Fault == RunnerExitUnknown {
		return reply, fmt.Errorf("%w: %s", ErrRunnerExitUnknown, reply.Detail)
	}
	return reply, nil
}

// End cancels the answer running on session and waits for its outcome. This joins the local
// process; the answer reports a missing remote exit to the daemon's launch gate separately.
// End says whether an answer was running.
func (e *Engine) End(session string) bool {
	e.mu.Lock()
	running := e.running[session]
	e.mu.Unlock()
	if running == nil {
		return false
	}
	running.end(errEnded)
	<-running.done
	return true
}

// Close ends every answer running, as End ends one, with errClosed, and returns once each has
// returned, its process reaped. No answer starts after it: Answer refuses one. The daemon calls it
// as it stops.
func (e *Engine) Close() {
	e.mu.Lock()
	e.closed = true
	running := slices.Collect(maps.Values(e.running))
	e.mu.Unlock()
	for _, answer := range running {
		answer.end(errClosed)
	}
	for _, answer := range running {
		<-answer.done
	}
}

// claim marks session as answered now, under a context of ctx's that End and Close end, refusing a
// session another answer is running on (one session has one writer) and any answer once the
// engine is closed.
func (e *Engine) claim(ctx context.Context, session string) (context.Context, *answering, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case e.closed:
		return nil, nil, errors.New("answer: the engine is closed")
	case e.running[session] != nil:
		return nil, nil, fmt.Errorf("answer: session %s is being answered already", session)
	}
	ctx, end := context.WithCancelCause(ctx)
	running := &answering{end: end, done: make(chan struct{})}
	e.running[session] = running
	return ctx, running, nil
}

// release ends session's claim, running, and tells End and Close it has returned.
func (e *Engine) release(session string, running *answering) {
	running.end(nil)
	e.mu.Lock()
	delete(e.running, session)
	e.mu.Unlock()
	close(running.done)
}

func (req Request) validate() error {
	switch {
	case req.Question.ID == "" || strings.TrimSpace(req.Question.Text) == "":
		return errors.New("answer: the request names no question")
	case strings.TrimSpace(req.Agent.Session) == "":
		return errors.New("answer: the request names no session")
	case req.GH == nil:
		return errors.New("answer: the request has no gh tool")
	case req.Agent.GHUsage.Repository.IsZero():
		return errors.New("answer: the request names no repository for the gh tool to call on")
	case (req.Store.SessionDir == "") == (req.Store.DSNFile == ""):
		return errors.New("answer: the request names not exactly one of a session directory and a DSN file")
	case req.Store.SessionDir != "" && !filepath.IsAbs(req.Store.SessionDir):
		return fmt.Errorf("answer: the session directory %q is not absolute", req.Store.SessionDir)
	case req.Store.DSNFile != "" && !filepath.IsAbs(req.Store.DSNFile):
		return fmt.Errorf("answer: the DSN file %q is not absolute", req.Store.DSNFile)
	case req.Store.SessionDir != "" && req.Store.SessionFile != "":
		return fmt.Errorf("answer: the request names the session table key %q under a files store", req.Store.SessionFile)
	case req.Store.DSNFile != "" && req.Store.SessionFile == "":
		return errors.New("answer: the request names a DSN file and no session table key to resume")
	case req.Store.DSNFile != "" && !filepath.IsAbs(req.Store.SessionFile):
		return fmt.Errorf("answer: the session table key %q is not absolute", req.Store.SessionFile)
	case req.Store.DSNFile != "" && !rowOf(req.Store.SessionFile, req.Agent.Session):
		return fmt.Errorf("answer: the session table key %q is no row of session %s: its last element does not end in _%s.jsonl",
			req.Store.SessionFile, req.Agent.Session, req.Agent.Session)
	case len(req.Earlier) > 0 && !req.Again:
		return errors.New("answer: the request carries an earlier run's tool calls and is not answered again")
	}
	return nil
}

// rowOf is whether key, a session table's key, is a row of the session id session: its last
// element, what follows its last `/`, ends in `_<session>.jsonl`, the suffix ompsessions.FindByID
// matches. A key ending in a `/`, whose last element is empty, is none, nor is a subagent's file
// under the session's own (`<…>_<session>/0-scout.jsonl`).
func rowOf(key, session string) bool {
	_, name := filepath.Split(key)
	return strings.HasSuffix(name, "_"+session+".jsonl")
}

// costOf is usage's USD at price, each USD per million tokens.
func costOf(usage Usage, price config.AnswerPrice) float64 {
	const perToken = 1e-6
	return (float64(usage.InputTokens)*price.Input + float64(usage.OutputTokens)*price.Output +
		float64(usage.CacheWriteTokens)*price.CacheWrite + float64(usage.CacheReadTokens)*price.CacheRead) * perToken
}

// errAnswerSeconds is the cause the answer's own timer ends its context with.
var errAnswerSeconds = errors.New("the answer_seconds bound")

// The causes the daemon ends an answer's context with: End's and Close's.
var (
	errEnded  = errors.New("the daemon ended the answer (Engine.End)")
	errClosed = errors.New("the daemon stopped (Engine.Close)")
)

// boundedContext is ctx ended at the answer's time bound by the engine's own timer, whose end's
// cause is errAnswerSeconds.
func boundedContext(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, bound, errAnswerSeconds)
}
