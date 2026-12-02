package answer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// eventsRead are the session events an answer's Oh My Pi writes (set_event_filter): the start and
// end of each message, from which the engine counts the model calls, reads their tokens and why
// each stopped, and reads Oh My Pi's own refusals of reply calls (refusedReply), and notices, which
// it logs. Host tool calls, their cancels, extension UI requests and the prompt's result are no
// session events, and come whatever the filter says.
var eventsRead = []string{omprpc.TypeMessageStart, omprpc.TypeMessageEnd, omprpc.TypeNotice}

// commandWait bounds each command the engine sends before the prompt, within the answer's own
// time bound.
const commandWait = 30 * time.Second

// abortWait bounds the abort that ends an answer, after which the process is closed whatever it
// answered (omprpc.Client.Close).
const abortWait = 5 * time.Second

// exitWait bounds the wait for an answer's process to exit once its output has ended or a command
// could not be written to it (exited): a process that stops exits at once then, and stop ends one
// that has not exited by the end of the wait.
const exitWait = 5 * time.Second

// run is one answer: the request, the process that answers it, and what the process's events said
// so far. Only the goroutine running answer touches it, but for the tool calls it starts, which
// hand their outputs back on done.
type run struct {
	e   *Engine
	req Request
	log *slog.Logger

	client *omprpc.Client
	// work is the answer's working directory, which the answer removes once its process has ended.
	work string
	// ready is whether the process wrote its ready frame, and reads commands.
	ready    bool
	promptID string
	model    string
	price    config.AnswerPrice

	// calls counts the model calls (the assistant messages Oh My Pi started), and lastCall is
	// whether the last one the model_calls bound allows has started.
	calls    int
	lastCall bool
	usage    Usage
	metered  bool
	// hosted are the model's tool-call ids of the reply calls Oh My Pi handed the engine
	// (host_tool_call), and refused is why the latest reply out of form was refused, "" when none
	// was.
	hosted  map[string]bool
	refused string

	// seq is the last seq taken, made each tool's calls by name, each counted on from Earlier.
	seq  int
	made map[string]int
	// running are the tool calls running now, by host call id; done takes each one's output.
	running   map[string]*toolRun
	done      chan toolDone
	toolCtx   context.Context
	searches  int
	searchUSD float64
}

// toolRun is one tool call running, and whether Oh My Pi withdrew it.
type toolRun struct {
	cancel    context.CancelFunc
	withdrawn bool
}

// toolDone is a tool call's output, for its host call id.
type toolDone struct {
	id  string
	out toolOutput
}

// ending is how an answer's run ended: a reply in form, or a fault with its detail. held is a reply
// an earlier run's model made, which the session holds (the restart read): no model call of this
// run made it.
type ending struct {
	form   *form
	held   bool
	fault  Fault
	detail string
}

// faulted is an ending with fault and the detail format makes.
func faulted(fault Fault, format string, args ...any) ending {
	return ending{fault: fault, detail: fmt.Sprintf(format, args...)}
}

// ended is the ending of an answer the daemon ended (Ended), by End or Close, whose causes say so,
// or by ending the context it gave Answer, which is the daemon stopping.
func ended(parent context.Context) ending {
	cause := context.Cause(parent)
	if errors.Is(cause, errEnded) || errors.Is(cause, errClosed) {
		return faulted(Ended, "%v", cause)
	}
	return faulted(Ended, "the daemon's context for the answer ended: %v", cause)
}

