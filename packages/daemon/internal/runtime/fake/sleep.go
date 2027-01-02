package fake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var _ runtime.IssueSleeper = (*Runtime)(nil)

// The phases that the fake records, as the actor runtime's owner record does.
const (
	phaseClosing    = "closing"
	phaseSuspending = "suspending"
	phaseOpening    = "opening"
)

// issueSleep is what the fake records of an issue's sleep: it outlives a daemon that a test starts again over the
// same fake, as the runtime's owner record does.
type issueSleep struct {
	uid        string
	transition string
	phase      string
	asleep     bool
	deadline   time.Time
	opens      []claim.Token
	resumeOwed bool
}

func (s issueSleep) recorded() bool { return s.asleep || s.transition != "" || len(s.opens) > 0 }

// ErrSuspendUnanswered is what SleepIssue answers after FailSleepIssueUnanswered: the pod went to sleep, and the
// answer was lost.
var ErrSuspendUnanswered = errors.New("the suspend of the pod got no answer")

func (r *Runtime) sleepOf(issue string) issueSleep {
	if r.sleeps == nil {
		r.sleeps = map[string]issueSleep{}
	}
	return r.sleeps[issue]
}

func (r *Runtime) view(key string, sleep issueSleep) runtime.IssueSleep {
	return runtime.IssueSleep{Key: key, UID: sleep.uid, Transition: sleep.transition, Phase: sleep.phase,
		Asleep: sleep.asleep && sleep.transition == "", Deadline: sleep.deadline, ResumeOwed: sleep.resumeOwed}
}

// SetAdmitter gives the fake the launchers' admission orders that its SleepIssue and its opens send, as the actor
// runtime sends them to its launchers.
func (r *Runtime) SetAdmitter(admit runtime.AgentAdmitter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.admitter = admit
}

// ScriptQuietSlots adds slots to the answers that SleepIssue gives the order's Final for the issue, beside one for each
// agent that it closed: a slot that runs an agent that the transition did not close, for one.
func (r *Runtime) ScriptQuietSlots(issue string, slots ...runtime.SlotAnswer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.quietSlots == nil {
		r.quietSlots = map[string][]runtime.SlotAnswer{}
	}
	r.quietSlots[issue] = slots
}

// FailSleepIssue makes each SleepIssue whose suspend it would send be refused with err, as a runtime that refuses
// the suspend does.
func (r *Runtime) FailSleepIssue(err error) { r.fail("SleepIssue", err) }

// FailSleepIssueUnanswered makes each SleepIssue put the pod to sleep and answer ErrSuspendUnanswered, with the
// suspend left recorded, as a suspend whose answer was lost does.
func (r *Runtime) FailSleepIssueUnanswered(on bool) {
	var err error
	if on {
		err = ErrSuspendUnanswered
	}
	r.fail("SleepIssueUnanswered", err)
}

// FailRecordIssueSleep makes the first record of each SleepIssue fail with err.
func (r *Runtime) FailRecordIssueSleep(err error) { r.fail("RecordIssueSleep", err) }

// FailSettleIssue makes each SettleIssue answer err, and change nothing.
func (r *Runtime) FailSettleIssue(err error) { r.fail("SettleIssue", err) }

// HoldSleepIssue runs hold inside each SleepIssue after the releases, before it reads the record again and asks the
// order's Final: the last moment before the suspend is recorded.
func (r *Runtime) HoldSleepIssue(hold func(issue string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holdSleep = hold
}

// HoldSuspend runs hold inside each SleepIssue after the suspend is recorded and the order's Armed told, while the
// suspend runs.
func (r *Runtime) HoldSuspend(hold func(issue string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holdSuspend = hold
}

// IssueAsleep says whether the fake's pod of the issue sleeps, and known whether the issue has a pod at all
// (ScriptIssuePod): an issue without one sleeps no more than it runs, so a test reads both.
func (r *Runtime) IssueAsleep(issue string) (asleep, known bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sleepOf(issue).asleep, r.issuePods[issue] != ""
}

// IssueTransition is the transition recorded for the issue that has not ended.
func (r *Runtime) IssueTransition(issue string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sleepOf(issue).transition
}

// IssuePhase is the phase of the transition recorded for the issue.
func (r *Runtime) IssuePhase(issue string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sleepOf(issue).phase
}

// IssueOpens are the opens that the record of the issue still owes.
func (r *Runtime) IssueOpens(issue string) []claim.Token {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sleepOf(issue).opens)
}

// IssueDeadline is the deadline recorded with the issue's sleep.
func (r *Runtime) IssueDeadline(issue string) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sleepOf(issue).deadline
}

