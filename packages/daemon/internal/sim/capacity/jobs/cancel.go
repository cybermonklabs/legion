package jobs

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The classes of a job's cancel (sim.JobRecord.CancelClass): its own, which no transition of the
// run made and which its outcome fit gives; one a group's replacement made; one its entry's
// removal made; and one a newer run of its concurrency group made. The run makes the last three
// itself, so they are never part of a job's fitted cancel rate.
const (
	cancelIndependent  = "independent"
	cancelReplacement  = "group_replacement"
	cancelRemoval      = "entry_removal"
	cancelConcurrency  = "concurrency"
	cancelledWaitState = "run_cancelled"
)

// transitionActs is each act of a cancellation policy that cancels a group's unfinished runs at a
// change of the queue, in the order the model takes them: Dispatch's webhook canceller first,
// where the workload revision holds it, since it keeps CI's own acts as its fallback; then the
// started act of the replacing group's run, or the dequeued act of the entry's removal; and the
// removal act on the deletion of the group's branch.
var transitionActs = map[sim.CapacityEventKind][]string{
	sim.EventGroupReplaced: {capacity.ActWebhook, raw.StartedAct.Name, raw.RemovalAct.Name},
	sim.EventGroupRemoved:  {capacity.ActWebhook, raw.DequeuedAct.Name, raw.RemovalAct.Name},
}

// ciOnlyActs are the acts that cancel a group's ci.yaml run alone: the removal act and the dequeued
// act force-cancel that one run (their CancelActDefinition's trigger).
var ciOnlyActs = []string{raw.RemovalAct.Name, raw.DequeuedAct.Name}

// stopRule is the act that stops a run's jobs: its name, its measured request-to-stop delays, and
// the act it stands in for where that act's timing is unknown, in which case the stop is the
// longest of the delays, the later stop and so the safe error.
type stopRule struct {
	act      string
	delays   []time.Duration
	fallback string
}

// delay is the stop delay of a job instance under the rule: one measured observation drawn by
// the instance's identity (sim.DrawCancelDelay), never an average; the longest where the rule
// stands in for an act of unknown timing.
func (s stopRule) delay(clock sim.JobClock, key sim.JobKey) time.Duration {
	if s.fallback != "" || len(s.delays) == 1 {
		return slices.Max(s.delays)
	}
	return s.delays[clock.DrawOf(sim.DrawCancelDelay, key).IntN(len(s.delays))]
}

// ruleFor is the act of the cancellation policy that stops r, of the acts given in their order:
// the first one the policy holds at r's workload revision, that cancels r's workflow, and whose
// request-to-stop timing is measured. An act held there whose timing is unknown, or whose presence
// at the revision the policy cannot say, is passed over for the next measured act, which then
// stands in for it with its longest delay. Where no measured act follows such an act, r's cancel is
// unknown: the reason names the act, and r runs on to its own end, never stopped at the request.
// Where the policy holds none of the acts at the revision, r is not cancelled, and the reason is
// "". Where the run holds no cancellation policy, or the policy names no acts of r's revision, the
// reason says so.
func (m *Model) ruleFor(r *run, acts []string) (stopRule, bool, string) {
	p := m.cfg.Cancellation
	if p == nil {
		return stopRule{}, false, "the run holds no cancellation policy"
	}
	var at *capacity.RevisionActs
	for i := range p.Revisions {
		if p.Revisions[i].Repository == r.repo && p.Revisions[i].Revision == r.plan.Revision {
			at = &p.Revisions[i]
		}
	}
	if at == nil {
		return stopRule{}, false, fmt.Sprintf("the cancellation policy names no acts of %s at %s", r.repo, r.plan.Revision)
	}
	held := map[string]bool{}
	for _, act := range at.Acts {
		held[act.Act] = true
	}
	unknown := map[string]bool{}
	for _, gap := range at.Unknown {
		unknown[gap.Act] = true
	}
	timing := map[string]capacity.CancelActPolicy{}
	for _, act := range p.Acts {
		timing[act.Act] = act
	}
	fallback := ""
	for _, act := range acts {
		if slices.Contains(ciOnlyActs, act) && r.plan.Workflow != raw.StartedAct.Workflow {
			continue
		}
		if !held[act] {
			if unknown[act] && fallback == "" {
				fallback = act
			}
			continue
		}
		policy := timing[act]
		if policy.Timing != capacity.TimingMeasured || len(policy.Observations) == 0 {
			if fallback == "" {
				fallback = act
			}
			continue
		}
		rule := stopRule{act: act, fallback: fallback}
		for _, o := range policy.Observations {
			rule.delays = append(rule.delays, time.Duration(o.DelaySeconds)*time.Second)
		}
		return rule, true, ""
	}
	if fallback != "" {
		return stopRule{}, false, fmt.Sprintf("the act %s of the cancellation policy has no measured request-to-stop timing at %s and no measured act stands in for it", fallback, r.plan.Revision)
	}
	return stopRule{}, false, ""
}

