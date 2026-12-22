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

// startIdentity is the agent a start of t's step at t's place runs under (the engine's busy read took
// it at workflow/effects.go:951-958): the line's names, but the claim agent of the task's own running
// step at that place where the record holds one. A run stored with a cross-role step on an
// agent-named claim keeps that claim (record_running.go's StepRunClaim), so the two names can differ
// until that run ends; the busy read uses the one the claim runs as.
func startIdentity(s State, t Task, step LineStep, claim string) agentIdentity {
	a := agentOfStep(step, claim)
	if !s.RunningAgentsKnown {
		return a
	}
	if i := slices.IndexFunc(s.RunningAgents, func(o AgentOccupant) bool {
		return o.Task == t.ID && o.Place == t.At && o.ClaimAgent != ""
	}); i >= 0 {
		a.claim = s.RunningAgents[i].ClaimAgent
	}
	return a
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

// forgetRunningAgent forgets every agent task holds: a move leaves each place it ran at, the
// members of a group among them.
func (st *stepping) forgetRunningAgent(task string) {
	if !st.s.RunningAgentsKnown {
		return
	}
	if slices.ContainsFunc(st.s.RunningAgents, func(a AgentOccupant) bool { return a.Task == task }) {
		st.s.RunningAgents = slices.DeleteFunc(slices.Clone(st.s.RunningAgents), func(a AgentOccupant) bool { return a.Task == task })
		if len(st.s.RunningAgents) == 0 {
			st.s.RunningAgents = nil
		}
	}
}

// rememberRunningAgent records that t occupies the agent its step runs as at its place
// (startIdentity), so a run stored under an agent-named claim keeps that name in the snapshot the
// step leaves, as the record's own next read gives it. A task holds one occupant at each place, so
// each member of a group holds its own.
func (st *stepping) rememberRunningAgent(t Task, step LineStep, claim string) {
	if !st.s.RunningAgentsKnown || t.ID == "" || claim == "" || step.Owner || step.Phase == Merging {
		return
	}
	a := startIdentity(st.s, t, step, claim)
	st.s.RunningAgents = put(st.s.RunningAgents, AgentOccupant{Task: t.ID, Place: t.At, Agent: a.planned, ClaimAgent: a.claim},
		func(a, b AgentOccupant) int {
			return cmp.Or(cmp.Compare(a.Task, b.Task), cmp.Compare(a.Place, b.Place))
		})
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

// waitAgent holds start, the start of t's step at its place, on a wait for its busy agent from
// since: the start's Claim, MovedBack, Report, Reason, Failed, GroupReports and Fresh, and that
// step's Role, Task, Place and Phase. The task's earlier waits are withdrawn first (mootAgentTask).
func (st *stepping) waitAgent(t Task, step LineStep, start Owe, since core.Time) {
	st.mootAgentTask(t.ID, core.EntrySuperseded)
	claim := start.Claim
	o := Owe{Claim: claim, Role: step.Role, Task: t.ID, Place: t.At, Phase: step.Phase,
		MovedBack: start.MovedBack, Report: start.Report, Reason: start.Reason, Failed: start.Failed, GroupReports: start.GroupReports, Fresh: start.Fresh}
	a := agentOfStep(step, claim)
	identity := AgentWaitIdentity{Generation: st.s.Generation, Since: since, Agent: a.planned, ClaimAgent: a.claim}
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
// start stays in the queue until the tree's own return releases it. A person's review can decide a
// joined review while its worker's start still waits.
func invalidAgentWait(s State, w AgentWaiter) core.Withdrawal {
	if w.Generation != s.Generation {
		return core.RunEnd
	}
	ti, ok := taskIndex(s.Tasks, w.Task)
	if !ok {
		return core.TaskWithdrawn
	}
	return invalidAgentWaitAt(s, s.Tasks[ti], w)
}

func invalidAgentWaitAt(s State, t Task, w AgentWaiter) core.Withdrawal {
	if tookReport(t, w.Place) || !memberStanding(t, w.Place) && (t.Wait != WaitAgent || t.At != w.Place) {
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
	st.mootAgentWaits(func(w AgentWaiter) bool { return w.Task == task }, by)
}

// mootAgentMember withdraws the waits of the member of task's group at place alone (waitMember):
// a member's new entry or wait supersedes its own earlier wait and leaves the other members'.
func (st *stepping) mootAgentMember(task string, place int64, by core.Withdrawal) {
	st.mootAgentWaits(func(w AgentWaiter) bool { return w.Task == task && w.Place == place }, by)
}

// mootAgentWaits withdraws each wait of the queue that of names, by by, a wait of another
// generation by run end; a wait no effect holds (Episode 0) is dropped with no withdrawal.
func (st *stepping) mootAgentWaits(of func(AgentWaiter) bool, by core.Withdrawal) {
	for i := 0; i < len(st.s.AgentWaiters); {
		w := st.s.AgentWaiters[i]
		if !of(w) {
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

// agentAvailable checks a fresh record snapshot. At a work point it only attempts the named wait;
// on a run-end or task-change event it also withdraws obsolete owned waits and checks every waiter.
// Each pass visits as many waiters as the list held when the pass began, as the copy's agentAvailable
// does: a waiter that an entry parks again during the pass is not visited again in that pass, so the
// pass ends whatever an entry does (the copy's CHECK).
func agentAvailable(s State, at core.Time, generation int64, point *WorkPoint) (State, []Effect) {
	if generation != s.Generation {
		return s, nil
	}
	st := &stepping{s: s, at: at}
	if point == nil {
		i := 0
		for range len(s.AgentWaiters) {
			w := waiterAt(st.s.AgentWaiters, i)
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
	i := 0
	for range len(st.s.AgentWaiters) {
		w := waiterAt(st.s.AgentWaiters, i)
		if w.Episode == 0 || w.Generation != generation || invalidAgentWait(st.s, w) != "" ||
			(point != nil && (point.Episode != int64(w.Episode) || point.Subject != agentWaitSubject(st.s.Issue, w))) ||
			!agentWaitReady(st.s, i) {
			i++
			continue
		}
		ti, _ := taskIndex(st.s.Tasks, w.Task)
		t := st.s.Tasks[ti]
		if memberStanding(t, w.Place) {
			st.startMemberWait(ti, i)
			continue
		}
		step, _ := stepAt(t, t.At)
		st.emit(Effect{Kind: EffectClose, Close: core.Close{Kind: "start", Subject: agentWaitSubject(st.s.Issue, w),
			Episode: int64(w.Episode), Outcome: core.Started}})
		st.removeAgentWait(i)
		t.Wait = ""
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
		// The re-entry runs the same entry checks as a direct entry: a child that opened while the
		// start waited for its agent holds the retro and tells the owner, rather than entering it.
		if st.holdsStart(t, w.Start.MovedBack, w.Start.Report, w.Start.Reason, Notice{}) {
			st.rememberHeldRetroAgent(t.ID)
			continue
		}
		t = st.s.Tasks[ti]
		st.carry = w.Start.GroupReports
		st.enterReady(t, step, w.Claim, w.Start.MovedBack, w.Start.Report, w.Start.Reason, Notice{}, true, w.Start.Failed, w.Start.Fresh)
		st.carry = nil
	}
	return st.s, st.effects
}

// waiterAt is waiters' waiter at i, the empty waiter (Episode 0, which no pass takes) past its end,
// as the copy reads it (getD).
func waiterAt(waiters []AgentWaiter, i int) AgentWaiter {
	if i < len(waiters) {
		return waiters[i]
	}
	return AgentWaiter{}
}

// agentWaitReady says whether the held start at index may start. The agent it reads is the one the
// start runs under now (startIdentity), not the names the wait recorded: the stored claim of the
// task's own open run is what the busy read held it against, and what it will run as. An earlier
// waiter is read by the names it recorded, which can only hold a start back.
func agentWaitReady(s State, index int) bool {
	w := s.AgentWaiters[index]
	ti, ok := taskIndex(s.Tasks, w.Task)
	if !ok || s.Tasks[ti].State != TaskRunning || w.ChildrenHeld || s.Tasks[ti].AgentHeldByChildren {
		return false
	}
	task := s.Tasks[ti]
	member := memberStanding(task, w.Place)
	if member {
		task = memberView(task, w.Place)
	}
	identity := agentIdentity{planned: w.Agent, claim: w.ClaimAgent}
	if step, found := stepAt(task, w.Place); found {
		identity = startIdentity(s, task, step, w.Claim)
	}
	// A member's agent is held, too, by another member of its group that has not reported.
	if agentRunning(s, w.Task, identity) || member && groupAgentRunning(s, task, w.Place, identity) {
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

// awaitAgent decides a start from the engine. It takes a start only at the place its task runs,
// with the step's role, phase and claim, and only when the task does not wait for its join.
// A valid wait the core already holds for that task, place and generation stays as it is
// (invalidAgentWait): a start found busy again opens no second wait. If the agent is busy, the
// core withdraws any start still owed at that place and role, forgets the task's reservation,
// and opens an agent wait carrying start's MovedBack, Report, Reason, Failed, GroupReports and
// Fresh. The wait keeps the Since of a wait the engine kept for that task and place (Episode 0),
// or takes the hand-off's time if there is none.
//
// Obligations (C5): it opens the start obligation of the start it holds, or none where that
// start's obligation is open already; it withdraws, as entry superseded, the step obligation of a
// task still owed at that place and role, and the start obligation of the task's earlier wait at
// another place or no longer valid (as run end where that wait is of another generation); it
// closes none.
func awaitAgent(s State, at core.Time, start Owe) (State, []Effect) {
	ti, ok := taskIndex(s.Tasks, start.Task)
	if !ok {
		return s, nil
	}
	t := s.Tasks[ti]
	step, ok := stepAt(t, start.Place)
	if !ok || t.At != start.Place || t.State != TaskRunning || step.Role != start.Role || step.Phase != start.Phase ||
		claimOf(s, t, start.Place) != start.Claim || t.Wait == WaitJoin {
		return s, nil
	}
	since := at
	for _, w := range s.AgentWaiters {
		if w.Generation != s.Generation || w.Task != t.ID || w.Place != t.At {
			continue
		}
		if w.Episode != 0 && invalidAgentWait(s, w) == "" {
			return s, nil
		}
		if w.Episode == 0 {
			since = w.Since
		}
	}
	st := &stepping{s: s, at: at}
	if grouped(t) {
		st.handGroup(ti, start)
		return st.s, st.effects
	}
	if !startBusy(s, t, step, start.Claim) {
		if slices.ContainsFunc(s.Owed, func(o Owed) bool {
			return o.Task == t.ID && o.Place == t.At && o.Role == step.Role && o.Claim == start.Claim
		}) {
			return s, nil
		}
		st.carry = start.GroupReports
		st.enterReady(t, step, start.Claim, start.MovedBack, start.Report, start.Reason, Notice{}, true, start.Failed, start.Fresh)
		st.carry = nil
		st.clearOwedHandOffWait(ti, 0)
		return st.s, st.effects
	}
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == t.At && o.Role == step.Role }, core.EntrySuperseded)
	st.forgetRunningAgent(t.ID)
	st.waitAgent(t, step, start, since)
	return st.s, st.effects
}

// A skipped member or an owner notice does not launch a worker. Only a worker start owed by this
// hand-off ends the task's wait.
func (st *stepping) clearOwedHandOffWait(ti, from int) {
	t := st.s.Tasks[ti]
	if t.Wait != "" && slices.ContainsFunc(st.effects[from:], func(f Effect) bool {
		return f.Kind == EffectOweTask && f.Owe.Task == t.ID
	}) {
		t.Wait = ""
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
	}
}
