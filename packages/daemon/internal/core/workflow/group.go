package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// Steps a plan joins with `+` (LineStep.Together, as in `tester+reviewer`) are a group. A group is a
// step place whose step is not joined to the one before it, and every later step place joined to
// the one before it; the first step of a line is never joined (the store's plan_step_together
// check). A task stands at the group's first member and its members run at once, on the head the
// move into the group names, each at its own place as a view of the task (memberView). The report
// of one member moves nothing: the group takes it (GroupTaken, GroupReturnTo) and moves once every
// active member has reported on one head (settleGroup), on past its last member where each passed,
// or back once, carrying every member's report. A task a failed member sent back into the middle of
// a group stands at that member, and its active members are it and the joined steps after it; the
// members before it must still hold a pass of the head the group moves on (unreadyEarlier).

// groupAfter is each step place after place on t's line joined to the one before it, in order.
func groupAfter(t Task, place int64) []int64 {
	var places []int64
	for p := place + 1; isStepPlace(t, p) && t.Line[p-1].Together; p++ {
		places = append(places, p)
	}
	return places
}

// groupOf is the active group of t: its place, and each step place after it joined to the one
// before it. A place that is no step place is a group of its own.
func groupOf(t Task) []int64 {
	if !isStepPlace(t, t.At) {
		return []int64{t.At}
	}
	return append([]int64{t.At}, groupAfter(t, t.At)...)
}

// groupStart is the first member of the stored group that holds t's place: t's place, or the place
// before each step joined to the one before it.
func groupStart(t Task) int64 {
	first := t.At
	for first > 1 && isStepPlace(t, first) && isStepPlace(t, first-1) && t.Line[first-1].Together {
		first--
	}
	return first
}

// wholeGroupOf is every member of the stored group that holds t's place, from its first.
func wholeGroupOf(t Task) []int64 {
	return groupOf(memberView(t, groupStart(t)))
}

// grouped says whether t stands in a group of more than one step.
func grouped(t Task) bool {
	return len(wholeGroupOf(t)) > 1
}

// memberView is t read at place, a member of its group: every per-step read of the core takes the
// place a task stands at, and the member runs at its own.
func memberView(t Task, place int64) Task {
	t.At = place
	return t
}

// groupMember is the place of the member of t's group whose step role works, 0 for none: an active
// member while t waits for nothing, and while t waits (its group's decision holds it, at the
// group's first member or at its last) any member of the whole group, so a late report of a member
// before the place t stands at is read as that member's too (lateMember).
func groupMember(t Task, role string) int64 {
	members := groupOf(t)
	if t.Wait != "" {
		members = wholeGroupOf(t)
	}
	for _, p := range members {
		if t.Line[p-1].Role == role {
			return p
		}
	}
	return 0
}

// A member's wait for an agent does not end another member's run. A task-wide wait, such as
// the attestation gate, ends the whole group's runs.
func memberStanding(t Task, place int64) bool {
	return (t.State == TaskRunning || t.State == TaskHeld) && t.Wait == "" && grouped(t) && slices.Contains(groupOf(t), place)
}

// settleReport is the settle of attestations a report's handling ends with (settleAttestations). A
// member's report moves nothing itself (stepping.group): its settle waits until the group has taken
// the report and settled, and afterMemberReport runs it then, in the same step, so no move of any
// task that settle makes is taken for the member's.
func (st *stepping) settleReport() {
	if st.group != nil {
		st.group.settle = true
		return
	}
	st.settleAttestations()
}

// groupTake is what a member's report came to under the report's group (stepping.group): whether
// it reported at all (a pass or a fail: moveOn and returnWork take it in place of moving), whether
// it failed, the step it named to return to and its reason; and whether the report owes the settle
// of attestations its handling ends with (settle), which waits until the group has taken the report
// (afterMemberReport) so that no move of any task that settle makes is taken for the member's.
type groupTake struct {
	place    int64
	reported bool
	failed   bool
	returnTo int64
	reason   string
	settle   bool
}

// reportMember is the place of the member of a group a report is of, 0 for none: the report's role
// works an active member of the running task the report scopes to (scopeTask), whose group holds
// more than one step.
func reportMember(s State, r Report) (int, int64) {
	ti, found := taskIndex(s.Tasks, scopeTask(s, r))
	if !found {
		return 0, 0
	}
	t := s.Tasks[ti]
	if t.State != TaskRunning || !grouped(t) {
		return ti, 0
	}
	return ti, groupMember(t, r.Role)
}

// afterMemberReport ends a member's report: the task stands at its group's first active member
// again (first), the group takes the report where it was one, and settles; then, with no member's
// report under way, the settle of attestations the report's handling owes runs (settleAttestations),
// in the same step, whether or not the group decided. A failure of a member that is no reviewer
// keeps the step it returns the task to, where it is the earliest the group's taken failures name
// (GroupReturnTo): the step it named, or for one that named none the step such a failure returns
// to (returnPlace), the same for every member of the group. A reviewer's round is read again when
// the group settles (readMember), so its failure keeps no step here.
func (st *stepping) afterMemberReport(ti int, first int64, inputWaiters []AgentWaiter) {
	g := *st.group
	st.group = nil
	st.finishMemberReport(ti, first, inputWaiters, g)
}