// cancelGroup cancels each unfinished run of a group the queue replaced or removed, at the queue's
// change, recorded at event, by the act of the cancellation policy that stops it (ruleFor). A run
// whose cancel the policy leaves unknown runs on to its own end, and the run is incomplete, naming
// the run and why.
func (m *Model) cancelGroup(g *group, change sim.CapacityEventKind, event int) {
	reason, class := sim.CancelGroupReplaced, cancelReplacement
	if change == sim.EventGroupRemoved {
		reason, class = sim.CancelGroupRemoved, cancelRemoval
	}
	for _, r := range g.runs {
		if r.completed || r.cancelled {
			continue
		}
		rule, stops, why := m.ruleFor(r, transitionActs[change])
		switch {
		case stops:
			m.cancelRun(r, reason, g.job.ID, rule, class, event)
		case why != "":
			m.clock.Incomplete(fmt.Sprintf("group %s: its run %s is not cancelled at its %s: %s, so it runs on to its own end", g.job.ID, r.attempt, reason, why))
		}
	}
}

// cancelRun requests the cancel of r's attempt now (run_cancel_requested) for reason, by the act of
// rule, caused by the record at cause (the queue's change, or the newer run of its concurrency
// group), and stops each of its jobs, each stop caused by the request: a job that runs is asked to
// stop (job_cancel_requested) and ends at the request plus its delay under the rule, its
// effective stop, where its own end does not come first, holding its slot until then, and a hold
// it stands in ends; a job ready for a slot is cancelled while queued, now, taking none; a job
// still waiting for its needs, which never became ready, ends with it. No job of the run becomes
// ready after the request. A run pending in its concurrency group completes cancelled at once,
// having started nothing.
func (m *Model) cancelRun(r *run, reason, group string, rule stopRule, class string, cause int) {
	now := m.clock.Now()
	r.cancelled = true
	r.cancelAt = m.clock.Emit(sim.CapacityEvent{Kind: sim.EventRunCancelRequested, Repo: r.repo, Copy: r.copy, Cause: new(cause), Cancel: &sim.CancelRecord{
		Attempt: r.attempt, Reason: reason, Group: group, Rule: rule.act, RequestAt: now,
	}})
	r.last = max(r.last, r.cancelAt)
	fit := fmt.Sprintf("cancelled by %s at the run's %s", rule.act, reason)
	if rule.fallback != "" {
		fit += fmt.Sprintf(", standing in with its longest measured delay for %s, whose timing is unknown", rule.fallback)
	}
	if r.pending {
		m.completePending(r)
		return
	}
	for _, in := range r.instances {
		switch in.state {
		case stateRunning:
			stop := now
			if len(rule.delays) > 0 {
				stop = now.Add(rule.delay(m.clock, in.key))
			}
			in.cancelPlace = m.clock.Emit(sim.CapacityEvent{Kind: sim.EventJobCancelRequested, Repo: r.repo, Copy: r.copy, Cause: new(r.cancelAt),
				Cancel: &sim.CancelRecord{Attempt: r.attempt, Instance: in.id, Reason: reason, Group: group, Rule: rule.act, RequestAt: now, StopAt: stop}})
			r.last = max(r.last, in.cancelPlace)
			if in.gen == 0 || in.endAt.After(stop) {
				in.outcome, in.cancelClass = Outcome{Conclusion: "cancelled", Fit: fit}, class
				m.scheduleEnd(in, stop, in.cancelPlace)
			}
			if h := in.hold; h != nil && h.waiting {
				h.waiting = false
				ended := m.emitWait(in, cancelledWaitState, false, 0, in.cancelPlace)
				m.closeTraceWait(in, ended)
			}
		case stateReady:
			in.cancelPlace = m.clock.Emit(sim.CapacityEvent{Kind: sim.EventJobCancelRequested, Repo: r.repo, Copy: r.copy, Cause: new(r.cancelAt),
				Cancel: &sim.CancelRecord{Attempt: r.attempt, Instance: in.id, Reason: reason, Group: group, Rule: rule.act, RequestAt: now}})
			r.last = max(r.last, in.cancelPlace)
			in.pool.drop(in)
			in.outcome, in.cancelClass = Outcome{Conclusion: "cancelled", Fit: fit + ", while queued: it took no slot"}, class
			in.endCause = in.cancelPlace
			m.end(in)
		case stateWaiting:
			in.state, in.endAt = stateEnded, now
			in.outcome, in.cancelClass = Outcome{Conclusion: "cancelled", Fit: fit + ", before it became ready"}, class
		}
	}
	m.completeIfDone(r)
	m.push(&action{at: now, kind: actDispatch, cause: r.cancelAt})
}