// answer runs the answer under its own time bound and turns its ending into the Reply.
func (r *run) answer(parent context.Context) Reply {
	ctx, cancel := boundedContext(parent, r.e.answers.Bounds.Answer)
	defer cancel()
	r.made, r.running, r.done, r.hosted = map[string]int{}, map[string]*toolRun{}, make(chan toolDone), map[string]bool{}
	for _, call := range r.req.Earlier {
		r.made[call.Tool]++
		r.seq = max(r.seq, call.Seq)
	}
	// A tool call ends when it finishes, when Oh My Pi withdraws it, at the end of the answer, or
	// when the daemon ends the answer: never at the time bound alone, which the abort that ends the
	// answer already turns into the withdrawal of every call still running.
	var toolCancel context.CancelFunc
	r.toolCtx, toolCancel = context.WithCancel(parent)
	defer toolCancel()
	end := r.converse(ctx, parent)
	r.stop()
	_ = os.RemoveAll(r.work)
	reply := Reply{
		Model: r.model, Calls: r.calls, Usage: r.usage, WebSearches: r.searches, WebSearchUSD: r.searchUSD,
		CostUSD: costOf(r.usage, r.price) + r.searchUSD,
	}
	switch {
	case end.form == nil:
		reply.Fault, reply.Detail = end.fault, end.detail
	case !r.metered && !end.held:
		// The answer replied and nothing counted it, so its cost is unknown and the day's spend
		// would not move: the reply is dropped rather than given away.
		reply.Fault, reply.Detail = Unmetered, fmt.Sprintf("the provider reported no tokens for the answer's %d model call(s)", r.calls)
	default:
		reply.Kind, reply.Text, reply.Needs = end.form.kind, end.form.text, end.form.needs
	}
	return reply
}

// converse starts the answer's Oh My Pi, offers the tools and checks the tools the process holds;
// for a question answered again (Request.Again), it reads what the session holds of the earlier
// runs (restartRead), and answers with the reply one of them made, if any; it checks the session's
// model, sends the prompt (the question's, with the calls the daemon recorded of an earlier run
// where the session does not show the question's prompt, or, where the session shows an earlier
// run cut off, the one that has the model finish it) and reads the process's frames until the
// answer ends.
func (r *run) converse(ctx, parent context.Context) ending {
	if err := r.e.writeConfiguration(); err != nil {
		r.log.Warn("answers: the configuration directory could not be written again; what was last written stands", "err", err)
	}
	work, err := r.e.workDir()
	if err != nil {
		return faulted(OmpFailed, "make the answer's working directory: %v", err)
	}
	r.work = work
	p := r.e.process(r.req, work)
	path, args := r.e.launch(p)
	r.client, err = omprpc.Start(omprpc.Spec{Path: path, Args: args, Env: p.env, Dir: p.dir, Start: r.e.start, Log: r.log})
	if err != nil {
		return faulted(OmpFailed, "%v", err)
	}
	if _, err := r.client.Ready(ctx); err != nil {
		return r.broke(ctx, parent, "start", err)
	}
	r.ready = true
	state, end := r.offer(ctx, parent)
	if end.fault != "" {
		return end
	}
	if end := r.checkTools(state); end.fault != "" {
		return end
	}
	if state.Model != nil {
		r.model = state.Model.Provider + "/" + state.Model.ID
	}
	var before earlier
	if r.req.Again {
		var end ending
		if before, end = r.restartRead(ctx, parent); end.fault != "" {
			return end
		}
		if before.reply != nil {
			return ending{form: before.reply, held: true}
		}
		r.seq = max(r.seq, before.seq)
	}
	if end := r.checkModel(state); end.fault != "" {
		return end
	}
	var prompt string
	if before.asked {
		prompt = continuationText(r.req, before.lacking)
	} else {
		prompt = promptText(r.req, r.e.answers.Bounds, before.lacking)
	}
	callCtx, cancel := context.WithTimeout(ctx, commandWait)
	r.promptID, err = r.client.Prompt(callCtx, prompt)
	cancel()
	if err != nil {
		return r.broke(ctx, parent, "prompt", err)
	}
	return r.read(ctx, parent)
}

