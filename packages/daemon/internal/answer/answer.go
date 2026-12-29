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

type Kind string

const (
	Answered    Kind = "answered"
	NotAnswered Kind = "not_answered"
	NeedsWork   Kind = "needs_work"
	None        Kind = "none"
)

type Fault string

const (
	AnswerSeconds Fault = "answer_seconds"
	ModelCalls    Fault = "model_calls"
	Length        Fault = "length"
	Malformed     Fault = "malformed"
	NoReply       Fault = "no_reply"
	ProviderError Fault = "provider_error"
	NoProvider    Fault = "no_provider"
	NoPrice       Fault = "no_price"
	ToolList      Fault = "tool_list"
	Unmetered     Fault = "unmetered"
	OmpFailed     Fault = "omp_failed"
	Lease         Fault = "lease"
	Ended         Fault = "ended"
)

type GH interface {
	Run(ctx context.Context, call GHCall) ghtool.Result
}

type GHCall struct {
	Seq  int
	N    int
	Args string
}

type GHTool struct {
	Answer *ghtool.Answer
	Bounds config.AnswerBounds
}

func (t GHTool) Run(ctx context.Context, call GHCall) ghtool.Result {
	return ghtool.Run(ctx, ghtool.Call{Answer: t.Answer, Seq: call.Seq, N: call.N, Args: call.Args, Bounds: t.Bounds})
}

type Dispatch interface {
	Run(ctx context.Context, call dispatchtool.Call) dispatchtool.Result
}

type WebSearch interface {
	Run(ctx context.Context, call websearch.Call) websearch.Result
}

type Agent struct {
	Role    claim.Role
	Issue   string
	Session string
	Phase   string
	GHUsage ghtool.Usage
}

type Store struct {
	SessionDir  string
	DSNFile     string
	SessionFile string
}

type Question struct {
	ID    string
	Text  string
	Asker string
	Where string
}

type Request struct {
	Agent          Agent
	Store          Store
	ChangeNote     string
	Question       Question
	MayAskNothing  bool
	Again          bool
	Earlier        []store.AnswerToolCall
	FallbackChains FallbackChains
	GH             GH
	Dispatch       Dispatch
	WebSearch      WebSearch
	Paused         func() bool
	Log            *slog.Logger
}

func (req Request) paused() bool { return req.Paused != nil && req.Paused() }

type Usage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheWriteTokens int64
	CacheReadTokens  int64
	ReasoningTokens  int64
}

func (u Usage) plus(v Usage) Usage {
	return Usage{
		InputTokens: u.InputTokens + v.InputTokens, OutputTokens: u.OutputTokens + v.OutputTokens,
		CacheWriteTokens: u.CacheWriteTokens + v.CacheWriteTokens, CacheReadTokens: u.CacheReadTokens + v.CacheReadTokens,
		ReasoningTokens: u.ReasoningTokens + v.ReasoningTokens,
	}
}

type Reply struct {
	Kind         Kind
	Text         string
	Needs        string
	Fault        Fault
	Detail       string
	Model        string
	Calls        int
	Usage        Usage
	WebSearches  int
	WebSearchUSD float64
	CostUSD      float64
}

type Config struct {
	OMP     HostOMP
	Dir     string
	Answers config.Answers
	Environ []string
	Start   procgroup.Starter
	Log     *slog.Logger
}

type Engine struct {
	omp     HostOMP
	home    string
	work    string
	answers config.Answers
	environ []string
	start   procgroup.Starter
	log     *slog.Logger
	keyDir  string
	// leaseWait, when set, bounds how long an answer waits at start once Oh My
	// Pi has said another process holds the session's lease. New leaves it 0,
	// so Oh My Pi's own wait for the lease bounds it; a test sets it.
	leaseWait time.Duration
	// leaseEngaged, when set, takes one value as leaseWait ends Oh My Pi's wait
	// for the lease, before the answer returns. New leaves it nil; a test sets
	// it to read that bound engaging without waiting for the answer, which
	// otherwise runs on to Oh My Pi's own 35 s stop.
	leaseEngaged chan<- struct{}

	configMu sync.Mutex
	mu       sync.Mutex
	running  map[string]*answering
	closed   bool
}

type answering struct {
	end  context.CancelCauseFunc
	done chan struct{}
}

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
		omp: cfg.OMP, home: filepath.Join(cfg.Dir, "home"), work: filepath.Join(cfg.Dir, "work"), keyDir: filepath.Join(cfg.Dir, "keys-cwd"),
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

func (e *Engine) agentDir() string { return filepath.Join(e.home, ".omp", "agent") }

// sawLeaseWait reports that leaseWait has read Oh My Pi's words for a held
// lease and is ending its wait. It never blocks: leaseEngaged is nil outside a
// test, and a test's channel holds the one value this sends.
func (e *Engine) sawLeaseWait() {
	if e.leaseEngaged == nil {
		return
	}
	select {
	case e.leaseEngaged <- struct{}{}:
	default:
	}
}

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
	return reply, nil
}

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
	case req.Store.DSNFile != "" && !isSessionFileKey(req.Store.SessionFile):
		return fmt.Errorf("answer: the session table key %q names no session file: its last element is no <name>.jsonl",
			req.Store.SessionFile)
	case len(req.Earlier) > 0 && !req.Again:
		return errors.New("answer: the request carries an earlier run's tool calls and is not answered again")
	}
	return nil
}

func isSessionFileKey(key string) bool {
	_, name := filepath.Split(key)
	stem, ok := strings.CutSuffix(name, ".jsonl")
	return ok && stem != ""
}

func costOf(usage Usage, price config.AnswerPrice) float64 {
	const perToken = 1e-6
	return (float64(usage.InputTokens)*price.Input + float64(usage.OutputTokens)*price.Output +
		float64(usage.CacheWriteTokens)*price.CacheWrite + float64(usage.CacheReadTokens)*price.CacheRead) * perToken
}

var errAnswerSeconds = errors.New("the answer_seconds bound")

var (
	errEnded  = errors.New("the daemon ended the answer (Engine.End)")
	errClosed = errors.New("the daemon stopped (Engine.Close)")
)

func boundedContext(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, bound, errAnswerSeconds)
}
