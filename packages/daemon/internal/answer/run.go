package answer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/answerrunner"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// eventsRead are the session events an answer's Oh My Pi writes (set_event_filter): the start and
// end of each message, from which the engine counts the model calls, reads their tokens and why
// each stopped, and reads Oh My Pi's own refusals of reply calls (refusedReply); the end of each
// tool call, on which a reply held until its turn's other calls have ended waits (holdReply); the
// thinking level `auto` settles before a prompt, which tells that its classifier may have called a
// model (judge); and notices, which it logs. Host tool calls, their cancels, extension UI requests
// and the prompt's result are no session events, and come whatever the filter says.
var eventsRead = []string{omprpc.TypeMessageStart, omprpc.TypeMessageEnd, omprpc.TypeToolExecutionEnd, omprpc.TypeThinkingLevelChanged, omprpc.TypeNotice}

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

	client     *omprpc.Client
	runnerExit *answerrunner.ExitWatch
	// work is the answer's working directory, which the answer removes once its process has ended.
	work string
	// ready is whether the process wrote its ready frame, and reads commands.
	ready    bool
	promptID string
	model    string

	// calls counts the model calls (the assistant messages Oh My Pi started), and lastCall is
	// whether the last one the model_calls bound allows has started. usage and modelUSD are what
	// those calls used and cost, each call at the answers.prices price of the model its message
	// names (count); metered is whether any of them reported a token; and unpriced, where set, is
	// the fault of a call whose tokens no price prices (NoPrice), which ends a reply with it in
	// place of the reply.
	calls    int
	lastCall bool
	usage    Usage
	modelUSD float64
	metered  bool
	unpriced ending
	// refused is why the latest reply out of form was refused, "" when none was.
	refused string
	// turn are the model's tool-call ids of the latest assistant message's calls but its reply calls,
	// and resulted those of them Oh My Pi ended (tool_execution_end). pendingReply is the reply in
	// form the engine took while a call of turn had not ended yet: the answer ends with it once each
	// has (holdReply).
	turn         []string
	resulted     map[string]bool
	pendingReply *form

	// started is when the answer started, and leaf the session's leaf entry before its prompt, ""
	// where it was not read (omprpc.Client.Leaf); judged is whether the session's `auto` thinking
	// level settled during the answer, its classifier maybe calling a model (judge); judgeUsage and
	// judgeUSD are what those calls used and cost at answers.prices, and judgeFault, where set, the
	// fault of a classifier call the answer cannot price or could not read, which ends a reply with
	// it in place of the reply.
	started    time.Time
	leaf       string
	judged     bool
	judgeUsage Usage
	judgeUSD   float64
	judgeFault ending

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
	r.made, r.running, r.done, r.resulted = map[string]int{}, map[string]*toolRun{}, make(chan toolDone), map[string]bool{}
	r.started = time.Now()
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
	if err := r.stop(parent); err != nil {
		end = faulted(RunnerExitUnknown, "%v", err)
	}
	// Under OMP_SESSION_EXCLUSIVE=1 a process whose session another process took or replaced seals
	// the session at once and exits a short while later, once it has released its claims
	// (#stopExclusive, session/session-manager.ts at the pin), so the time bound or a reply the
	// sealed session never holds can end the answer first. Whatever ended the answer but the
	// daemon, a process that stopped so is the lease fault: nothing is posted.
	if end.fault != Ended && end.fault != Lease && end.fault != RunnerExitUnknown && r.client != nil && r.client.SessionHeld() {
		end = faulted(Lease, "Oh My Pi stopped during the answer, since another process writes session %s: %s", r.req.Agent.Session, strings.TrimSpace(r.client.Stderr()))
	}
	if end.form != nil && r.unpriced.fault != "" {
		end = r.unpriced
	}
	if end.form != nil && r.judgeFault.fault != "" {
		end = r.judgeFault
	}
	if r.work != "" && end.fault != RunnerExitUnknown {
		_ = os.RemoveAll(r.work)
		_ = os.Remove(settingsFile(r.work))
	}
	reply := Reply{
		Model: r.model, Calls: r.calls, Usage: r.usage.plus(r.judgeUsage), WebSearches: r.searches, WebSearchUSD: r.searchUSD,
		CostUSD: r.modelUSD + r.judgeUSD + r.searchUSD,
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

// The RPC client calls the starter's completion callback after its local cmd.Wait. For a
// sidecar that child is the relay; the runner's evidence travels in a separate pipe.
func (r *run) startAnswerChild(cmd *exec.Cmd) (func(), error) {
	if r.e.answers.RunnerSocket != "" {
		watch, writer, err := answerrunner.WatchExit(cmd)
		if err != nil {
			return nil, err
		}
		defer writer.Close()
		done, err := r.e.start(cmd)
		if err != nil {
			_ = watch.Close()
			return nil, err
		}
		r.runnerExit = watch
		return done, nil
	}
	done, err := r.e.start(cmd)
	if err != nil {
		return nil, err
	}
	ticks := answerChildStartTicks(cmd.Process.Pid)
	return func() {
		if state := cmd.ProcessState; state != nil {
			r.log.Info("answers: RPC child exited", "question", r.req.Question.ID, "session", r.req.Agent.Session,
				"child_kind", "omp", "pid", state.Pid(), "process_start_ticks", ticks,
				"exit_status", state.ExitCode(), "exit_result", state.String())
		}
		done()
	}, nil
}

// /proc supplies the Linux start identity (field 22) independently of the wall clock.
// A missing procfs observation is not a runtime failure.
func answerChildStartTicks(pid int) string {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	stat := string(raw)
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return ""
	}
	fields := strings.Fields(stat[end+1:])
	const startTicks = 22 - 3
	if len(fields) <= startTicks {
		return ""
	}
	ticks := fields[startTicks]
	if n, err := strconv.ParseUint(ticks, 10, 64); err != nil || n == 0 {
		return ""
	}
	return ticks
}