// offer sets the event filter and the host tools, and reads the state the process answers with.
func (r *run) offer(ctx, parent context.Context) (omprpc.State, ending) {
	callCtx, cancel := context.WithTimeout(ctx, commandWait)
	defer cancel()
	if err := r.client.SetEventFilter(callCtx, eventsRead); err != nil {
		return omprpc.State{}, r.broke(ctx, parent, "set_event_filter", err)
	}
	if _, err := r.client.SetHostTools(callCtx, hostTools(r.req)); err != nil {
		return omprpc.State{}, r.broke(ctx, parent, "set_host_tools", err)
	}
	state, err := r.client.GetState(callCtx)
	if err != nil {
		return omprpc.State{}, r.broke(ctx, parent, "get_state", err)
	}
	return state, ending{}
}

// restartRead reads, through the process, what the session holds of the question from its earlier
// runs (earlierReader), once the tools are checked and before anything is asked of the model.
func (r *run) restartRead(ctx, parent context.Context) (earlier, ending) {
	reader := newEarlierReader(r.req)
	if err := r.client.EachMessage(ctx, reader.take); err != nil {
		return earlier{}, r.broke(ctx, parent, "get_messages_page", err)
	}
	return reader.result(), ending{}
}

// broke is the ending of an answer whose command what failed with err: the daemon ending the
// answer is Ended, the time bound AnswerSeconds, a process whose output ended or that the command
// could not be written to is how it exited (exited), and anything else the process's (OmpFailed).
func (r *run) broke(ctx, parent context.Context, what string, err error) ending {
	switch {
	case parent.Err() != nil:
		return ended(parent)
	case errors.Is(context.Cause(ctx), errAnswerSeconds):
		return faulted(AnswerSeconds, "the answer ran to its %s bound before Oh My Pi answered %s", r.e.answers.Bounds.Answer, what)
	case errors.Is(err, omprpc.ErrExited), errors.Is(err, omprpc.ErrWrite):
		return r.exited(ctx, parent, what, err)
	}
	return faulted(OmpFailed, "%s: %v", what, err)
}

// exited is the ending of an answer whose process's output ended, or that took no more commands
// (err), at what, once the process has exited: Lease where it stopped because another process
// writes the session (omprpc.Client.SessionHeld), else OmpFailed, with how it exited and its
// stderr. The wait for that exit ends at the answer's time bound (AnswerSeconds), as the daemon
// ends the answer (Ended), and after exitWait (OmpFailed, with err); stop then ends the process.
func (r *run) exited(ctx, parent context.Context, what string, err error) ending {
	wait := time.NewTimer(exitWait)
	defer wait.Stop()
	select {
	case <-r.client.Exited():
	case <-ctx.Done():
		if parent.Err() != nil {
			return ended(parent)
		}
		return faulted(AnswerSeconds, "the answer ran to its %s bound before Oh My Pi exited at %s", r.e.answers.Bounds.Answer, what)
	case <-wait.C:
		return faulted(OmpFailed, "%s: %v; Oh My Pi had not exited %s later", what, err, exitWait)
	}
	if r.client.SessionHeld() {
		return faulted(Lease, "Oh My Pi stopped at %s, since another process writes session %s: %s", what, r.req.Agent.Session, strings.TrimSpace(r.client.Stderr()))
	}
	return faulted(OmpFailed, "Oh My Pi exited at %s (%v): %s", what, r.client.ExitErr(), r.client.Stderr())
}

// checkTools reads the tools the process offers the model, before anything is asked of it: they
// must be exactly the ones the engine offered; one more, as an extension or an MCP server adds, or
// one fewer is ToolList.
func (r *run) checkTools(state omprpc.State) ending {
	offered := []string{replyTool}
	for _, t := range r.req.offeredTools() {
		offered = append(offered, t.name)
	}
	listed := []string{}
	for _, t := range state.DumpTools {
		listed = append(listed, t.Name)
	}
	slices.Sort(offered)
	slices.Sort(listed)
	if !slices.Equal(offered, listed) {
		return faulted(ToolList, "Oh My Pi offers the model the tools %s, and the engine offered %s", strings.Join(listed, ", "), strings.Join(offered, ", "))
	}
	return ending{}
}

