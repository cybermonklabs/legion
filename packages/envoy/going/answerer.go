package going

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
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

const (
	StructuredOutputAccepted = "accepted"
	StructuredOutputRefused  = "refused"
)

type Final struct {
	Answer string     `json:"answer"`
	Block  FinalBlock `json:"block"`
}

type FinalBlock struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Spec  string `json:"spec"`
}

type Outcome struct {
	StructuredOutput     string
	Final                *Final
	ModelCalls, Searches int
	FirstCall            agentloop.Usage
	SeedBodyChars        []int
}

type Answerer struct {
	model    agentloop.Model
	pacer    *modelpace.Caller
	loop     func(context.Context, agentloop.Request) (agentloop.Result, error)
	askAgain int

	formatRefused  atomic.Bool
	formatAccepted atomic.Bool
}

type AnswererConfig struct {
	Model agentloop.Model
	Pace  *modelpace.Caller
	Loop  func(context.Context, agentloop.Request) (agentloop.Result, error)
}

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

func (a *Answerer) Blocks() (blocks, known bool) {
	switch {
	case a.formatRefused.Load():
		return false, true
	case a.formatAccepted.Load():
		return true, true
	}
	return false, false
}

type Body struct {
	Passage string
	Fields  string
}

// Found is what the search for a question answers. Incomplete says that Dispatch can hold items
// the search missed.
type Found struct {
	Hits       []Hit
	Incomplete bool
}

// Look is what a typed decision reads in a question's words alone, before anything is read: whether
// general knowledge answers it, and whether Dispatch's or GitHub's records do.
type Look struct {
	General bool
	Records bool
}

type Request struct {
	Words string
	Page  string
	Look  func(ctx context.Context) (Look, error)
	// Held says whether one of the search's hits says something about what a question that general
	// knowledge alone answers asks about, before the card says that Dispatch holds nothing about it.
	Held      func(ctx context.Context, hits []Hit) (bool, error)
	Search    func(ctx context.Context, q string) (Found, error)
	Bodies    func(ctx context.Context, hits []Hit) (map[string]Body, error)
	Named     func(ctx context.Context, keys []string) ([]Hit, error)
	OnOutcome func(Outcome) error
	OnUsage   func(agentloop.Usage)
}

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
	looked := run.lookBeside(ctx)
	items, incomplete, err := run.search(ctx, request.Words)
	run.steps.seedingSearch(started, time.Now())
	if err != nil {
		return run.send(Fault(run.readFault(ctx, err)))
	}
	look := looked()
	if request.Look != nil {
		run.steps.looked(time.Now())
	}
	if look.General && !look.Records && !run.heldByHits(ctx) {
		return run.handOn()
	}

	filter := newAnswerFilter(run.citations, run.send)
	answering, stopCalls := context.WithCancel(ctx)
	defer stopCalls()
	run.stop = stopCalls
	run.input = run.ask(items, incomplete)
	if look.General {
		run.input += "\n\n" + generalAlso
	}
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
		result, runErr = run.attempt(answering, call, calls, filter, true)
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
		result, runErr = run.attempt(answering, call, calls, filter, false)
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
			slog.Warn("going: the run's time ran out with no model call waiting on its reply", "cause", cause)
			return contracts.GoingErrorServerBusy
		}
		slog.Warn("going: a model call went past its time while it waited on its reply", "cause", cause)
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
			slog.Warn("going: the quota could not pace a call inside the call's time")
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
	onPage          string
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

func (r *answerRun) attempt(ctx context.Context, call agentloop.Request, calls int,
	filter *answerFilter, structured bool) (agentloop.Result, error) {
	r.callOut.Store(false)
	r.paceFailed.Store(false)
	if deadline, bounded := ctx.Deadline(); bounded && !time.Now().Before(deadline) {
		return agentloop.Result{Fault: agentloop.FaultTime, Detail: "the caller's time was spent before the call"}, nil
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
	call.Bounds = agentloop.Bounds{Time: ProseTime, Restarts: true, Calls: calls, OutputTokens: answerOutputTokens}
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
	return contracts.GoingErrorSearchFailed
}

func isDeadline(ctx context.Context, err error) bool {
	return errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)
}

// lookBeside starts the request's typed look at the words beside the search, and gives a function
// that waits for it. With no look, or one that fails, the card reads the question as one about
// Dispatch alone, and the full answer still answers what general knowledge does.
func (r *answerRun) lookBeside(ctx context.Context) func() Look {
	if r.request.Look == nil {
		return func() Look { return Look{Records: true} }
	}
	done := make(chan Look, 1)
	go func() {
		look, err := r.request.Look(ctx)
		if err != nil {
			slog.Warn("going: the card's look at the words failed, so it reads them as a question about Dispatch", "error", err)
			look = Look{Records: true}
		}
		done <- look
	}()
	return func() Look { return <-done }
}

func (r *answerRun) heldByHits(ctx context.Context) bool {
	hits := r.hitsFound()
	if len(hits) == 0 {
		return false
	}
	if r.request.Held == nil {
		return true
	}
	held, err := r.request.Held(ctx, hits)
	if err != nil {
		slog.Warn("going: the card's look at its hits failed, so it answers from them", "error", err)
		return true
	}
	return held
}

func (r *answerRun) hitsFound() []Hit {
	r.mu.Lock()
	defer r.mu.Unlock()
	hits := make([]Hit, 0, len(r.citations))
	for at := 1; at <= len(r.citations); at++ {
		if hit, held := r.citations[strconv.Itoa(at)]; held {
			hits = append(hits, hit)
		}
	}
	return hits
}

// handOn ends the card of a question that general knowledge alone answers with the words that hand
// it on to the full answer, and calls no model.
func (r *answerRun) handOn() error {
	r.ended(endedAnswered, "")
	return r.end(Outcome{}, func() error {
		if err := r.send(Text(GeneralHandOn)); err != nil {
			return err
		}
		return r.send(End(len(strings.Fields(GeneralHandOn)), 0))
	})
}
