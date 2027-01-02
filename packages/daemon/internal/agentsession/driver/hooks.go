package driver

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

const inheritedHookSource = "inherited"

type hookPoint struct {
	kind    hooks.Event
	turn    int
	trigger int64
	subject string
	call    *hooks.Call
	last    string
}

// Tool points use the durable call ID. Start and Stop points can have more than one trigger in a
// turn, so they carry the triggering event's sequence and the matcher's subject instead.
type hookKey struct {
	id, sourceKind, source, call, subject string
	trigger                               int64
}

func (p hookPoint) key(h hooks.Spec) hookKey {
	key := hookKey{id: h.ID, sourceKind: h.Source.Kind, source: h.Source.Name, trigger: p.trigger, subject: p.subject}
	if p.call != nil {
		key.call = p.call.ID
	}
	return key
}

type hookHistory struct {
	facts              map[hookKey]hookFact
	firstStop          map[int]int64
	continued          map[int]int64
	checkedOldStopTurn int
	checkpoint         int64
	writtenThrough     int64
}

type hookFact struct {
	seq      int64
	decision hooks.Decision
}

func (h *hookHistory) compact(floor int64, turn int) {
	for key, fact := range h.facts {
		if fact.seq <= floor {
			delete(h.facts, key)
		}
	}
	for stopped, seq := range h.firstStop {
		if stopped < turn && seq <= floor {
			delete(h.firstStop, stopped)
			delete(h.continued, stopped)
		}
	}
}

func init() {
	registeredHooks = hookPoints{
		beforeTool: (*session).beforeToolHooks, beforeModel: (*session).beforeModelHooks,
		index: (*session).indexHook, beforeFeed: (*session).beforeFeedHooks, translate: (*session).translateHookReply,
	}
}

func (s *session) indexHook(ev event.Event) {
	if ev.Kind != event.KindHookRan {
		return
	}
	h, err := event.Decode[event.HookRan](ev.Body)
	if err == nil {
		s.rememberHook(ev.Seq, h)
	}
}

func (s *session) rememberHook(seq int64, h event.HookRan) {
	state := &s.hookHistory
	key := hookKey{id: h.HookID, sourceKind: h.Source.Kind, source: h.Source.Name, call: h.CallID, subject: h.Subject, trigger: h.TriggerSeq}
	if state.facts == nil {
		state.facts = make(map[hookKey]hookFact)
	}
	fact := hookFact{seq: seq}
	if h.Event == string(hooks.PreToolUse) {
		fact.decision = hooks.Decision{Hook: h.HookID, Source: h.Source.Name, Status: h.Status, Verdict: h.Verdict, Reason: h.Reason}
	}
	state.facts[key] = fact
	if h.Event != string(hooks.Stop) {
		return
	}
	if state.firstStop == nil {
		state.firstStop = make(map[int]int64)
	}
	first := state.firstStop[h.Turn]
	if first == 0 || h.TriggerSeq < first {
		state.firstStop[h.Turn] = h.TriggerSeq
	}
	if h.Verdict == hooks.VerdictContinue {
		if state.continued == nil {
			state.continued = make(map[int]int64)
		}
		state.continued[h.Turn] = h.TriggerSeq
	}
}

// mcpHookCall names an MCP tool's server as its configuration does: the model name has lost the
// characters outside [A-Za-z0-9_-].
func (s *session) mcpHookCall(c *hooks.Call) *hooks.Call {
	if t := s.mcpTool(c.Name); t != nil {
		c.Server = t.Server
	}
	return c
}

func (s *session) beforeToolHooks(plan event.ToolPlanned) (bool, error) {
	matched := hooks.Match(s.extensionHooks, hooks.PreToolUse, plan.Name)
	if len(matched) == 0 {
		return false, nil
	}
	p := hookPoint{kind: hooks.PreToolUse, turn: plan.Turn, subject: plan.Name,
		call: s.mcpHookCall(&hooks.Call{Name: plan.Name, Args: plan.Args, ID: plan.CallID})}
	facts, decisions, err := s.runHooks(p, matched)
	if err != nil {
		return false, err
	}
	d := hooks.Combine(hooks.PreToolUse, decisions)
	denied := d.Verdict == hooks.VerdictDeny
	if denied {
		return true, s.refuseTool(plan, d.Reason, facts...)
	}
	if len(facts) != 0 {
		if err := s.commitHookEvents(facts); err != nil {
			return false, err
		}
		if err := s.catchUp(); err != nil {
			return false, err
		}
	}
	return false, nil
}