func (st *stepping) finishMemberReport(ti int, first int64, inputWaiters []AgentWaiter, g groupTake) {
	t := st.s.Tasks[ti]
	t.At = first
	if g.reported {
		t.GroupTaken = put(t.GroupTaken, g.place, cmp.Compare[int64])
		if step, ok := stepAt(t, g.place); ok && g.failed && step.Phase != Reviewing {
			if target := returnPlace(t, g.returnTo); t.GroupReturnTo == 0 || target < t.GroupReturnTo {
				t.GroupReturnTo = target
			}
		}
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	if g.reported {
		st.forgetMember(t.ID, g.place)
		st.settleGroup(ti, inputWaiters)
	}
	if g.settle {
		st.settleAttestations()
	}
}

// tookReport says whether t's group took the report of its member at place.
func tookReport(t Task, place int64) bool {
	return slices.Contains(t.GroupTaken, place)
}

// enterGroup starts each active member of t's group at its own place, as enter starts one step: a
// member whose agent is busy, another task's or a member's started in this pass (memberBusy), waits
// for it in the agent queue at its own place (waitMember) and starts once that agent is free
// (startWaitingMembers, agentAvailable). The group's entry supersedes every earlier wait of the
// task, as a step's entry does. The owner is told the step the move ended once.
func (st *stepping) enterGroup(t Task, movedBack bool, carried Handoff, reason string, ended Notice, fresh bool) {
	members := groupOf(t)
	st.endGroupEntryRuns(t, members[len(members)-1])
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	t.GroupTaken, t.GroupReturnTo = nil, 0
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.mootAgentTask(t.ID, core.EntrySuperseded)
	for i, p := range members {
		told := Notice{}
		if i == 0 {
			told = ended
		}
		st.enterMember(t, p, movedBack, carried, reason, told, false, FailedInput{}, fresh)
	}
}

// A return can start the same group again before the fact's settle sees the old runs.
// Once the reports are cleared, those runs would make the new members wait for each other.
func (st *stepping) endGroupEntryRuns(t Task, last int64) {
	first := groupStart(t)
	named := len(st.effects)
	st.endSelectedRuns(func(r OpenRun) bool {
		return r.Task == t.ID && r.Generation == st.s.Generation && first <= r.Place && r.Place <= last
	}, func(r OpenRun) {
		if !slices.ContainsFunc(st.effects[:named], func(e Effect) bool {
			return e.Kind == EffectEndStep && (e.Step.Generation != 0 || e.Step.Result == ResultStopped) &&
				e.Step.Generation == r.Generation && e.Step.Claim == r.Claim && namesRun(e.Step, r)
		}) {
			st.endRun(r, nil)
		}
	})
}

func namesRun(step StepRecord, r OpenRun) bool {
	return step.Task == r.Task && step.Place == r.Place && step.Role == r.Role && step.Entry == r.Entry
}

// enterMember starts t's member at place p, or holds its start in the agent queue where its agent
// is busy (waitMember): its row's last completion cleared and any start still owed for it withdrawn
// either way, so the held start answers for the owed start its entry withdraws. fromAgent, failed
// and fresh are enterReady's: the engine's start hand-off (awaitAgent), the failed input, and
// whether the start asks for a fresh session.
func (st *stepping) enterMember(t Task, p int64, movedBack bool, carried Handoff, reason string, told Notice, fromAgent bool, failed FailedInput, fresh bool) {
	view := memberView(t, p)
	step := t.Line[p-1]
	claim := claimOf(st.s, view, p)
	if step.Phase == Accepting {
		// The owner step starts no worker. Retire any retained starts at this place.
		st.mootAgentMember(t.ID, p, core.EntrySuperseded)
		st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == p }, core.EntrySuperseded)
		run := Run{Task: t.ID, Place: p, Role: step.Role, Claim: claim}
		// A hand-off can repeat before the carrier has opened the owner's real run.
		if fromAgent && slices.Contains(st.s.Runs, run) {
			st.tellEnded(told)
			return
		}
		st.clearSignOff(view, step.Role)
		st.s.Runs = putRun(st.s.Runs, run)
		st.tellEnded(told)
		st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticeOwnerStepStart,
			Task: t.ID, Place: p, Role: step.Role, Phase: step.Phase, Why: reason}})
		return
	}
	if st.memberBusy(view, step, claim) {
		if row, stands := enteredRow(st.s, view, step); stands {
			st.s.Rows = putRow(st.s.Rows, row)
		}
		st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == p }, core.EntrySuperseded)
		st.waitMember(t, p, step, Owe{Claim: claim, MovedBack: movedBack, Report: carried, Reason: reason, Failed: failed,
			GroupReports: st.carry, Fresh: fresh}, st.at)
		st.tellEnded(told)
		return
	}
	st.enterReady(view, step, claim, movedBack, carried, reason, told, fromAgent, failed, fresh)
}

// waitMember holds start, the start of the member of t's group at place, on a wait for its busy
// agent from since, as waitAgent holds the start of a step of its own: an await_agent of the
// member's start at its place, its start obligation, and its place in the agent queue. The waiter is
// the one the await_agent opens (WaiterOfAwait), which the runner keeps until its start obligation
// closes or is withdrawn, so a reload gives it back whole. Only that member's earlier wait is
// withdrawn (mootAgentMember); the task itself waits for nothing and stands where it stood, beside
// its other members' runs.
func (st *stepping) waitMember(t Task, place int64, step LineStep, start Owe, since core.Time) {
	st.mootAgentMember(t.ID, place, core.EntrySuperseded)
	st.forgetMember(t.ID, place)
	claim := start.Claim
	o := Owe{Claim: claim, Role: step.Role, Task: t.ID, Place: place, Phase: step.Phase,
		MovedBack: start.MovedBack, Report: start.Report, Reason: start.Reason, Failed: start.Failed, GroupReports: start.GroupReports, Fresh: start.Fresh}
	a := agentOfStep(step, claim)
	f := Effect{Kind: EffectAwaitAgent, Owe: o, AgentWait: AgentWaitIdentity{Generation: st.s.Generation, Since: since, Agent: a.planned,
		ClaimAgent: a.claim}}
	f.ID = st.emit(f)
	w := WaiterOfAwait(f)
	st.s.AgentWaiters = put(st.s.AgentWaiters, w, func(a, b AgentWaiter) int {
		return cmp.Or(cmp.Compare(a.Since, b.Since), cmp.Compare(a.Task, b.Task), cmp.Compare(a.Episode, b.Episode))
	})
	st.emit(Effect{Kind: EffectOpen, Open: core.Open{Kind: "start", Subject: agentWaitSubject(st.s.Issue, w),
		Episode: int64(f.ID), Owner: st.s.Owner, WorkLimit: core.StartBound}})
}

