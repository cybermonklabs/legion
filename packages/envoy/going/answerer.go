package going

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

const answerOutputTokens = 4096

const answerStreamLimit = 4 << 20

const answerAskAgain = 1

var finalSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "answer": {
      "type": "string",
      "description": "The answer to the question, in the words and with the links the rules ask for."
    },
    "block": {
      "type": "object",
      "description": "One block drawn beside the answer, or kind none for an answer that needs none.",
      "properties": {
        "kind": {
          "type": "string",
          "enum": ["chart", "progress", "table", "issue_list", "agent_status", "metric", "timeline", "none"],
          "description": "The kind of block, or none."
        },
        "title": {"type": "string", "description": "The block's title, or empty for none."},
        "spec": {"type": "string", "description": "The block's specification as JSON text, or empty for none."}
      },
      "required": ["kind", "title", "spec"],
      "additionalProperties": false
    }
  },
  "required": ["answer", "block"],
  "additionalProperties": false
}`)

// What a run's answer call came to, as Outcome.StructuredOutput says it.
const (
	// StructuredOutputAccepted is an answer that came as the Final object.
	StructuredOutputAccepted = "accepted"
	// StructuredOutputRefused is an answer that came as prose: the service refused the
	// structured request with a 400, answered something that did not fit it, or had refused
	// one before, so this run did not ask.
	StructuredOutputRefused = "refused"
)

// Final is the answer as the structured reply wrote it: the answer's text and the block drawn
// beside it.
type Final struct {
	Answer string     `json:"answer"`
	Block  FinalBlock `json:"block"`
}

// FinalBlock is a structured reply's block: its kind, BlockNone for none, its title and its
// spec, the spec as the JSON text the model wrote.
type FinalBlock struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Spec  string `json:"spec"`
}

// Outcome is what a run's answer came to beyond the frames it streamed.
type Outcome struct {
	StructuredOutput     string
	Final                *Final
	ModelCalls, Searches int
	FirstCall            agentloop.Usage
	SeedBodyChars        []int
}

// Answerer answers one question from what Dispatch holds. It is built once at boot from the
// settings and used by every request, with one share of the process's modelpace limiter and
// one account of structured output.
type Answerer struct {
	model    agentloop.Model
	pacer    *modelpace.Caller
	loop     func(context.Context, agentloop.Request) (agentloop.Result, error)
	askAgain int

	formatRefused  atomic.Bool
	formatAccepted atomic.Bool
}

// AnswererConfig configures an Answerer.
type AnswererConfig struct {
	Model agentloop.Model
	Pace  *modelpace.Caller
	Loop  func(context.Context, agentloop.Request) (agentloop.Result, error)
}

// NewAnswerer checks cfg's shape and returns an Answerer. It makes no call, so a model service
// that is down at boot never refuses boot.
func NewAnswerer(cfg AnswererConfig) (*Answerer, error) {
	switch {
	case cfg.Model.ID == "":
		return nil, errors.New("going: an answerer needs a model")
	case cfg.Model.Endpoint.BaseURL == "":
		return nil, errors.New("going: an answerer needs its model's endpoint")
	case cfg.Model.Endpoint.Token == nil:
		return nil, errors.New("going: an answerer needs its endpoint's credential")
	}
	loop := cfg.Loop
	if loop == nil {
		loop = agentloop.Run
	}
	return &Answerer{model: cfg.Model, pacer: cfg.Pace, loop: loop, askAgain: answerAskAgain}, nil
}

// Blocks reports whether this process's model answers with blocks: blocks once a structured reply
// was accepted, not once the service refused a structured request with a 400, and known false
// while neither has happened. A refusal outweighs an acceptance, since after it no run asks.
func (a *Answerer) Blocks() (blocks, known bool) {
	switch {
	case a.formatRefused.Load():
		return false, true
	case a.formatAccepted.Load():
		return true, true
	}
	return false, false
}

// Body is one hit's text as the model is given it: Passage, the hit's own text that search matched,
// cut to contracts.GoingHitRuneMax runes and spent against the run's one rune budget of
// contracts.GoingRequestRuneMax (answerRun.search); and Fields, an issue hit's line of fields (its
// status, assignee, open children, claim holder and pull requests), which stands apart from both.
// So a field cannot push a passage past its cap, and an issue past the budget still carries its
// fields.
type Body struct {
	Passage string
	Fields  string
}

// Request is one question and the reads the answerer makes through its caller, which is what
// lets this package stay outside internal/ while the reads live in the API package. Search and
// Bodies are required; a nil Named joins no issue the words name.
type Request struct {
	Words     string
	Page      string
	Search    func(ctx context.Context, q string) ([]Hit, error)
	Bodies    func(ctx context.Context, hits []Hit) (map[string]Body, error)
	Named     func(ctx context.Context, keys []string) ([]Hit, error)
	OnOutcome func(Outcome) error
	OnUsage   func(agentloop.Usage)
}

// Run answers Words, emitting the stream's events in order with exactly one terminal event last.
// The error it returns is emit's or OnOutcome's alone: everything else that fails is an event.
//
// A run asks for the Final object first, and its text frames are the answer property's growth
// across the object's partial snapshots, for every kind of question, but for an answer withheld
// keeps, which reaches the reader whole once its reply is accepted (answerRun.withheld). The
// check reads a reply whole as its stream ends (answerRun.check). A reply it refuses is asked for
// once more, once a run at most (answerAskAgain), with one sentence that says everything the
// check refused: where some of the refused reply's answer had already streamed, a replace frame
// voids it first and the answer starts again (answerRun.replace). agentloop returns the reply to
// that ask without the check, as it returns any last reply the run has no ask or no model call
// left to ask again for, so once it has returned the server holds such a reply to rules of its
// own (answerRun.lastRules): a number or chart the seed does not back is refused. A reply that
// passes is the answer the stream carries and OnOutcome is told. A reply one of them refuses is not: a
// replace frame voids what streamed of it, the answer is the server's own sentence
// (uncheckedAnswer), which streams after that frame as an answer's text does, and the run ends as
// answered, with that sentence as the answer OnOutcome is told, beside no block. A replace frame
// likewise voids the answer an earlier model call of the run wrote beside a read it called, where
// a later call's answer goes back on it (beginAgain), so the stream carries the answer the run
// accepts and never words the model left behind. A service that refuses that request with a 400,
// or answers it with a reply that does not fit the schema, is asked the same again for prose,
// whose text frames are the prose itself; the run then has no block, and reports the refusal.
// Where that refusal came on the run's last model call, no call is left to ask for prose with,
// and the run ends ANSWER_FAILED, as it does where the service refuses the prose call too. But
// once the check refused a reply and the run asked the model again, such a 400 or such a reply
// ends the run as a reply the server's own rules refuse does, with the server's sentence beside
// no block after a replace frame where some of that reply had streamed: prose runs with no check
// and no rule of a last reply, so the run asks for none (Answerer.refusedAgain). Where agentloop
// waits out a 429 before it makes a model call again, the run writes a wait frame with the moment
// the wait ends as the wait begins, and one with none once it ended (answerRun.waiting); neither
// changes any other frame.
// However it ends, the run says the time of each of its steps in one log line as it returns
// (answerSteps.log).
func (a *Answerer) Run(ctx context.Context, request Request, emit func(Event) error) error {
	started := time.Now()
	run := &answerRun{
		request:    request,
		emit:       emit,
		loop:       a.loop,
		askAgain:   a.askAgain,
		citations:  make(map[string]Hit),
		runesLeft:  contracts.GoingRequestRuneMax,
		named:      KindsNamed(request.Words),
		asked:      slices.Collect(answerNumbers(request.Words)),
		aboutLinks: asksOfLinks(request.Words, request.Page),
		steps: answerSteps{
			started: started,
			steps:   make([]answerStep, 0, answerStepRoom),
			charges: make([]callCharge, 0, answerCallRoom),
		},
		ending: runEnding{how: endedWriterFailed},
	}
	defer func() {
		run.steps.log(run.ending, a.pacer)
		run.tellUsage()
	}()
	deadline := started.Add(contracts.GoingRunWindow)
	items, err := run.search(ctx, request.Words)
	run.steps.seedingSearch(started, time.Now())
	if err != nil {
		return run.send(Fault(run.readFault(ctx, err)))
	}

	filter := newAnswerFilter(run.citations, run.send)
	answering, stopCalls := context.WithCancel(ctx)
	defer stopCalls()
	run.stop = stopCalls
	run.input = run.ask(items)
	call := agentloop.Request{
		Model:       a.paced(run),
		System:      answerRules,
		StreamLimit: answerStreamLimit,
	}

	outcome := Outcome{StructuredOutput: StructuredOutputRefused}
	var result agentloop.Result
	var runErr error
	calls := contracts.GoingModelCallMax
	prose := a.formatRefused.Load()
	if !prose {
		result, runErr = run.attempt(answering, call, deadline, calls, filter, true)
		calls -= run.steps.callsMade()
		again := a.refusedAgain(run, result, runErr)
		structuredRefused := !again && a.refused(run, result, runErr)
		prose = structuredRefused && calls > 0
		switch {
		case prose:
			slog.Warn("going: the model service refused this run's structured request, or its reply did not fit, so this run answers in prose",
				"status", result.Status, "fault", result.Fault)
		case structuredRefused:
		case runErr == nil && result.Fault == "":
			var final Final
			_ = json.Unmarshal(result.Value, &final)
			var refusal error
			if !run.accepted {
				refusal = run.lastRules(final)
			}
			if refusal == nil {
				run.answerEnded(len(result.Steps) - 1)
				run.beginAgain(filter, final.Answer, true)
			}
			if outcome, err = a.give(run, filter, final, refusal); err != nil {
				return err
			}
		case again:
			if outcome, err = a.give(run, filter, Final{}, errUnreadReply); err != nil {
				return err
			}
			result = agentloop.Result{}
		case result.Fault == agentloop.FaultMalformed:
			result = agentloop.Result{}
		default:
			outcome.StructuredOutput = ""
		}
	}
	if prose {
		result, runErr = run.attempt(answering, call, deadline, calls, filter, false)
	}
	if run.emitErr != nil {
		return run.emitErr
	}
	if code := a.faultCode(ctx, run, result, runErr); code != "" {
		run.ended(endedFault, code)
		return run.end(outcome, func() error { return run.send(Fault(code)) })
	}
	if err := filter.Settle(); err != nil {
		return err
	}
	run.ended(endedAnswered, "")
	return run.end(outcome, filter.Close)
}

var errUnreadReply = errors.New("the reply to the run's ask again was refused or did not fit, and no check read it")

func (a *Answerer) give(run *answerRun, filter *answerFilter, final Final, refusal error) (Outcome, error) {
	if run.replace(filter, refusal) != nil {
		final = Final{Answer: uncheckedAnswer, Block: FinalBlock{Kind: BlockNone}}
	}
	if err := run.grow(filter, final.Answer); err != nil {
		return Outcome{}, err
	}
	a.formatAccepted.Store(true)
	return Outcome{StructuredOutput: StructuredOutputAccepted, Final: &final}, nil
}

func (a *Answerer) refused(run *answerRun, result agentloop.Result, runErr error) bool {
	if runErr != nil {
		return false
	}
	switch {
	case badRequest(result):
		if a.formatRefusedBy(result.Detail) {
			slog.Warn("going: the model service refused the structured answer, so no later run of this process asks for one",
				"status", result.Status)
		}
		return !run.answered()
	case result.Fault == agentloop.FaultMalformed:
		return !run.answered()
	}
	return false
}

func (a *Answerer) refusedAgain(run *answerRun, result agentloop.Result, runErr error) bool {
	if !run.steps.askedAgainInRun() || runErr != nil {
		return false
	}
	switch {
	case badRequest(result):
		a.formatRefusedBy(result.Detail)
		slog.Warn("going: the model service refused the run's ask again with a 400, so the run gives its own sentence in place of an answer no check read",
			"status", result.Status)
		return true
	case result.Fault == agentloop.FaultMalformed:
		slog.Warn("going: the model's reply to the run's ask again did not fit the structured answer, so the run gives its own sentence in place of an answer no check read")
		return true
	}
	return false
}

var structuredOutputMarks = []string{"response_format", "json_schema", "response format", "structured output"}

func structuredOutputRefusal(detail string) bool {
	detail = strings.ToLower(detail)
	return slices.ContainsFunc(structuredOutputMarks, func(mark string) bool { return strings.Contains(detail, mark) })
}

func badRequest(result agentloop.Result) bool {
	return (result.Fault == agentloop.FaultProviderError || result.Fault == agentloop.FaultContentFilter) && result.Status == http.StatusBadRequest
}

func (a *Answerer) formatRefusedBy(detail string) bool {
	if !structuredOutputRefusal(detail) {
		return false
	}
	a.formatRefused.Store(true)
	return true
}

func (a *Answerer) faultCode(ctx context.Context, run *answerRun, result agentloop.Result, runErr error) string {
	switch {
	case runErr != nil && isDeadline(ctx, runErr), runErr == nil && result.Fault == agentloop.FaultTime:
		cause := result.Detail
		if runErr != nil {
			cause = runErr.Error()
		}
		if !run.callOut.Load() {
			slog.Warn("going: the run's window ended with no model call waiting on its reply", "cause", cause)
			return contracts.GoingErrorServerBusy
		}
		slog.Warn("going: the run's window ended while a model call waited on its reply", "cause", cause)
		return contracts.GoingErrorAnswerDidNotArrive
	case runErr != nil:
		slog.Warn("going: the answer call could not be made", "error", runErr)
		return contracts.GoingErrorAnswerFailed
	}
	switch result.Fault {
	case "", agentloop.FaultCalls:
		return ""
	case agentloop.FaultProviderError:
		switch {
		case run.paceFailed.Load():
			slog.Warn("going: the quota could not pace a call inside what was left of the window")
			return contracts.GoingErrorServerBusy
		case result.Status == http.StatusTooManyRequests:
			slog.Warn("going: the model service answered 429, which the run could not wait out")
			return contracts.GoingErrorServerBusy
		}
		slog.Warn("going: the model service refused the run", "status", result.Status)
		return contracts.GoingErrorAnswerFailed
	default:
		slog.Warn("going: the model gave no answer the run could use", "fault", result.Fault)
		return contracts.GoingErrorAnswerFailed
	}
}

type answerRun struct {
	request Request
	emit    func(Event) error
	loop    func(context.Context, agentloop.Request) (agentloop.Result, error)

	mu              sync.Mutex
	citations       map[string]Hit
	fed             strings.Builder
	fedEnded        bool
	snapshotCall    int
	searches        int
	runesLeft       int
	spent           bool
	seedBodies      []int
	carried         []int64
	askAgain        int
	accepted        bool
	noAnswerInvited bool
	named           []string
	asked           []int64
	aboutLinks      bool
	input           string
	prompt          int
	paceFailed      atomic.Bool
	callOut         atomic.Bool
	pace            sync.Mutex
	reservation     *modelpace.Reservation
	drawn           int
	used            agentloop.Usage
	firstCall       agentloop.Usage
	settled         int

	stop    context.CancelFunc
	emitErr error
	ending  runEnding
	steps   answerSteps
}

func (r *answerRun) attempt(ctx context.Context, call agentloop.Request, deadline time.Time, calls int,
	filter *answerFilter, structured bool) (agentloop.Result, error) {
	r.callOut.Store(false)
	r.paceFailed.Store(false)
	left := time.Until(deadline)
	if left <= 0 {
		return agentloop.Result{Fault: agentloop.FaultTime, Detail: "the run's window was spent before the call"}, nil
	}
	input := r.input
	if structured {
		input += r.blockText()
	}
	call.Input = []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: input}}}}
	r.prompt = PromptChars(call.System, call.Input, call.Tools)
	r.pace.Lock()
	r.reservation, r.drawn = nil, 0
	r.pace.Unlock()
	call.Bounds = agentloop.Bounds{Time: left, Calls: calls, OutputTokens: answerOutputTokens}
	var settled atomic.Int64
	if structured {
		call.Final = finalSchema
		call.Check = func(value json.RawMessage) error {
			refusal := r.replace(filter, r.check(value))
			r.accepted = refusal == nil
			if refusal != nil {
				r.steps.refused()
			}
			return refusal
		}
		call.AskAgain = r.askAgain
		call.OnPartial = func(modelCall int, snapshot json.RawMessage) error {
			r.answerEnded(modelCall)
			var partial struct {
				Answer *string `json:"answer"`
			}
			if json.Unmarshal(snapshot, &partial) != nil || partial.Answer == nil {
				return nil
			}
			answer := *partial.Answer
			r.beginAgain(filter, answer, false)
			if r.withheld(answer) {
				return nil
			}
			return r.grow(filter, answer)
		}
	} else {
		call.OnText = func(delta string) error { return r.write(filter, delta) }
	}
	call.OnStep = func(step agentloop.Step) error {
		r.callOut.Store(false)
		settled.Add(1)
		r.settle(step.Usage)
		r.steps.stepGiven(time.Now(), step.Finish == agentloop.FinishToolCalls)
		return nil
	}
	call.OnWait = func(until time.Time) { r.waiting(ctx, until) }
	r.steps.beginAttempt()
	result, err := r.loop(ctx, call)
	for _, step := range result.Steps[min(int(settled.Load()), len(result.Steps)):] {
		r.settle(step.Usage)
	}
	r.pace.Lock()
	drawn := r.drawn
	r.pace.Unlock()
	r.steps.attemptEnded(result, err, time.Now(), drawn)
	return result, err
}

func (r *answerRun) waiting(ctx context.Context, until time.Time) {
	if ctx.Err() != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.send(Wait(until)) != nil {
		r.stop()
	}
}

func (r *answerRun) grow(filter *answerFilter, answer string) error {
	r.mu.Lock()
	fed := r.fed.String()
	r.mu.Unlock()
	added, extends := strings.CutPrefix(answer, fed)
	if !extends || added == "" {
		return nil
	}
	return r.write(filter, added)
}

func (r *answerRun) write(filter *answerFilter, delta string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fed.WriteString(delta)
	r.fedEnded = false
	return filter.Write(delta)
}

func (r *answerRun) answered() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fed.Len() > 0
}

func (r *answerRun) answerEnded(call int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if call > r.snapshotCall {
		r.snapshotCall = call
		r.fedEnded = r.fed.Len() > 0
	}
}

func (r *answerRun) beginAgain(filter *answerFilter, answer string, complete bool) {
	r.mu.Lock()
	fed := r.fed.String()
	again := r.fedEnded && !strings.HasPrefix(answer, fed) && (complete || !strings.HasPrefix(fed, answer))
	r.mu.Unlock()
	if again {
		r.restart(filter)
	}
}

func (r *answerRun) replace(filter *answerFilter, refusal error) error {
	if refusal == nil || !r.answered() {
		return refusal
	}
	r.restart(filter)
	return refusal
}

func (r *answerRun) restart(filter *answerFilter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fed.Reset()
	r.fedEnded = false
	filter.reset()
	if r.send(Replace()) != nil {
		r.stop()
	}
}

func (r *answerRun) end(outcome Outcome, terminal func() error) error {
	if r.request.OnOutcome != nil {
		r.pace.Lock()
		outcome.FirstCall = r.firstCall
		r.pace.Unlock()
		outcome.ModelCalls, outcome.Searches, outcome.SeedBodyChars = r.steps.callsMade(), r.searches, r.seedBodies
		if err := r.request.OnOutcome(outcome); err != nil {
			return err
		}
	}
	return terminal()
}

func (r *answerRun) send(event Event) error {
	if err := r.emit(event); err != nil {
		r.emitErr = err
		return err
	}
	return nil
}

func (r *answerRun) readFault(ctx context.Context, err error) string {
	code := readFaultCode(ctx, err)
	slog.Warn("going: a store read the answer needed failed", "error", err)
	r.ended(endedReadFault, code)
	return code
}

func (r *answerRun) ended(how, code string) {
	r.ending = runEnding{how: how, code: code}
}

func readFaultCode(ctx context.Context, err error) string {
	if isDeadline(ctx, err) {
		return contracts.GoingErrorServerBusy
	}
	return contracts.GoingErrorAnswerFailed
}

func isDeadline(ctx context.Context, err error) bool {
	return errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)
}
