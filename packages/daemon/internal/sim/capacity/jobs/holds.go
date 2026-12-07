package jobs

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
)

// The rules of capacity.WaitSteps the model plays, each as the wait step's own script ends it.
const (
	// ruleFront is ci.yaml ci-ok's hold, .github/scripts/ci-ok-hold.sh: a failing verdict of a
	// merge-group run's first attempt waits until the group is the front of the queue, the group
	// leaves it, or the group is holdAge old, counted from its run's creation.
	ruleFront = capacity.WaitRuleFront
	// ruleApproval is large-pr-lanes.yaml ci-ok's `large-pr-lanes.sh hold`: it reads the run's jobs
	// every approvalPoll from its step's start and ends at the first read after the approval-time
	// verdict (approvalVerdict) completed, concluding as it did; after approvalEndedReads reads in a
	// row with every job of the approval call ended and no verdict it fails; and the job's
	// timeout-minutes (approvalTimeout) cut it off.
	ruleApproval = capacity.WaitRuleApproval
)

// The figures of the recorded workflows' holds.
const (
	// holdAge is ci.yaml ci-ok's CI_OK_HOLD_AGE_SECONDS, 10200 s: 170 minutes.
	holdAge = 10200 * time.Second
	// approvalPoll is large-pr-lanes.sh's HOLD_POLL, 60 s.
	approvalPoll = capacity.LargePullRequestHoldPoll
	// approvalEndedReads is large-pr-lanes.sh's HOLD_ENDED_READS, 3.
	approvalEndedReads = 3
	// approvalTimeout is large-pr-lanes.yaml ci-ok's timeout-minutes, 180.
	approvalTimeout = 180 * time.Minute
	// approvalCaller is the hold step's CALLER, the job of large-pr-lanes.yaml that calls ci.yaml,
	// and approvalVerdict the check name of ci.yaml's verdict in that call.
	approvalCaller  = "approval"
	approvalVerdict = approvalCaller + " / ci-ok"
)

// The verdict job of the recorded workflows: ci.yaml's ci-ok, which needs every job of the run and
// fails when ci-ok.sh's verdict over their results fails.
const (
	verdictWorkflow = ".github/workflows/ci.yaml"
	verdictJob      = "ci-ok"
)

// The states that control a hold at a change of it (sim.WaitRecord.State).
const (
	holdBehindFront    = "behind_front"
	holdAtFront        = "at_front"
	holdGroupLeft      = "group_left"
	holdAgeLimit       = "age_limit"
	holdVerdictPending = "verdict_pending"
	holdVerdict        = "verdict_completed"
	holdNoVerdict      = "caller_ended_without_verdict"
	holdJobTimeout     = "job_timeout"
)

// hold is one job instance's state-dependent wait: the rule it ends by, its reason (the step that
// waits, <workflow path>#<job key>#<step name>), whether it has begun and is waiting, the reads it
// has made, the reads in a row that found the approval call ended with no verdict, and the verdict
// it awaits.
type hold struct {
	rule       string
	reason     string
	begun      bool
	waiting    bool
	reads      int
	endedReads int
	awaited    *instance
}

// knownRules refuses a wait step whose rule the model does not play: such a step's wait would
// stay inside no event.
func knownRules() error {
	for _, step := range capacity.WaitSteps {
		if step.Rule != ruleFront && step.Rule != ruleApproval {
			return fmt.Errorf("the wait step of %s#%s ends by %q, which the job model does not play", step.Workflow, step.Job, step.Rule)
		}
	}
	return nil
}

// roleOf is the role a selected job plays and the hold of its wait step at its revision, nil
// where it has none.
func roleOf(job Job) (int, *hold) {
	key := lastKey(job.Key)
	var h *hold
	for _, step := range capacity.WaitSteps {
		if step.Workflow == job.Workflow && step.Job == key && job.WaitStep != "" {
			h = &hold{rule: step.Rule, reason: step.Workflow + "#" + step.Job + "#" + job.WaitStep}
		}
	}
	switch {
	case job.Workflow == verdictWorkflow && key == verdictJob:
		return roleVerdict, h
	case h != nil && h.rule == ruleApproval:
		return roleApprovalHold, h
	}
	return roleJob, nil
}

// verdictOf is ci-ok.sh's verdict over the jobs the verdict job needs, each of which has ended:
// failure where a selected one failed or was cancelled, success where every one passed or was
// skipped, an unselected job skipped failing nothing.
func verdictOf(in *instance) Outcome {
	for _, need := range in.needs {
		if failing(need.outcome.Conclusion) {
			return Outcome{Conclusion: "failure", Fit: fmt.Sprintf("ci-ok.sh's verdict: %s concluded %s", need.id, need.outcome.Conclusion)}
		}
	}
	return Outcome{Conclusion: "success", Fit: "ci-ok.sh's verdict: every job it needs passed or was skipped"}
}

// holdBegin begins an instance's hold at its wait step's start, caused by the record at cause (its
// start). ci-ok's hold ends at once where its group is the front or has left, and otherwise waits,
// with its age limit on the clock; the large pull request's hold makes its first read.
func (m *Model) holdBegin(in *instance, cause int) {
	if in.state != stateRunning || in.cancelClass != "" {
		return
	}
	h := in.hold
	h.begun, h.waiting = true, true
	if in.trace != nil {
		in.trace.holdStart = m.clock.Now()
	}
	switch h.rule {
	case ruleFront:
		switch g := in.run.group; {
		case g.ended:
			m.holdEnd(in, holdGroupLeft, 0, cause)
		case g.front:
			m.holdEnd(in, holdAtFront, 0, cause)
		default:
			waited := m.emitWait(in, holdBehindFront, true, 0, cause)
			m.scheduleFrontHoldRequests(in, waited)
			m.push(&action{at: maxTime(g.job.Created.Add(holdAge), m.clock.Now()), kind: actHoldLimit, instance: in, cause: waited})
		}
	case ruleApproval:
		m.poll(in, cause)
	}
}