// WaiterOfAwait is the held start the await_agent f opens, read from f alone: its wait's generation,
// moment and agents, its task, place, role and claim, its id as the episode, and its start whole.
// The runner keeps f until its start obligation closes or is withdrawn (workflowcore's Effect), and
// the loader reads a member's wait back from it, so the waiter a reload gives is the one the core
// held (waitMember).
func WaiterOfAwait(f Effect) AgentWaiter {
	return AgentWaiter{Generation: f.AgentWait.Generation, Task: f.Owe.Task, Place: f.Owe.Place, Role: f.Owe.Role, Claim: f.Owe.Claim,
		Agent: f.AgentWait.Agent, ClaimAgent: f.AgentWait.ClaimAgent, Since: f.AgentWait.Since, Episode: f.ID, Start: f.Owe}
}

// startMemberWait starts the member whose wait is the agent queue's at i, a member of the group of
// the task at ti: its wait ends as started, and its task is owed from the wait at its own place,
// carrying the start the wait kept whole. The runner keeps the await_agent that opened the wait;
// the loader reads it back (WaiterOfAwait) so the start is the one waitMember held.
func (st *stepping) startMemberWait(ti, i int) {
	w := st.s.AgentWaiters[i]
	t := st.s.Tasks[ti]
	step, _ := stepAt(t, w.Place)
	st.emit(Effect{Kind: EffectClose, Close: core.Close{Kind: "start", Subject: agentWaitSubject(st.s.Issue, w),
		Episode: int64(w.Episode), Outcome: core.Started}})
	st.removeAgentWait(i)
	st.carry = w.Start.GroupReports
	st.enterReady(memberView(t, w.Place), step, w.Claim, w.Start.MovedBack, w.Start.Report, w.Start.Reason, Notice{}, true,
		w.Start.Failed, w.Start.Fresh)
	st.carry = nil
}

// handGroup takes start, a start of the first active member of the group the task at ti stands at
// that the engine handed the core (awaitAgent), as the start of each active member the group has
// not started this round (memberStarted): each starts at its own place, or waits where its agent
// is busy (enterMember), carrying the start's report, reason, failed input, group reports and
// request for a fresh session. An engine hand-off (Events.Start) carries no report: where start
// names neither a report nor group reports, every member reads the work the group reads
// (workFromHandoff), if the record holds that step's completion (completedWork).
func (st *stepping) handGroup(ti int, start Owe) {
	t := st.s.Tasks[ti]
	places := groupOf(t)
	// The engine already settles before handing off (workflow/run_end.go:331–340,368–376).
	// Use the same run-over pass at the active group, without forcing an unhanded member to restart
	// (settle.go:119–128,190–209). A standing sibling's open run still backs that member.
	st.endOverRunsWhere(nil, func(r OpenRun) bool {
		return r.Task == t.ID && slices.Contains(places, r.Place)
	})
	if t.Wait != "" {
		// When two members can still answer, one can clear the hold while the other is
		// skipped. Ignore stale member waits and obsolete owed roles only at this boundary.
		untaken := 0
		for _, p := range places {
			if !tookReport(t, p) {
				untaken++
			}
		}
		if untaken >= 2 {
			idle := t
			idle.Wait = ""
			st.mootAgentWaits(func(w AgentWaiter) bool {
				return w.Task == t.ID && slices.Contains(places, w.Place) && !tookReport(t, w.Place) &&
					w.Generation == st.s.Generation && w.Episode != 0 && invalidAgentWaitAt(st.s, idle, w) != ""
			}, core.EntrySuperseded)
			st.mootOwed(func(o Owed) bool {
				if o.Task != t.ID || !slices.Contains(places, o.Place) || tookReport(t, o.Place) {
					return false
				}
				step, ok := stepAt(t, o.Place)
				return ok && step.Role != o.Role
			}, core.EntrySuperseded)
		}
		// A matching old owe cannot stand in for a member's new start after the hold.
		// Withdraw it only if nothing else will make memberStarted skip that member.
		s := st.s
		st.mootOwed(func(o Owed) bool {
			if o.Task != t.ID || !slices.Contains(places, o.Place) {
				return false
			}
			step, ok := stepAt(t, o.Place)
			return ok && step.Role == o.Role && !memberHasOtherStart(s, t, o.Place) &&
				!slices.ContainsFunc(s.Owed, func(other Owed) bool {
					return other.Task == t.ID && other.Place == o.Place && other.Role != o.Role
				})
		}, core.EntrySuperseded)
	}
	from := len(st.effects)
	st.carry = start.GroupReports
	report := start.Report
	if report == (Handoff{}) && len(start.GroupReports) == 0 {
		report = completedWork(st.s, t)
	}
	for _, p := range places {
		t := st.s.Tasks[ti]
		if memberStarted(st.s, t, p) {
			continue
		}
		st.enterMember(t, p, start.MovedBack, report, start.Reason, Notice{}, true, start.Failed, start.Fresh)
	}
	st.carry = nil
	st.clearOwedHandOffWait(ti, from)
}

// completedWork is the work t's group reads (workFromHandoff) where the record holds that step's
// completion, else no report: a start carries only a report the record holds a completed row of,
// which its carrier renders.
func completedWork(s State, t Task) Handoff {
	from := returnTarget(memberView(t, groupStart(t)))
	if from == 0 || rowAt(s.Rows, t.ID, from, t.Line[from-1].Role).Completed == 0 {
		return Handoff{}
	}
	return workFromHandoff(s, t)
}

