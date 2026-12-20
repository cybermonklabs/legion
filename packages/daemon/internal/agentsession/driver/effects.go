package driver

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// mayHaveRunText is what the model reads of a call whose process may have run: it started, and no
// executor record of it was left to say how it ended.
const mayHaveRunText = "This call may have run: its process started, but after the harness restarted no record of it was left, " +
	"so whether it ran to its end, and what it did, is unknown. Check its effects before you run it again."

// do carries out one effect.
func (s *session) do(eff core.Effect) error {
	switch e := eff.(type) {
	case core.StartTurn:
		return s.write(event.KindTurnStarted, event.TurnStarted{Turn: int(e.Turn), InputSeqs: seqs(e.Inputs)})
	case core.CallModel:
		return s.callModel(e)
	case core.PlanTool:
		return s.planTool(e)
	case core.RunTool:
		return s.runTool(e.Call)
	case core.KillTool:
		return s.killTool(e.Call)
	case core.ApplyCancel:
		killed := make([]string, len(e.Kill))
		for i, id := range e.Kill {
			killed[i] = string(id)
		}
		return s.write(event.KindCancelApplied, event.CancelApplied{Turn: int(e.Turn), Killed: killed})
	case core.MarkMayHaveRun:
		return s.write(event.KindToolResult, event.ToolResult{CallID: string(e.Call), Status: event.StatusMayHaveRun,
			Result: event.TextResult(mayHaveRunText, true)})
	case core.Attach:
		// The executor follows an attached call itself since it answered Reconcile, and appends its
		// result to the log, where the driver reads it.
		return nil
	case core.EndTurn:
		model, usage := s.turnFacts(int(s.state.Turn))
		return s.write(event.KindTurnEnded, event.TurnEnded{Turn: int(s.state.Turn), Code: logCode(e.Code), Model: model,
			Usage: usage, InputSeqs: seqs(e.Inputs)})
	case core.Compact:
		return s.compact(e)
	case core.EndSession:
		if err := s.write(event.KindSessionEnded, s.sessionEnded(e.Code)); err != nil {
			return err
		}
		return s.closeChildren()
	case core.PublishChildEnd:
		return s.publishChildEnd(e)
	}
	return fmt.Errorf("an effect the driver does not know: %T", eff)
}

// write appends one decision fenced by the lease's epoch and feeds the log up to it.
func (s *session) write(kind event.Kind, body any) error {
	ev, err := event.New(kind, event.AuthorDriver, body)
	if err != nil {
		return err
	}
	return s.writeEvent(ev)
}

func (s *session) writeEvent(ev event.Event) error {
	if _, err := s.commit(ev); err != nil {
		return err
	}
	return s.catchUp()
}

// commit appends ev fenced by the lease's epoch and answers its seq. A model reply goes to the live
// sink at once, as a model call writes it beside the loop; the loop hands each other event it wrote
// to the sink when it reads it back (feed), since a result the log already held answers the first
// one's seq. It reads only what never changes while the session is held, so a model call's
// goroutine calls it too.
func (s *session) commit(ev event.Event) (int64, error) {
	seqs, err := s.log().Write(s.ctx(), s.id, s.lease.epoch, ev)
	if err != nil {
		return 0, fmt.Errorf("write %s: %w", ev.Kind, err)
	}
	if ev.Kind == event.KindModelReply {
		ev.Session, ev.Seq, ev.Epoch = s.id, seqs[0], s.lease.epoch
		s.d.live.Committed(ev)
	}
	return seqs[0], nil
}

func (s *session) planTool(e core.PlanTool) error {
	item, ok := s.replyCalls[e.Call]
	if !ok {
		return fmt.Errorf("plan call %s: no reply in the window holds it", e.Call)
	}
	planned, _ := tools.Plan(item.CallID, item.Name, json.RawMessage(item.Arguments), s.allowed)
	for _, c := range s.state.Calls {
		if c.ID == e.Call {
			planned.Turn = int(c.Turn)
		}
	}
	return s.write(event.KindToolPlanned, planned)
}

// runTool runs a planned call where it was placed: a workspace call through the executor, which
// returns once its tool_started committed or failed, a driver-side call here.
func (s *session) runTool(call core.CallID) error {
	plan, ok := s.planned[call]
	if !ok {
		return fmt.Errorf("run call %s: its tool_planned was not read", call)
	}
	if plan.Placement == event.PlacementDriver {
		return s.runDriverTool(plan)
	}
	if s.workspace == nil {
		return s.write(event.KindToolResult, event.ToolResult{CallID: string(call), Status: event.StatusError,
			Result: event.TextResult("This session has no workspace now, so this call did not run.", true)})
	}
	ex, err := s.d.cfg.Executor(s.ctx(), s.workspace.ExecutorID)
	if errors.Is(err, sessionlog.ErrNoExecutor) {
		return s.write(event.KindToolResult, event.ToolResult{CallID: string(call), Status: event.StatusError,
			Result: event.TextResult(fmt.Sprintf("The workspace's executor %q is not registered, so this call did not run.", s.workspace.ExecutorID), true)})
	}
	if err != nil {
		return fmt.Errorf("resolve executor %q: %w", s.workspace.ExecutorID, err)
	}
	run := tools.ExecutorRun(s.id, s.lease.epoch, plan, s.toolEnv())
	runErr := ex.Run(s.ctx(), run)
	switch {
	case runErr == nil, errors.Is(runErr, sessionlog.ErrCancelled), errors.Is(runErr, sessionlog.ErrStarted),
		errors.Is(runErr, sessionlog.ErrResultExists), errors.Is(runErr, executor.ErrHasRecord):
		// Started, or refused for a reason the log already shows: its turn's cancel, or the
		// call's start or result.
		return s.catchUp()
	case s.isLost(runErr), s.ctx().Err() != nil:
		return runErr
	}
	return s.afterFailedRun(ex, call, runErr)
}

