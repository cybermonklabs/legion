package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

const mayHaveRunText = "This call may have run: the executor could not account for it, so whether it ran to its end, " +
	"and what it did, is unknown. Check its effects before you run it again."

func (s *session) do(eff core.Effect) error {
	switch e := eff.(type) {
	case core.StartTurn:
		if s.state.Phase != core.Starting || e.Turn != s.state.Turn {
			return nil
		}
		blocked, err := s.dailyBudgetBlocked()
		if err != nil {
			return err
		}
		err = s.write(event.KindTurnStarted, event.TurnStarted{Turn: int(e.Turn), InputSeqs: seqs(e.Inputs), BudgetBlocked: blocked, TimeLimitSeconds: s.def.TurnSeconds})
		if errors.Is(err, sessionlog.ErrRewinding) {
			return s.catchUp()
		}
		return err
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
		body := event.CancelApplied{Turn: int(e.Turn), Killed: killed, Code: logCode(e.Code)}
		if e.Code == core.CodeCostLimit && s.deadlineQueued {
			body.Limit = turnSecondsLimit
		}
		return s.write(event.KindCancelApplied, body)
	case core.MarkMayHaveRun:
		if plan, ok := s.planned[e.Call]; ok && plan.Placement == event.PlacementDriver && plan.Name == tools.Task {
			return s.recoverTask(plan)
		}
		return s.write(event.KindToolResult, event.ToolResult{CallID: string(e.Call), Status: event.StatusMayHaveRun,
			Result: event.TextResult(mayHaveRunText, true)})
	case core.Attach:
		return nil
	case core.EndTurn:
		model, usage := s.turnFacts(int(s.state.Turn))
		limit := s.facts.turn.Limit
		if limit == "" && e.Code == core.CodeCostLimit && s.facts.turn.BudgetBlocked {
			limit = "budget"
		}
		return s.write(event.KindTurnEnded, event.TurnEnded{Turn: int(s.state.Turn), Code: logCode(e.Code), Model: model,
			Usage: usage, InputSeqs: seqs(e.Inputs), EndedBy: string(e.EndedBy), Limit: limit})
	case core.Compact:
		return s.compact(e)
	case core.CompactSkipped:
		return s.write(event.KindCompactionFailed, event.CompactionFailed{Order: []event.Method{}, Attempts: []event.Attempt{},
			Reason: e.Reason})
	case core.Rewind:
		return s.rewind(e)
	case core.EndSession:
		body := s.sessionEnded(e.Code)
		body.RefusedRewinds = e.RefusedRewinds
		if err := s.write(event.KindSessionEnded, body); err != nil {
			if errors.Is(err, sessionlog.ErrCompactionBusy) {
				// A request reached the log before the session end. Read and
				// settle it before retrying the end.
				if err := s.catchUp(); err != nil {
					return err
				}
				s.queue = slices.Insert(s.queue, 0, core.Effect(e))
				return nil
			}
			return err
		}
		if err := s.stopToolScopes(); err != nil {
			return err
		}
		return s.closeChildren()
	case core.PublishChildEnd:
		return s.publishChildEnd(e)
	}
	return fmt.Errorf("an effect the driver does not know: %T", eff)
}

func (s *session) stopToolScopes() error {
	return s.d.stopToolScopes(s.ctx(), s.id, s.lease.epoch)
}

