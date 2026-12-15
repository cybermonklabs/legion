package workflow

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// An agent has both its plan name and its actual claim's agent name. Either can reserve it.
type agentIdentity struct {
	planned string
	claim   string
}

func agentOfStep(step LineStep, claim string) agentIdentity {
	actual := step.ClaimAgent
	if actual == "" {
		actual = claim
	}
	return agentIdentity{planned: step.Agent, claim: actual}
}

func agentsMatch(a, b agentIdentity) bool {
	return a.planned != "" && a.planned == b.planned || a.claim != "" && a.claim == b.claim
}

func agentRunning(s State, except string, identity agentIdentity) bool {
	if s.RunningAgentsKnown {
		for _, running := range s.RunningAgents {
			if running.Task != except && !running.ChildrenHeld &&
				agentsMatch(identity, agentIdentity{planned: running.Agent, claim: running.ClaimAgent}) {
				return true
			}
		}
		return false
	}
	for _, task := range s.Tasks {
		place := task.At
		step, ok := stepAt(task, place)
		if ok && task.State == TaskHeldForChildren && step.Phase == Merging && !task.OwnersRetro {
			place = lastImplementation(task)
			step, ok = stepAt(task, place)
		}
		if !ok || task.ID == except || (task.State != TaskRunning && task.State != TaskHeld && task.State != TaskHeldForChildren) ||
			task.Wait != "" || task.AgentHeldByChildren || step.Owner || step.Phase == Merging {
			continue
		}
		if agentsMatch(identity, agentOfStep(step, claimOf(s, task, place))) {
			return true
		}
	}
	return false
}

func (st *stepping) forgetRunningAgent(task string) {
	if !st.s.RunningAgentsKnown {
		return
	}
	if i := slices.IndexFunc(st.s.RunningAgents, func(a AgentOccupant) bool { return a.Task == task }); i >= 0 {
		st.s.RunningAgents = slices.Delete(slices.Clone(st.s.RunningAgents), i, i+1)
		if len(st.s.RunningAgents) == 0 {
			st.s.RunningAgents = nil
		}
	}
}

func (st *stepping) rememberRunningAgent(t Task, step LineStep, claim string) {
	if !st.s.RunningAgentsKnown || t.ID == "" || claim == "" || step.Owner || step.Phase == Merging {
		return
	}
	a := agentOfStep(step, claim)
	st.s.RunningAgents = put(st.s.RunningAgents, AgentOccupant{Task: t.ID, Agent: a.planned, ClaimAgent: a.claim},
		func(a, b AgentOccupant) int { return cmp.Compare(a.Task, b.Task) })
}

// A parent held before its retro is read as occupying its last implementation agent even when the
// retro is beside the merge; a start held by the issue's children wait occupies no agent.
func (st *stepping) rememberHeldRetroAgent(task string) {
	if !st.s.RunningAgentsKnown {
		return
	}
	i, ok := taskIndex(st.s.Tasks, task)
	if !ok {
		return
	}
	t := st.s.Tasks[i]
	if t.State != TaskHeldForChildren || t.OwnersRetro {
		return
	}
	place := lastImplementation(t)
	if step, ok := stepAt(t, place); ok {
		st.rememberRunningAgent(t, step, claimOf(st.s, t, place))
	}
}

func agentWaitSubject(issue string, w AgentWaiter) string {
	return fmt.Sprintf("%s/%s/%d/%s/agent-wait", issue, w.Task, w.Place, w.Role)
}

func (st *stepping) waitAgent(t Task, step LineStep, claim string, movedBack bool, carried Handoff, reason string) {
	st.mootAgentTask(t.ID, core.EntrySuperseded)
	o := Owe{Claim: claim, Role: step.Role, Task: t.ID, Place: t.At, Phase: step.Phase,
		MovedBack: movedBack, Report: carried, Reason: reason}
	a := agentOfStep(step, claim)
	identity := AgentWaitIdentity{Generation: st.s.Generation, Since: st.at, Agent: a.planned, ClaimAgent: a.claim}
	id := st.emit(Effect{Kind: EffectAwaitAgent, Owe: o, AgentWait: identity})
	w := AgentWaiter{Generation: identity.Generation, Task: t.ID, Place: t.At, Role: step.Role, Claim: claim,
		Agent: identity.Agent, ClaimAgent: identity.ClaimAgent, Since: identity.Since, Episode: id, Start: o}
	st.s.AgentWaiters = put(st.s.AgentWaiters, w, func(a, b AgentWaiter) int {
		return cmp.Or(cmp.Compare(a.Since, b.Since), cmp.Compare(a.Task, b.Task), cmp.Compare(a.Episode, b.Episode))
	})
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	t.Wait = WaitAgent
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.emit(Effect{Kind: EffectOpen, Open: core.Open{Kind: "start", Subject: agentWaitSubject(st.s.Issue, w),
		Episode: int64(id), Owner: st.s.Owner, WorkLimit: core.StartBound}})
}

func (st *stepping) setAgentWaitFailure(episode core.EffectID, failed FailedInput) {
	for i, w := range st.s.AgentWaiters {
		if w.Episode == episode {
			st.s.AgentWaiters = slices.Clone(st.s.AgentWaiters)
			st.s.AgentWaiters[i].Start.Failed = failed
			return
		}
	}
}