// checkModel reads the session's model before the prompt, in this order: there must be one, on a
// provider answers.providers names (NoProvider); answers.prices must price it (NoPrice); and the
// routes must give it the output_tokens bound as its output limit (NoProvider). The provider is
// read before the price because config's readAnswerPrices holds every price's provider to one
// answers.providers names, so a model on any other provider is priced by nothing either, and what
// it lacks is the provider. The price is read before the output limit because the routes give the
// bound to each model a provider of answers.providers lists or overrides and to each model of it
// answers.prices prices (routes): a model Oh My Pi serves as one of its built-in models that
// answers.prices does not price keeps Oh My Pi's own output limit, and what it lacks is the price,
// not a provider. The provider's key is Oh My Pi's to read at the model call (keyCommand): one that
// cannot be read fails that call (ProviderError, result).
func (r *run) checkModel(state omprpc.State) ending {
	if state.Model == nil {
		return faulted(NoProvider, "Oh My Pi resumed session %s on no model", r.req.Agent.Session)
	}
	provider := config.AnswerProvider(state.Model.Provider)
	if _, ok := r.e.answers.Providers[provider]; !ok {
		return faulted(NoProvider, "the session's model %s is on a provider answers.providers does not name", r.model)
	}
	price, ok := r.e.answers.Prices[r.model]
	if !ok {
		return faulted(NoPrice, "answers.prices prices no %s", r.model)
	}
	if bound := r.e.answers.Bounds.OutputTokens; state.Model.MaxTokens != bound {
		return faulted(NoProvider, "the routes give the session's model %s an output limit of %d, not the output_tokens bound %d", r.model, state.Model.MaxTokens, bound)
	}
	r.price = price
	return ending{}
}

// read reads the process's frames and the tool calls' outputs until the answer ends.
func (r *run) read(ctx, parent context.Context) ending {
	events := r.client.Events()
	for {
		select {
		case frame, ok := <-events:
			if !ok {
				return r.exited(ctx, parent, "the answer", omprpc.ErrExited)
			}
			if end, over := r.handle(frame); over {
				return end
			}
		case done := <-r.done:
			r.finished(done, true)
		case <-ctx.Done():
			if parent.Err() != nil {
				return ended(parent)
			}
			return faulted(AnswerSeconds, "the answer ran to its %s bound", r.e.answers.Bounds.Answer)
		}
	}
}