// IssueResumeOwed says whether the record of the issue owes a resume.
func (r *Runtime) IssueResumeOwed(issue string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sleepOf(issue).resumeOwed
}

// ScriptIssueSleep records an issue asleep or in a transition, as a daemon that stopped left it. Its UID is the
// issue's pod (ScriptIssuePod) when the script names none.
func (r *Runtime) ScriptIssueSleep(sleep runtime.IssueSleep, opens ...claim.Token) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sleepOf(sleep.Key)
	uid := sleep.UID
	if uid == "" {
		uid = r.issuePods[sleep.Key]
	}
	r.sleeps[sleep.Key] = issueSleep{uid: uid, transition: sleep.Transition, phase: sleep.Phase, asleep: sleep.Asleep,
		deadline: sleep.Deadline, opens: opens, resumeOwed: sleep.ResumeOwed}
}

// OweResume writes a wake into the record of the issue, as store.OweActorResume does: the record owes a resume when it
// holds the pod asleep or in a transition. It answers whether it does.
func (r *Runtime) OweResume(issue string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	sleep := r.sleepOf(issue)
	if !sleep.asleep && sleep.transition == "" {
		return false
	}
	sleep.resumeOwed = true
	r.sleeps[issue] = sleep
	return true
}

// keyOf is the issue whose record or pod is uid.
func (r *Runtime) keyOf(uid string) (string, bool) {
	for key, sleep := range r.sleeps {
		if sleep.uid == uid && uid != "" {
			return key, true
		}
	}
	for key, pod := range r.issuePods {
		if now, live := r.podNow(pod); live && now == uid && uid != "" {
			return key, true
		}
	}
	return "", false
}

// open sends the open of each agent that the record of key owes, and records the pod running once each is
// confirmed. r.mu is held, and released while the orders go.
func (r *Runtime) open(ctx context.Context, key string) error {
	sleep := r.sleeps[key]
	admit := r.admitter
	for len(sleep.opens) > 0 {
		token := sleep.opens[0]
		r.calls = append(r.calls, Call{Method: "OpenAgent", Issue: key, PodUID: sleep.uid, Token: token})
		if admit == nil {
			return errors.New("the fake has no admitter to send an open")
		}
		r.mu.Unlock()
		_, err := admit.AgentAdmission(ctx, token, sleep.uid, openGeneration(token), shimwire.AdmissionOpOpen)
		r.mu.Lock()
		if err != nil && !errors.Is(err, runtime.ErrOrderNotTaken) {
			return fmt.Errorf("open %s: %w", token, err)
		}
		sleep = r.sleeps[key]
		sleep.opens = slices.DeleteFunc(slices.Clone(sleep.opens), func(each claim.Token) bool { return each == token })
		r.sleeps[key] = sleep
	}
	delete(r.sleeps, key)
	return nil
}

// openGeneration is the generation an open names; the fake's admitters read the agent's run by its claim.
func openGeneration(claim.Token) uint64 { return 0 }

// abort ends a transition before its suspend: the record takes the phase opening with the agents that it closed,
// and the pod runs once each open is confirmed. r.mu is held.
func (r *Runtime) abort(ctx context.Context, key string, why error) (runtime.IssueSleep, error) {
	sleep := r.sleeps[key]
	r.sleeps[key] = issueSleep{uid: sleep.uid, transition: sleep.transition, phase: phaseOpening, opens: sleep.opens}
	if err := r.open(ctx, key); err != nil {
		return r.view(key, r.sleeps[key]), fmt.Errorf("the suspend of %s is called off (%v), and its opens are not confirmed: %w", key, why, err)
	}
	return runtime.IssueSleep{Key: key, UID: sleep.uid}, fmt.Errorf("%w: %w", runtime.ErrSleepRefused, why)
}