// feedHookPoint describes an event whose core transition waits for its hook facts. It does not
// write: recovery uses it to find the first missing fact before reconciling the executor.
func (s *session) feedHookPoint(ev event.Event) (hookPoint, []hooks.Spec, error) {
	if len(s.extensionHooks) == 0 || s.extensionErr != nil {
		return hookPoint{}, nil, nil
	}
	switch ev.Kind {
	case event.KindToolResult:
		r, err := event.Decode[event.ToolResult](ev.Body)
		if err != nil {
			return hookPoint{}, nil, err
		}
		if r.Status == event.StatusMayHaveRun || r.Status == event.StatusNotStarted || s.startedOn[core.CallID(r.CallID)] == "" {
			return hookPoint{}, nil, nil
		}
		plan := s.planned[core.CallID(r.CallID)]
		matched := hooks.Match(s.extensionHooks, hooks.PostToolUse, plan.Name)
		if len(matched) == 0 {
			return hookPoint{}, nil, nil
		}
		result, err := event.Encode(r.Result)
		return hookPoint{kind: hooks.PostToolUse, turn: plan.Turn, subject: plan.Name,
			call: s.mcpHookCall(&hooks.Call{Name: plan.Name, Args: plan.Args, ID: r.CallID, Result: result})}, matched, err
	case event.KindModelReply:
		matched := hooks.Match(s.extensionHooks, hooks.Stop, "")
		if len(matched) == 0 || s.state.Cancel != core.CancelNone || !s.state.Calling {
			return hookPoint{}, nil, nil
		}
		translated, err := s.translateBase(ev)
		if err != nil {
			return hookPoint{}, nil, err
		}
		reply, ok := translated.(core.Reply)
		if !ok || !reply.Final || len(reply.Calls) != 0 || reply.Turn != s.state.Turn || reply.Step != s.state.Step {
			return hookPoint{}, nil, nil
		}
		turn := int(reply.Turn)
		if err := s.restoreCoveredStop(turn); err != nil {
			return hookPoint{}, nil, err
		}
		if first := s.hookHistory.firstStop[turn]; first != 0 && first != ev.Seq {
			return hookPoint{}, nil, nil
		}
		body, err := event.Decode[event.ModelReply](ev.Body)
		if err != nil {
			return hookPoint{}, nil, err
		}
		var text strings.Builder
		for _, item := range body.Items {
			if item.Type == event.ItemMessage && item.Role == event.RoleAssistant {
				for _, part := range item.Content {
					text.WriteString(part.Text)
				}
			}
		}
		return hookPoint{kind: hooks.Stop, turn: turn, trigger: ev.Seq, last: text.String()}, matched, nil
	}
	return hookPoint{}, nil, nil
}

// An earlier turn or model step already crossed its hook gates. A configuration
// change must not run new hooks against those historical acts.
func hookReplayFrontier(tail []event.Event) int64 {
	for i := len(tail) - 1; i >= 0; i-- {
		switch tail[i].Kind {
		case event.KindModelReply, event.KindTurnStarted, event.KindTurnEnded, event.KindSessionEnded:
			return tail[i].Seq
		}
	}
	return 0
}

func (s *session) missingHookFacts(p hookPoint, matched []hooks.Spec) bool {
	for _, h := range matched {
		if _, ok := s.hookHistory.facts[p.key(h)]; !ok {
			return true
		}
	}
	return false
}

func (s *session) beforeFeedHooks(ev event.Event) error {
	p, matched, err := s.feedHookPoint(ev)
	if err != nil || len(matched) == 0 {
		return err
	}
	return s.finishFeedHooks(p, matched)
}

func (s *session) finishFeedHooks(p hookPoint, matched []hooks.Spec) error {
	facts, _, err := s.runHooks(p, matched)
	if err != nil {
		return err
	}
	return s.commitHookEvents(facts)
}

func (s *session) translateHookReply(ev event.Event, translated core.Event) (core.Event, error) {
	if r, ok := translated.(core.Reply); ok && r.Final && len(r.Calls) == 0 && s.hookHistory.continued[int(r.Turn)] == ev.Seq {
		r.Final = false
		return r, nil
	}
	return translated, nil
}