// memberBusy says whether the member of view's task at view's place waits for its agent: another
// task holds or waits for it (agentBusyUnder), or another member of the same group that has not
// reported holds it (groupAgentRunning). The agent is the one the
// member's start runs under (startIdentity), as a step of no group reads it (startBusy) and as
// agentWaitReady reads a member's held start: a hand-off does not forget the task's running agents,
// so the claim agent stored for the member's own run at its place is the one it would run as.
func (st *stepping) memberBusy(view Task, step LineStep, claim string) bool {
	if view.ID == "" || claim == "" || step.Phase == Merging || step.Owner {
		return false
	}
	identity := startIdentity(st.s, view, step, claim)
	return agentBusyUnder(st.s, view, step, claim, identity) || groupAgentRunning(st.s, view, view.At, identity)
}

// A standing row for a later member alone is not a reservation: a handoff can see every
// member before any starts. An earlier member's row must still fence a later start in the
// gap between ending the earlier member's run and handing its start to the core.
func groupAgentRunning(s State, t Task, place int64, identity agentIdentity) bool {
	members := wholeGroupOf(t)
	other := func(p int64) bool {
		return p != place && slices.Contains(members, p) && !tookReport(t, p)
	}
	recorded := func(a AgentOccupant) bool {
		return a.Task == t.ID && !a.ChildrenHeld && agentsMatch(identity, agentIdentity{planned: a.Agent, claim: a.ClaimAgent})
	}
	holds := func(p int64, claim string) bool {
		if !other(p) {
			return false
		}
		step, ok := stepAt(t, p)
		return ok && (agentsMatch(identity, agentOfStep(step, claim)) ||
			s.RunningAgentsKnown && slices.ContainsFunc(s.RunningAgents, func(a AgentOccupant) bool { return a.Place == p && recorded(a) }))
	}
	for _, u := range s.OpenRuns {
		if u.Task == t.ID && u.Generation == s.Generation && holds(u.Place, u.Claim) {
			return true
		}
	}
	for _, o := range s.Owed {
		if o.Task == t.ID && holds(o.Place, o.Claim) {
			return true
		}
	}
	return s.RunningAgentsKnown && t.State == TaskRunning && !t.AgentHeldByChildren && t.Wait == "" &&
		slices.ContainsFunc(s.RunningAgents, func(a AgentOccupant) bool { return a.Place < place && other(a.Place) && recorded(a) })
}

// memberStarted says whether t's member at p was started in this round of its group: the group took
// its report, a start of it is owed, an open run of it stands (OpenRuns), or its start waits in the
// agent queue (waitMember). The record's running agents list a member waiting for its agent as
// running, so they do not say it started.
func memberStarted(s State, t Task, p int64) bool {
	return memberHasOtherStart(s, t, p) || slices.ContainsFunc(s.Owed, func(o Owed) bool {
		return o.Task == t.ID && o.Place == p
	})
}

// A taken report, a retained member wait or a current run still keeps a member from re-entering,
// even after the hand-off withdraws a matching owe.
func memberHasOtherStart(s State, t Task, p int64) bool {
	if tookReport(t, p) {
		return true
	}
	if slices.ContainsFunc(s.AgentWaiters, func(w AgentWaiter) bool {
		return w.Task == t.ID && w.Place == p && w.Generation == s.Generation && w.Episode != 0
	}) {
		return true
	}
	return slices.ContainsFunc(s.OpenRuns, func(u OpenRun) bool {
		return u.Task == t.ID && u.Place == p && u.Generation == s.Generation
	})
}

// A report can free an agent for another member in the same step. A wait opened during
// that step must stay open: if an existing wait has the same time, task order can put
// the new one first even though it was not in the queue when the event arrived.
func (st *stepping) startWaitingMembers(ti int, inputWaiters []AgentWaiter) {
	t := st.s.Tasks[ti]
	if !memberStanding(t, t.At) || st.s.Lingers {
		return
	}
	for _, p := range groupOf(t) {
		i := slices.IndexFunc(st.s.AgentWaiters, func(w AgentWaiter) bool { return w.Task == t.ID && w.Place == p && w.Episode != 0 })
		if i < 0 {
			continue
		}
		w := &st.s.AgentWaiters[i]
		queued := slices.ContainsFunc(inputWaiters, func(prior AgentWaiter) bool {
			return prior.Episode == w.Episode && prior.Task == w.Task && prior.Place == w.Place &&
				prior.Role == w.Role && prior.Generation == w.Generation
		})
		if !queued || invalidAgentWait(st.s, *w) != "" || !agentWaitReady(st.s, i) {
			continue
		}
		st.startMemberWait(ti, i)
	}
}

// workFromHandoff is the report of the step whose work t's group reads: the first step before the
// group's first member of the type implementation (returnTarget), as its row holds it.
func workFromHandoff(s State, t Task) Handoff {
	first := memberView(t, groupStart(t))
	from := returnTarget(first)
	if from == 0 {
		return Handoff{}
	}
	step := t.Line[from-1]
	return handoffOfRow(rowAt(s.Rows, t.ID, from, step.Role), step.Phase)
}

// handoffOfRow is row's report as a next task carries it, its word that of phase where row's role
// writes it.
func handoffOfRow(row Row, phase Phase) Handoff {
	word, writer := handoffOf(phase)
	if writer != row.Role {
		word = ""
	}
	return Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
		Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}
}

// forgetMember releases only the reservation at a member's own place.
func (st *stepping) forgetMember(task string, place int64) {
	if !st.s.RunningAgentsKnown {
		return
	}
	match := func(o AgentOccupant) bool { return o.Task == task && o.Place == place }
	if !slices.ContainsFunc(st.s.RunningAgents, match) {
		return
	}
	st.s.RunningAgents = slices.DeleteFunc(slices.Clone(st.s.RunningAgents), match)
	if len(st.s.RunningAgents) == 0 {
		st.s.RunningAgents = nil
	}
}