// SleepIssue takes the steps of the actor runtime's SleepIssue on the issue's pod, with the admitter's orders.
func (r *Runtime) SleepIssue(ctx context.Context, key string, order runtime.SleepOrder) (runtime.IssueSleep, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	hold, during, admit := r.holdSleep, r.holdSuspend, r.admitter
	pod, live := r.podNow(r.issuePods[key])
	if r.issuePods[key] == "" || !live {
		pod = ""
	}
	r.calls = append(r.calls, Call{Method: "SleepIssue", Issue: key, PodUID: pod})
	prior := r.sleepOf(key)
	switch {
	case pod == "":
		return runtime.IssueSleep{Key: key}, fmt.Errorf("%w: %w: %s has no live pod", runtime.ErrSleepRefused, runtime.ErrNoActor, key)
	case prior.recorded():
		return r.view(key, prior), fmt.Errorf("the pod of %s is recorded asleep or in a transition already", key)
	case admit == nil:
		return runtime.IssueSleep{Key: key, UID: pod}, fmt.Errorf("%w: the fake has no admitter", runtime.ErrSleepRefused)
	}
	if err := r.failures["RecordIssueSleep"]; err != nil {
		return runtime.IssueSleep{Key: key, UID: pod}, fmt.Errorf("%w: record the suspend: %w", runtime.ErrSleepRefused, err)
	}
	var opens []claim.Token
	for _, agent := range order.Agents {
		opens = append(opens, agent.Token)
	}
	r.sleeps[key] = issueSleep{uid: pod, transition: order.Transition, phase: phaseClosing, opens: opens}
	send := func(agent runtime.SuspendAgent, op shimwire.AdmissionOp) (shimwire.LauncherAdmissionStatus, error) {
		r.mu.Unlock()
		defer r.mu.Lock()
		return admit.AgentAdmission(ctx, agent.Token, pod, agent.Generation, op)
	}
	unlocked := func(f func() error) error {
		r.mu.Unlock()
		defer r.mu.Lock()
		return f()
	}
	for _, agent := range order.Agents {
		status, err := send(agent, shimwire.AdmissionOpClose)
		if err != nil {
			return r.abort(ctx, key, fmt.Errorf("%s did not close its admission: %w", agent.Token, err))
		}
		if order.Closed != nil {
			if err := unlocked(func() error { return order.Closed(agent, status) }); err != nil {
				return r.abort(ctx, key, fmt.Errorf("%s: %w", agent.Token, err))
			}
		}
	}
	for _, agent := range order.Agents {
		if _, err := send(agent, shimwire.AdmissionOpRelease); err != nil {
			return r.abort(ctx, key, fmt.Errorf("%s did not release its roles and registration: %w", agent.Token, err))
		}
	}
	if hold != nil {
		_ = unlocked(func() error { hold(key); return nil })
	}
	if r.sleeps[key].resumeOwed {
		return r.abort(ctx, key, errors.New("the record changed during the close: a wake came"))
	}
	var slots []runtime.SlotAnswer
	for _, agent := range order.Agents {
		status, err := send(agent, shimwire.AdmissionOpStatus)
		if err != nil {
			return r.abort(ctx, key, fmt.Errorf("%s did not answer its status: %w", agent.Token, err))
		}
		slots = append(slots, runtime.SlotAnswer{Token: agent.Token, Generation: agent.Generation, Connection: agent.Connection, Status: status})
	}
	slots = append(slots, r.quietSlots[key]...)
	slices.SortFunc(slots, func(a, b runtime.SlotAnswer) int { return strings.Compare(string(a.Token), string(b.Token)) })
	var deadline time.Time
	err := unlocked(func() error {
		var err error
		deadline, err = order.Final(pod, slots)
		return err
	})
	if err != nil {
		return r.abort(ctx, key, err)
	}
	if r.sleeps[key].resumeOwed {
		return r.abort(ctx, key, errors.New("the record changed before the suspend was recorded: a wake came"))
	}
	r.sleeps[key] = issueSleep{uid: pod, transition: order.Transition, phase: phaseSuspending, deadline: deadline, opens: opens}
	_ = unlocked(func() error {
		if order.Armed != nil {
			order.Armed(deadline)
		}
		if during != nil {
			during(key)
		}
		return nil
	})
	if err := r.failures["SleepIssue"]; err != nil {
		return r.abort(ctx, key, fmt.Errorf("the suspend is refused: %w", err))
	}
	r.calls = append(r.calls, Call{Method: "SuspendPod", Issue: key, PodUID: pod})
	if err := r.failures["SleepIssueUnanswered"]; err != nil {
		return r.view(key, r.sleeps[key]), err
	}
	return r.suspended(key), nil
}