func (d *Driver) stopToolScopes(ctx context.Context, sid uuid.UUID, epoch int64) error {
	ids, err := d.cfg.Log.ToolExecutors(ctx, sid)
	if err != nil {
		return fmt.Errorf("find workspace executors with tool calls: %w", err)
	}
	for _, id := range ids {
		callCtx, cancel := d.cfg.Clock.WithTimeout(ctx, DefaultExecutorCallTimeout)
		ex, err := d.cfg.CurrentExecutor(callCtx, id)
		if err == nil {
			err = ex.Kill(callCtx, executor.Kill{Session: sid, Epoch: epoch, All: true})
		}
		cancel()
		if err != nil {
			d.cfg.Logger.Warn("driver: could not confirm tool namespace cleanup", "session", sid, "executor", id, "error", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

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

func (s *session) commit(evs ...event.Event) (int64, error) {
	ev := evs[0]
	seqs, err := s.log().Write(s.ctx(), s.id, s.lease.epoch, evs...)
	if err != nil {
		return 0, fmt.Errorf("write %s: %w", ev.Kind, err)
	}
	s.wrote.Store(true)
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
		return s.write(event.KindToolPlanned, s.planItem(item, int(c.Turn)))
	}
	return nil
}

func (s *session) planItem(item event.Item, turn int) event.ToolPlanned {
	if s.d.mcp.plan != nil {
		if plan, ok := s.d.mcp.plan(s, item); ok {
			plan.Turn = turn
			return plan
		}
	}
	plan, err := s.d.tools.Plan(item.CallID, item.Name, json.RawMessage(item.Arguments), s.base)
	if err == nil {
		plan.EndsTurn = plan.EndsTurn || slices.Contains(s.def.EndsTurn, item.Name)
	}
	plan.Turn = turn
	return plan
}

// runTool runs a planned call where it was placed, only after its hook gate.
func (s *session) runTool(call core.CallID) error {
	if s.callStatus(call) != core.Planned || s.state.Cancel != core.CancelNone || s.stopAtTurnDeadline() {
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
				return s.refuseTool(plan, problem.Error())
			}
		}
	} else if s.workspace == nil {
		return s.refuseTool(plan, "No workspace is attached, so this call did not run.")
	} else if !slices.Contains(s.allowed, plan.Name) {
		return s.refuseTool(plan, fmt.Sprintf("this session has no tool %q", plan.Name))
	}
	if reason := s.missingToolHook(plan); reason != "" {
		return s.refuseTool(plan, reason)
	}
	if s.d.hooks.beforeTool != nil {
		if handled, err := s.d.hooks.beforeTool(s, plan); handled || err != nil {
			return err
		}
		if s.callStatus(call) != core.Planned || s.state.Cancel != core.CancelNone || s.stopAtTurnDeadline() {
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
	if s.workspace == nil {
		return s.refuseTool(plan, "No workspace is attached, so this call did not run.")
	}
	return s.runExecutorCommand(plan, tools.ExecutorRun(s.id, s.lease.epoch, plan, s.workspace.Dir, s.toolEnv()))
}

func (s *session) runExecutorCommand(plan event.ToolPlanned, run executor.Run) error {
	if s.workspace == nil {
		return s.refuseTool(plan, "No workspace is attached, so this call did not run.")
	}
	ctx := s.workContext()
	ex, err := s.d.cfg.Executor(ctx, s.workspace.ExecutorID)
	if s.stopAtTurnDeadline() {
		return nil
	}
	if errors.Is(err, sessionlog.ErrNoExecutor) {
		return s.refuseTool(plan, fmt.Sprintf("The workspace's executor %q is not registered, so this call did not run.", s.workspace.ExecutorID))
	}
	if err != nil {
		return fmt.Errorf("resolve executor %q: %w", s.workspace.ExecutorID, err)
	}
	call := core.CallID(plan.CallID)
	run.Dir = s.workspace.Dir
	for _, planned := range s.state.Calls {
		if planned.ID == call {
			run.Reply = planned.Opened
			break
		}
	}
	if run.MCP == nil && len(s.d.cfg.ToolSecrets) != 0 {
		maps.Copy(run.Env, s.d.cfg.ToolSecrets)
		run.SecretEnv = slices.Sorted(maps.Keys(s.d.cfg.ToolSecrets))
	}
	run.TurnDeadline = s.turnDeadline
	runErr := ex.Run(ctx, run)
	if errors.Is(context.Cause(ctx), errTurnDeadline) {
		if err := s.catchUp(); err != nil {
			return err
		}
		s.stopAtTurnDeadline()
		return nil
	}
	switch {
	case runErr == nil, errors.Is(runErr, sessionlog.ErrCancelled), errors.Is(runErr, sessionlog.ErrStarted),
		errors.Is(runErr, sessionlog.ErrResultExists), errors.Is(runErr, executor.ErrHasRecord):
		return s.catchUp()
	case errors.Is(runErr, executor.ErrWorkspace):
		return s.refuseTool(plan, runErr.Error())
	case s.isLost(runErr), s.ctx().Err() != nil:
		return runErr
	case errors.Is(runErr, executor.ErrNotStarted):
		return s.write(event.KindToolResult, event.ToolResult{CallID: string(call), Status: event.StatusError,
			Result: event.TextResult(runErr.Error(), true)})
	}
	return s.afterFailedRun(call, runErr)
}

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

func (s *session) toolEnv() map[string]string {
	env := maps.Clone(s.d.cfg.ToolEnv)
	if env == nil {
		env = map[string]string{}
	}
	maps.Copy(env, s.head.Spec.Env)
	return env
}

var errDriverToolCancelled = errors.New("the turn cancelled the driver tool before it started")

// runDriverTool lets child creation reject an invalid task before its fenced start.
func (s *session) runDriverTool(plan event.ToolPlanned) error {
	start := func() error {
		started, err := s.startDriverTool(plan)
		if err == nil && !started {
			err = errDriverToolCancelled
		}
		return err
	}
	env := tools.Env{SessionID: s.id, Turn: plan.Turn, Tools: s.allowed, Depth: s.depth, Logger: s.d.cfg.Logger.With("session", s.id, "call", plan.CallID)}
	if plan.Name == tools.Task {
		env.MCPAliases = s.mcpAliases()
	}
	ctx := s.workContext()
	outcome, err := s.d.tools.RunDriver(ctx, s, env, start, plan.CallID, plan.Name, plan.Args)
	s.stopAtTurnDeadline()
	if errors.Is(context.Cause(ctx), errTurnDeadline) && err != nil {
		if s.callStatus(core.CallID(plan.CallID)) != core.Started {
			return nil
		}
		return s.write(event.KindToolResult, event.ToolResult{CallID: plan.CallID, Status: event.StatusMayHaveRun,
			Result: event.TextResult("The turn expired while this tool was running.", true)})
	}
	var refused *refusal
	switch {
	case errors.Is(err, errDriverToolCancelled):
		return nil
	case errors.As(err, &refused):
		outcome = tools.DriverResult{CallToolResult: event.TextResult(fmt.Sprintf("%s: %v", plan.Name, refused.err), true), Refused: true}
	case err != nil:
		return fmt.Errorf("call %s (%s): %w", plan.CallID, plan.Name, err)
	}
	return s.writeDriverResult(plan, outcome)
}

func (s *session) writeDriverResult(plan event.ToolPlanned, outcome tools.DriverResult) error {
	status := outcome.Status
	if status == "" {
		status = event.StatusOK
		if outcome.IsError {
			status = event.StatusError
		}
	}
	body := event.ToolResult{CallID: plan.CallID, Status: status, Result: outcome.CallToolResult, Refused: outcome.Refused}
	if refusalAfter(s.facts.turn.Refusal, plan, body.Refused).Count < refusalLimit {
		return s.write(event.KindToolResult, body)
	}
	return s.stopRefusedLoop(body)
}

func (s *session) stopRefusedLoop(result event.ToolResult, facts ...event.Event) error {
	killed := make([]string, 0)
	for _, c := range s.state.Calls {
		if s.mcpCalls[c.ID] != nil || c.Placement == core.PlaceExecutor && (c.Status == core.Planned || c.Status == core.Started) {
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
	if _, err := s.log().Write(s.ctx(), s.id, s.lease.epoch, append(facts, stop, refused)...); err != nil {
		return err
	}
	s.wrote.Store(true)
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
	if s.stopAtTurnDeadline() {
		return false, nil
	}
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
	if s.callStatus(core.CallID(plan.CallID)) == core.Started && s.stopAtTurnDeadline() {
		return false, s.write(event.KindToolResult, event.ToolResult{CallID: plan.CallID, Status: event.StatusNotStarted,
			Result: event.TextResult("The turn expired before this tool ran.", true)})
	}
	return s.callStatus(core.CallID(plan.CallID)) == core.Started, nil
}

// refuseTool commits the refusal with any facts that caused it; no reader can see only one.
func (s *session) refuseTool(plan event.ToolPlanned, reason string, facts ...event.Event) error {
	body := event.ToolResult{CallID: plan.CallID, Status: event.StatusError, Result: event.TextResult(reason, true), Refused: true}
	if refusalAfter(s.facts.turn.Refusal, plan, body.Refused).Count >= refusalLimit {
		return s.stopRefusedLoop(body, facts...)
	}
	ev, err := event.New(event.KindToolResult, event.AuthorDriver, body)
	if err != nil {
		return err
	}
	if _, err := s.commit(append(facts, ev)...); err != nil {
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
	if s.callStatus(call) == core.Done {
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
	kill := executor.Kill{Session: s.id, Call: string(call), Epoch: s.lease.epoch}
	attempt := func(lookup func(context.Context, string) (executor.Commander, error)) error {
		ctx, cancel := s.d.cfg.Clock.WithTimeout(s.ctx(), DefaultExecutorCallTimeout)
		defer cancel()
		ex, err := lookup(ctx, id)
		if err != nil {
			return err
		}
		return ex.Kill(ctx, kill)
	}
	err := attempt(s.d.cfg.Executor)
	if err != nil && !s.isLost(err) && s.ctx().Err() == nil {
		s.d.cfg.Logger.Warn("driver: kill failed; retrying with current registration",
			"session", s.id, "call", call, "executor", id, "error", err)
		err = attempt(s.d.cfg.CurrentExecutor)
	}
	if s.isLost(err) || s.ctx().Err() != nil {
		return err
	}
	if err == nil {
		if catchErr := s.catchUp(); catchErr != nil {
			return catchErr
		}
		if s.callStatus(call) != core.Started {
			return nil
		}
		var rec executor.Reconciliation
		rec, err = s.reconcileOnce(id, []string{string(call)})
		if err == nil {
			return s.settle(rec)
		}
		if s.isLost(err) || s.ctx().Err() != nil {
			return err
		}
	}
	s.d.cfg.Logger.Warn("driver: could not confirm the tool stopped",
		"session", s.id, "call", call, "executor", id, "error", err)
	if catchErr := s.catchUp(); catchErr != nil {
		return catchErr
	}
	if s.callStatus(call) != core.Started {
		return nil
	}
	return s.write(event.KindToolResult, event.ToolResult{CallID: string(call), Status: event.StatusMayHaveRun,
		Result: event.TextResult("The harness could not confirm that the executor stopped this tool. "+mayHaveRunText, true)})
}

func (s *session) turnFacts(turn int) (string, event.Usage) {
	if t := s.facts.turn; t.Turn == turn {
		return t.Model, t.Usage
	}
	return "", event.Usage{}
}

func addUsage(a, b event.Usage) event.Usage {
	return a.Add(b)
}

func seqs(xs []int64) []int64 {
	if xs == nil {
		return []int64{}
	}
	return xs
}