// converse writes the answer's own settings, with the request's fallback chains
// (writeAnswerSettings), starts the answer's Oh My Pi, offers the tools and checks the tools the
// process holds; for a question answered again (Request.Again), it reads what the session holds of
// the earlier runs (restartRead), and answers with the reply one of them made, if any; it checks
// the session's model, sends the prompt (the question's where the session does not show the
// question's prompt, or, where the session shows an earlier run cut off, the one that has the
// model finish it, each with every call the daemon recorded of the earlier runs) and reads the
// process's frames until the answer ends.
func (r *run) converse(ctx, parent context.Context) ending {
	if err := r.e.writeConfiguration(); err != nil {
		r.log.Warn("answers: the configuration directory could not be written again; what was last written stands", "err", err)
	}
	work, err := r.e.workDir()
	if err != nil {
		return faulted(OmpFailed, "make the answer's working directory: %v", err)
	}
	r.work = work
	if err := r.e.writeAnswerSettings(r.req, work); err != nil {
		return faulted(OmpFailed, "%v", err)
	}
	p := r.e.process(r.req, work)
	path, args := r.e.launch(p)
	spec := omprpc.Spec{Path: path, Args: args, Env: p.env, Dir: p.dir, Start: r.startAnswerChild, Log: r.log}
	if r.e.answers.RunnerSocket != "" {
		spec.RelayContext = ctx
	}
	r.client, err = omprpc.Start(spec)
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
	}
	if end := r.checkModel(state); end.fault != "" {
		return end
	}
	var prompt string
	if before.asked {
		prompt = continuationText(r.req)
	} else {
		prompt = promptText(r.req, r.e.answers.Bounds)
	}
	callCtx, cancel := context.WithTimeout(ctx, commandWait)
	defer cancel()
	// The session's leaf before the prompt, from which the judge reads only what the answer writes
	// (judge); where it cannot be read, the judge reads every entry, the answer's by their time.
	if r.leaf, err = r.client.Leaf(callCtx); err != nil {
		r.log.Warn("answers: the session's leaf could not be read; a judge read reads every entry", "session", r.req.Agent.Session, "err", err)
	}
	r.promptID, err = r.client.Prompt(callCtx, prompt)
	if err != nil {
		return r.broke(ctx, parent, "prompt", err)
	}
	return r.read(ctx, parent)
}

