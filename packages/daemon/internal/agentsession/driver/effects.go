package driver

import (
	"context"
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
		return s.write(event.KindCancelApplied, event.CancelApplied{Turn: int(e.Turn), Killed: killed, Code: logCode(e.Code)})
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
			Usage: usage, InputSeqs: seqs(e.Inputs), EndedBy: string(e.EndedBy)})
	case core.Compact:
		return s.compact(e)
	case core.CompactSkipped:
		return s.write(event.KindCompactionFailed, event.CompactionFailed{Order: []event.Method{}, Attempts: []event.Attempt{},
			Reason: e.Reason})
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
	for _, c := range s.state.Calls {
		if c.ID != e.Call || c.Status != core.Planning {
			continue
		}
		item, ok := s.replyCalls[e.Call]
		if !ok {
			return fmt.Errorf("plan call %s: no reply in the window holds it", e.Call)
		}
		planned := s.planCall(item)
		planned.Turn = int(c.Turn)
		return s.write(event.KindToolPlanned, planned)
	}
	// A cancellation may have closed the call since PlanTool was queued.
	return nil
}

func (s *session) planCall(item event.Item) event.ToolPlanned {
	if s.d.mcp.plan != nil {
		if plan, ok := s.d.mcp.plan(s, item); ok {
			return plan
		}
	}
	plan, err := s.d.tools.Plan(item.CallID, item.Name, json.RawMessage(item.Arguments), s.allowed)
	if err == nil {
		plan.EndsTurn = plan.EndsTurn || slices.Contains(s.def.EndsTurn, item.Name)
	}
	return plan
}

// runTool runs a planned call where it was placed: a workspace call through the executor, which
// returns once its tool_started committed or failed, a driver-side call here.
func (s *session) runTool(call core.CallID) error {
	if s.callStatus(call) != core.Planned || s.state.Cancel != core.CancelNone {
		// A cancel fed after the RunTool was queued withdrew it; its cancel_applied closes the
		// call, which never started.
		return nil
	}
	plan, ok := s.planned[call]
	if !ok {
		return fmt.Errorf("run call %s: its tool_planned was not read", call)
	}
	if s.setupErr != nil {
		return s.refuseTool(plan, s.setupErr.Error())
	}
	if s.extensionErr != nil {
		return s.refuseTool(plan, s.extensionErr.Error())
	}
	if plan.Placement == event.PlacementDriver {
		var mcpCall bool
		if s.d.mcp.plan != nil {
			_, mcpCall = s.d.mcp.plan(s, s.replyCalls[call])
		}
		if !mcpCall {
			if _, problem := s.d.tools.Plan(plan.CallID, plan.Name, plan.Args, s.allowed); problem != nil {
				return s.finishDriverTool(plan, tools.DriverResult{
					CallToolResult: event.TextResult(problem.Error(), true), Refused: true,
				})
			}
		}
	}
	if reason := s.missingToolHook(plan); reason != "" {
		return s.refuseTool(plan, reason)
	}
	if s.d.hooks.beforeTool != nil {
		if handled, err := s.d.hooks.beforeTool(s, plan); handled || err != nil {
			return err
		}
		if s.callStatus(call) != core.Planned || s.state.Cancel != core.CancelNone {
			return nil
		}
	}
	if s.d.mcp.run != nil {
		if handled, err := s.d.mcp.run(s, plan); handled || err != nil {
			return err
		}
	}
	if plan.Placement == event.PlacementDriver {
		return s.runDriverTool(plan)
	}
	return s.runExecutorCommand(plan, tools.ExecutorRun(s.id, s.lease.epoch, plan, s.toolEnv()))
}