// handle reads one frame, and answers whether the answer is over and how it ended. A model call
// cut at the output_tokens bound (StopLength) ends the answer at its message_end, as Length: Oh My
// Pi runs no tool call of a cut message, a complete reply call among them, and hands none to the
// engine, answering each itself as not run, and then starts the next model call by itself. The
// prompt's result (result) comes only after a model call that calls no tool, so an answer that
// waited for it would run on to the model_calls bound. Ending at the message_end, the engine reads
// the fault before the next model call's message_start; the abort that ends the answer (stop)
// races that call, though, since no host tool call of the cut message is left pending to hold Oh
// My Pi, so a second request may reach the provider, and its tokens are not counted. A model call
// that fails or is aborted ends the answer at the prompt's result (result) whatever calls it
// completed, a reply call among them: Oh My Pi runs none of them, hands none to the engine and
// answers each itself as not run, which refusedReply reads as no refusal of the reply.
func (r *run) handle(frame omprpc.Frame) (ending, bool) {
	switch frame.Type {
	case omprpc.TypeMessageStart:
		var event omprpc.MessageEvent
		if frame.Decode(&event) != nil || event.Message.Role != omprpc.RoleAssistant {
			return ending{}, false
		}
		r.calls++
		if bound := r.e.answers.Bounds.ModelCalls; r.calls > bound {
			return faulted(ModelCalls, "Oh My Pi started model call %d, past the model_calls bound of %d", r.calls, bound), true
		}
		r.lastCall = r.calls == r.e.answers.Bounds.ModelCalls
	case omprpc.TypeMessageEnd:
		var event omprpc.MessageEvent
		if frame.Decode(&event) != nil {
			return ending{}, false
		}
		if event.Message.Role == omprpc.RoleToolResult {
			return r.refusedReply(event.Message)
		}
		if event.Message.Role != omprpc.RoleAssistant {
			return ending{}, false
		}
		r.count(event.Message.Usage)
		switch {
		case event.Message.StopReason == omprpc.StopLength:
			return faulted(Length, "model call %d was cut at the output_tokens bound of %d", r.calls, r.e.answers.Bounds.OutputTokens), true
		case r.lastCall && event.Message.StopReason == omprpc.StopToolUse && !callsReply(event.Message):
			return faulted(ModelCalls, "the answer's last allowed model call, %d of the model_calls bound, called tools and no reply", r.calls), true
		}
	case omprpc.TypeHostToolCall:
		var call omprpc.HostToolCall
		if err := frame.Decode(&call); err != nil {
			r.log.Warn("answers: a host tool call that does not decode", "err", err)
			return ending{}, false
		}
		if call.ToolName == replyTool {
			r.hosted[call.ToolCallID] = true
			return r.reply(call)
		}
		r.startTool(call)
	case omprpc.TypeHostToolCancel:
		var cancel omprpc.HostToolCancel
		if frame.Decode(&cancel) == nil {
			if running := r.running[cancel.TargetID]; running != nil {
				running.withdrawn = true
				running.cancel()
			}
		}
	case omprpc.TypePromptResult:
		var result omprpc.PromptResult
		if frame.Decode(&result) != nil || result.ID != r.promptID {
			return ending{}, false
		}
		return r.result(result), true
	case omprpc.TypeUIRequest:
		var request omprpc.UIRequest
		if frame.Decode(&request) == nil && request.Dialog() {
			// No one answers a dialog for a stopped agent.
			if err := r.client.CancelUIRequest(request.ID); err != nil {
				r.log.Warn("answers: decline Oh My Pi's dialog", "method", request.Method, "err", err)
			}
		}
	case omprpc.TypeNotice:
		var notice omprpc.Notice
		if frame.Decode(&notice) == nil {
			r.log.Info("answers: Oh My Pi notice", "session", r.req.Agent.Session, "level", notice.Level, "source", notice.Source, "message", notice.Message)
		}
	}
	return ending{}, false
}

// count adds one model call's tokens to the answer's.
func (r *run) count(usage *omprpc.Usage) {
	if usage == nil {
		return
	}
	r.usage.InputTokens += usage.Input
	r.usage.OutputTokens += usage.Output
	r.usage.CacheReadTokens += usage.CacheRead
	r.usage.CacheWriteTokens += usage.CacheWrite
	r.usage.ReasoningTokens += usage.ReasoningTokens
	if usage.Input+usage.Output+usage.CacheRead+usage.CacheWrite > 0 {
		r.metered = true
	}
}

// callsReply says whether an assistant message calls the reply tool.
func callsReply(message omprpc.Message) bool {
	return slices.ContainsFunc(message.Blocks(), func(block omprpc.Block) bool {
		return block.Type == omprpc.BlockToolCall && block.Name == replyTool
	})
}