// memberReport is one active member as the group reads it when it settles: its place, step, row and
// run, the head its report is of, whether it passed, and for a reviewer what its round comes to now.
type memberReport struct {
	place       int64
	step        LineStep
	row         Row
	entry       Run
	head        string
	passed      bool
	reviewer    bool
	waiting     bool
	invalidated bool
	onItsWay    bool
	reason      string
}

// groupHead is the head the members of t's group report on: the head of its pull request where the
// record holds one, else the head its runs started on; "" where neither names one.
func groupHead(s State, t Task) string {
	if s.PullRequest.State != "" && s.PullRequest.Head != "" {
		return s.PullRequest.Head
	}
	for _, p := range groupOf(t) {
		if run, ok := entryRun(s.Runs, t.ID, p, t.Line[p-1].Role); ok && run.StartHead != "" {
			return run.StartHead
		}
	}
	return ""
}

// Prefer the run's start head over the handoff head so an implicit commit on a rerun
// cannot be mistaken for the original head. For work already on main, the completed
// report decides the review because GitHub can no longer decide its round.
func (st *stepping) readMember(t Task, p int64) memberReport {
	step := t.Line[p-1]
	view := memberView(t, p)
	row := rowAt(st.s.Rows, t.ID, p, step.Role)
	entry, _ := entryRun(st.s.Runs, t.ID, p, step.Role)
	m := memberReport{place: p, step: step, row: row, entry: entry}
	if step.Phase == Accepting {
		m.head, m.passed = row.Commit, rowPasses(row)
		return m
	}
	m.head = cmp.Or(row.Commit, entry.StartHead, workFromHandoff(st.s, t).Head)
	if step.Phase != Reviewing {
		m.passed = rowPasses(row)
		if step.Phase == Implementing && t.PassedHead != "" && (onMain(t) || mergedToMain(st.s.PullRequest)) {
			m.head = t.PassedHead
		}
		return m
	}
	m.reviewer = true
	if onMain(view) && row.Completed != 0 {
		m.passed = rowPasses(row)
		return m
	}
	r := reviewRound(st.s, view, row, st.at)
	m.waiting, m.onItsWay = approvalWaits(st.s, view, row)
	m.passed = r.outcome == roundApproved || m.waiting
	m.invalidated = r.outcome != roundApproved && r.outcome != roundRejected && !m.waiting && !m.onItsWay
	m.reason = r.body
	switch {
	case r.outcome == roundRejected && row.Decision.State != DecisionChangesRequested:
		m.head = groupHead(st.s, t)
	default:
		m.head = row.Decision.Head
	}
	return m
}

// rowPasses says whether the row of a member that is no reviewer holds a pass for its group: it
// completed with no fail. A completion that carries no verdict, the planner's or the implementer's,
// passes.
func rowPasses(row Row) bool {
	return row.Completed != 0 && row.Verdict != VerdictFail
}

// approvalWaits says, of the round of view's reviewer at its place, whether an approval stands on
// the head of each pull request of the round and one of them waits on GitHub's merge state
// (waiting), and whether a push is on its way from an approved head (onItsWay): the task's own pull
// request, and for the task that works the links each open linked one that merges in the round. A
// pull request of the round with no approval standing on its head ends the wait: an own approval
// that waits on GitHub conceals no linked head or decision that invalidated the round.
func approvalWaits(s State, view Task, row Row) (waiting, onItsWay bool) {
	stands := true
	check := func(pr PullRequest, d ReviewDecision) {
		if d.State != DecisionApproved {
			stands = false
			return
		}
		if codeOnItsWay(pr) {
			onItsWay = true
			return
		}
		if !approvalStands(pr, d.Head) {
			stands = false
			return
		}
		if roundWaitsOnMergeState(d, pr) {
			waiting = true
		}
	}
	if s.PullRequest.State != "" {
		check(s.PullRequest, row.Decision)
	}
	if worksLinks(view) {
		for _, other := range s.Linked {
			if other.State == PullRequestOpen && mergesInRound(other, false) {
				check(other, other.Decision)
			}
		}
	}
	return waiting && stands, onItsWay
}

// settleGroup moves the task at ti, which stands at a group, once every active member has reported
// (GroupTaken), and does nothing before that, nor while its task waits (Wait not "": the group's
// decision already holds it, so no member starts and nothing moves again):
//
//   - a push is on its way from a reviewer's approved head: every report stays, and the group waits
//     for the head the push brings;
//   - a member's report is of another head than the group's (groupHead), or a reviewer's round no
//     longer ends: the run of each such member ends, and it starts again on that head, and the
//     group waits for it (rerunMembers);
//   - a member before the active ones holds no pass of that head: the task re-enters from the
//     earliest such member (unreadyEarlier) unless its work is on main, where it can neither go
//     back nor count the stale pass;
//   - a member failed: if the work is on main, tell the failed members and return nothing;
//     otherwise the task returns once to the earliest step the failures name (returnGroup).
//   - each passed, and a reviewer's approval waits only on GitHub's merge state: the group waits
//     for GitHub's answer;
//   - each passed on one head: the task moves on past the group's last member once (passGroup),
//     carrying every member's report.
func (st *stepping) settleGroup(ti int, inputWaiters []AgentWaiter) {
	t := st.s.Tasks[ti]
	if t.State != TaskRunning || t.Wait != "" || !grouped(t) || st.s.Lingers {
		return
	}
	members := groupOf(t)
	for _, p := range members {
		if !tookReport(t, p) {
			st.startWaitingMembers(ti, inputWaiters)
			return
		}
	}
	reports := make([]memberReport, len(members))
	for i, p := range members {
		reports[i] = st.readMember(t, p)
		if reports[i].onItsWay {
			return
		}
	}
	head := groupHead(st.s, t)
	var stale []memberReport
	for _, m := range reports {
		if head != "" && (m.head != head || m.invalidated) {
			stale = append(stale, m)
		}
	}
	if len(stale) > 0 {
		st.rerunMembers(ti, reports, stale, head)
		return
	}
	earliest := unreadyEarlier(st.s, t, head)
	if earliest != 0 && !onMain(t) {
		st.enterGroupAgain(ti, earliest)
		return
	}
	failed := slices.ContainsFunc(reports, func(m memberReport) bool { return !m.passed })
	if failed {
		st.returnGroup(ti, reports)
		return
	}
	if earliest != 0 || slices.ContainsFunc(reports, func(m memberReport) bool { return m.waiting }) {
		return
	}
	st.passGroup(ti, reports)
}