// concurrency is one concurrency group of a repository as GitHub runs it: the run in progress in
// it and the one run pending behind that run.
type concurrency struct {
	running, pending *run
}

// enterConcurrency puts a new run in its concurrency group by GitHub's rule, at its creation: where
// the group holds a run in progress, a run pending behind that run is cancelled, the run in
// progress is cancelled too where the new run's group cancels in progress, and the new run waits
// pending until the run in progress ends; else the new run is the group's run in progress. Each
// cancel is GitHub's concurrency act (capacity.ActConcurrency), requested at the new run's
// creation, which causes it, and stopped by that act's measured delays; where the policy cannot
// stop it, the run in progress runs on to its end, and the run is incomplete, naming it.
func (m *Model) enterConcurrency(r *run) {
	group := r.plan.Concurrency
	if group == nil || group.Group == "" {
		return
	}
	r.concurrency = r.repo + "\x00" + group.Group
	c := m.concurrency[r.concurrency]
	if c == nil {
		c = &concurrency{}
		m.concurrency[r.concurrency] = c
	}
	if c.running == nil || c.running.completed {
		c.running = r
		return
	}
	responsible := ""
	if r.group != nil {
		responsible = r.group.job.ID
	}
	if pending := c.pending; pending != nil && !pending.cancelled {
		// A pending run that a newer one replaces has started nothing, so its cancel stops no job
		// and needs no request-to-stop delay.
		m.cancelRun(pending, sim.CancelConcurrency, responsible, stopRule{act: capacity.ActConcurrency}, cancelConcurrency, r.created)
	}
	if older := c.running; group.CancelInProgress && !older.cancelled {
		rule, stops, why := m.ruleFor(older, []string{capacity.ActConcurrency})
		switch {
		case stops:
			m.cancelRun(older, sim.CancelConcurrency, responsible, rule, cancelConcurrency, r.created)
		default:
			m.clock.Incomplete(fmt.Sprintf("run %s is not cancelled by the newer run %s of its concurrency group %s: %s, so it runs on to its own end",
				older.attempt, r.attempt, group.Group, cmp.Or(why, "the cancellation policy holds no concurrency act at its revision")))
		}
	}
	r.pending, c.pending = true, r
}

// leaveConcurrency frees a completed run's concurrency group, and starts the run pending behind it
// now, caused by the completion recorded at completed: its attempt starts, and its first jobs are
// ready.
func (m *Model) leaveConcurrency(r *run, completed int) {
	c := m.concurrency[r.concurrency]
	if c == nil || c.running != r {
		return
	}
	c.running = nil
	next := c.pending
	if next == nil {
		return
	}
	c.running, c.pending, next.pending = next, nil, false
	m.attemptStarted(next, completed)
	for _, in := range next.instances {
		m.readyIfDue(in)
	}
	m.completeIfDone(next)
}