// offer negotiates RPC protocol 2, so a session holding a message past Oh My Pi's 1 MiB line bound
// is read whole (omprpc.Client.NegotiateProtocol); turns Oh My Pi's own compaction off for the
// process (omprpc.Client.SetAutoCompaction), since a compaction calls a model whose tokens no
// assistant message reports, before the prompt and between its turns, and writes its summary into
// the agent's own session; sets the event filter and the host tools; and reads the state the
// process answers with.
func (r *run) offer(ctx, parent context.Context) (omprpc.State, ending) {
	callCtx, cancel := context.WithTimeout(ctx, commandWait)
	defer cancel()
	if err := r.client.NegotiateProtocol(callCtx); err != nil {
		return omprpc.State{}, r.broke(ctx, parent, "negotiate_protocol", err)
	}
	if err := r.client.SetAutoCompaction(callCtx, false); err != nil {
		return omprpc.State{}, r.broke(ctx, parent, "set_auto_compaction", err)
	}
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
// one fewer is ToolList. Oh My Pi is ready only once each MCP server it starts has listed its tools
// or failed (Engine.process), so the list holds every tool a server lists at its start. A server
// can still add a tool later, by announcing a changed tool list or by connecting again once its
// connection closes, and the pin has no way to keep MCP servers out of the process or to report
// such a change; the configuration directory, the engine's own, holds no MCP server.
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
// cannot be read fails that call (ProviderError, result). The price of each model call, a call on
// the next model of a fallback chain among them, is read again at its message_start (handle) and
// counted at its message_end (count).
func (r *run) checkModel(state omprpc.State) ending {
	if state.Model == nil {
		return faulted(NoProvider, "Oh My Pi resumed session %s on no model", r.req.Agent.Session)
	}
	provider := config.AnswerProvider(state.Model.Provider)
	if _, ok := r.e.answers.Providers[provider]; !ok {
		return faulted(NoProvider, "the session's model %s is on a provider answers.providers does not name", r.model)
	}
	if !r.priced(r.model) {
		return faulted(NoPrice, "answers.prices prices no %s", r.model)
	}
	if bound := r.e.answers.Bounds.OutputTokens; state.Model.MaxTokens != bound {
		return faulted(NoProvider, "the routes give the session's model %s an output limit of %d, not the output_tokens bound %d", r.model, state.Model.MaxTokens, bound)
	}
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
			if frame.Type == omprpc.TypeThinkingLevelChanged {
				r.judge(ctx, frame)
				continue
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

// handle reads one frame, and answers whether the answer is over and how it ended. It counts a
// model call at its message_start, and ends the answer at a message_start past the model_calls
// bound (ModelCalls), or at the message_start of a call on a model answers.prices does not price
// (NoPrice): Oh My Pi starts such a call when it moves the answer to the next model of a fallback
// chain (Request.FallbackChains), and the message_start names the call's model. That call's
// request can reach the provider before the engine's abort lands: the tokens Oh My Pi reports of it
// before its answer to the abort (afterAbort) count in the answer's Usage and add nothing to its
// CostUSD, since no price prices them (count). It counts each call's tokens and cost at its
// message_end, and ends the answer there where that message names a model no price prices, which
// leaves the answer's cost unknown (NoPrice). On the answer's last allowed model call it ends the
// answer at that call's message_end where no reply in form can follow: a call that failed
// (StopError), as ProviderError, and a call whose calls hold no reply (ModelCalls), whatever its
// stop reason, since Oh My Pi runs the calls of a message that ends with stop reason stop as well as
// toolUse. On any call, a call cut at the output_tokens bound (StopLength) ends the answer at its
// message_end, as Length: Oh My Pi runs no tool call of a cut message, a complete reply call among
// them, and answers each itself as not run, so an answer that waited for the prompt's result would
// run on through Oh My Pi's re-samples of the cut message, up to three in a row
// (MAX_CUT_TOOL_CALL_CONTINUATIONS in agent-loop.ts at the pin), or to the model_calls bound where
// that comes first. A reply call Oh My Pi refuses itself on the last allowed call ends the answer
// at the refused call's result (refusedReply, Malformed).
//
// What holds Oh My Pi after the answer ends is a host tool call the engine leaves pending: Oh My Pi
// calls the model again only once every call of the turn has its result. On the last allowed call
// the engine leaves a reply pending, in form or out of it, and every call of a message whose calls
// hold no reply, since it ends the answer at that message's message_end before it reads them; a
// gh, dispatch or web_search call it reads beside a reply it answers with its last-call refusal
// (startTool), so such a call holds Oh My Pi only where the answer ended before the engine read it.
// So a last call that hands the engine a reply makes no further model request, nor does one whose
// calls hold no reply and that Oh My Pi handed over. On every other path Oh My Pi can start one
// more model request by itself before stop's abort lands, and nothing at the pin makes it wait for
// the engine: the retry of a failure it holds transient (retry.enabled, on by default at the pin,
// which the engine keeps), the move of a failed call to the next model of a fallback chain
// (retry.modelFallback, settings), the malformed-function-call continuation, the call after a
// message cut at the output bound, the call after a message whose calls Oh My Pi refused itself
// (arguments that are no JSON or fail their schema, a tool name it does not hold), and the call
// after a last call whose reply Oh My Pi refused and whose other calls the engine answered first.
// After a last call that ended with none of the rules above, Oh My Pi's unexpected-stop
// continuation of a thinking-only turn, a Codex pause_turn re-sample and a DeepSeek DSML nudge
// start that request too, and the engine ends the answer at its message_start, counting it. On
// each path the answer posts nothing; the engine counts as model calls those whose message_start
// it read while the answer ran, and the tokens of every call Oh My Pi reports before its answer to
// the abort (afterAbort), a request past the bound among them. A request past the bound that
// reaches the provider is a model call past the bound, and its tokens are not counted where Oh My
// Pi reports none of them before that answer: the pin bounds no prompt's model calls, and that gap
// is closed only by a bound Oh My Pi itself enforces before each main-loop request, in its
// beforeModelCall gate, which the engine sets once the pin carries it.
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
		if model := event.Message.Provider + "/" + event.Message.Model; !r.priced(model) {
			return faulted(NoPrice, "Oh My Pi started model call %d on %s, which answers.prices does not price", r.calls, model), true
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
		r.count(event.Message)
		if r.unpriced.fault != "" {
			return r.unpriced, true
		}
		r.turn = otherCalls(event.Message)
		switch message := event.Message; {
		case message.StopReason == omprpc.StopLength:
			return faulted(Length, "model call %d was cut at the output_tokens bound of %d", r.calls, r.e.answers.Bounds.OutputTokens), true
		case r.lastCall && message.StopReason == omprpc.StopError:
			return faulted(ProviderError, "the answer's last allowed model call, %d of the model_calls bound, failed: %s %s: %s", r.calls, message.Provider, message.Model, message.ErrorMessage), true
		case r.lastCall && len(r.turn) > 0 && !callsReply(message):
			return faulted(ModelCalls, "the answer's last allowed model call, %d of the model_calls bound, called tools and no reply", r.calls), true
		}
	case omprpc.TypeToolExecutionEnd:
		// Each call's end, as Oh My Pi makes its result, its own refusal of a call's arguments among
		// them (omprpc.ToolExecutionEnd). The results' message_ends come later, in the order of the
		// message's calls, and none comes past the reply the engine leaves pending, so a held reply
		// waits on this.
		var end omprpc.ToolExecutionEnd
		if frame.Decode(&end) == nil {
			r.resulted[end.ToolCallID] = true
			return r.holdReply()
		}
	case omprpc.TypeHostToolCall:
		var call omprpc.HostToolCall
		if err := frame.Decode(&call); err != nil {
			r.log.Warn("answers: a host tool call that does not decode", "err", err)
			return ending{}, false
		}
		if call.ToolName == replyTool {
			if r.pendingReply != nil {
				// A later reply of the turn whose first reply in form the engine holds: left pending,
				// so it never runs, and withdrawn with the turn's other pending calls at the abort.
				return ending{}, false
			}
			end, over := r.reply(call)
			if over && end.form != nil {
				r.pendingReply = end.form
				return r.holdReply()
			}
			return end, over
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

// count adds one model call's tokens to the answer's, and their cost at the answers.prices price of
// the model the call's message names (`<provider>/<model>`), which need not be the session's: a
// call Oh My Pi moved to the next model of a fallback chain is priced at that model's price, not at
// the session model's. Tokens of a model answers.prices does not price count in Usage and add no
// cost; there the answer's cost is unknown, and unpriced holds the NoPrice fault that ends the
// answer at that message_end (handle) and replaces a reply in form (answer). The engine ends an
// answer at the message_start of a call on such a model, so only a message_end that names another
// model than its start did, or one Oh My Pi reports after the engine's abort (afterAbort), counts
// such tokens.
func (r *run) count(message omprpc.Message) {
	if message.Usage == nil {
		return
	}
	usage := usageOf(*message.Usage)
	r.usage = r.usage.plus(usage)
	if usage.InputTokens+usage.OutputTokens+usage.CacheReadTokens+usage.CacheWriteTokens == 0 {
		return
	}
	r.metered = true
	model := message.Provider + "/" + message.Model
	price, ok := r.e.answers.Prices[model]
	if !ok {
		if r.unpriced.fault == "" {
			r.unpriced = faulted(NoPrice, "a model call on %s, which answers.prices does not price, reported tokens", model)
		}
		return
	}
	r.modelUSD += costOf(usage, price)
}

// priced says whether answers.prices prices model (`<provider>/<model>`).
func (r *run) priced(model string) bool {
	_, ok := r.e.answers.Prices[model]
	return ok
}

// usageOf is the Usage of one message's or one recorded model call's token counts.
func usageOf(usage omprpc.Usage) Usage {
	return Usage{
		InputTokens: usage.Input, OutputTokens: usage.Output, CacheWriteTokens: usage.CacheWrite,
		CacheReadTokens: usage.CacheRead, ReasoningTokens: usage.ReasoningTokens,
	}
}

// judge counts the model calls of the `auto` thinking classifier, once a thinking_level_changed
// event configured AutoThinking tells that it settled the prompt's level. Oh My Pi calls the judge
// role's model for it (settings) before the prompt's first model call, reports those calls in no
// message, and records their tokens in the agent's session as model_usage entries of purpose
// auto-thinking before it writes that event (ModelControls.applyAutoThinkingLevel at the pin), so
// judge reads the session's entries written since its leaf before the prompt (get_entries since
// leaf: what the answer wrote, not the agent's whole session), or every entry where that leaf was
// not read, and counts those of the answer (countJudge). Entries it could not read leave the
// answer's cost unknown (OmpFailed): the answer then ends with that fault in place of a reply in
// form (answer). The judge's calls are no model calls of the answer's: Calls and the model_calls
// bound count the assistant messages alone.
func (r *run) judge(ctx context.Context, frame omprpc.Frame) {
	var event omprpc.ThinkingLevelChanged
	if r.judged || frame.Decode(&event) != nil || event.Configured != omprpc.AutoThinking {
		return
	}
	r.judged = true
	callCtx, cancel := context.WithTimeout(ctx, commandWait)
	defer cancel()
	entries, err := r.client.Entries(callCtx, r.leaf)
	if err != nil {
		r.judgeFault = faulted(OmpFailed, "the session's record of the `auto` thinking classifier's model calls could not be read: %v", err)
		return
	}
	r.countJudge(entries)
}

// countJudge adds to the answer the judge's calls entries record since the answer started: their
// tokens to its Usage, and their cost at answers.prices to its cost. A call of a model
// answers.prices does not price (NoPrice), or one recorded at a time the engine cannot read
// (OmpFailed), leaves the answer's cost unknown, and the answer ends with that fault in place of a
// reply in form (answer).
func (r *run) countJudge(entries []omprpc.Entry) {
	for _, entry := range entries {
		if entry.Type != omprpc.EntryModelUsage || entry.Purpose != omprpc.PurposeAutoThinking || entry.Usage == nil {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, entry.Timestamp)
		if err != nil {
			r.judgeFault = faulted(OmpFailed, "a record of the `auto` thinking classifier's model call has no time the engine reads (%q)", entry.Timestamp)
			continue
		}
		if at.Before(r.started) {
			continue
		}
		usage := usageOf(*entry.Usage)
		r.judgeUsage = r.judgeUsage.plus(usage)
		model := entry.Provider + "/" + entry.Model
		price, ok := r.e.answers.Prices[model]
		if !ok {
			r.judgeFault = faulted(NoPrice, "the `auto` thinking classifier called %s, which answers.prices does not price", model)
			continue
		}
		r.judgeUSD += costOf(usage, price)
	}
}

// callsReply says whether an assistant message calls the reply tool.
func callsReply(message omprpc.Message) bool {
	return slices.ContainsFunc(message.Blocks(), func(block omprpc.Block) bool {
		return block.Type == omprpc.BlockToolCall && block.Name == replyTool
	})
}

// otherCalls are the model's tool-call ids of an assistant message's calls but its reply calls.
func otherCalls(message omprpc.Message) []string {
	var ids []string
	for _, block := range message.Blocks() {
		if block.Type == omprpc.BlockToolCall && block.Name != replyTool {
			ids = append(ids, block.ID)
		}
	}
	return ids
}

// holdReply ends the answer with its reply in form (pendingReply) once every other call of the
// turn that made it has ended (turn, resulted): Oh My Pi starts every call of a turn at once, since
// its host tools share their concurrency, so the turn's gh or dispatch call can be running, or not
// yet handed over, as its reply comes. Ending the answer then would withdraw the call (stop), and a
// reply that says a write was made would reach the asker for a write cut off or never made. The
// reply call is left pending meanwhile, which holds Oh My Pi from any further model call; the
// answer's time bound still ends the answer, with nothing posted.
func (r *run) holdReply() (ending, bool) {
	if r.pendingReply == nil {
		return ending{}, false
	}
	for _, id := range r.turn {
		if !r.resulted[id] {
			return ending{}, false
		}
	}
	return ending{form: r.pendingReply}, true
}

// reply reads one reply call. Oh My Pi checks none of the form but the object's own type
// (replySchema), so it hands the engine every reply call whose arguments it can read as a JSON
// object. The first in form is the answer, and the answer is over once every other call of its
// turn has ended (holdReply): the call is left pending, so Oh My Pi cannot start another model
// call, and the abort that ends the answer (stop) withdraws it, with every later reply of its turn,
// so no later reply is ever read or run. Answering it first would complete the turn, and Oh My Pi
// starts the next model call as soon as a turn's calls are answered, before an abort sent right
// after can reach it: the pin's host tool result has no member that ends the turn
// (HostToolResultPayload, rpc wire/frames.ts). So Oh My Pi records the reply call as aborted, which
// the prompt tells the agent to expect (systemPrompt). A reply out of form is answered as an error
// result naming the rule it broke, which the model may reply again after within the bounds, except
// on the last allowed model call, where the call is left pending the same way and it ends the
// answer as Malformed.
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
// marks as its refusal of the call's arguments (omprpc.Details.ArgumentsRefused), which it writes
// only for a call it never hands the engine, is that refusal: it refuses a call whose arguments it
// cannot read as a JSON object, no JSON whatever the schema and JSON of any other type, such as
// `[]` or `"answered"`, for the schema's object type (replySchema), answers it with that error and
// calls the model again. Such a call is a reply out of form, recorded as run.reply records one
// (refused): before the last allowed model call nothing more is done, since Oh My Pi's own error
// result already asks the model again; on the last allowed model call it ends the answer as
// Malformed, with Oh My Pi's refusal. The engine reads that result before the next model call's
// message_start, so the answer ends Malformed whatever Oh My Pi does next; but where no host tool
// call of the turn is left pending to hold Oh My Pi, the engine having answered the turn's other
// calls with its last-call refusal (startTool) or the turn holding no other call, the abort that
// ends the answer (stop) races the model call Oh My Pi starts by itself, a second request may
// reach the provider, past the bound, and stop counts what Oh My Pi reports of it before its answer
// to the abort. Any other result Oh My Pi writes itself for a reply call it never handed over says
// only that the call was not run, and is no refusal: the one
// it marks as its own (`__synthetic` in its details, which carry no refusal, omprpc.Details) for
// each complete call of a model call that failed, was aborted or was cut at the output bound, and
// the one of a call an abort reached before it started. Read as a refusal, such a result would
// leave refused set, so a run that then ended with no reply would end Malformed rather than
// NoReply. No run at the pin 18.18.6-sami.20261201-121057 reaches that skip: a failed last allowed
// call ends the answer at its message_end first (handle), and before it Oh My Pi either runs a
// complete call of a model call it tries again (that message ends with stop reason toolUse) or ends
// the run failed, which result reads before any refusal. So
// TestAnswerProviderFailureAfterAReplyCallOnTheLastCall covers the skip only together with the
// last-call error stop, while that stop alone covers an error Oh My Pi tries again.
func (r *run) refusedReply(message omprpc.Message) (ending, bool) {
	if message.ToolName != replyTool || !message.IsError || !message.Details.ArgumentsRefused {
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
// failed (ProviderError), or a run that ended after a reply out of form (Malformed) or with no
// reply (NoReply). A model call cut at the output bound ends the answer before the prompt's result
// can (handle).
func (r *run) result(result omprpc.PromptResult) ending {
	switch result.Status {
	case omprpc.PromptFailed:
		if result.Error == nil {
			return faulted(ProviderError, "the run failed and Oh My Pi named no error")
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
// mark of its own (pg.Worker, in the supervise class of the daemon's loops): Oh My Pi hands the
// engine every call of one turn at once (a host tool's concurrency is shared), and each tool
// records its call in the store through the context it is given (StartAnswerToolCall,
// FinishAnswerToolCall), so on the answer's one mark a call inside one of those transactions would
// have the pool refuse the other calls' records (poolguard.ErrNestedAcquire): a start refused is a
// call not run, a finish refused a call that ran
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
	ctx, cancel := context.WithCancel(pg.Worker(r.toolCtx, pg.ClassSupervise))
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
// makes no further call and every host tool call still pending is withdrawn, and then the frames Oh
// My Pi wrote before its answer to the abort are read (afterAbort), so the tokens of a model call
// the abort cut short are counted; then every tool call still running is withdrawn as Oh My Pi
// withdraws it, and waited for, its cost counted; then the process is closed and reaped
// (omprpc.Client.Close, which signals one that never got ready at once).
func (r *run) stop(parent context.Context) error {
	if r.client == nil {
		return nil
	}
	stopCtx := context.Background()
	if r.runnerExit != nil {
		var cancel context.CancelFunc
		stopCtx, cancel = context.WithTimeout(stopCtx, answerrunner.ExitWait)
		defer cancel()
		defer r.runnerExit.Close()
		if parent.Err() != nil {
			r.log.Info("answers: stopping runner child", "session", r.req.Agent.Session, "question", r.req.Question.ID)
		}
	}
	select {
	case <-r.client.Exited():
	default:
		if r.ready {
			ctx, cancel := context.WithTimeout(stopCtx, abortWait)
			switch err := r.client.Abort(ctx); {
			case err == nil:
				r.afterAbort(ctx)
			case !errors.Is(err, omprpc.ErrExited):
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
	if r.runnerExit == nil {
		r.client.Close()
		return nil
	}
	r.client.CloseRelay(stopCtx, parent.Err() != nil)
	exit, err := r.runnerExit.Read(stopCtx)
	if err != nil {
		// A dead relay cannot produce evidence, but it must not cut short the cancellation
		// window and make the gate treat local teardown as a remote exit.
		<-stopCtx.Done()
		return fmt.Errorf("no matching runner exit frame within %s: %w", answerrunner.ExitWait, err)
	}
	r.log.Info("answers: RPC child exited", "question", r.req.Question.ID, "session", r.req.Agent.Session,
		"child_kind", "omp", "pid", exit.PID, "process_start_ticks", strconv.FormatUint(exit.StartTicks, 10),
		"exit_status", exit.Status, "runner_invocation", exit.Invocation)
	return nil
}

// afterAbort reads the frames Oh My Pi wrote before its answer to the engine's abort, which the
// client marks (omprpc.TypeAbortAnswered), and counts the tokens of each assistant message_end
// among them: Oh My Pi writes the message_end of the model call the abort cut short, with the
// tokens it used so far, before that answer (agent-loop.ts at the pin), so an answer that ended at
// its time bound, by the daemon's End, or at a model call Oh My Pi started past the bound counts
// that call's tokens and cost too, at the price of the model its message names (count): a call on a
// model answers.prices does not price, at whose message_start the engine ended the answer
// (NoPrice), adds its tokens and no cost. The call itself was counted at its message_start, or is
// one Oh My Pi started as the answer ended, which the engine does not count as a model call. Each
// other frame is read and set aside: the answer is over. ctx bounds the read, and a process whose
// output ends first ends it.
func (r *run) afterAbort(ctx context.Context) {
	events := r.client.Events()
	for {
		select {
		case frame, ok := <-events:
			if !ok || frame.Type == omprpc.TypeAbortAnswered {
				return
			}
			var event omprpc.MessageEvent
			if frame.Type == omprpc.TypeMessageEnd && frame.Decode(&event) == nil && event.Message.Role == omprpc.RoleAssistant {
				r.count(event.Message)
			}
		case <-ctx.Done():
			return
		}
	}
}
