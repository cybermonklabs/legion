package supervise

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

type Budgets struct {
	LaunchFailures int
	Deaths         int
	PromptFailures int
	PromptRetires  int
}

type Limits struct {
	LaunchFailures int
	PromptFailures int
	PromptRetires  int
}

func (b Budgets) Spent(l Limits) bool {
	return spentAt(b.LaunchFailures, l.LaunchFailures) || spentAt(b.Deaths, l.LaunchFailures) ||
		spentAt(b.PromptFailures, l.PromptFailures) || spentAt(b.PromptRetires, l.PromptRetires)
}

func spentAt(count, limit int) bool { return limit > 0 && count >= limit }

func (b Budgets) OneAttemptLeft(l Limits) Budgets {
	if !b.Spent(l) {
		return Budgets{}
	}
	short := func(count *int, limit int) {
		if spentAt(*count, limit) {
			*count = limit - 1
		}
	}
	short(&b.LaunchFailures, l.LaunchFailures)
	short(&b.Deaths, l.LaunchFailures)
	short(&b.PromptFailures, l.PromptFailures)
	short(&b.PromptRetires, l.PromptRetires)
	return b
}

type FailureCause string

const (
	CauseLaunchRefused          FailureCause = "launch_refused"
	CauseDied                   FailureCause = "died"
	CauseNeverRegistered        FailureCause = "never_registered"
	CauseStalePlugin            FailureCause = "stale_plugin"
	CausePromptRetiresExhausted FailureCause = "prompt_retires_exhausted"
	CauseProviderError          FailureCause = "provider_error"
	CauseCyberPolicy            FailureCause = "cyber_policy"
	CauseAssignedHeadMoved      FailureCause = "assigned_head_moved"
	CauseUnrecorded             FailureCause = "unrecorded"
)

var FailureCauses = []FailureCause{
	CauseLaunchRefused,
	CauseDied,
	CauseNeverRegistered,
	CauseStalePlugin,
	CausePromptRetiresExhausted,
	CauseProviderError,
	CauseCyberPolicy,
	CauseAssignedHeadMoved,
	CauseUnrecorded,
}

func (m *Machine) relaunchAfterFailure(ctx context.Context, o runtime.Outcome, ending string, place *wakepace.Place) error {
	if !Charges(o) {
		return m.launchAfter(ctx, false, false, false, place, ending)
	}
	if err := m.checkLaunch(ctx); err != nil {
		return m.relaunchRefused(ctx, m.pluginRelaunch.waitsUnder(), func(ctx context.Context) error {
			return m.relaunchAfterFailure(ctx, o, ending, nil)
		}, err)
	}
	charging := !m.deathLaunchFailureCharged(failureCause(o))
	if failed, err := m.chargeRelaunch(ctx, o); failed {
		return err
	}
	if charging && Charges(o) && m.awaitingRecord.empty() {
		return errors.Join(m.persist(ctx), m.launchAfter(ctx, true, false, false, place, ending))
	}
	return m.launchAfter(ctx, true, false, false, place, ending)
}

func (m *Machine) chargeRelaunch(ctx context.Context, o runtime.Outcome) (bool, error) {
	cause := failureCause(o)
	spent := m.relaunchSpends(o)
	if !m.deathLaunchFailureCharged(cause) {
		m.claim.PendingCause = cause
		m.chargeLaunch(o)
	}
	if !spent {
		return false, nil
	}
	return true, m.fail(ctx, cause, "launch failures ran out")
}

func (m *Machine) deathLaunchFailureCharged(cause FailureCause) bool {
	return cause == CauseDied && m.claim.DeathCharged && m.claim.PendingCause == CauseDied
}

func (m *Machine) chargeLaunch(o runtime.Outcome) bool {
	if !Charges(o) {
		return false
	}
	m.claim.Budgets.LaunchFailures++
	m.recordLaunchFailure()
	return m.launchBudgetSpent()
}

const launchFailureWindow = time.Hour