func (s *session) beforeModelHooks(call core.CallModel) error {
	if len(s.extensionHooks) == 0 {
		return nil
	}
	turn := int(call.Turn)
	var points []hookPoint
	if turn == 1 && call.Step == 1 {
		if s.head.Spec.Parent == nil {
			points = append(points, hookPoint{kind: hooks.SessionStart, turn: turn, subject: "startup"})
		} else {
			points = append(points, hookPoint{kind: hooks.SubagentStart, turn: turn, subject: s.head.Spec.Agent})
		}
	}
	if cp := s.window.Checkpoint; cp != nil && cp.Method != event.MethodOpen {
		points = append(points, hookPoint{kind: hooks.SessionStart, turn: turn, trigger: s.hookHistory.checkpoint, subject: "compact"})
	}
	if turn > 1 && call.Step == 1 && len(hooks.Match(s.extensionHooks, hooks.SessionStart, "resume")) != 0 {
		started, ended, err := s.hookTurnTimes(turn)
		if err != nil {
			return err
		}
		if !ended.IsZero() && started.Sub(ended) >= s.d.cfg.Extensions.ResumeDelay() {
			points = append(points, hookPoint{kind: hooks.SessionStart, turn: turn, trigger: s.hookTurnStartSeq(), subject: "resume"})
		}
	}
	var pending []event.Event
	for _, p := range points {
		facts, _, err := s.runHooks(p, hooks.Match(s.extensionHooks, p.kind, p.subject))
		if err != nil {
			return err
		}
		pending = append(pending, facts...)
	}
	if len(pending) == 0 {
		return nil
	}
	if err := s.commitHookEvents(pending); err != nil {
		return err
	}
	return s.catchUp()
}

func (s *session) hookTurnStartSeq() int64 {
	for i := len(s.since) - 1; i >= 0; i-- {
		if e := s.since[i]; e.Kind == event.KindTurnStarted {
			return e.Seq
		}
	}
	// At the first call the checkpoint can cover only up to before its oldest unanswered input.
	return 0
}

func (s *session) hookTurnTimes(turn int) (started, ended time.Time, err error) {
	read := func(e event.Event) bool {
		switch e.Kind {
		case event.KindTurnStarted:
			start, err := event.Decode[event.TurnStarted](e.Body)
			if err == nil && start.Turn == turn {
				started = e.At
			}
		case event.KindTurnEnded:
			end, err := event.Decode[event.TurnEnded](e.Body)
			if err == nil && end.Turn == turn-1 {
				ended = e.At
				return true
			}
		}
		return false
	}
	for i := len(s.since) - 1; i >= 0; i-- {
		if read(s.since[i].Event) {
			return started, ended, nil
		}
	}
	err = s.readCoveredHooks(read)
	return started, ended, err
}

// An open turn's first Stop fact can be covered by a checkpoint taken during its continuation.
// Read back to that turn's start, not through the session's entire history.
func (s *session) restoreCoveredStop(turn int) error {
	state := &s.hookHistory
	if state.firstStop[turn] != 0 || state.checkedOldStopTurn == turn || s.origin.state.Turn != int64(turn) || s.origin.state.Step <= 1 {
		return nil
	}
	state.checkedOldStopTurn = turn
	return s.readCoveredHooks(func(ev event.Event) bool {
		switch ev.Kind {
		case event.KindHookRan:
			h, err := event.Decode[event.HookRan](ev.Body)
			if err == nil && h.Turn == turn && h.Event == string(hooks.Stop) {
				s.rememberHook(ev.Seq, h)
			}
		case event.KindTurnStarted:
			return true
		}
		return false
	})
}

func (s *session) readCoveredHooks(visit func(event.Event) bool) error {
	const batch = 64
	for hi := s.origin.seq; hi > 0; hi -= batch {
		evs, err := s.log().Range(s.ctx(), s.id, max(1, hi-batch+1), hi)
		if err != nil {
			return err
		}
		for i := len(evs) - 1; i >= 0; i-- {
			if visit(evs[i]) {
				return nil
			}
		}
	}
	return nil
}

