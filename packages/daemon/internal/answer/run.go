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
	"github.com/sjawhar/legion/daemon/internal/store"
)

var eventsRead = []string{omprpc.TypeMessageStart, omprpc.TypeMessageEnd, omprpc.TypeToolExecutionEnd, omprpc.TypeThinkingLevelChanged, omprpc.TypeNotice}

const commandWait = 30 * time.Second

const abortWait = 5 * time.Second

const exitWait = 5 * time.Second

type run struct {
	e   *Engine
	req Request
	log *slog.Logger

	client   *omprpc.Client
	runnerExit *answerrunner.ExitWatch
	reaped     *store.AnswerRunnerExit

	work     string
	ready    bool
	promptID string
	model    string

	calls        int
	lastCall     bool
	usage        Usage
	modelUSD     float64
	metered      bool
	unpriced     ending
	refused      string
	turn         []string
	resulted     map[string]bool
	pendingReply *form

	started    time.Time
	leaf       string
	judged     bool
	judgeUsage Usage
	judgeUSD   float64
	judgeFault ending

	seq       int
	made      map[string]int
	running   map[string]*toolRun
	done      chan toolDone
	toolCtx   context.Context
	searches  int
	searchUSD float64
}

type toolRun struct {
	cancel    context.CancelFunc
	withdrawn bool
}

type toolDone struct {
	id  string
	out toolOutput
}

type ending struct {
	form   *form
	held   bool
	fault  Fault
	detail string
}

func faulted(fault Fault, format string, args ...any) ending {
	return ending{fault: fault, detail: fmt.Sprintf(format, args...)}
}

func ended(parent context.Context) ending {
	cause := context.Cause(parent)
	if errors.Is(cause, errEnded) || errors.Is(cause, errClosed) {
		return faulted(Ended, "%v", cause)
	}
	return faulted(Ended, "the daemon's context for the answer ended: %v", cause)
}

func (r *run) answer(parent context.Context) Reply {
	ctx, cancel := boundedContext(parent, r.e.answers.Bounds.Answer)
	defer cancel()
	r.made, r.running, r.done, r.resulted = map[string]int{}, map[string]*toolRun{}, make(chan toolDone), map[string]bool{}
	r.started = time.Now()
	for _, call := range r.req.Earlier {
		r.made[call.Tool]++
		r.seq = max(r.seq, call.Seq)
	}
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
		RunnerExit: r.reaped,
	}
	switch {
	case end.form == nil:
		reply.Fault, reply.Detail = end.fault, end.detail
	case !r.metered && !end.held:
		reply.Fault, reply.Detail = Unmetered, fmt.Sprintf("the provider reported no tokens for the answer's %d model call(s)", r.calls)
	default:
		reply.Kind, reply.Text, reply.Needs = end.form.kind, end.form.text, end.form.needs
	}
	return reply
}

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
	if r.leaf, err = r.client.Leaf(callCtx); err != nil {
		r.log.Warn("answers: the session's leaf could not be read; a judge read reads every entry", "session", r.req.Agent.Session, "err", err)
	}
	r.promptID, err = r.client.Prompt(callCtx, prompt)
	if err != nil {
		return r.broke(ctx, parent, "prompt", err)
	}
	return r.read(ctx, parent)
}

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
	if state.SessionID != r.req.Agent.Session {
		return omprpc.State{}, faulted(OmpFailed, "Oh My Pi resumed session %q, not the addressed session %q", state.SessionID, r.req.Agent.Session)
	}
	return state, ending{}
}

func (r *run) restartRead(ctx, parent context.Context) (earlier, ending) {
	reader := newEarlierReader(r.req)
	if err := r.client.EachMessage(ctx, reader.take); err != nil {
		return earlier{}, r.broke(ctx, parent, "get_messages_page", err)
	}
	return reader.result(), ending{}
}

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

func (r *run) priced(model string) bool {
	_, ok := r.e.answers.Prices[model]
	return ok
}

func usageOf(usage omprpc.Usage) Usage {
	return Usage{
		InputTokens: usage.Input, OutputTokens: usage.Output, CacheWriteTokens: usage.CacheWrite,
		CacheReadTokens: usage.CacheRead, ReasoningTokens: usage.ReasoningTokens,
	}
}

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

func callsReply(message omprpc.Message) bool {
	return slices.ContainsFunc(message.Blocks(), func(block omprpc.Block) bool {
		return block.Type == omprpc.BlockToolCall && block.Name == replyTool
	})
}

func otherCalls(message omprpc.Message) []string {
	var ids []string
	for _, block := range message.Blocks() {
		if block.Type == omprpc.BlockToolCall && block.Name != replyTool {
			ids = append(ids, block.ID)
		}
	}
	return ids
}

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

func (r *run) send(id, text string, isError bool) {
	if err := r.client.HostToolResult(id, text, isError); err != nil {
		r.log.Warn("answers: answer a host tool call", "err", err)
	}
}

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
	r.reaped = &store.AnswerRunnerExit{PID: exit.PID, StartTicks: exit.StartTicks, Invocation: exit.Invocation, Status: exit.Status}
	r.log.Info("answers: RPC child exited", "question", r.req.Question.ID, "session", r.req.Agent.Session,
		"child_kind", "omp", "pid", exit.PID, "process_start_ticks", strconv.FormatUint(exit.StartTicks, 10),
		"exit_status", exit.Status, "runner_invocation", exit.Invocation)
	return nil
}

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