// reply reads one reply call. Oh My Pi checks none of the form but the object's own type
// (replySchema), so it hands the engine every reply call whose arguments it can read as a JSON
// object. The first in form is the answer, and the answer is over: the call is left pending, so Oh
// My Pi cannot start another model call, and the abort that ends the answer (stop) withdraws it,
// with every other call of its turn, so no later reply is ever read or run. Answering it first
// would complete the turn, and Oh My Pi starts the next model call as soon as a turn's calls are
// answered, before an abort sent right after can reach it: the pin's host tool result has no
// member that ends the turn (HostToolResultPayload, rpc wire/frames.ts). So Oh My Pi records the
// reply call as aborted, which the prompt tells the agent to expect (systemPrompt). A reply out of
// form is answered as an error result naming the rule it broke, which the model may reply again
// after within the bounds, except on the last allowed model call, where the call is left pending
// the same way and it ends the answer as Malformed.
func (r *run) reply(call omprpc.HostToolCall) (ending, bool) {
	f, err := parseReply(call.Arguments, r.req.MayAskNothing)
	if err != nil {
		r.refused = err.Error()
		if r.lastCall {
			return faulted(Malformed, "%s, on the answer's last allowed model call", r.refused), true
		}
		r.send(call.ID, "Your reply is not in the reply form, so it reaches no one: "+r.refused+". Call reply again with kind, text and needs.", true)
		return ending{}, false
	}
	return ending{form: &f}, true
}

// refusedReply reads one tool result's message_end. An error result of a reply call that Oh My Pi
// never handed the engine (hosted), and that it did not mark as written for a call it never ran
// (omprpc.Details.Synthetic), is Oh My Pi's own refusal of the call's arguments: it refuses a call
// whose arguments it cannot read as a JSON object, no JSON whatever the schema and JSON of any
// other type, such as `[]` or `"answered"`, for the schema's object type (replySchema), answers it
// with that error and calls the model again. Such a call is a reply out of form, recorded as
// run.reply records one (refused): before the last allowed model call nothing more is done, since
// Oh My Pi's own error result already asks the model again; on the last allowed model call it ends
// the answer as Malformed, with Oh My Pi's refusal. The engine reads that result before the next
// model call's message_start, so the answer ends Malformed whatever Oh My Pi does next; but no host
// tool call of the turn is left pending to hold Oh My Pi, so the abort that ends the answer (stop)
// races the model call it starts by itself, a second request may reach the provider, and its
// tokens are not counted. A result Oh My Pi marks as its own says only that the call was not run,
// and is no refusal: it writes one for each complete call of a model call that failed or was
// aborted, before the prompt's result that carries the failure (result, ProviderError or
// CyberPolicy), and for each of a model call cut at the output bound, which ends the answer at its
// own message_end (handle, Length). Read as a refusal, it would end a failed last allowed model
// call as Malformed before the prompt's result could, and leave refused set by a failed earlier
// one that Oh My Pi tries again, so a run that then ended with no reply would end Malformed rather
// than NoReply.
func (r *run) refusedReply(message omprpc.Message) (ending, bool) {
	if message.ToolName != replyTool || !message.IsError || message.Details.Synthetic || r.hosted[message.ToolCallID] {
		return ending{}, false
	}
	refusal := strings.TrimSpace(message.Text())
	r.refused = "Oh My Pi refused the reply call: " + refusal
	if r.lastCall {
		return faulted(Malformed, "Oh My Pi refused the reply call on the answer's last allowed model call: %s", refusal), true
	}
	return ending{}, false
}

// result is how the prompt's result ends an answer that had no reply in form: a model call that
// failed (CyberPolicy for OpenAI's cyber-policy refusal, else ProviderError), or a run that ended
// after a reply out of form (Malformed) or with no reply (NoReply). A model call cut at the output
// bound ends the answer before the prompt's result can (handle).
func (r *run) result(result omprpc.PromptResult) ending {
	switch result.Status {
	case omprpc.PromptFailed:
		if result.Error == nil {
			return faulted(ProviderError, "the run failed and Oh My Pi named no error")
		}
		if result.Error.Code == claim.TurnCodeCyberPolicy {
			return faulted(CyberPolicy, "%s", result.Error.Message)
		}
		if result.Error.HTTPStatus != 0 {
			return faulted(ProviderError, "%s %s: HTTP %d: %s", result.Error.Provider, result.Error.Model, result.Error.HTTPStatus, result.Error.Message)
		}
		return faulted(ProviderError, "%s", result.Error.Message)
	case omprpc.PromptAborted:
		return faulted(NoReply, "Oh My Pi aborted the run before any reply in form")
	}
	if r.refused != "" {
		return faulted(Malformed, "the run ended after a reply out of form: %s", r.refused)
	}
	return faulted(NoReply, "the run ended with no reply")
}