// afterFailedRun settles a Run whose failure says nothing of whether the call started, such as a
// dropped connection to an executor apart. A Run is sent at most once per call and epoch, since a
// second one whose first reached toolwrap would start the tool twice, so the driver asks the
// executor instead, behind the Run in the session's command slot: a call it holds runs or ran, and
// its result comes; one it does not hold never started, and is answered as such.
func (s *session) afterFailedRun(ex executor.Commander, call core.CallID, runErr error) error {
	s.d.cfg.Logger.Warn("driver: run failed; asking the executor where the call stands", "session", s.id, "call", call, "error", runErr)
	rec, err := ex.Reconcile(s.ctx(), executor.Reconcile{Session: s.id, Epoch: s.lease.epoch, Calls: []string{string(call)}})
	if err != nil {
		return fmt.Errorf("reconcile call %s after its run failed (%v): %w", call, runErr, err)
	}
	if err := s.catchUp(); err != nil {
		return err
	}
	if s.callStatus(call) != core.Planned || slices.Contains(rec.Live, string(call)) || slices.Contains(rec.Exited, string(call)) {
		return nil
	}
	return s.write(event.KindToolResult, event.ToolResult{CallID: string(call), Status: event.StatusError,
		Result: event.TextResult(fmt.Sprintf("The executor could not start this call: %v", runErr), true)})
}

func (s *session) callStatus(call core.CallID) core.CallStatus {
	for _, c := range s.state.Calls {
		if c.ID == call {
			return c.Status
		}
	}
	return core.Done
}

// toolEnv is a tool process's whole environment: the driver's tool environment under the
// session's own.
func (s *session) toolEnv() map[string]string {
	env := maps.Clone(s.d.cfg.ToolEnv)
	if env == nil {
		env = map[string]string{}
	}
	maps.Copy(env, s.head.Spec.Env)
	return env
}

// runDriverTool runs a call the driver holds (task, notes, history) or answers a call tools.Plan
// refused with its reason, and writes the result.
func (s *session) runDriverTool(plan event.ToolPlanned) error {
	var result event.CallToolResult
	if _, problem := tools.Plan(plan.CallID, plan.Name, plan.Args, s.allowed); problem != nil {
		result = event.TextResult(problem.Error(), true)
	} else {
		s.callID = plan.CallID
		r, err := tools.RunDriver(s.ctx(), s, tools.Env{Tools: s.allowed, Depth: s.depth}, plan.Name, plan.Args)
		s.callID = ""
		var refused *refusal
		switch {
		case errors.As(err, &refused):
			result = event.TextResult(fmt.Sprintf("%s: %v", plan.Name, refused.err), true)
		case err != nil:
			return fmt.Errorf("call %s (%s): %w", plan.CallID, plan.Name, err)
		default:
			result = r
		}
	}
	status := event.StatusOK
	if result.IsError {
		status = event.StatusError
	}
	return s.write(event.KindToolResult, event.ToolResult{CallID: plan.CallID, Status: status, Result: result})
}

// killTool kills a workspace call's process group, through the executor that started it, else
// the workspace's. A driver-side call has none.
func (s *session) killTool(call core.CallID) error {
	plan, ok := s.planned[call]
	if !ok || plan.Placement == event.PlacementDriver {
		return nil
	}
	id, ok := s.startedOn[call]
	if !ok && s.workspace != nil {
		id, ok = s.workspace.ExecutorID, true
	}
	if !ok {
		return nil
	}
	ex, err := s.d.cfg.Executor(s.ctx(), id)
	if err == nil {
		err = ex.Kill(s.ctx(), executor.Kill{Session: s.id, Call: string(call), Epoch: s.lease.epoch})
	}
	if err != nil && !s.isLost(err) && s.ctx().Err() == nil {
		s.d.cfg.Logger.Warn("driver: kill failed", "session", s.id, "call", call, "executor", id, "error", err)
		return nil
	}
	return err
}

// turnFacts is the model that served a turn's last reply, as the provider named it, and what the
// turn's replies consumed, as the window holds them.
func (s *session) turnFacts(turn int) (string, event.Usage) {
	var model string
	var usage event.Usage
	for _, ev := range s.window.Events {
		if ev.Kind != event.KindModelReply {
			continue
		}
		r, err := event.Decode[event.ModelReply](ev.Body)
		if err != nil || r.Turn != turn {
			continue
		}
		model = r.Model
		if r.ServedModel != "" {
			model = r.ServedModel
		}
		usage = addUsage(usage, r.Usage)
	}
	return model, usage
}

func addUsage(a, b event.Usage) event.Usage {
	return event.Usage{
		Input: a.Input + b.Input, Output: a.Output + b.Output, CacheWrite: a.CacheWrite + b.CacheWrite,
		CacheRead: a.CacheRead + b.CacheRead, Reasoning: a.Reasoning + b.Reasoning, CostUSD: a.CostUSD + b.CostUSD,
		Metered: a.Metered || b.Metered,
	}
}

func seqs(xs []int64) []int64 {
	if xs == nil {
		return []int64{}
	}
	return xs
}