// unreadyEarlier is the earliest member of t's stored group before its active ones whose row holds
// no pass of head, 0 for none: a member that passed before the task went back into the group on
// another head has not judged the head the group moves on.
func unreadyEarlier(s State, t Task, head string) int64 {
	for _, p := range wholeGroupOf(t) {
		if p >= t.At {
			return 0
		}
		step := t.Line[p-1]
		row := rowAt(s.Rows, t.ID, p, step.Role)
		pass := rowPasses(row)
		reported := row.Commit
		if step.Phase == Reviewing {
			pass, reported = row.Decision.State == DecisionApproved, row.Decision.Head
		}
		if !pass || head != "" && reported != head {
			return p
		}
	}
	return 0
}

// enterGroupAgain enters the task at ti's group again from its member at place, earlier than the one
// it stands at: every member from there runs again on the group's head.
func (st *stepping) enterGroupAgain(ti int, place int64) {
	t := st.s.Tasks[ti]
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID && slices.Contains(groupOf(t), o.Place) }, core.NoLongerWanted)
	t.At = place
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	reason := fmt.Sprintf("the step at place %d of task %s of %s passed on another head than the one the steps it runs together with report on, so it runs again with them", place, t.ID, st.s.Issue)
	st.enter(t, false, workFromHandoff(st.s, t), reason, Notice{})
}