func (m *Machine) recordLaunchFailure() {
	now := m.deps.Clock.Now()
	kept := append(launchFailuresWithin(m.claim.LaunchFailureTimes, now), now)
	if limit := m.deps.Limits.LaunchFailures; limit > 0 && len(kept) > limit {
		kept = kept[len(kept)-limit:]
	}
	m.claim.LaunchFailureTimes = kept
}

func launchFailuresWithin(times []time.Time, now time.Time) []time.Time {
	since := now.Add(-launchFailureWindow)
	var within []time.Time
	for _, at := range times {
		if at.After(since) {
			within = append(within, at)
		}
	}
	return within
}

func (m *Machine) launchFailuresFull() (time.Time, bool) {
	return launchFailuresFullAt(m.claim.LaunchFailureTimes, m.deps.Limits.LaunchFailures, m.deps.Clock.Now())
}

func launchFailuresFullAt(times []time.Time, limit int, now time.Time) (time.Time, bool) {
	if limit <= 0 {
		return time.Time{}, false
	}
	within := launchFailuresWithin(times, now)
	if len(within) < limit {
		return time.Time{}, false
	}
	return within[len(within)-limit].Add(launchFailureWindow), true
}

func LaunchHeldForFailures(deps *Deps, c *Claim, charging bool) bool {
	times, now := c.LaunchFailureTimes, deps.Clock.Now()
	if charging {
		times = append(slices.Clone(times), now)
	}
	_, full := launchFailuresFullAt(times, deps.Limits.LaunchFailures, now)
	return full
}

const launchFailureHoldLine = "supervise: this claim's launches failed launch_failure_limit times within the hour; it takes no turn of the wake pacing and is launched again when the oldest of those failures is an hour old"

func (c *Claim) lastLaunchFailureCause() string {
	if c.LastStartFailure != "" && !c.LastStartFailureAt.Before(c.LastDeathAt) {
		return c.LastStartFailure
	}
	return c.LastDeathCause
}

func (m *Machine) waitOutLaunchFailures(ctx context.Context, until time.Time, cause string, charged, exempt bool) error {
	m.takePluginRelaunch()
	loc := cloneLocator(m.claim.Locator)
	after := m.letGo(ctx, cause)
	if loc != nil {
		after.stops = []processStop{{loc: loc}}
	}
	m.log.Warn(launchFailureHoldLine, "failedLaunches", len(launchFailuresWithin(m.claim.LaunchFailureTimes, m.deps.Clock.Now())),
		"limit", m.deps.Limits.LaunchFailures, "window", launchFailureWindow, "until", until,
		"cause", m.claim.lastLaunchFailureCause(), "pendingCause", string(m.claim.PendingCause),
		"launchFailures", m.claim.Budgets.LaunchFailures)
	m.relaunchLater(until.Sub(m.deps.Clock.Now()), WakeLaunch, func(ctx context.Context) error {
		return m.launchAfter(ctx, charged, exempt, false, nil, noEnd)
	})
	m.relaunch.until = until
	m.awaitRecord(after)
	return m.persist(ctx)
}

func (m *Machine) waitsOutLaunchFailures() bool {
	return m.relaunch != nil && !m.relaunch.until.IsZero()
}

func (m *Machine) retryHeldLaunch(ctx context.Context, ev Event) (bool, error) {
	if !m.waitsOutLaunchFailures() || m.claim.Locator != nil {
		return false, nil
	}
	again := askedRetry
	switch ev := ev.(type) {
	case RequestAskedRetry:
		m.log.Info("supervise: a retry a person or the controller asked reached a claim whose launch waits out its failed launches; the retry starts their count over",
			"until", m.relaunch.until, "by", ev.By)
	case RequestRetry:
		if ev.Readmission.Issue == "" {
			return false, nil
		}
		if !m.readmissionNew(ev.Readmission) {
			m.log.Info("supervise: the start of a re-admission the claim took already reached its launch held for its failed launches; the hold stands",
				"until", m.relaunch.until, "readmittedIssue", ev.Readmission.Issue, "readmittedSeq", ev.Readmission.Seq)
			return true, nil
		}
		m.log.Info("supervise: the start of a re-admission reached a claim whose launch waits out its failed launches; the re-admission starts their count over",
			"until", m.relaunch.until, "readmittedIssue", ev.Readmission.Issue, "readmittedSeq", ev.Readmission.Seq)
		again = retry
	default:
		return false, nil
	}
	held := m.relaunch
	m.relaunch = nil
	m.disarm(TimerRelaunch)
	err := again(m, ctx, ev)
	if _, full := m.launchFailuresFull(); full && m.refusal == nil && m.relaunch == nil && m.wake == nil &&
		m.claim.Locator == nil && m.claim.State == StateLaunching {
		m.relaunch = held
		m.arm(TimerRelaunch, held.until.Sub(m.deps.Clock.Now()), "")
	}
	return true, err
}

