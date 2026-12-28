package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/executor"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/sessionlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/tools"
	core "github.com/cybermonklabs/legion/packages/daemon/internal/core/agentsession"
)

const mayHaveRunText = "This call may have run: its process started, but after the harness restarted no record of it was left, " +
	"so whether it ran to its end, and what it did, is unknown. Check its effects before you run it again."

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
		planned, _ := s.d.tools.Plan(item.CallID, item.Name, json.RawMessage(item.Arguments), s.allowed)
		planned.Turn = int(c.Turn)
		return s.write(event.KindToolPlanned, planned)
	}
	return nil
}

func (s *session) runTool(call core.CallID) error {
	if s.callStatus(call) != core.Planned || s.state.Cancel != core.CancelNone {
		return nil
	}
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
		return s.catchUp()
	case s.isLost(runErr), s.ctx().Err() != nil:
		return runErr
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

func (s *session) runDriverTool(plan event.ToolPlanned) error {
	var outcome tools.DriverResult
	if _, problem := s.d.tools.Plan(plan.CallID, plan.Name, plan.Args, s.allowed); problem != nil {
		outcome = tools.DriverResult{CallToolResult: event.TextResult(problem.Error(), true), Refused: true}
	} else {
		started, err := event.New(event.KindToolStarted, event.AuthorDriver, event.ToolStarted{CallID: plan.CallID})
		if err != nil {
			return err
		}
		if _, err := s.commit(started); err != nil && !errors.Is(err, sessionlog.ErrCancelled) {
			return err
		}
		if err := s.catchUp(); err != nil {
			return err
		}
		if s.callStatus(core.CallID(plan.CallID)) != core.Started {
			return nil
		}
		r, err := s.d.tools.RunDriver(s.ctx(), s, tools.Env{Tools: s.allowed, Depth: s.depth}, plan.CallID, plan.Name, plan.Args)
		var refused *refusal
		switch {
		case errors.As(err, &refused):
			outcome = tools.DriverResult{CallToolResult: event.TextResult(fmt.Sprintf("%s: %v", plan.Name, refused.err), true), Refused: true}
		case err != nil:
			return fmt.Errorf("call %s (%s): %w", plan.CallID, plan.Name, err)
		default:
			outcome = r
		}
	}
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