// rerunMembers starts again each member of stale, whose report is of another head than head or
// whose review round no longer ends, on head: the group takes its report back, its row's last
// completion is cleared, and its task says why. The group keeps one step to return to for the
// failures of its members that are no reviewers (GroupReturnTo), so a stale one among them takes
// that step back, and every other such failure the group took runs again on head with it
// (namesReturn): the group then returns only to a step its reports on head name. The run of each
// member that runs again reported, so it is over before the member starts again (endRerunRuns): it
// holds its agent no more, and two members of one agent take turns (groupAgentRunning) rather than
// each waiting for the other's ended run.
func (st *stepping) rerunMembers(ti int, reports, stale []memberReport, head string) {
	t := st.s.Tasks[ti]
	said := make([]string, len(reports))
	for i, m := range reports {
		said[i] = fmt.Sprintf("step %d (%s) on %s", m.place, m.step.Role, m.head)
	}
	reason := fmt.Sprintf("the steps that run together reported on different heads: %s, and the pull request's head is %s, so each step whose report is of another head runs again on %s; a report counts for the head its handoff record names",
		strings.Join(said, ", "), head, head)
	for _, m := range stale {
		if m.invalidated {
			reason = fmt.Sprintf("the review round no longer ends on the current pull requests, so the reviewer runs again on %s; each step's report must still decide the work it reads", head)
			break
		}
	}
	reasons := make(map[int64]string, len(reports))
	for _, m := range stale {
		reasons[m.place] = reason
	}
	if slices.ContainsFunc(stale, namesReturn) {
		t.GroupReturnTo = 0
		for _, m := range reports {
			if _, rerun := reasons[m.place]; !rerun && namesReturn(m) {
				reasons[m.place] = fmt.Sprintf("a step that runs together with this one failed on another head than %s, and the step their return goes back to is read from their reports on %s alone, so this step reports its failure on %s again",
					head, head, head)
			}
		}
	}
	t.GroupTaken = slices.DeleteFunc(slices.Clone(t.GroupTaken), func(p int64) bool {
		_, rerun := reasons[p]
		return rerun
	})
	if len(t.GroupTaken) == 0 {
		t.GroupTaken = nil
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.endRerunRuns(t.ID, reasons)
	for _, m := range reports {
		if why, rerun := reasons[m.place]; rerun {
			st.enterMember(st.s.Tasks[ti], m.place, false, Handoff{}, why, Notice{}, false, FailedInput{}, false)
		}
	}
}

// endRerunRuns ends each open run of task at a place of reruns, the members rerunMembers starts
// again, as endOverRuns ends a run that is over (endRun), and drops it from OpenRuns.
func (st *stepping) endRerunRuns(task string, reruns map[int64]string) {
	st.endSelectedRuns(func(r OpenRun) bool {
		_, rerun := reruns[r.Place]
		return r.Task == task && rerun
	}, func(r OpenRun) { st.endRun(r, nil) })
}

func (st *stepping) endSelectedRuns(over func(OpenRun) bool, end func(OpenRun)) {
	runs := st.s.OpenRuns
	first := slices.IndexFunc(runs, over)
	if first < 0 {
		return
	}
	kept := runs[:first:first]
	end(runs[first])
	for _, r := range runs[first+1:] {
		if over(r) {
			end(r)
			continue
		}
		if len(kept) == first {
			kept = slices.Grow(kept, len(runs)-first-1)
		}
		kept = append(kept, r)
	}
	if len(kept) == 0 {
		kept = nil
	}
	st.s.OpenRuns = kept
}

// namesReturn says whether m's report is a failure of a member that is no reviewer, whose step to
// return to the group keeps (GroupReturnTo).
func namesReturn(m memberReport) bool {
	return !m.reviewer && !m.passed
}

// The move sends the last notice after starting the next step so the notices stay
// in plan order and only the last one names the reason for the move.
func (st *stepping) endGroupRuns(t Task, reports []memberReport, own memberReport, target int64) (ended Notice, worked StepRecord) {
	reenter := st.s.Generation != 0 && isStepPlace(t, target) && groupStart(t) == groupStart(memberView(t, target))
	for i, m := range reports {
		notice, run := endingOf(st.s, memberView(t, m.place), m.step.Phase, m.row, m.entry)
		if reenter {
			if i := slices.IndexFunc(st.s.OpenRuns, func(r OpenRun) bool { return r.Generation == st.s.Generation && namesRun(run, r) }); i >= 0 {
				run.Claim, run.Generation = st.s.OpenRuns[i].Claim, st.s.Generation
			}
		}
		if i == len(reports)-1 {
			ended = notice
		} else {
			st.tellEnded(notice)
		}
		if m.place == own.place {
			worked = run
			continue
		}
		run.Result = ResultPassed
		if !m.passed {
			run.Result, run.ReturnedTo = ResultFailed, target
		}
		st.emit(Effect{Kind: EffectEndStep, Step: run})
	}
	return ended, worked
}

// groupReportsOf is the report of each member of reports, in place order: the head its report is
// of, its verdict, and its role's row. The move the group makes carries them (Owe.GroupReports).
func groupReportsOf(reports []memberReport) []GroupReport {
	out := make([]GroupReport, len(reports))
	for i, m := range reports {
		verdict := m.row.Verdict
		if m.reviewer {
			verdict = m.row.Decision.State
		}
		out[i] = GroupReport{Place: m.place, Head: m.head, Verdict: verdict, Report: m.row.Report, Role: m.step.Role,
			Record: m.row.Record, Version: m.row.Version, Session: m.row.Session, Summary: m.row.Summary}
	}
	return out
}

// carriedOf is the report the group's move carries as its own, among the members whose row stands
// (rowStands): the reviewer's where a reviewer is such a member, else the first failed such member's
// on a return and the first such member's on a pass. A member whose row does not stand (a request
// for changes on GitHub its reviewer has not completed) has no report a start can follow; where no
// member's row stands, the move carries none of its own (carriedReport), and every member's row
// still goes with it (Owe.GroupReports).
func carriedOf(reports []memberReport, failed bool) memberReport {
	stands := func(m memberReport) bool { return rowStands(m.row) }
	if i := slices.IndexFunc(reports, func(m memberReport) bool { return stands(m) && m.reviewer && (!failed || !m.passed) }); i >= 0 {
		return reports[i]
	}
	if failed {
		if i := slices.IndexFunc(reports, func(m memberReport) bool { return stands(m) && !m.passed }); i >= 0 {
			return reports[i]
		}
	}
	if i := slices.IndexFunc(reports, stands); i >= 0 {
		return reports[i]
	}
	return reports[0]
}

// rowStands says whether row holds a report a start can follow: it completed, or it holds a
// review's approval no person gave, which the core reads as standing (its settle of attestations).
func rowStands(row Row) bool {
	return row.Completed != 0 || row.Decision.State == DecisionApproved && !row.Decision.Person
}

// carriedReport is m's report as the group's move carries it (handoffOfRow), none where m's row does
// not stand (carriedOf).
func carriedReport(m memberReport) Handoff {
	if !rowStands(m.row) {
		return Handoff{}
	}
	return handoffOfRow(m.row, m.step.Phase)
}

// rejectionOf is the reason of the first failed reviewer member's rejected round in reports, "" for
// none: a group's return carries it, whichever member's report it carries as its own.
func rejectionOf(reports []memberReport) string {
	if i := slices.IndexFunc(reports, func(m memberReport) bool { return m.reviewer && !m.passed }); i >= 0 {
		return reports[i].reason
	}
	return ""
}

func (st *stepping) tellGroupFailureOnMain(t Task, m memberReport) {
	told := Told{Kind: ToldFailureOnMain, Key: fmt.Sprintf("%s:%d:%s:group:%d:%d:%d:%s",
		st.s.Issue, st.s.Generation, t.ID, m.place, m.entry.Entry, t.JoinAttempt, m.head)}
	if slices.Contains(st.s.Told, told) {
		return
	}
	st.s.Told = putTold(st.s.Told, told)
	if claim := cmp.Or(m.entry.Claim, m.step.Claim); claim != "" && isIssueKey(st.s.Issue) {
		body := fmt.Sprintf("The %s step at place %d of task %s failed, but the work is already on main: the failure is main's. Nothing was sent back. Pass this step and tell the architect what fails on main.",
			m.step.Role, m.place, t.ID)
		st.emit(Effect{Kind: EffectRoleMessage, Message: Message{To: claim, Role: m.step.Role, Body: body}})
	}
}

// returnGroup returns the task at ti once, every member having reported on one head and at least
// one failed: to the earliest step a failed member's report returns the task to, the step the group
// keeps for the failures of its members that are no reviewers (GroupReturnTo), and for a failed
// reviewer the step a failure that names none returns to (returnPlace). Each member's step is told
// finished, and each
// member's run ends with its own report: passed, or failed and returned to that step. The move
// carries every member's report, and a rejected review's reason. On an attesting plan, a failed
// member that failed inputs it attests returns those inputs instead, read at its own place
// (returnAttestedAt), and the group's task is held for attestation (returnGroupAttested).
func (st *stepping) returnGroup(ti int, reports []memberReport) {
	t := st.s.Tasks[ti]
	if onMain(t) {
		for _, m := range reports {
			if !m.passed {
				st.tellGroupFailureOnMain(t, m)
			}
		}
		return
	}
	if st.returnGroupAttested(ti, reports) {
		return
	}
	fallback := returnPlace(memberView(t, t.At), 0)
	var earliest int64
	for _, m := range reports {
		if m.passed {
			continue
		}
		named := fallback
		if !m.reviewer && t.GroupReturnTo > 0 {
			named = t.GroupReturnTo
		}
		if earliest == 0 || named < earliest {
			earliest = named
		}
	}
	carried := carriedOf(reports, true)
	handoff := carriedReport(carried)
	reason := rejectionOf(reports)
	ended, worked := st.endGroupRuns(t, reports, failedOwn(reports, carried), earliest)
	st.mootFallbackReturnWaits(t)
	t.GroupTaken, t.GroupReturnTo = nil, 0
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.carry = groupReportsOf(reports)
	st.returnWork(ti, earliest, handoff, reason, ended, worked)
	st.carry = nil
}

// returnWork can hold the original head for inputs the failed member did not attest.
// Only an owe that survives that hold could collide with a wait the mark clear revives.
func (st *stepping) mootFallbackReturnWaits(t Task) {
	if !st.s.Attests || implements(t) || len(st.s.AgentWaiters) == 0 || len(st.s.Owed) == 0 {
		return
	}
	head, ok := stepAt(t, t.At)
	if !ok {
		return
	}
	idle := t
	idle.GroupTaken, idle.Wait = nil, ""
	collides := func(w AgentWaiter) bool {
		return w.Task == t.ID && w.Generation == st.s.Generation && w.Episode != 0 && tookReport(t, w.Place) &&
			slices.ContainsFunc(st.s.Owed, func(o Owed) bool {
				return o.Task == w.Task && o.Place == w.Place &&
					(t.Wait == WaitAttestation || o.Place != t.At || o.Role != head.Role)
			}) && invalidAgentWaitAt(st.s, idle, w) == ""
	}
	if slices.ContainsFunc(st.s.AgentWaiters, collides) {
		entry, _ := entryRun(st.s.Runs, t.ID, t.At, head.Role)
		if len(failedInputs(st.s, t, t.At, entry.Entry)) != 0 {
			st.mootAgentWaits(collides, core.EntrySuperseded)
		}
	}
}

// A return may carry a passing member's handoff when a GitHub rejection has no
// completed reviewer handoff. Attribute the failure to a failed member, not the carrier.
func failedOwn(reports []memberReport, carried memberReport) memberReport {
	if !carried.passed {
		return carried
	}
	if i := slices.IndexFunc(reports, func(m memberReport) bool { return !m.passed }); i >= 0 {
		return reports[i]
	}
	return carried
}

// Return each failed input once even if several members name it. Keep all members'
// reports for the worker who fixes the input, not just the first failure.
func (st *stepping) returnGroupAttested(ti int, reports []memberReport) bool {
	if !st.s.Attests || implements(st.s.Tasks[ti]) {
		return false
	}
	type failure struct {
		place int64
		input string
		row   Row
	}
	held := false
	var failures []failure
	for _, m := range reports {
		if m.passed {
			continue
		}
		failed, row, ok := st.holdAttestedAt(ti, m.place)
		held = held || ok
		for _, id := range failed {
			if !slices.ContainsFunc(failures, func(f failure) bool { return f.input == id }) {
				failures = append(failures, failure{place: m.place, input: id, row: row})
			}
		}
	}
	if !held {
		return false
	}
	st.carry = groupReportsOf(reports)
	carried := carriedReport(carriedOf(reports, true))
	for _, f := range failures {
		st.returnFailedInput(st.s.Tasks[ti].ID, f.place, f.input, f.row, carried)
	}
	st.carry = nil
	t := st.s.Tasks[ti]
	st.mootAgentWaits(func(w AgentWaiter) bool {
		if w.Task != t.ID || w.Generation != st.s.Generation || !tookReport(t, w.Place) {
			return false
		}
		return slices.ContainsFunc(st.s.Owed, func(o Owed) bool {
			return o.Task == w.Task && o.Place == w.Place
		})
	}, core.EntrySuperseded)
	t.GroupTaken, t.GroupReturnTo = nil, 0
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	for _, m := range reports {
		_, run := endingOf(st.s, memberView(t, m.place), m.step.Phase, m.row, m.entry)
		run.Result = ResultPassed
		if !m.passed {
			run.Result = ResultFailed
		}
		st.emit(Effect{Kind: EffectEndStep, Step: run})
	}
	return true
}

// passGroup moves the task at ti on once past its group's last member, every member having passed
// on one head: each member's step is told finished and its run ends passed, and the move carries
// every member's report.
func (st *stepping) passGroup(ti int, reports []memberReport) {
	t := st.s.Tasks[ti]
	carried := carriedOf(reports, false)
	handoff := carriedReport(carried)
	ended, worked := st.endGroupRuns(t, reports, carried, 0)
	last := reports[len(reports)-1]
	// At the attestation gate only the last member can stand again. The hold withdraws
	// matching-role owes (waitAttestation), but a different-role owe would survive the clear.
	if st.s.Attests && last.place < int64(len(t.Line)) && !isStepPlace(t, last.place+1) && Merges(t) &&
		slices.ContainsFunc(st.s.Owed, func(o Owed) bool {
			return o.Task == t.ID && o.Place == last.place && o.Role != last.step.Role
		}) {
		st.mootAgentWaits(func(w AgentWaiter) bool {
			return w.Task == t.ID && w.Generation == st.s.Generation && w.Place == last.place && tookReport(t, w.Place)
		}, core.EntrySuperseded)
	}
	t.GroupTaken, t.GroupReturnTo = nil, 0
	t.At = last.place
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.carry = groupReportsOf(reports)
	owed := len(st.effects)
	st.moveOn(ti, handoff, ended, worked)
	if slices.ContainsFunc(reports, func(m memberReport) bool { return m.step.Phase == Accepting }) {
		st.markAccepted(t.ID, carried.place, owed)
	}
	st.carry = nil
}
