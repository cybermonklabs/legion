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

// answerOutputTokens is the most tokens one model call of a run may write. The answer itself is
// at most contracts.GoingAnswerWordMax words, about 200 tokens, and the block's spec a few hundred
// more; the rest is room for the reasoning a reasoning model counts against the same bound, so a
// model that thinks before it answers is not cut off at its first sentence. A reply past it ends
// the run with agentloop.FaultLength.
const answerOutputTokens = 4096

// answerStreamLimit is the most bytes of one answer call's response stream the run reads
// (agentloop.Request.StreamLimit): a call past it is cut there and the run fails, so a model that
// streams without end costs the server 4 MiB and no more (R15, R16).
const answerStreamLimit = 4 << 20

// answerAskAgain is the most times a run asks the model again for a reply its check refused
// (agentloop.Request.AskAgain): once, which is one of the run's contracts.GoingModelCallMax model
// calls.
const answerAskAgain = 1

// searchToolSchema is the one tool's arguments: the words to search for, and nothing else. The
// server supplies the project, the limit and the offset, so there is no field for the model to
// widen a search with.
var searchToolSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "q": {"type": "string", "description": "The words to search Dispatch for."}
  },
  "required": ["q"],
  "additionalProperties": false
}`)

// finalSchema is the object an answer is asked to be (R3): the answer's own text and the block
// drawn beside it. It keeps to the subset of JSON Schema every service that serves structured
// outputs takes - one object, every property required, additionalProperties false on every
// object, no union - which schema_test.go holds it to. answer is the first property, so it is the
// first thing the model writes and the first thing that streams.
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
	// StructuredOutput is StructuredOutputAccepted or StructuredOutputRefused, and empty for
	// a run that ended on a fault before either could be told.
	StructuredOutput string
	// Final is the structured reply, set exactly when StructuredOutput is accepted. The
	// stream carries its answer; its block is the caller's to draw.
	Final *Final
	// Usage is what the run's model calls used, summed, as their provider reported it; a call
	// still out as its attempt ended, which left no step, reported none.
	Usage agentloop.Usage
	// ModelCalls is how many model calls the run made, a structured request refused with a 400
	// included, and Searches how many searches, the seeding search included.
	ModelCalls, Searches int
	// FirstCall is what the run's first model call used, as its provider reported it: zero, and
	// not metered, where the run made none or its provider reported nothing.
	FirstCall agentloop.Usage
	// SeedBodyChars is the characters of each body the seeding search gave the first call, in the
	// seed's rank order, each as cut, 0 for a hit given no body.
	SeedBodyChars []int
}

// Answerer answers one question from what Dispatch holds. It is built once at boot from the
// settings and used by every request, with one share of the process's modelpace limiter and
// one account of structured output.
type Answerer struct {
	model agentloop.Model
	pacer *modelpace.Caller
	// loop makes each answer call: agentloop.Run, or AnswererConfig.Loop.
	loop func(context.Context, agentloop.Request) (agentloop.Result, error)
	// askAgain is the most times a run asks the model again for a reply its check refused:
	// answerAskAgain, but in a test that sets another.
	askAgain int

	// formatRefused is set by the first structured request the service answered 400 for the
	// structured output itself (structuredOutputRefusal), and makes every later run ask for prose
	// alone, so a service that serves no structured output costs one call an answer and not two.
	// A 400 for anything else - a context too long, a content filter - falls back for its own run
	// alone. formatAccepted is set by the first structured reply accepted. A restart forgets both
	// and tries again.
	formatRefused  atomic.Bool
	formatAccepted atomic.Bool
}

// AnswererConfig configures an Answerer.
type AnswererConfig struct {
	// Model is the model that answers, at its endpoint; required. The quota paces each HTTP
	// attempt as it reads the endpoint's Token (Answerer.paced): every attempt on openai-chat,
	// the protocol cmd/dispatch builds; agentloop reads no token for an azure-anthropic
	// endpoint's first attempt, so such a model would not be paced.
	Model agentloop.Model
	// Pace is the answerer's share of the process's shared deployment limiter. Each HTTP
	// attempt reserves its prompt's estimate before it is sent (modelpace.Caller.Reserve), and
	// each model call settles its last attempt's reservation to the usage its provider reported
	// (modelpace.Reservation.Settle). Nil paces no call.
	Pace *modelpace.Caller
	// Loop replaces agentloop.Run, which makes each answer call; a test wraps the callbacks a
	// call is given with it, to order them as no stream decides.
	Loop func(context.Context, agentloop.Request) (agentloop.Result, error)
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

// Request is one question and the reads the answerer makes through its caller, which is what
// lets this package stay outside internal/ while the reads live in the API package. Search and
// Bodies are required; Reads is the caller's to supply or leave empty.
type Request struct {
	// Words is the question.
	Words string
	// Page is the issue key the page names where the words were typed (the bar's context chip),
	// or empty: words typed there that name a block between issues but no issue, no session and
	// no role ask about that issue's blocks (asksOfLinks).
	Page string
	// Search answers one search of the caller's project at the caller's limit and offset: the
	// server supplies those, so the model cannot widen the search past what the caller may read.
	Search func(ctx context.Context, q string) ([]Hit, error)
	// Bodies answers each hit's own stored text, keyed by Hit.Key, already cut to
	// contracts.GoingHitRuneMax runes per hit. A hit it answers nothing for has no body.
	Bodies func(ctx context.Context, hits []Hit) (map[string]string, error)
	// OnOutcome, when set, is told what the answer came to, once, just before the terminal
	// frame of every run that asked the model, and after every other frame of an answer that
	// ends through the filter, so a frame it emits follows the answer's text. An error from it
	// ends the run there, with no terminal frame, and is the error Run returns, as emit's is.
	OnOutcome func(Outcome) error
	// Reads are the read tools the caller lets this run call beside the search, by tool name
	// (ReadRoster and the rest), each made as the run's author. A name it omits is a tool the
	// model is not offered, and a block whose kind only that read fills is not offered either.
	Reads map[string]ReadFunc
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
// own (answerRun.lastRules): the one that refuses a whole number no read of the run returned and
// a chart named beside no block the server draws, and, unless the sentence the run asked again
// with invites the answer of no answer, which it then asked for where what that sentence names
// holds none, the one that refuses an answer of no answer after a read returned rows of the kind
// the words ask for. A reply they pass is the answer the stream carries and OnOutcome is told, as
// a reply the check accepted is. A reply one of them refuses is not: a replace frame voids what
// streamed of it, the answer is the server's own sentence (uncheckedAnswer), which streams after
// that frame as an answer's text does, and the run ends as answered, with that sentence as the
// answer OnOutcome is told, beside no block. A replace frame likewise voids the answer an earlier
// model call of the run wrote beside a read it called, where a later call's answer goes back on
// it (beginAgain), so the stream carries the answer the run accepts and never words the model
// left behind. A service that refuses that request with a 400, or answers it with a reply that
// does not fit the schema, is asked the same again for prose, whose text frames are the prose
// itself; the run then has no block, and reports the refusal. Where that refusal came on the run's
// last model call, no call is left to ask for prose with, and the run ends ANSWER_FAILED, as it
// does where the service refuses the prose call too. But once the check refused a reply
// and the run asked the model again, such a 400 or such a reply ends the run as a reply the
// server's own rules refuse does, with the server's sentence beside no block after a replace frame
// where some of that reply had streamed: prose runs with no check and no rule of a last reply, so
// the run asks for none (Answerer.refusedAgain). Where agentloop waits out a 429 before it makes
// a model call again, the run writes a wait frame with the moment the wait ends as the wait
// begins, and one with none once it ended (answerRun.waiting); neither changes any other frame.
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
		// Each return below records how the run ended (ended); one that records nothing hands
		// back the stream writer's failure.
		ending: runEnding{how: endedWriterFailed},
	}
	defer func() { run.steps.log(run.ending, run.reads, a.pacer) }()
	// The run's window is measured from here, the moment it began: both of its answer calls
	// share it, so a fallback to prose spends what the structured attempt left.
	deadline := started.Add(contracts.GoingRunWindow)
	// The server's own seeding search is the first of contracts.GoingSearchMax: the model gets
	// what the question itself found before it is asked anything.
	items, err := run.search(ctx, request.Words)
	run.steps.seedingSearch(started, time.Now())
	if err != nil {
		return run.send(Fault(run.readFault(ctx, err)))
	}

	// One filter for the whole run, so every piece of the answer is cleared by the same state
	// machine and no half of a link the server would drop ever reaches a reader.
	filter := newAnswerFilter(run.citations, run.send)
	// The calls run on a context of this run's own, which a failed store read cancels: a search
	// the store could not serve leaves the run nothing further to give the model, so no call is
	// made after it.
	answering, stopCalls := context.WithCancel(ctx)
	defer stopCalls()
	run.stop = stopCalls
	run.input = run.ask(items)
	call := agentloop.Request{
		Model:       a.paced(run),
		System:      run.systemMessage(),
		Tools:       append([]agentloop.Tool{run.searchTool()}, run.readTools()...),
		StreamLimit: answerStreamLimit,
	}

	outcome := Outcome{StructuredOutput: StructuredOutputRefused}
	var result agentloop.Result
	var runErr error
	calls := contracts.GoingModelCallMax
	prose := a.formatRefused.Load()
	if !prose {
		result, runErr = run.attempt(answering, call, deadline, calls, filter, true)
		// Every call the attempt made counts, a structured request refused with a 400 included,
		// which leaves no step: a prose attempt has what is left of the run's calls.
		calls -= run.steps.callsMade()
		again := a.refusedAgain(run, result, runErr)
		refusal := !again && a.refused(run, result, runErr)
		prose = refusal && calls > 0
		switch {
		case prose:
			// The status or the fault alone: the service's own error text, and the detail of a
			// malformed reply, can echo the question's words.
			slog.Warn("going: the model service refused this run's structured request, or its reply did not fit, so this run answers in prose",
				"status", result.Status, "fault", result.Fault)
		case refusal:
			// The refusal came on the run's last call, so no call is left to ask for prose
			// with: the run ends as the attempt ended, ANSWER_FAILED (faultCode), as it ends
			// where the service refuses the prose call too.
		case runErr == nil && result.Fault == "":
			// agentloop accepted the value as an object of finalSchema, every one of which
			// reads as a Final. Where the check accepted no reply, agentloop returned this one
			// without the check, and the server's own rules may refuse it with no ask left.
			var final Final
			_ = json.Unmarshal(result.Value, &final)
			var refusal error
			if !run.accepted {
				refusal = run.lastRules(final)
			}
			if refusal == nil {
				// The reader is given the answer whole: whatever of it the snapshots had not
				// fed the filter, the whole of an answer withheld kept among it, is fed by
				// give, from its first byte where it goes back on words a model call before
				// the reply's left (answerEnded, beginAgain): the reply is the attempt's last
				// call's.
				run.answerEnded(len(result.Steps) - 1)
				run.beginAgain(filter, final.Answer, true)
			}
			if outcome, err = a.give(run, filter, final, refusal); err != nil {
				return err
			}
		case again:
			// The service refused the reply to the run's ask again, or that reply did not fit,
			// and no check read it.
			if outcome, err = a.give(run, filter, Final{}, errUnreadReply); err != nil {
				return err
			}
			result = agentloop.Result{}
		case result.Fault == agentloop.FaultMalformed:
			// The reply did not fit, but its answer had already reached the reader, so the
			// same call asked again for prose would write the answer twice: the answer that
			// streamed stands, with no block.
			result = agentloop.Result{}
		default:
			outcome.StructuredOutput = ""
		}
	}
	if prose {
		result, runErr = run.attempt(answering, call, deadline, calls, filter, false)
	}
	// runErr is a callback's error or the context ending. The one callback the calls are given
	// here is the filter's, whose error is emit's own, which run.send kept: that is the one
	// error this run hands its caller, and it is handed back unwrapped.
	if run.emitErr != nil {
		return run.emitErr
	}
	// A failed store read ends the run, and it is read before the call's own fault: the fault
	// is this run having stopped the call at that read, and what the reader is owed is the
	// read's own code. The run ends here and nowhere else - no further model call was made,
	// and no tool result told the model the search merely found nothing - so a reader is never
	// written a whole answer this run then disowns with an error. Text the filter had already
	// cleared and emitted stays emitted: it was cleared, and an error frame is terminal, so no
	// end follows it.
	if run.readErr != nil {
		code := run.readFault(ctx, run.readErr)
		return run.end(Outcome{}, func() error { return run.send(Fault(code)) })
	}
	if code := a.faultCode(ctx, run, result, runErr); code != "" {
		run.ended(endedFault, code)
		return run.end(outcome, func() error { return run.send(Fault(code)) })
	}
	// The model answered, or it spent the call budget: either way what the filter cleared up to
	// here is a whole answer - the budget is the budget - so the run ends through the filter's
	// own Close and not with an error frame. The answer is settled before the caller is told
	// what it came to, so a frame the caller writes then follows every frame of the answer.
	if err := filter.Settle(); err != nil {
		return err
	}
	if err := run.citeSources(filter); err != nil {
		return err
	}
	run.ended(endedAnswered, "")
	return run.end(outcome, filter.Close)
}

// errUnreadReply is the refusal of the reply to the run's ask again that the service refused with
// a 400, or that did not fit the schema, which no check read (refusedAgain): Run gives none of it.
var errUnreadReply = errors.New("the reply to the run's ask again was refused or did not fit, and no check read it")

// give ends the structured attempt with final, the reply the attempt returned, which the reader is
// given whole, or, where refusal refuses that reply, with the server's own sentence
// (uncheckedAnswer) beside no block in its place: what streamed of the reply is void
// (answerRun.replace), and the sentence is fed from its first byte. Either way the run ends as
// answered with a structured reply accepted, which it answers as its outcome. The error is emit's,
// which run.send kept.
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

// refused reports whether a structured attempt's ending is the service refusing the structured
// request, which the run answers by asking again for prose where a call is left to ask with (Run):
// a 400, or a reply that does not fit the schema, which says less about the service than a 400
// does and so is answered for this run alone. A 400 whose detail names the structured output
// (structuredOutputRefusal) also sets the process's flag so no later run asks; any other 400 - a
// context too long, a content filter - is this run's alone. Neither is a refusal once the answer
// had begun to reach the reader: asked again, the answer would be written twice. Run calls it
// only for an attempt that did not ask the model again; one that did ends such a reply with the
// server's own sentence (refusedAgain), which sets the process's flag for the same 400s.
func (a *Answerer) refused(run *answerRun, result agentloop.Result, runErr error) bool {
	if runErr != nil || run.readErr != nil {
		return false
	}
	switch {
	case badRequest(result):
		// A 400 comes before any of the reply, so no answer has streamed. The flag is set
		// whether or not the prose call can be made, since it is the service that refused. The
		// status alone is logged: the service's own error text can echo the question's words.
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

// refusedAgain reports whether the structured attempt ended, after the check refused a reply and
// the run asked the model again (answerSteps.askedAgain), with what refused answers by asking for
// prose: a 400, or a reply that does not fit the schema, whether or not some of that reply's answer
// had reached the reader. No check reads the reply to that ask, and a prose attempt runs with no
// check and no rule of a last reply (lastRules), so a number no read returned could reach the
// reader: Run gives the server's own sentence in its place (uncheckedAnswer) and asks for no prose.
// A 400 whose detail names the structured output (structuredOutputRefusal) also sets the process's
// flag, as refused does, so no later run asks for a structured reply.
func (a *Answerer) refusedAgain(run *answerRun, result agentloop.Result, runErr error) bool {
	if !run.steps.askedAgainInRun() || runErr != nil || run.readErr != nil {
		return false
	}
	switch {
	case badRequest(result):
		a.formatRefusedBy(result.Detail)
		slog.Warn("going: the model service refused the run's ask again with a 400, so the run gives its own sentence in place of an answer no check read",
			"status", result.Status)
		return true
	case result.Fault == agentloop.FaultMalformed:
		// The fault alone: the detail of a malformed reply quotes the model's own words.
		slog.Warn("going: the model's reply to the run's ask again did not fit the structured answer, so the run gives its own sentence in place of an answer no check read")
		return true
	}
	return false
}

// structuredOutputMarks are the words a service's 400 names the structured output by, in its
// own error: the request parameter (response_format), its schema form (json_schema) and the
// feature's names. A 400 that names none of them refused the request for another cause.
var structuredOutputMarks = []string{"response_format", "json_schema", "response format", "structured output"}

// structuredOutputRefusal reports whether a 400's detail - the service's own error, as agentloop
// reports it - refuses the structured output itself, which no later structured request would get
// past either.
func structuredOutputRefusal(detail string) bool {
	detail = strings.ToLower(detail)
	return slices.ContainsFunc(structuredOutputMarks, func(mark string) bool { return strings.Contains(detail, mark) })
}

// badRequest reports whether an attempt ended with the service refusing its request with a 400,
// as a provider error or as its content filter's refusal.
func badRequest(result agentloop.Result) bool {
	return (result.Fault == agentloop.FaultProviderError || result.Fault == agentloop.FaultContentFilter) && result.Status == http.StatusBadRequest
}

// formatRefusedBy sets the process's flag that makes every later run ask for prose alone
// (formatRefused) where detail, a 400's, refuses the structured output itself
// (structuredOutputRefusal), and reports whether it does.
func (a *Answerer) formatRefusedBy(detail string) bool {
	if !structuredOutputRefusal(detail) {
		return false
	}
	a.formatRefused.Store(true)
	return true
}

// faultCode is the error code a run's ending carries, or empty for a run that answered or spent
// its call budget, which ends through the filter. Each ending the reader is told one code for is
// said here, once, for an operator: the run's window ending, the service's refusal and every
// other way a call failed. A window that ended - the context
// past its deadline, or the run's own window (agentloop.FaultTime) - ends the run with the code of
// what the run waited on as it ended: ANSWER_DID_NOT_ARRIVE where a model call waited on its reply
// (callOut), because the model did not reply, and SERVER_BUSY where none did, because Dispatch was
// too busy to finish the answer: the run waited on the pacer or on a tool, or its window was
// spent before its next model call. A pacer that cannot fit a model call into the time left
// (modelpace.ErrPastDeadline) ends that call as a provider error, which ends the run SERVER_BUSY too,
// and so does a 429 the model service answered that agentloop did not or could not wait out: its
// Retry-After lay past the window, or it answered agentloop's one retry. Either way the model's
// capacity could not fit the call into the time left, and no model call waits on a reply.
// What is logged carries no credential, none of the question's words and none of the model
// service's own error text: a time fault names what the run waited on, and a provider's refusal
// its status alone.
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
			// The pacer could not fit the call into what was left of the window
			// (modelpace.ErrPastDeadline), so the call was never sent and no model call waits on
			// a reply.
			slog.Warn("going: the quota could not pace a call inside what was left of the window")
			return contracts.GoingErrorServerBusy
		case result.Status == http.StatusTooManyRequests:
			// A 429 agentloop did not or could not wait out, after its own line of each 429
			// attempt (agentloop's modelTransport.rateLimited).
			slog.Warn("going: the model service answered 429, which the run could not wait out")
			return contracts.GoingErrorServerBusy
		}
		// The reader is told ANSWER_FAILED and no more than that, so this is the one place
		// the run's refusal is said: an operator whose deployment answers 401 reads it here.
		slog.Warn("going: the model service refused the run", "status", result.Status)
		return contracts.GoingErrorAnswerFailed
	default:
		// A reply cut at answerOutputTokens, a stream cut at answerStreamLimit, or a refusal.
		slog.Warn("going: the model gave no answer the run could use", "fault", result.Fault)
		return contracts.GoingErrorAnswerFailed
	}
}

// paced is the answerer's model with the quota's pacing taken in its endpoint's Token, which
// agentloop calls before every HTTP attempt, the retry included, so the quota is charged for each
// attempt the service is sent. Each attempt reserves the estimate of what it sends
// (modelpace.Caller.Reserve, with no reply bound, since the request names none): the system
// prompt, the question and its items, the tool definitions, and the tool output so far. The model
// call settles that reservation as it ends (answerRun.settle); an attempt whose credential could
// not be read is never sent, so its reservation is settled to nothing at once. With nil
// AnswererConfig.Pace, no estimate is charged. Either way the wrapper sets callOut once an HTTP
// attempt has cleared the pacer and read its credential, as the attempt is sent, so faultCode
// tells a window that ended while a model call waited on its reply from one that ended while
// the run waited on anything else.
func (a *Answerer) paced(run *answerRun) agentloop.Model {
	model := a.model
	token := model.Endpoint.Token
	model.Endpoint.Token = func(ctx context.Context) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var reservation *modelpace.Reservation
		chars := run.promptChars()
		if a.pacer != nil {
			var err error
			if reservation, err = a.pacer.Reserve(ctx, chars, 0); err != nil {
				run.paceRefused(err)
				return "", err
			}
			run.held(reservation.Waited())
		}
		key, err := token(ctx)
		if err != nil {
			if reservation != nil {
				reservation.Settle(0)
			}
			return "", err
		}
		if reservation != nil {
			run.reserved(reservation, modelpace.Charge(chars, 0))
		}
		run.callOut.Store(true)
		return key, nil
	}
	return model
}

// answerRun is one run's own state: what the model has been given, what is left of the run's
// budgets, the failures that end the run, how it ended, and the times of its steps.
type answerRun struct {
	request Request
	emit    func(Event) error
	// loop makes the attempts' answer calls (Answerer.loop).
	loop func(context.Context, agentloop.Request) (agentloop.Result, error)

	// mu orders the run's two writers: the search tool, which adds the hits it finds to the
	// citations, and the callback that feeds the answer to the filter, which reads them at
	// each link and emits what it cleared. agentloop calls them from goroutines of its own.
	mu sync.Mutex
	// citations is every hit given to the model, with or without a body, keyed by href as the
	// filter reads it. The filter holds this same map, so a hit a later search found is citable.
	citations map[string]Hit
	// fed is the answer as the filter has been given it so far: the answer property's text
	// across the structured reply's snapshots, or the prose's. restart empties it where the
	// check, or the server's own rules of the attempt's last reply (lastRules), refused a reply
	// whose answer had begun to stream, and where a later model call's answer goes back on it.
	// fedEnded says a model call that has since ended wrote it (answerEnded), and the answer has
	// not grown since; snapshotCall is the model call of the last snapshot answerEnded was told
	// of, as agentloop counts the calls of an attempt.
	fed          strings.Builder
	fedEnded     bool
	snapshotCall int
	// searches counts the searches made, the seeding search included; runesLeft is what is left
	// of the run's body budget, and spent says it is gone, so the hits after the first body that
	// did not fit are named to the model without one.
	searches  int
	runesLeft int
	spent     bool
	// seedBodies is the characters of each body the seeding search gave the model, in its rank
	// order (Outcome.SeedBodyChars).
	seedBodies []int
	// reads counts the read tools' calls, against readMax.
	reads int
	// made is each read the run made that answered, by its source as a block's spec names it,
	// with what it answered (readCall); a source read again keeps its last answer. check reads
	// it under mu.
	made map[readSource]madeRead
	// askAgain is the most times the structured attempt asks again (Answerer.askAgain). accepted
	// says the check read a reply of that attempt and accepted it, which is then the attempt's
	// last, so Run does not hold it to the server's own rules of a last reply the check did not
	// read (lastRules). Where the check refuses a reply of that attempt, so the model is asked
	// again, the run's steps keep that it did (answerSteps.askedAgain), and Run asks for no prose
	// after it (refusedAgain). noAnswerInvited says the sentence the check last asked again with
	// invites the answer of no answer (invitation): the last rule's own (noAnswerAfterKindRows),
	// or one of a rule of firstRules that asks the model to say so where what it names holds none,
	// so lastRules does not hold the reply to that rule. agentloop calls Check on the goroutine
	// that runs the attempt, which alone reads and writes accepted and noAnswerInvited.
	askAgain        int
	accepted        bool
	noAnswerInvited bool
	// named is the kinds of block the words name (KindsNamed), asked each whole number the words
	// write on their own (answerNumbers), and aboutLinks whether they ask about the blocks between
	// issues (asksOfLinks), each found once for the run.
	named      []string
	asked      []int64
	aboutLinks bool
	// input is the question with its items, as both calls are asked it; the structured call
	// is asked it with the blocks it may draw besides (blockText).
	input string
	// prompt is how many characters the system prompt, the call's input and its tool
	// definitions come to (PromptChars), and toolChars how many the tool output of the current
	// call has added, which together are what the next HTTP attempt is charged against the
	// quota.
	prompt    int
	toolChars atomic.Int64
	// paceFailed says the pacer did not let an attempt of the model call in flight go out
	// (paceRefused): it could not fit the attempt into the time left, which ends the call, never
	// sent, as a provider error, or the window ended while it held the attempt. Either way the run
	// ends SERVER_BUSY (faultCode).
	paceFailed atomic.Bool
	// callOut says a model call waits on its reply: an HTTP attempt of it cleared the pacer and
	// read its credential (paced), and the call has not yet ended in a tool call (toolBegins) or a
	// step (OnStep). attempt clears it as each answer call begins, and paceRefused where the pacer
	// refuses an attempt. A window that ends while it is set ends the run ANSWER_DID_NOT_ARRIVE,
	// and one that ends while it is clear ends it SERVER_BUSY (faultCode). It stays set while
	// agentloop waits to make a call again after a 429 or another outage status, a wait the reader
	// is told of on a 429 alone (waiting); agentloop enters that wait only where the run's deadline
	// lies past the wait's end (its waitable), so the window never ends a run there, and only a
	// writer that refuses the wait frame does (waiting).
	callOut atomic.Bool
	// pace guards reservations, drawn and used. reservations are what the pacer served the HTTP
	// attempts of the model call in flight (Answerer.paced), oldest first, which that call settles
	// as it ends (settle), and drawn the tokens they were charged; both stay empty where the
	// answerer was configured with no pacer. used is what the run's model calls used, as their
	// provider reported it, which Outcome.Usage tells.
	pace         sync.Mutex
	reservations []*modelpace.Reservation
	drawn        int
	used         agentloop.Usage
	// firstCall is what the run's first model call used (Outcome.FirstCall), and settled how many
	// of its model calls have settled; both are guarded by pace.
	firstCall agentloop.Usage
	settled   int

	// readErr is the first store read that failed, which ends the run: Run sends its code as
	// the run's one ending, and stop has already kept the run from making another call. The
	// first is kept because it is the one that ended the run: a read made after stop answers
	// context.Canceled, which is the run's own stop of its calls and not the store's failure.
	readErr error
	// stop ends the run's model calls. Run holds the cancel of the context the calls run on,
	// so a tool that ends the run stops it there rather than letting one more call be made.
	stop context.CancelFunc
	// emitErr is the stream writer's failure, the one failure Run hands back to its caller.
	emitErr error
	// ending is how the run ended, which its log line names (ended). Run's own goroutine reads
	// and writes it.
	ending runEnding
	// steps is the run's steps as its log line says them.
	steps answerSteps
}

// attempt makes one answer call: structured asks for the Final object, told the blocks it may
// draw, checks it (check), starting the answer again where the check refuses a reply whose answer
// had begun to stream (replace), and streams its answer property's growth, for every kind of
// question, but for an answer withheld keeps whole; otherwise the call asks for prose and streams
// the prose, told no block, since prose carries none. It has what is left of the run's window and
// calls model calls. Each model call settles the reservations of its HTTP attempts as it ends
// (settle): agentloop gives it to OnStep before the next call is paced, and a call it gives
// none, one whose reply passed its limit or that came after a callback failed, settles as Run
// returns. Each model call joins the run's steps as it ends (answerSteps.toolBegins, stepGiven,
// attemptEnded), and the reader is told of each wait on a 429 that agentloop makes before it
// makes a model call again (waiting).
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
	r.toolChars.Store(0)
	// The reservations of a model call still out as the last attempt ended keep their charge.
	r.pace.Lock()
	r.reservations, r.drawn = r.reservations[:0], 0
	r.pace.Unlock()
	call.Bounds = agentloop.Bounds{Time: left, Calls: calls, OutputTokens: answerOutputTokens}
	// settled counts the model calls of the attempt that OnStep was given. agentloop gives OnStep
	// each call before the stream it is on ends, so as the check reads a reply it counts every
	// call of the attempt, that reply's among them.
	var settled atomic.Int64
	if structured {
		call.Final = finalSchema
		// A reply the check refuses is asked for once more, with one sentence that says
		// everything the check refused (check). An answer streams as the model writes it, but
		// one withheld keeps, which reaches the filter only once its reply is accepted. The
		// check reads the whole reply as its stream ends: beside a kind among checkedKinds the
		// words name it holds every number of the answer to the run's reads, and it refuses an
		// answer that names a chart or a table where the server draws no block, which only the
		// block the reply writes after its answer tells. So an answer that streamed before the
		// check refused its reply is voided by a replace frame. The call that answers a refusal
		// is the attempt's last where every call but one of calls has been made, and agentloop
		// offers that call no tool, so check asks it for no read. accepted says the check
		// accepted the reply it read: agentloop then returns that reply, and returns without
		// the check a reply it cannot ask again for, which Run holds to the server's own rules
		// (lastRules).
		call.Check = func(value json.RawMessage) error {
			refusal := r.replace(filter, r.check(value, int(settled.Load()) == calls-1))
			r.accepted = refusal == nil
			if refusal != nil {
				r.steps.refused()
			}
			return refusal
		}
		// The run asks again once at most (answerAskAgain), so the one sentence the check
		// refuses a reply with is the only one the model is asked again with, and agentloop
		// returns the reply to it without the check.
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
		r.steps.stepGiven(time.Now())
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

// waiting tells the reader that the model call waits out a 429 the model service answered
// (agentloop.Request.OnWait): a wait event with until, the moment the wait ends, as the wait
// begins, and one with none once it ended (Wait). It is sent under mu, as every frame the filter
// writes during a call is, so it falls between two of them and changes none. A call whose context
// ended sends none: the run ends with its terminal frame, at which the reader drops the words
// too. A writer that fails on the event stops the run's calls, as a failed replace frame does.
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

// held joins the pacer's wait for an HTTP attempt of the model call in flight (Answerer.paced) to
// the run's steps, ending now, so the model call starts after it. The pacer counts its own lock in
// the wait (modelpace.Reservation.Waited), so an attempt it served at once still reads some
// microseconds; a wait shorter than the millisecond the log line counts in held nothing, and adds
// no step.
func (r *answerRun) held(waited time.Duration) {
	if waited >= time.Millisecond {
		r.steps.paced(waited, time.Now())
	}
}

// paceRefused keeps that the pacer refused an HTTP attempt of the model call in flight with err
// (Answerer.paced): the quota failed to pace the call. The wait the refusal says the attempt made
// first (modelpace.ReserveError) joins the run's steps.
func (r *answerRun) paceRefused(err error) {
	var refused *modelpace.ReserveError
	if errors.As(err, &refused) {
		r.held(refused.Waited)
	}
	r.paceFailed.Store(true)
	r.callOut.Store(false)
}

// reserved keeps the reservation the pacer served an HTTP attempt of the model call in flight
// (Answerer.paced), and the tokens it was charged, for the call to settle as it ends (settle).
func (r *answerRun) reserved(reservation *modelpace.Reservation, drawn int) {
	r.pace.Lock()
	defer r.pace.Unlock()
	r.reservations = append(r.reservations, reservation)
	r.drawn += drawn
}

// settle settles, as a model call ends, the reservation of its last HTTP attempt to the tokens the
// call spent as its provider reported them (modelpace.Reservation.Settle), since that attempt's
// reply is the one the usage counts: what the call did not use goes back to the quota at once, and
// what it used past that reservation is debt the calls after it wait out. An attempt before it,
// which the service answered with no reply, keeps its charge, and so does every attempt of a call
// whose provider reported no usage, since what it used is then unknown. settle keeps what the call
// drew and spent for the run's log line (answerSteps.settled), adds its usage to the run's
// (Outcome.Usage), and starts the count of the next call's draws.
func (r *answerRun) settle(usage agentloop.Usage) {
	r.pace.Lock()
	charged := callCharge{drawn: r.drawn, spent: SpentTokens(usage)}
	if n := len(r.reservations); n > 0 && usage.Metered {
		r.reservations[n-1].Settle(charged.spent)
	}
	r.reservations, r.drawn = r.reservations[:0], 0
	r.used = agentloop.SumUsage(r.used, usage)
	if r.settled == 0 {
		r.firstCall = usage
	}
	r.settled++
	r.pace.Unlock()
	r.steps.settled(charged)
}

// grow feeds the filter what answer adds to the answer fed so far. A snapshot is the whole of
// the object as far as the model has written it, so its answer is the last one's and more; one
// that is not is a snapshot the model went back on, which the reader has already been given
// what it can be given of, unless a later model call wrote it (beginAgain).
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

// write feeds the filter one piece of the answer, which the model call in flight wrote.
func (r *answerRun) write(filter *answerFilter, delta string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fed.WriteString(delta)
	r.fedEnded = false
	return filter.Write(delta)
}

// answered reports whether any of the answer has reached the filter.
func (r *answerRun) answered() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fed.Len() > 0
}

// answerEnded marks the answer fed so far as written by a model call that has ended, where call,
// the model call of a snapshot or of the reply the run accepts, is later than the call of every
// snapshot before it: every call but an attempt's last ends by calling a tool. agentloop gives
// OnPartial each snapshot with its call, every snapshot of a call before any of the next, on the
// goroutine that feeds the filter, so the mark falls where one call's words end on the card and
// the next call's begin, whatever OnStep, on a goroutine of the SDK's own, has been given by
// then: a call's last snapshots can reach OnPartial after OnStep was given that call or a later
// one.
func (r *answerRun) answerEnded(call int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if call > r.snapshotCall {
		r.snapshotCall = call
		r.fedEnded = r.fed.Len() > 0
	}
}

// beginAgain starts the answer again where answer, the run's answer as far as the model has
// written it, goes back on the answer fed so far, and a model call that has since ended wrote
// that (answerEnded): the words a model wrote as its answer beside a read it called, which the
// answer of the call after the read does not carry on. The reader is sent replace and answer is
// then fed from its first byte (restart), so the reader is shown the answer the run accepts, the
// one the check judges, and never the words a finished call left. A snapshot of the later call
// that is still a start of those words may yet carry them on, and is waited past; the accepted
// answer, which is whole (complete), goes back on them unless it extends them. Within one call a
// snapshot that does not extend the one before is passed over, as grow passes it over.
func (r *answerRun) beginAgain(filter *answerFilter, answer string, complete bool) {
	r.mu.Lock()
	fed := r.fed.String()
	again := r.fedEnded && !strings.HasPrefix(answer, fed) && (complete || !strings.HasPrefix(fed, answer))
	r.mu.Unlock()
	if again {
		r.restart(filter)
	}
}

// replace starts the answer again where a refusal is of a reply some of whose answer had reached
// the filter, and hands the refusal on. The refusal is the check's (check), or that of the
// server's own rules of the attempt's last reply (lastRules). agentloop calls Check only where
// the run has an ask, a model call and time left, so the check's refusal is always followed by
// one more ask, and before that ask's first frame the reader is sent replace (restart); the
// refusal of the last reply is followed by the server's own sentence (Answerer.Run). A reply none
// of whose answer reached the filter is refused with no frame. The run asks again once at most
// (answerAskAgain), so the check replaces its answer once at most, and the server's own rules
// once more at most.
func (r *answerRun) replace(filter *answerFilter, refusal error) error {
	if refusal == nil || !r.answered() {
		return refusal
	}
	r.restart(filter)
	return refusal
}

// restart voids the answer that reached the reader: the reader is sent replace, which voids
// every text, item, cut, changed and none frame of the run, and the answer fed so far and all the
// filter holds of it are dropped, so the next answer is fed from its first byte and withheld
// judges it as a fresh answer. A writer that fails on the frame stops the run's calls, as a
// failed store read does, since neither a refusal nor a snapshot can end the run: Run hands that
// failure back.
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

// end tells the caller what the answer came to, with what the run's model calls used and the
// run's counts, then writes the run's terminal frame.
func (r *answerRun) end(outcome Outcome, terminal func() error) error {
	if r.request.OnOutcome != nil {
		r.pace.Lock()
		outcome.Usage, outcome.FirstCall = r.used, r.firstCall
		r.pace.Unlock()
		outcome.ModelCalls, outcome.Searches, outcome.SeedBodyChars = r.steps.callsMade(), r.searches, r.seedBodies
		if err := r.request.OnOutcome(outcome); err != nil {
			return err
		}
	}
	return terminal()
}

// citeSources names, as sources the answer rests on (answerFilter.Cite), the page of each read
// the run made that backs the answer the reader was given (answerFilter.Shown), in the order
// madeSources gives them: a read that returned a whole number the answer writes and the words do
// not (answerNumbers, madeRead.counts), or whose rows name an issue key the answer writes
// (madeRead.keys). So the card links the page the answer's counts came from, and says the answer
// rests on no source only where no read of the run backs it. An answer that says Dispatch holds
// no answer rests on no read, and a read with no page (Read.Page) names none.
func (r *answerRun) citeSources(filter *answerFilter) error {
	r.mu.Lock()
	answer := filter.Shown()
	var pages []Hit
	if len(r.made) > 0 && !saysNoAnswer(answer) {
		numbers := slices.DeleteFunc(slices.Collect(answerNumbers(answer)), func(number int64) bool {
			return slices.Contains(r.asked, number)
		})
		keys := issueKeys.FindAllString(answer, -1)
		if len(numbers) > 0 || len(keys) > 0 {
			for _, source := range r.madeSources() {
				made := r.made[source]
				if made.answer.Page.Href != "" &&
					(slices.ContainsFunc(numbers, func(number int64) bool { return made.counts[number] }) ||
						slices.ContainsFunc(keys, func(key string) bool { return made.keys[key] })) {
					pages = append(pages, made.answer.Page)
				}
			}
		}
	}
	r.mu.Unlock()
	for _, page := range pages {
		if err := filter.Cite(page); err != nil {
			return err
		}
	}
	return nil
}

// saysNoAnswer reports whether text says Dispatch holds no answer: it writes noAnswerWords, in
// any case.
func saysNoAnswer(text string) bool {
	return containsFold([]byte(text), []byte(noAnswerWords))
}

// promptChars is the characters the next HTTP attempt sends, which the quota charges it before it
// is made (modelpace.Charge, Answerer.paced). It counts the request alone, which is what a call can
// be charged for before its reply exists.
func (r *answerRun) promptChars() int {
	return r.prompt + int(r.toolChars.Load())
}

// send hands one event to the stream's writer and keeps its failure, which is the only error a
// run reports to its caller.
func (r *answerRun) send(event Event) error {
	if err := r.emit(event); err != nil {
		r.emitErr = err
		return err
	}
	return nil
}

// readFault records that a store read that failed ended the run, and answers the one code the
// reader is told (readFaultCode): the read's own error is said here, where the run's time fault
// and the provider's refusal are said, so an operator whose store refused a read of an answer
// reads why. It is the one place that error is logged, and it carries no credential and none of
// the question's words.
func (r *answerRun) readFault(ctx context.Context, err error) string {
	code := readFaultCode(ctx, err)
	slog.Warn("going: a store read the answer needed failed", "error", err)
	r.ended(endedReadFault, code)
	return code
}

// ended records how the run ended: how, one of the endings its log line names, and code, the
// code the reader was told.
func (r *answerRun) ended(how, code string) {
	r.ending = runEnding{how: how, code: code}
}

// readFaultCode names what a failed store read ends the run with: its window ended while the
// read, a search or a read tool's, ran, with no model call waiting on a reply, which ends it
// SERVER_BUSY; or the store failed.
func readFaultCode(ctx context.Context, err error) string {
	if isDeadline(ctx, err) {
		return contracts.GoingErrorServerBusy
	}
	return contracts.GoingErrorAnswerFailed
}

// isDeadline reports whether err is this run running out of time: its context passed its
// deadline, or a call could not be made inside the time the run had left (modelpace.ErrPastDeadline,
// which wraps context.DeadlineExceeded). faultCode ends a run whose window ended with
// ANSWER_DID_NOT_ARRIVE where a model call waited on its reply, and with SERVER_BUSY where none
// did; readFaultCode ends a run whose read ran out of time with SERVER_BUSY.
func isDeadline(ctx context.Context, err error) bool {
	return errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)
}

// LeastCallChars is the least byte-count prompt estimate the answerer's pacer uses: the actual system
// prompt and mandatory search tool, including its argument schema. Optional reads, the question,
// search results and structured-output instructions add to it. Boot rejects a quota no greater
// than modelpace.Charge of this size because no complete call would fit.
func LeastCallChars() int {
	return PromptChars(answerRules, nil, []agentloop.Tool{(&answerRun{}).searchTool()})
}