// completePending completes a pending run whose cancel was requested, now: it started no attempt
// and no job, so none of its jobs has a record, and its concurrency group keeps no run pending.
func (m *Model) completePending(r *run) {
	if c := m.concurrency[r.concurrency]; c != nil && c.pending == r {
		c.pending = nil
	}
	r.pending = false
	for _, in := range r.instances {
		in.state, in.outcome, in.cancelClass = stateEnded, Outcome{Conclusion: "cancelled", Fit: "cancelled while pending in its concurrency group"}, cancelConcurrency
	}
	m.completeIfDone(r)
}

// Open is the work the model holds open at the run's end (sim.JobBoundary): each workflow attempt
// that has not completed, and each job instance with an attempt that has not ended and each
// competing recorded job that holds or waits for a slot, with the moment its run's clock has it end
// at where that is set, and the bound of the runner time it still takes after the end: what is left
// of a set end, or else the rest of its intrinsic work and the limit of each wait it still stands
// in (the ci-ok hold's age, the large pull request's job timeout).
func (m *Model) Open(end time.Time) sim.OpenWork {
	var work sim.OpenWork
	for _, r := range m.runs {
		if r.completed {
			continue
		}
		work.Attempts = append(work.Attempts, r.attempt)
		if r.pending {
			continue
		}
		for _, in := range r.instances {
			if in.state == stateEnded || in.missing != "" {
				continue
			}
			open := sim.OpenJob{Instance: in.id, State: stateNames[in.state]}
			if in.pool != nil {
				open.Pool = in.pool.decl.PoolID
			}
			if in.slot >= 0 {
				open.Slot = in.pool.slotID(in.slot)
			}
			switch {
			case in.state == stateRunning && in.gen > 0:
				open.Until, open.Remaining = in.endAt, max(in.endAt.Sub(end), 0)
			case in.state == stateRunning:
				open.Remaining = max(in.waitBound().Sub(end), 0)
			default:
				open.Remaining = in.work.Intrinsic + in.waitLimit()
			}
			work.Jobs = append(work.Jobs, open)
		}
	}
	for _, o := range m.occupants {
		if o.ended {
			continue
		}
		open := sim.OpenJob{Instance: o.id(), State: stateNames[stateReady], Pool: o.pool.decl.PoolID, Remaining: o.o.End.Sub(o.o.Start)}
		if !o.started.IsZero() {
			open.State, open.Slot, open.Until, open.Remaining = stateNames[stateRunning], o.pool.slotID(o.slot), o.until, max(o.until.Sub(end), 0)
		}
		work.Jobs = append(work.Jobs, open)
	}
	for _, req := range m.openReqs {
		if req.done {
			continue
		}
		work.Requests = append(work.Requests, sim.OpenRequest{
			Instance: req.instance, RequestSeq: req.seq, TraceID: req.trace, StartedAt: req.startedAt, ResponseAt: req.respAt,
		})
	}
	return work
}

// stateNames is the name of each state of a job instance an open job stands in.
var stateNames = map[int]string{stateWaiting: "waiting", stateReady: "ready", stateRunning: "running"}

// waitLimit is the longest a job's state-dependent wait holds it: the ci-ok hold's age limit, the
// large pull request's job timeout less its intrinsic work, none for a job with no hold.
func (in *instance) waitLimit() time.Duration {
	switch {
	case in.hold == nil:
		return 0
	case in.hold.rule == ruleApproval:
		return max(approvalTimeout-in.work.Intrinsic, 0)
	}
	return holdAge
}

// waitBound is the latest a running job with no end set yet ends: the large pull request's hold at
// its job's timeout; ci-ok's hold at its group's age limit, or its wait step's start where that is
// later, and then the rest of its intrinsic work.
func (in *instance) waitBound() time.Time {
	if in.hold != nil && in.hold.rule == ruleApproval {
		return in.startedAt.Add(approvalTimeout)
	}
	rest := in.work.Intrinsic - in.stepFrom(in.job.WaitStep)
	limit := in.startedAt.Add(in.stepFrom(in.job.WaitStep))
	if in.run.group != nil {
		limit = maxTime(limit, in.run.group.job.Created.Add(holdAge))
	}
	return limit.Add(rest)
}