func (s *session) runExecutorCommand(plan event.ToolPlanned, run executor.Run) error {
	if s.workspace == nil {
		return s.refuseTool(plan, "This session has no workspace now, so this call did not run.")
	}
	ex, err := s.d.cfg.Executor(s.ctx(), s.workspace.ExecutorID)
	if errors.Is(err, sessionlog.ErrNoExecutor) {
		return s.refuseTool(plan, fmt.Sprintf("The workspace's executor %q is not registered, so this call did not run.", s.workspace.ExecutorID))
	}
	if err != nil {
		return fmt.Errorf("resolve executor %q: %w", s.workspace.ExecutorID, err)
	}
	call := core.CallID(plan.CallID)
	run.Workdir = s.workspace.Dir
	runErr := ex.Run(s.ctx(), run)
	switch {
	case runErr == nil, errors.Is(runErr, sessionlog.ErrCancelled), errors.Is(runErr, sessionlog.ErrStarted),
		errors.Is(runErr, sessionlog.ErrResultExists), errors.Is(runErr, executor.ErrHasRecord):
		// Started, or refused for a reason the log already shows: its turn's cancel, or the
		// call's start or result.
		return s.catchUp()
	case errors.Is(runErr, executor.ErrWorkspace):
		return s.refuseTool(plan, runErr.Error())
	case s.isLost(runErr), s.ctx().Err() != nil:
		return runErr
	}
	return s.afterFailedRun(call, runErr)
}

// afterFailedRun settles a Run whose failure says nothing of whether the call started, such as a
// dropped connection to an executor apart, or an executor that restarted and dropped the starting
// record of a toolwrap that died with it. A Run is sent at most once per call and epoch, since a
// second one whose first reached toolwrap would start the tool twice, so the driver asks the
// executor where each of the session's open calls on it stands, behind the Run in the session's
// command slot: a call it holds runs or ran, and its result comes; one it does not hold is shown
// to the model as one that may have run.
func (s *session) afterFailedRun(call core.CallID, runErr error) error {
	s.d.cfg.Logger.Warn("driver: run failed; asking the executor where the open calls stand", "session", s.id, "call", call, "error", runErr)
	open := []string{string(call)}
	for _, c := range s.state.Calls {
		if c.ID != call && c.Placement == core.PlaceExecutor && c.Status == core.Started && s.startedOn[c.ID] == s.workspace.ExecutorID {
			open = append(open, string(c.ID))
		}
	}
	rec, err := s.reconcileOnce(s.workspace.ExecutorID, open)
	if err != nil {
		if s.ctx().Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			// A committed cancel fences a late start even when the executor has not said
			// whether the Run reached it. Do not wait out the lease to read that cancel.
			if catchErr := s.catchUp(); catchErr != nil {
				return catchErr
			}
			if s.state.Cancel != core.CancelNone {
				return nil
			}
		}
		return fmt.Errorf("reconcile the open calls after call %s's run failed (%v): %w", call, runErr, err)
	}
	return s.settle(rec)
}