// endFrontHolds ends each waiting ci-ok hold of the group's jobs now, at the state given, caused by
// the queue's change recorded at event.
func (m *Model) endFrontHolds(g *group, state string, event int) {
	for _, r := range g.runs {
		for _, in := range r.instances {
			if in.hold != nil && in.hold.rule == ruleFront && in.hold.waiting && in.state == stateRunning {
				m.holdEnd(in, state, 0, event)
			}
		}
	}
}

// poll is one read of the large pull request's hold, caused by the record at cause (the hold's
// begin, or the read before): it ends the hold where the awaited verdict has completed, concluding
// as it did; fails it at the third read in a row that finds every other job of the approval call
// ended and no verdict; and otherwise reads again a poll later.
func (m *Model) poll(in *instance, cause int) {
	h := in.hold
	if in.state != stateRunning || !h.waiting {
		return
	}
	h.reads++
	if in.trace != nil {
		in.trace.holdReads = append(in.trace.holdReads, capacity.WaitRead{At: m.clock.Now(), Listed: in.run.readyCount})
	}
	switch {
	case h.awaited != nil && h.awaited.state == stateEnded:
		in.outcome = Outcome{Conclusion: h.awaited.outcome.Conclusion,
			Fit: fmt.Sprintf("large-pr-lanes.sh hold: the approval-time verdict %s concluded %s", h.awaited.id, h.awaited.outcome.Conclusion)}
		m.holdEnd(in, holdVerdict, h.reads, cause)
		return
	case m.callerEnded(in):
		if h.endedReads++; h.endedReads >= approvalEndedReads {
			in.outcome = Outcome{Conclusion: "failure",
				Fit: fmt.Sprintf("large-pr-lanes.sh hold: %d reads in a row found every job of the %s call ended and no verdict", approvalEndedReads, approvalCaller)}
			m.holdEnd(in, holdNoVerdict, h.reads, cause)
			return
		}
	default:
		h.endedReads = 0
	}
	read := m.emitWait(in, holdVerdictPending, true, h.reads, cause)
	if in.trace != nil {
		m.scheduleApprovalReadRequests(in, len(in.trace.holdReads)-1, read)
	}
	m.push(&action{at: m.clock.Now().Add(approvalPoll), kind: actPoll, instance: in, cause: read})
}

// callerEnded says whether every job of the approval call in the hold's run but its verdict has
// ended, and the verdict has not.
func (m *Model) callerEnded(in *instance) bool {
	awaited := in.hold.awaited
	if awaited != nil && awaited.state == stateEnded {
		return false
	}
	for _, other := range in.run.instances {
		if other != awaited && strings.HasPrefix(other.job.Key, approvalCaller+"/") && other.state != stateEnded {
			return false
		}
	}
	return true
}

// holdLimit is a hold's bound, caused by the record at cause that set it: ci-ok's hold ends at its
// age limit, the verdict failing as it was; the large pull request's job is cut off by its
// timeout-minutes, its hold with it, and concludes cancelled, as a job its own timeout cuts off
// does.
func (m *Model) holdLimit(in *instance, cause int) {
	h := in.hold
	if in.state != stateRunning {
		return
	}
	switch h.rule {
	case ruleFront:
		if h.waiting {
			m.holdEnd(in, holdAgeLimit, 0, cause)
		}
	case ruleApproval:
		in.endCause = cause
		if h.waiting {
			h.waiting = false
			in.endCause = m.emitWait(in, holdJobTimeout, false, 0, cause)
			m.closeTraceWait(in, in.endCause)
		}
		in.outcome = Outcome{Conclusion: "cancelled", Fit: fmt.Sprintf("the job's timeout-minutes, %d, cut it off", int(approvalTimeout/time.Minute))}
		// The timeout stops the job before any cancel requested of its run takes effect.
		in.cancelClass = ""
		m.end(in)
	}
}

// holdEnd ends a hold now, at the state given, at the read given (0 for a change no read made),
// caused by the record at cause: the job runs the rest of its intrinsic work from its wait step
// on, and ends, by the hold's end.
func (m *Model) holdEnd(in *instance, state string, read, cause int) {
	in.hold.waiting = false
	now := m.clock.Now()
	if in.trace != nil {
		in.trace.holdEnd = new(now)
	}
	ended := m.emitWait(in, state, false, read, cause)
	if in.trace != nil {
		switch in.hold.rule {
		case ruleFront:
			if state == holdGroupLeft || state == holdAtFront {
				m.scheduleFrontHoldRequests(in, ended)
			}
		case ruleApproval:
			if read > 0 && len(in.trace.holdReads) > 0 {
				m.scheduleApprovalReadRequests(in, len(in.trace.holdReads)-1, ended)
			}
		}
		m.scheduleHoldEndRequests(in, ended)
	}
	m.scheduleEnd(in, now.Add(in.work.Intrinsic-in.stepFrom(in.job.WaitStep)), ended)
}

// emitWait records a change of the instance's hold, caused by the record at cause: the state that
// controls it now, whether it waits on, and the read this change is, 0 for a change no read made.
// It answers the record's place.
func (m *Model) emitWait(in *instance, state string, waiting bool, read, cause int) int {
	return m.clock.Emit(sim.CapacityEvent{Kind: sim.EventJobWaitChanged, Repo: in.run.repo, Copy: in.run.copy, Cause: new(cause), Wait: &sim.WaitRecord{
		Instance: in.id, Reason: in.hold.reason, State: state, Waiting: waiting, Read: read,
	}})
}
