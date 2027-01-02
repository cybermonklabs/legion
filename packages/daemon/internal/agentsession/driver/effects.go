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
		if err := s.write(event.KindTurnStarted, event.TurnStarted{Turn: int(e.Turn), InputSeqs: seqs(e.Inputs)}); err != nil {
			return err
		}
		return s.stopAtDailyBudget(e.Turn)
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
		if e.Code == core.CodeCostLimit {
			body.Limit = s.limit
		}
		s.limit = ""
		return s.write(event.KindCancelApplied, body)
	case core.MarkMayHaveRun:
		return s.write(event.KindToolResult, event.ToolResult{CallID: string(e.Call), Status: event.StatusMayHaveRun,
			Result: event.TextResult(mayHaveRunText, true)})
	case core.Attach:
		return nil
	case core.EndTurn:
		model, usage := s.turnFacts(int(s.state.Turn))
		body := event.TurnEnded{Turn: int(s.state.Turn), Code: logCode(e.Code), Model: model,
			Usage: usage, InputSeqs: seqs(e.Inputs), EndedBy: string(e.EndedBy)}
		if t := s.facts.turn; t.Turn == body.Turn && e.Code == core.CodeCostLimit {
			body.Limit = t.Limit
		}
		return s.write(event.KindTurnEnded, body)
	case core.Compact:
		return s.compact(e)
	case core.CompactSkipped:
		return s.write(event.KindCompactionFailed, event.CompactionFailed{Order: []event.Method{}, Attempts: []event.Attempt{},
			Reason: e.Reason})
	case core.EndSession:
		if err := s.write(event.KindSessionEnded, s.sessionEnded(e.Code)); err != nil {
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

// planItem is the tool_planned of a call item the model made in turn. A call with no problem is
// refused past its tool_calls limit, and otherwise ends the turn when its tool does or the
// definition's ends_turn names it.
func (s *session) planItem(item event.Item, turn int) event.ToolPlanned {
	plan, problem := s.d.tools.Plan(item.CallID, item.Name, json.RawMessage(item.Arguments), s.base)
	plan.Turn = turn
	if problem != nil {
		return plan
	}
	if refusal := s.toolCallRefusal(item.Name, turn); refusal != "" {
		plan.Refusal, plan.EndsTurn = refusal, false
		return plan
	}
	plan.EndsTurn = plan.EndsTurn || slices.Contains(s.def.EndsTurn, item.Name)
	return plan
}

func (s *session) runTool(call core.CallID) error {
	if s.callStatus(call) != core.Planned || s.state.Cancel != core.CancelNone {
		return nil
	}
	plan, ok := s.planned[call]
	if !ok {
		return fmt.Errorf("run call %s: its tool_planned was not read", call)
	}
	if plan.Refusal != "" {
		return s.writeDriverResult(plan, tools.DriverResult{CallToolResult: event.TextResult(plan.Refusal, true), Refused: true})
	}
	if plan.Placement == event.PlacementDriver {
		return s.runDriverTool(plan)
	}
	if s.workspace == nil {
		return s.writeDriverResult(plan, tools.DriverResult{
			CallToolResult: event.TextResult("No workspace is attached, so this call did not run.", true),
			Refused:        true,
		})
	}
	ex, err := s.d.cfg.Executor(s.ctx(), s.workspace.ExecutorID)
	if errors.Is(err, sessionlog.ErrNoExecutor) {
		return s.write(event.KindToolResult, event.ToolResult{CallID: string(call), Status: event.StatusError,
			Result: event.TextResult(fmt.Sprintf("The workspace's executor %q is not registered, so this call did not run.", s.workspace.ExecutorID), true)})
	}
	if err != nil {
		return fmt.Errorf("resolve executor %q: %w", s.workspace.ExecutorID, err)
	}
	env, secret := s.runEnv()
	run := tools.ExecutorRun(s.id, s.lease.epoch, plan, s.workspace.Dir, env)
	run.SecretEnv = secret
	for _, planned := range s.state.Calls {
		if planned.ID == call {
			run.Reply = planned.Opened
			break
		}
	}
	runErr := ex.Run(s.ctx(), run)
	switch {
	case runErr == nil, errors.Is(runErr, sessionlog.ErrCancelled), errors.Is(runErr, sessionlog.ErrStarted),
		errors.Is(runErr, sessionlog.ErrResultExists), errors.Is(runErr, executor.ErrHasRecord):
		return s.catchUp()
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
	s.ownSession(env)
	return env
}

func (s *session) runEnv() (map[string]string, []string) {
	env := s.toolEnv()
	if len(s.d.cfg.ToolSecrets) == 0 {
		return env, nil
	}
	maps.Copy(env, s.d.cfg.ToolSecrets)
	secret := slices.Sorted(maps.Keys(s.d.cfg.ToolSecrets))
	if s.ownSession(env) {
		secret = slices.DeleteFunc(secret, func(name string) bool { return name == dispatchSessionVar })
	}
	return env, secret
}

func (s *session) ownSession(env map[string]string) bool {
	if env[dispatchHostVar] == "" {
		return false
	}
	env[dispatchSessionVar] = s.id.String()
	return true
}

const (
	dispatchHostVar    = "DISPATCH_HOST"
	dispatchSessionVar = "DISPATCH_SESSION_ID"
)

var errDriverToolCancelled = errors.New("the turn cancelled the driver tool before it started")

func (s *session) runDriverTool(plan event.ToolPlanned) error {
	var outcome tools.DriverResult
	if _, problem := s.d.tools.Plan(plan.CallID, plan.Name, plan.Args, s.base); problem != nil {
		outcome = tools.DriverResult{CallToolResult: event.TextResult(problem.Error(), true), Refused: true}
	} else {
		start := func() error {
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
				return errDriverToolCancelled
			}
			return nil
		}
		env := tools.Env{Tools: s.base, Depth: s.depth, Logger: s.d.cfg.Logger.With("session", s.id, "call", plan.CallID)}
		r, err := s.d.tools.RunDriver(s.ctx(), s, env, start, plan.CallID, plan.Name, plan.Args)
		var refused *refusal
		switch {
		case errors.Is(err, errDriverToolCancelled):
			return nil
		case errors.As(err, &refused):
			outcome = tools.DriverResult{CallToolResult: event.TextResult(fmt.Sprintf("%s: %v", plan.Name, refused.err), true), Refused: true}
		case err != nil:
			return fmt.Errorf("call %s (%s): %w", plan.CallID, plan.Name, err)
		default:
			outcome = r
		}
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

func (s *session) killTool(call core.CallID) error {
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
	return event.Usage{
		Input: a.Input + b.Input, Output: a.Output + b.Output, CacheWrite: a.CacheWrite + b.CacheWrite,
		CacheRead: a.CacheRead + b.CacheRead, Reasoning: a.Reasoning + b.Reasoning, CostUSD: a.CostUSD + b.CostUSD,
		Metered:   a.Metered || b.Metered,
		Estimated: a.Estimated || b.Estimated,
	}
}

func seqs(xs []int64) []int64 {
	if xs == nil {
		return []int64{}
	}
	return xs
}