func (m *Machine) clearLaunchFailures() { m.claim.LaunchFailureTimes = nil }

type Readmission struct {
	Issue string
	Seq   int64
}

type Readmissions map[string]int64

func (t Readmissions) Took(r Readmission) bool {
	taken, ok := t[r.Issue]
	return ok && r.Seq <= taken
}

func (t Readmissions) With(r Readmission) Readmissions {
	taken := make(Readmissions, len(t)+1)
	maps.Copy(taken, t)
	taken[r.Issue] = r.Seq
	return taken
}

func (m *Machine) readmissionNew(r Readmission) bool {
	return r.Issue != "" && !m.claim.Readmissions.Took(r)
}

func (m *Machine) takeReadmission(r Readmission) {
	if !m.readmissionNew(r) {
		return
	}
	m.log.Info("supervise: a re-admission starts the hour of the claim's failed launches over",
		"readmittedIssue", r.Issue, "readmittedSeq", r.Seq, "failedLaunches", len(m.claim.LaunchFailureTimes),
		"tookSeqBefore", m.claim.Readmissions[r.Issue])
	m.claim.Readmissions = m.claim.Readmissions.With(r)
	m.clearLaunchFailures()
}

func (m *Machine) takingReadmission(r Readmission) func() {
	if r.Issue == "" {
		return nil
	}
	return func() { m.takeReadmission(r) }
}

func (m *Machine) TakeReadmission(ctx context.Context, r Readmission) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "TakeReadmission"
	if err := m.rereadWait(); err != nil {
		return err
	}
	if !m.readmissionNew(r) {
		return nil
	}
	m.takeReadmission(r)
	m.endLaunchFailureHold()
	return m.persist(ctx)
}

func (m *Machine) endLaunchFailureHold() {
	if !m.waitsOutLaunchFailures() {
		return
	}
	m.relaunch.until = time.Time{}
	m.disarm(TimerRelaunch)
	m.arm(TimerRelaunch, 0, "")
}

func (m *Machine) ForgetLaunchFailures(ctx context.Context, by string) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "ForgetLaunchFailures"
	if err := m.rereadWait(); err != nil {
		return err
	}
	if len(m.claim.LaunchFailureTimes) == 0 {
		return nil
	}
	m.log.Info("supervise: a retry asked outside the workflow starts the hour of the claim's failed launches over before the workflow's start reaches the claim",
		"by", by, "failedLaunches", len(m.claim.LaunchFailureTimes), "state", m.claim.State)
	m.clearLaunchFailures()
	m.endLaunchFailureHold()
	return m.persist(ctx)
}

func (m *Machine) launchBudgetSpent() bool {
	return m.launchBudgetSpentAt(m.claim.Budgets.LaunchFailures)
}

func (m *Machine) launchBudgetSpentAt(failures int) bool {
	return failures >= m.deps.Limits.LaunchFailures
}

func (m *Machine) relaunchSpends(o runtime.Outcome) bool {
	if !Charges(o) {
		return false
	}
	if m.deathLaunchFailureCharged(failureCause(o)) {
		return m.launchBudgetSpent()
	}
	return m.launchBudgetSpentAt(m.claim.Budgets.LaunchFailures + 1)
}