// settle reads the log before filling in missing results so a result that raced Reconcile wins.
func (s *session) settle(rec executor.Reconciliation) error {
	if err := s.catchUp(); err != nil {
		return err
	}
	for _, id := range rec.Missing {
		if st := s.callStatus(core.CallID(id)); st != core.Planned && st != core.Started {
			continue
		}
		if err := s.write(event.KindToolResult, event.ToolResult{CallID: id, Status: event.StatusMayHaveRun,
			Result: event.TextResult(mayHaveRunText, true)}); err != nil {
			return err
		}
	}
	return nil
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

// runDriverTool starts a validated built-in or compiled-in call. A fenced start with no result
// tells the next driver the call may have run and must not be sent again.
func (s *session) runDriverTool(plan event.ToolPlanned) error {
	started, err := s.startDriverTool(plan)
	if err != nil || !started {
		return err
	}
	env := tools.Env{Tools: s.allowed, Depth: s.depth}
	if plan.Name == tools.Task {
		env.MCPAliases = s.mcpAliases()
	}
	outcome, err := s.d.tools.RunDriver(s.ctx(), s, env, plan.CallID, plan.Name, plan.Args)
	var refused *refusal
	switch {
	case errors.As(err, &refused):
		outcome = tools.DriverResult{CallToolResult: event.TextResult(fmt.Sprintf("%s: %v", plan.Name, refused.err), true), Refused: true}
	case err != nil:
		return fmt.Errorf("call %s (%s): %w", plan.CallID, plan.Name, err)
	}
	return s.finishDriverTool(plan, outcome)
}

func (s *session) finishDriverTool(plan event.ToolPlanned, outcome tools.DriverResult) error {
	status := event.StatusOK
	if outcome.IsError {
		status = event.StatusError
	}
	body := event.ToolResult{CallID: plan.CallID, Status: status, Result: outcome.CallToolResult, Refused: outcome.Refused}
	if refusalAfter(s.facts.turn.Refusal, plan, body.Refused).Count < refusalLimit {
		return s.write(event.KindToolResult, body)
	}
	return s.stopRefusedLoop(body)
}

func (s *session) stopRefusedLoop(result event.ToolResult) error {
	killed := make([]string, 0)
	for _, c := range s.state.Calls {
		if c.Placement == core.PlaceExecutor && (c.Status == core.Planned || c.Status == core.Started) {
			killed = append(killed, string(c.ID))
		}
	}
	stop, err := event.New(event.KindCancelApplied, event.AuthorDriver,
		event.CancelApplied{Turn: int(s.state.Turn), Killed: killed, Code: event.CodeRefusedLoop})
	if err != nil {
		return err
	}
	refused, err := event.New(event.KindToolResult, event.AuthorDriver, result)
	if err != nil {
		return err
	}
	// Commit the stop with the refusal, and replay it first so a refused turn-ending
	// call cannot end the turn as done before the stop takes effect.
	if _, err := s.log().Write(s.ctx(), s.id, s.lease.epoch, stop, refused); err != nil {
		return err
	}
	if err := s.catchUp(); err != nil {
		return err
	}
	for _, call := range killed {
		if err := s.killTool(core.CallID(call)); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) startDriverTool(plan event.ToolPlanned) (bool, error) {
	started, err := event.New(event.KindToolStarted, event.AuthorDriver, event.ToolStarted{
		CallID: plan.CallID, ExecutorID: "driver:" + s.d.cfg.Owner,
	})
	if err != nil {
		return false, err
	}
	if _, err := s.commit(started); err != nil && !errors.Is(err, sessionlog.ErrCancelled) {
		return false, err
	}
	if err := s.catchUp(); err != nil {
		return false, err
	}
	return s.callStatus(core.CallID(plan.CallID)) == core.Started, nil
}

// refuseTool commits the refusal with any facts that caused it; no reader can see only one.
func (s *session) refuseTool(plan event.ToolPlanned, reason string, facts ...event.Event) error {
	ev, err := event.New(event.KindToolResult, event.AuthorDriver, event.ToolResult{
		CallID: plan.CallID, Status: event.StatusError, Result: event.TextResult(reason, true),
	})
	if err != nil {
		return err
	}
	if _, err := s.log().Write(s.ctx(), s.id, s.lease.epoch, append(facts, ev)...); err != nil {
		return fmt.Errorf("write refusal for %s: %w", plan.CallID, err)
	}
	return s.catchUp()
}

// killTool kills a workspace call's process group, through the executor that started it, else
// the workspace's. A driver-side call has none.
func (s *session) killTool(call core.CallID) error {
	if cancel := s.mcpCalls[call]; cancel != nil {
		cancel()
		return nil
	}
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
		kill := executor.Kill{Session: s.id, Call: string(call), Epoch: s.lease.epoch}
		err = ex.Kill(s.ctx(), kill)
		if s.ctx().Err() == nil && (errors.Is(err, executor.ErrUnauthorized) || errors.Is(err, executor.ErrUnreachable)) {
			ex, err = s.d.cfg.CurrentExecutor(s.ctx(), id)
			if err == nil {
				err = ex.Kill(s.ctx(), kill)
			}
		}
	}
	if err != nil && !s.isLost(err) && s.ctx().Err() == nil {
		s.d.cfg.Logger.Warn("driver: kill failed", "session", s.id, "call", call, "executor", id, "error", err)
		return nil
	}
	return err
}

// turnFacts is the model that served a turn's last reply, as the provider named it, and what the
// turn spent, its compactions included: the running sums, which a checkpoint carries over.
func (s *session) turnFacts(turn int) (string, event.Usage) {
	if t := s.facts.turn; t.Turn == turn {
		return t.Model, t.Usage
	}
	return "", event.Usage{}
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