// suspended records the pod of key asleep after its suspend, with the opens and the resume owed that the record
// holds. r.mu is held.
func (r *Runtime) suspended(key string) runtime.IssueSleep {
	sleep := r.sleeps[key]
	r.sleeps[key] = issueSleep{uid: sleep.uid, asleep: true, deadline: sleep.deadline, opens: sleep.opens, resumeOwed: sleep.resumeOwed}
	return r.view(key, r.sleeps[key])
}

// SettleIssue finishes what the record of the pod uid holds, as the actor runtime does, and resumes the pod when it
// is asleep and resume is set or its record owes a resume. A resume sends the opens that the record owes.
func (r *Runtime) SettleIssue(ctx context.Context, uid string, resume bool) (runtime.IssueSleep, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key, ok := r.keyOf(uid)
	r.calls = append(r.calls, Call{Method: "SettleIssue", Issue: key, PodUID: uid})
	if !ok {
		return runtime.IssueSleep{UID: uid}, fmt.Errorf("%w: pod %s", runtime.ErrNoActor, uid)
	}
	if err := r.failures["SettleIssue"]; err != nil {
		return r.view(key, r.sleepOf(key)), err
	}
	sleep := r.sleepOf(key)
	switch sleep.phase {
	case phaseClosing:
		if _, err := r.abort(ctx, key, errors.New("a transition left in closing")); !errors.Is(err, runtime.ErrSleepRefused) {
			return r.view(key, r.sleeps[key]), err
		}
		return runtime.IssueSleep{Key: key, UID: uid}, nil
	case phaseOpening:
		if err := r.open(ctx, key); err != nil {
			return r.view(key, r.sleeps[key]), err
		}
		return runtime.IssueSleep{Key: key, UID: uid}, nil
	case phaseSuspending:
		r.calls = append(r.calls, Call{Method: "SuspendPod", Issue: key, PodUID: uid})
		sleep = issueSleep{uid: uid, asleep: true, deadline: sleep.deadline, opens: sleep.opens, resumeOwed: sleep.resumeOwed}
		r.sleeps[key] = sleep
	}
	if !sleep.asleep || !resume && !sleep.resumeOwed {
		return r.view(key, sleep), nil
	}
	r.calls = append(r.calls, Call{Method: "ResumePod", Issue: key, PodUID: uid})
	r.sleeps[key] = issueSleep{uid: uid, transition: "resume", phase: phaseOpening, opens: sleep.opens}
	if err := r.open(ctx, key); err != nil {
		return r.view(key, r.sleeps[key]), err
	}
	return runtime.IssueSleep{Key: key, UID: uid}, nil
}

func (r *Runtime) IssueSleeps(context.Context) ([]runtime.IssueSleep, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.failures["IssueSleeps"]; err != nil {
		return nil, err
	}
	var out []runtime.IssueSleep
	for key, sleep := range r.sleeps {
		if sleep.recorded() {
			out = append(out, r.view(key, sleep))
		}
	}
	slices.SortFunc(out, func(a, b runtime.IssueSleep) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

// FailIssueSleeps makes each IssueSleeps answer err.
func (r *Runtime) FailIssueSleeps(err error) { r.fail("IssueSleeps", err) }