func (m *Machine) chargeDeath(o runtime.Outcome) bool {
	if slices.Contains(unready, m.claim.State) {
		return false
	}
	open := m.turnOpen()
	task := HoldsTask(m.claim.Pending)
	if !task && !open {
		return false
	}
	if !Charges(o) {
		return false
	}
	m.claim.Budgets.Deaths++
	m.closeEndedTurn()
	m.log.Warn("supervise: the agent died with work outstanding", "outcome", string(o), "deaths", m.claim.Budgets.Deaths,
		"limit", m.deps.Limits.LaunchFailures, "pending", pendingID(m.claim.Pending), "turnOpen", open)
	return m.claim.Budgets.Deaths >= m.deps.Limits.LaunchFailures
}

func (m *Machine) turnOpen() bool {
	_, open := m.claim.OpenTurn()
	return m.claim.State == StateWorking || open
}

func (m *Machine) chargePrompt(ctx context.Context, o runtime.Outcome) error {
	if !Charges(o) {
		m.log.Info("supervise: the turn's outcome charges nothing", "outcome", string(o))
		return nil
	}
	failures := m.claim.Budgets.PromptFailures + 1
	if failures < m.deps.Limits.PromptFailures {
		m.claim.Budgets.PromptFailures = failures
		m.log.Warn("supervise: prompt failure", "outcome", string(o), "promptFailures", failures,
			"limit", m.deps.Limits.PromptFailures)
		return m.persist(ctx)
	}
	if m.held != nil {
		return m.suspendHeld(ctx)
	}
	retires := m.claim.Budgets.PromptRetires + 1
	last := retires >= m.deps.Limits.PromptRetires
	if last {
		m.recordEnd(ctx, endRetired, "", false, false, false)
	} else {
		if err := m.checkLaunch(ctx); err != nil {
			return fmt.Errorf("retire %s after %d prompt failures: %w", m.claim.Token, failures, err)
		}
		if err := m.suspendProcess(ctx, endRetired); err != nil {
			return fmt.Errorf("retire %s after %d prompt failures: suspend: %w", m.claim.Token, failures, err)
		}
	}
	m.claim.Budgets.PromptRetires = retires
	m.log.Warn("supervise: retired after prompt failures", "outcome", string(o), "promptFailures", failures,
		"relaunchCycle", retires, "limit", m.deps.Limits.PromptRetires)
	if last {
		m.claim.Budgets.PromptFailures = failures
		return m.fail(ctx, CausePromptRetiresExhausted, "prompt retirements ran out")
	}
	m.claim.Budgets.PromptFailures = 0
	return m.launch(ctx, noEnd)
}

func (m *Machine) answeredLive(ctx context.Context) error {
	b := &m.claim.Budgets
	if b.PromptFailures == 0 {
		return nil
	}
	m.log.Info("supervise: the agent answered, so its run of silent prompt failures ends",
		"promptFailures", b.PromptFailures, "promptRetires", b.PromptRetires)
	b.PromptFailures = 0
	return m.persist(ctx)
}

func (m *Machine) answeredFailure(ctx context.Context, why string) error {
	if p := m.claim.Pending; p != nil {
		if !p.QueuedAt.Equal(m.answeredTask) {
			m.answeredTask, m.answeredFailures = p.QueuedAt, 0
		}
		m.answeredFailures++
		if m.answeredFailures == m.deps.Limits.PromptFailures {
			m.tellPromptAnswers(*p, why)
		}
	}
	return m.answeredLive(ctx)
}

func (m *Machine) tellPromptAnswers(p Delivery, why string) {
	reason := fmt.Sprintf("The %s claim %s did not get its task %s: %d sends of this task have failed with an answer since it was queued or a turn last took it. "+
		"A worker that answers is not stopped, so the daemon keeps the worker and sends the task again at each sweep. "+
		"The last answer was: %s", m.claim.Role, m.claim.Token, p.ID, m.answeredFailures, why)
	m.log.Warn("supervise: the far side keeps answering the pending task's sends with a failure; the issue's architect is told",
		"delivery", p.ID, "answeredFailures", m.answeredFailures, "why", why)
	if m.deps.PromptAnswersReached != nil {
		m.deps.PromptAnswersReached(m.current(), reason)
	}
}