func (s *session) runHooks(p hookPoint, matched []hooks.Spec) ([]event.Event, []hooks.Decision, error) {
	var facts []event.Event
	var decisions []hooks.Decision
	for _, h := range matched {
		if d, ok := s.hookHistory.facts[p.key(h)]; ok {
			decisions = append(decisions, d.decision)
			continue
		}
		fact, decision, err := s.runHook(p, h)
		if err != nil {
			return nil, nil, err
		}
		facts, decisions = append(facts, fact), append(decisions, decision)
	}
	return facts, decisions, nil
}

func (s *session) runHook(p hookPoint, h hooks.Spec) (event.Event, hooks.Decision, error) {
	cwd, placement := "", h.Placement
	if s.workspace != nil {
		cwd = s.workspace.Dir
	} else {
		placement = hooks.PlacementDriver
	}
	if h.Type == hooks.TypeLegion {
		placement = hooks.PlacementDriver
	}
	inputContext := hooks.InputCtx{Session: s.id, Root: s.head.Spec.Root, Parent: s.head.Spec.Parent,
		Agent: s.head.Spec.Agent, Turn: p.turn, Cwd: cwd, Tools: s.allowed, Source: p.subject, LastMessage: p.last, Call: p.call}
	if p.call != nil && s.workspace != nil {
		switch p.call.Name {
		case tools.Bash, tools.Read, tools.Write, tools.Edit, tools.ApplyPatch:
			inputContext.ToolEnv = s.toolEnv()
		}
	}
	input := hooks.Input(p.kind, inputContext)
	env := hooks.Env{ProjectDir: cwd, PluginRoot: h.Source.Root, PluginData: h.Source.DataDir,
		Session: s.id, Root: s.head.Spec.Root, Parent: s.head.Spec.Parent, HookID: h.ID}
	var output hooks.Output
	if placement == hooks.PlacementDriver && h.ToolProcesses {
		output = hooks.Output{Exit: -1, StartFailed: true, Stderr: []byte("tool script inspection needs a bound executor")}
	} else if placement == hooks.PlacementDriver {
		output = hooks.Run(s.ctx(), h, input, env, cwd, nil)
	} else {
		ex, err := s.d.cfg.Executor(s.ctx(), s.workspace.ExecutorID)
		if err == nil {
			if runner, ok := ex.(executor.HookCommander); ok {
				output, err = runner.RunHook(s.ctx(), executor.RunHook{Session: s.id, Epoch: s.lease.epoch,
					Workdir: cwd, Hook: h, Input: input, Env: env})
			} else {
				err = fmt.Errorf("executor %s does not run hooks", s.workspace.ExecutorID)
			}
		}
		if s.isLost(err) {
			return event.Event{}, hooks.Decision{}, err
		}
		if err != nil {
			output = hooks.Output{Exit: -1, StartFailed: true, Stderr: []byte(err.Error())}
		}
	}
	if err := s.ctx().Err(); err != nil {
		return event.Event{}, hooks.Decision{}, err
	}
	d := hooks.Parse(p.kind, h, output)
	key := p.key(h)
	digest := output.InputSHA256
	if digest == "" {
		hash := sha256.Sum256(input)
		digest = hex.EncodeToString(hash[:])
	}
	fact, err := event.New(event.KindHookRan, event.AuthorDriver, event.HookRan{
		HookID: h.ID, Source: event.HookSource{Kind: h.Source.Kind, Name: h.Source.Name},
		Event: string(p.kind), Matcher: h.Matcher, CallID: key.call, Turn: p.turn, TriggerSeq: p.trigger,
		Subject: p.subject, Placement: event.Placement(placement), Status: d.Status, Verdict: d.Verdict,
		Reason: d.Reason, Context: d.Context, ExitCode: output.Exit, DurationMS: output.Duration.Milliseconds(),
		Stdout: event.ValidText(output.Stdout), StderrTail: event.ValidText(output.Stderr), InputSHA256: digest, Ignored: d.Ignored,
	})
	return fact, d, err
}

func (s *session) commitHookEvents(events []event.Event) error {
	if len(events) == 0 {
		return nil
	}
	seqs, err := s.log().Write(s.ctx(), s.id, s.lease.epoch, events...)
	if err != nil {
		return fmt.Errorf("commit hook outcomes: %w", err)
	}
	s.wrote.Store(true)
	for i, ev := range events {
		ev.Seq = seqs[i]
		s.indexHook(ev)
	}
	s.hookHistory.writtenThrough = max(s.hookHistory.writtenThrough, seqs[len(seqs)-1])
	return nil
}