// startTool starts one call of a loop tool. Every call takes the next seq, counted on from the
// earlier run's (Request.Earlier); one the engine runs takes its tool's next number too, which that
// tool's bound reads. A call of no offered tool, one made on the last allowed model call, and,
// while the project is paused, a gh or dispatch call that writes, are answered with their refusal
// and never handed to their tool. A call the engine runs runs on a goroutine of its own, on a hold
// mark of its own (store.ForConcurrentWorker): Oh My Pi hands the engine every call of one turn at
// once (a host tool's concurrency is shared), and each tool records its call in the store through
// the context it is given (StartAnswerToolCall, FinishAnswerToolCall), so on the answer's one mark
// a call inside one of those transactions would have the pool refuse the other calls' records
// (store.ErrNestedAcquire): a start refused is a call not run, a finish refused a call that ran
// with no outcome recorded. The engine makes no store call of its own while its calls run, so a
// fresh mark hides no connection the answer holds.
func (r *run) startTool(call omprpc.HostToolCall) {
	offered := r.req.offeredTools()
	i := slices.IndexFunc(offered, func(t tool) bool { return t.name == call.ToolName })
	if i < 0 {
		r.send(call.ID, fmt.Sprintf("refused: this answer offers no tool %q", call.ToolName), true)
		return
	}
	t := offered[i]
	r.seq++
	seq := r.seq
	if r.lastCall {
		r.send(call.ID, lastCallRefusal, true)
		return
	}
	if t.writes != nil && r.req.paused() && t.writes(argsOf(call.Arguments)) {
		r.send(call.ID, pausedRefusal, true)
		return
	}
	r.made[t.name]++
	n := r.made[t.name]
	ctx, cancel := context.WithCancel(store.ForConcurrentWorker(r.toolCtx))
	r.running[call.ID] = &toolRun{cancel: cancel}
	input := call.Arguments
	go func() {
		r.done <- toolDone{id: call.ID, out: t.run(ctx, r.req, seq, n, input)}
	}()
}

// finished takes one tool call's output: what a web search cost counts whatever came of the call,
// and the output goes to Oh My Pi as the call's result unless Oh My Pi withdrew the call or the
// answer is over (deliver false).
func (r *run) finished(done toolDone, deliver bool) {
	running := r.running[done.id]
	delete(r.running, done.id)
	r.searches += done.out.searches
	r.searchUSD += done.out.usd
	if running == nil {
		return
	}
	running.cancel()
	if deliver && !running.withdrawn {
		r.send(done.id, done.out.text, done.out.isError)
	}
}

// send answers the host tool call id.
func (r *run) send(id, text string, isError bool) {
	if err := r.client.HostToolResult(id, text, isError); err != nil {
		r.log.Warn("answers: answer a host tool call", "err", err)
	}
}

// stop ends the answer's process: abort first, where the process reads commands, so the model
// makes no further call and every host tool call still pending is withdrawn; then every tool call
// still running is withdrawn as Oh My Pi withdraws it, and waited for, its cost counted; then the
// process is closed and reaped (omprpc.Client.Close, which signals one that never got ready at
// once).
func (r *run) stop() {
	if r.client == nil {
		return
	}
	select {
	case <-r.client.Exited():
	default:
		if r.ready {
			ctx, cancel := context.WithTimeout(context.Background(), abortWait)
			if err := r.client.Abort(ctx); err != nil && !errors.Is(err, omprpc.ErrExited) {
				r.log.Warn("answers: abort the answer's Oh My Pi", "session", r.req.Agent.Session, "err", err)
			}
			cancel()
		}
	}
	for _, running := range r.running {
		running.cancel()
	}
	for len(r.running) > 0 {
		r.finished(<-r.done, false)
	}
	r.client.Close()
}
