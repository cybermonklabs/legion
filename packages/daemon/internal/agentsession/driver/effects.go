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

// mayHaveRunText describes an unresolved call without a usable executor record.
const mayHaveRunText = "This call may have run: the executor could not account for it, so whether it ran to its end, " +
	"and what it did, is unknown. Check its effects before you run it again."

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
		if err := s.stopToolScopes(); err != nil {
			return err
		}
		return s.closeChildren()
	case core.PublishChildEnd:
		return s.publishChildEnd(e)
	}
	return fmt.Errorf("an effect the driver does not know: %T", eff)
}

// stopToolScopes includes normally exited calls and workspace executors replaced
// since they started. The session's current workspace alone cannot name them.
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

// commit appends evs under the lease's epoch and returns the first seq. A model reply goes to
// the live sink at once. The loop publishes the other events after reading them back, since a
// write of a result can return an earlier result's seq.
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
	// A cancellation may have closed the call since PlanTool was queued.
	return nil
}

func (s *session) planItem(item event.Item, turn int) event.ToolPlanned {
	plan, _ := s.d.tools.Plan(item.CallID, item.Name, json.RawMessage(item.Arguments), s.base)
	plan.Turn = turn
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
	run := tools.ExecutorRun(s.id, s.lease.epoch, plan, s.workspace.Dir, s.toolEnv())
	for _, planned := range s.state.Calls {
		if planned.ID == call {
			// Opened is the committed model reply's sequence, shared by
			// every call of that reply and stable across driver restarts.
			run.Reply = planned.Opened
			break
		}
	}
	if len(s.d.cfg.ToolSecrets) != 0 {
		maps.Copy(run.Env, s.d.cfg.ToolSecrets)
		run.SecretEnv = slices.Sorted(maps.Keys(s.d.cfg.ToolSecrets))
	}
	runErr := ex.Run(s.ctx(), run)
	switch {
	case runErr == nil, errors.Is(runErr, sessionlog.ErrCancelled), errors.Is(runErr, sessionlog.ErrStarted),
		errors.Is(runErr, sessionlog.ErrResultExists), errors.Is(runErr, executor.ErrHasRecord):
		// Started, or refused for a reason the log already shows: its turn's cancel, or the
		// call's start or result.
		return s.catchUp()
	case s.isLost(runErr), s.ctx().Err() != nil:
		return runErr
	case errors.Is(runErr, executor.ErrNotStarted):
		return s.write(event.KindToolResult, event.ToolResult{CallID: string(call), Status: event.StatusError,
			Result: event.TextResult(runErr.Error(), true)})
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

var errDriverToolCancelled = errors.New("the turn cancelled the driver tool before it started")

// runDriverTool runs a call the driver holds (task, notes, history) or answers a call tools.Plan
// refused with its reason, and writes the result. A call that runs is started first by a fenced
// tool_started, as the executor starts its own, so a driver that dies while it runs leaves the
// call started with no result, which the next driver shows as may-have-run rather than run again.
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

// writeDriverResult applies the same refusal policy to any result the driver records.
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
	// Commit the stop with the refusal, and replay it first so a refused turn-ending
	// call cannot end the turn as done before the stop takes effect.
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

// killTool kills a workspace call's process group, through the executor that started it, else
// the workspace's. A driver-side call has none.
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
		// An idempotent Kill also succeeds when the executor has no record. Confirm
		// that a still-open call has a result coming, rather than wait for it forever.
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