// invalidAgentWait distinguishes an obsolete owned wait from a still-held wait. A children-held
// start stays in the queue until the tree's own return releases it.
func invalidAgentWait(s State, w AgentWaiter) core.Withdrawal {
	if w.Generation != s.Generation {
		return core.RunEnd
	}
	ti, ok := taskIndex(s.Tasks, w.Task)
	if !ok {
		return core.TaskWithdrawn
	}
	t := s.Tasks[ti]
	if t.State == TaskStopped {
		return core.TaskStopped
	}
	if t.Wait != WaitAgent || t.At != w.Place {
		return core.EntrySuperseded
	}
	if t.State != TaskRunning && t.State != TaskAwaitingChildren && t.State != TaskHeldForChildren && t.State != TaskHeld {
		return core.EntrySuperseded
	}
	step, ok := stepAt(t, w.Place)
	if !ok || step.Role != w.Role || claimOf(s, t, w.Place) != w.Claim {
		return core.NoLongerWanted
	}
	if w.Episode != 0 {
		agent := agentOfStep(step, w.Claim)
		if w.Agent != agent.planned || w.ClaimAgent != agent.claim || w.Start.Task != w.Task || w.Start.Place != w.Place ||
			w.Start.Role != w.Role || w.Start.Claim != w.Claim || w.Start.Phase != step.Phase {
			return core.NoLongerWanted
		}
	}
	return ""
}

func (st *stepping) mootAgentWait(i int, by core.Withdrawal) {
	w := st.s.AgentWaiters[i]
	st.emit(Effect{Kind: EffectMoot, Moot: core.Moot{Kind: "start", Subject: agentWaitSubject(st.s.Issue, w),
		Episode: int64(w.Episode), By: by}})
	st.removeAgentWait(i)
}

func (st *stepping) removeAgentWait(i int) {
	st.s.AgentWaiters = slices.Delete(slices.Clone(st.s.AgentWaiters), i, i+1)
	if len(st.s.AgentWaiters) == 0 {
		st.s.AgentWaiters = nil
	}
}

func (st *stepping) mootAgentTask(task string, by core.Withdrawal) {
	for i := 0; i < len(st.s.AgentWaiters); {
		w := st.s.AgentWaiters[i]
		if w.Task != task {
			i++
		} else if w.Episode == 0 {
			st.removeAgentWait(i)
		} else {
			reason := by
			if w.Generation != st.s.Generation {
				reason = core.RunEnd
			}
			st.mootAgentWait(i, reason)
		}
	}
}

func agentWaitsWithdrawn(s State, at core.Time, generation int64, by core.Withdrawal) (State, []Effect) {
	if by != core.RunEnd && by != core.Backlog && by != core.ProjectPause {
		return s, nil
	}
	st := &stepping{s: s, at: at}
	for i := 0; i < len(st.s.AgentWaiters); {
		w := st.s.AgentWaiters[i]
		if w.Episode != 0 && w.Generation == generation {
			st.mootAgentWait(i, by)
		} else {
			i++
		}
	}
	return st.s, st.effects
}

// agentAvailable checks a fresh record snapshot. At a work point it only attempts the named wait;
// on a run-end or task-change event it also withdraws obsolete owned waits and checks every waiter.
func agentAvailable(s State, at core.Time, generation int64, point *WorkPoint) (State, []Effect) {
	if generation != s.Generation {
		return s, nil
	}
	st := &stepping{s: s, at: at}
	if point == nil {
		for i := 0; i < len(st.s.AgentWaiters); {
			w := st.s.AgentWaiters[i]
			if w.Episode != 0 {
				if by := invalidAgentWait(st.s, w); by != "" {
					st.mootAgentWait(i, by)
					continue
				}
			}
			i++
		}
	}
	if st.s.Lingers {
		return st.s, st.effects
	}
	for i := 0; i < len(st.s.AgentWaiters); {
		w := st.s.AgentWaiters[i]
		if w.Episode == 0 || w.Generation != generation || invalidAgentWait(st.s, w) != "" ||
			(point != nil && (point.Episode != int64(w.Episode) || point.Subject != agentWaitSubject(st.s.Issue, w))) ||
			!agentWaitReady(st.s, i) {
			i++
			continue
		}
		ti, _ := taskIndex(st.s.Tasks, w.Task)
		t := st.s.Tasks[ti]
		step, _ := stepAt(t, t.At)
		st.emit(Effect{Kind: EffectClose, Close: core.Close{Kind: "start", Subject: agentWaitSubject(st.s.Issue, w),
			Episode: int64(w.Episode), Outcome: core.Started}})
		st.removeAgentWait(i)
		t.Wait = ""
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
		// The re-entry runs the same entry checks as a direct entry: a child that opened while the
		// start waited for its agent holds the retro and tells the owner, rather than entering it.
		if st.holdsStart(t, w.Start.MovedBack, w.Start.Report, Notice{}) {
			st.rememberHeldRetroAgent(t.ID)
			continue
		}
		t = st.s.Tasks[ti]
		st.enterReady(t, step, w.Claim, w.Start.MovedBack, w.Start.Report, w.Start.Reason, Notice{}, true, w.Start.Failed)
	}
	return st.s, st.effects
}

func agentWaitReady(s State, index int) bool {
	w := s.AgentWaiters[index]
	ti, ok := taskIndex(s.Tasks, w.Task)
	if !ok || s.Tasks[ti].State != TaskRunning || w.ChildrenHeld || s.Tasks[ti].AgentHeldByChildren {
		return false
	}
	identity := agentIdentity{planned: w.Agent, claim: w.ClaimAgent}
	if agentRunning(s, w.Task, identity) {
		return false
	}
	for _, earlier := range s.AgentWaiters[:index] {
		if earlier.Generation != s.Generation || earlier.ChildrenHeld || invalidAgentWait(s, earlier) != "" {
			continue
		}
		ti, ok := taskIndex(s.Tasks, earlier.Task)
		if ok && s.Tasks[ti].State == TaskRunning && !s.Tasks[ti].AgentHeldByChildren &&
			agentsMatch(identity, agentIdentity{planned: earlier.Agent, claim: earlier.ClaimAgent}) {
			return false
		}
	}
	return true
}
