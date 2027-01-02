package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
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
	if held, err := m.taskProcessHeld(ctx); held || err != nil {
		if err != nil || m.claim.State == StateQueued && !m.claim.ProcessEndedAt().IsZero() {
			return err
		}
		if err := m.endTaskProcessForRecovery(ctx, ending); err != nil {
			return err
		}
		return m.finishTaskLaunchFailure(ctx, o)
	}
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
	if charging && Charges(o) && m.awaitingRecord.emptyButFailures() {
		return errors.Join(m.persist(ctx), m.launchAfter(ctx, true, false, false, place, ending))
	}
	return m.launchAfter(ctx, true, false, false, place, ending)
}

func (m *Machine) chargeRelaunch(ctx context.Context, o runtime.Outcome) (bool, error) {
	if !m.spendRelaunchBudget(o) {
		return false, nil
	}
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	return true, m.exhaust(ctx, failureCause(o), "launch failures ran out")
}

func (m *Machine) exhausts() bool {
	return m.claim.Role != claim.RoleArchitect
=======
	return true, m.fail(ctx, failureCause(o), LaunchFailuresRanOut)
}

func (m *Machine) launchExhausted(ctx context.Context, spent bool) bool {
	if !spent {
		return false
	}
	if !m.claim.treeRoot() || m.deps.HeldRefreshPending == nil {
		return true
	}
	pending, err := m.deps.HeldRefreshPending(ctx, m.claim.Issue)
	if err != nil {
		// A read that fails holds no launch past the limit: the claim ends as any claim whose launches ran out.
		m.logFarSideError(ctx, slog.LevelWarn, "supervise: cannot read whether the root architect owes a held refresh; its launch failures ran out", err)
		return true
	}
	return !pending
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
}

func (m *Machine) spendRelaunchBudget(o runtime.Outcome) bool {
	cause := failureCause(o)
	// A run that stayed up starts the count over before the relaunch is weighed against the limit.
	m.forgiveLaunchFailures()
	spent := m.relaunchSpends(o)
	if !m.deathLaunchFailureCharged(cause) {
		m.claim.PendingCause = cause
		m.chargeLaunch(o)
	}
	return spent
}

func (m *Machine) finishTaskLaunchFailure(ctx context.Context, o runtime.Outcome) error {
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	if Charges(o) && m.spendRelaunchBudget(o) {
		return m.persistEndedClaim(ctx, StateExhausted, failureCause(o), "launch failures ran out")
=======
	ended := m.claim.EndedWork
	checkoutFailed := ended.Generation == m.claim.Generation && ended.Death == runtime.DeathMissingCheckout
	if !checkoutFailed && Charges(o) && m.spendRelaunchBudget(o) {
		return m.persistFailedClaim(ctx, failureCause(o), LaunchFailuresRanOut)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	}
	return m.queueEndedTaskProcess(ctx)
}

func (m *Machine) deathLaunchFailureCharged(cause FailureCause) bool {
	return cause == CauseDied && m.claim.DeathCharged && m.claim.PendingCause == CauseDied
}

func (m *Machine) chargeLaunch(o runtime.Outcome) bool {
	if !Charges(o) {
		return false
	}
	m.forgiveLaunchFailures()
	m.claim.Budgets.LaunchFailures++
	m.recordLaunchFailure()
	m.startFailed(o)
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
	return m.holdLaunch(ctx, until, cause, charged, exempt, slog.LevelWarn, launchFailureHoldLine,
		"failedLaunches", len(launchFailuresWithin(m.claim.LaunchFailureTimes, m.deps.Clock.Now())),
		"limit", m.deps.Limits.LaunchFailures, "window", launchFailureWindow, "until", until,
		"cause", m.claim.lastLaunchFailureCause(), "pendingCause", string(m.claim.PendingCause),
		"launchFailures", m.claim.Budgets.LaunchFailures)
}

// holdLaunch lets the claim's process go, logs line with attrs at level, and holds the claim's next launch until
// until, when it is launched again. The view names the wait WakeLaunchHeld, and the wait takes no turn of the wake
// pacing.
func (m *Machine) holdLaunch(ctx context.Context, until time.Time, cause string, charged, exempt bool, level slog.Level, line string,
	attrs ...any) error {
	m.takePluginRelaunch()
	loc := cloneLocator(m.claim.Locator)
	after := m.letGo(ctx, cause)
	if loc != nil {
		after.stops = []processStop{{loc: loc}}
	}
	m.log.Log(ctx, level, line, attrs...)
	m.relaunchLater(until.Sub(m.deps.Clock.Now()), WakeLaunch, func(ctx context.Context) error {
		return m.launchAfter(ctx, charged, exempt, false, nil, noEnd)
	})
	m.relaunch.until = until
	m.awaitRecord(after)
	return m.persist(ctx)
}

const budgetHoldLine = "supervise: the controller's failure budget ran out; the controller never ends on a failure budget, so its launch is held and it is launched again at until"

// holdPastBudget holds the launch of a claim that never ends on a failure budget (endsOnBudget) where the budget that
// ran out, why, would end any other claim. The claim keeps its budgets, and its launch waits out the launch failure
// hold: until the oldest of its launch failures within the hour is an hour old where they fill the limit, as launches
// refused before ready do, and otherwise for launchFailureWindow from now, since ready clears that record and a death
// after ready or with work outstanding leaves it short. Then the claim is launched again. A failure after that launch
// finds the budget still spent and is held again, until a run stays up for launchFailureWindow
// (forgiveLaunchFailures) or a turn starts or ends (PromptRetires, Deaths). The hold is logged at ERROR, as the end
// it replaces was: a controller that never comes up leaves an error each hour.
func (m *Machine) holdPastBudget(ctx context.Context, cause FailureCause, why string) error {
	until, full := m.launchFailuresFull()
	if !full {
		until = m.deps.Clock.Now().Add(launchFailureWindow)
	}
	b := m.claim.Budgets
	return m.holdLaunch(ctx, until, endHeld(why), true, false, slog.LevelError, budgetHoldLine, "reason", why, "until", until,
		"cause", string(cause), "window", launchFailureWindow, "launchFailures", b.LaunchFailures, "deaths", b.Deaths,
		"limit", m.deps.Limits.LaunchFailures, "promptRetires", b.PromptRetires, "promptRetireLimit", m.deps.Limits.PromptRetires)
}

func (m *Machine) waitsOutLaunchFailures() bool {
	return m.relaunch != nil && !m.relaunch.until.IsZero()
}

func (m *Machine) retryHeldLaunch(ctx context.Context, ev Event) (bool, error) {
	if !m.waitsOutLaunchFailures() || m.claim.Locator != nil {
		return false, nil
	}
	again := retry
	switch ev := ev.(type) {
	case RequestAskedRetry:
		// A held launch is retried for whoever may ask a retry, the controller's too: askedRetry leaves a failed
		// controller to the keeper, but the keeper retries only a failed controller, and the hold is all that stands
		// between a held controller and its next launch (holdPastBudget). A refused asker leaves the hold as it stands.
		if err := askedBy(m, "retry", ev.By); err != nil {
			return true, err
		}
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

// TakeTaskReadmission takes a person's re-admission of a task claim's issue (a move of it, or of its tree's
// root, back to todo) at a task launch that reaches the claim, once, as the outbox's start of a re-admitted
// issue does with RequestRetry and TakeReadmission: it starts the hour of the claim's failed launches over,
// and a claim that failed is queued again with its budgets whole, so that the task launch starts it. A
// re-admission the claim took already, or none, changes nothing, so that no later launch of the same run
// starts the hour over.
func (m *Machine) TakeTaskReadmission(ctx context.Context, r Readmission) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "TakeTaskReadmission"
	if err := m.rereadWait(); err != nil {
		return err
	}
	if !m.readmissionNew(r) || ClaimOver(&m.claim) {
		return nil
	}
	m.takeReadmission(r)
	if IsGone(m.claim.State) {
		m.log.Info("supervise: a re-admission queues the failed task claim again with its budgets whole",
			"readmittedIssue", r.Issue, "readmittedSeq", r.Seq, "cause", string(m.claim.FailureCause), "budgets", m.claim.Budgets)
		m.claim.State = StateQueued
		m.claim.Budgets, m.claim.PendingCause = Budgets{}, ""
		m.claim.Failure, m.claim.FailureCause, m.claim.FailedAt = "", "", time.Time{}
		m.claim.LeakCheckCause = ""
	}
	m.endLaunchFailureHold()
	return m.persist(ctx)
}

// TakeNewTaskAttempt takes the first launch of a new attempt of a task at the claim that runs it: a claim
// that failed is queued again with its budgets whole and the hour of its failed launches started over, so
// that a launch an earlier attempt could not make, such as one of a role or a model the deployment lacked,
// does not hold back the corrected attempt. The daemon calls it only for an attempt that has no launch yet,
// so the attempt that failed, and an event that brings no new attempt, still start nothing.
//
// takePosition is the outbox row id that the attempt's take reserved (store.TaskTakePosition), or 0 for none. The
// claim's last start row moves up to it, as it does for a start that comes from an outbox row: a stop mark that was
// written before the take is about an earlier attempt, so it no longer holds. A later launch of the same attempt moves
// nothing, so a stop that is made after the take still holds.
func (m *Machine) TakeNewTaskAttempt(ctx context.Context, takePosition int64) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "TakeNewTaskAttempt"
	if err := m.rereadWait(); err != nil {
		return err
	}
	gone := IsGone(m.claim.State)
	if ClaimOver(&m.claim) || !gone && takePosition <= m.claim.LastStartRow {
		return nil
	}
	m.claim.LastStartRow = max(m.claim.LastStartRow, takePosition)
	if gone {
		m.log.Info("supervise: a new task attempt queues the failed task claim again with its budgets whole",
			"cause", string(m.claim.FailureCause), "budgets", m.claim.Budgets)
		m.clearLaunchFailures()
		m.claim.State = StateQueued
		m.claim.Budgets, m.claim.PendingCause = Budgets{}, ""
		m.claim.Failure, m.claim.FailureCause, m.claim.FailedAt = "", "", time.Time{}
		m.claim.LeakCheckCause = ""
		m.endLaunchFailureHold()
	}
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

func (m *Machine) PrepareAskedRetry(ctx context.Context, by Asker, fresh bool) (forgot string, err error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "PrepareAskedRetry"
	if err := m.rereadWait(); err != nil {
		return "", err
	}
	const request = "retry in a new session"
	if fresh && (!RunsNothingState(m.claim.State) || m.claim.Locator != nil) {
		return "", &RefusedError{State: m.claim.State, Request: request,
			Reason: "the claim has a process now, so its session was kept; read the claim's state (`read_state`, or `legion claims list`), then send the retry again"}
	}
	var epoch uint64
	if fresh {
		if err := judgeStanding(ctx, m.claim.Token, true); err != nil {
			return "", err
		}
		if epoch, err = m.mayForget(ctx, request); err != nil {
			return "", err
		}
	}
	run, changed := m.claim.SessionRun, false
	if len(m.claim.LaunchFailureTimes) > 0 {
		m.log.Info("supervise: a retry a person or the controller asked starts the hour of the claim's failed launches over before the workflow's start reaches the claim",
			"by", string(by), "failedLaunches", len(m.claim.LaunchFailureTimes), "state", m.claim.State)
		m.clearLaunchFailures()
		m.endLaunchFailureHold()
		changed = true
	}
	if fresh {
		why, err := forgottenBy(by)
		if err != nil {
			return "", err
		}
		if m.claim.Session != "" {
			forgot = m.claim.Session
			m.leaving = &leavingSession{abandoned: m.abandonedSession(why), epoch: epoch,
				line:  "supervise: a retry in a new session leaves the claim's recorded session behind before the workflow's start reaches the claim",
				attrs: []any{"by", string(by), "session", forgot, "state", m.claim.State}}
			changed = true
		}
		if m.claim.authorizeFreshCodexLaunch() {
			changed = true
		}
	}
	if !changed {
		return "", nil
	}
	if err := m.persist(ctx); err != nil {
		if fresh && writeFailureOf(err) != WriteOwed {
			// The store did not take the clear, so the claim keeps its session and the Codex home that holds it.
			m.leaving, m.claim.SessionRun = nil, run
		}
		return "", m.clearRefused(request, err)
	}
	return forgot, nil
}

type TaskRetry struct {
	Launch     *claim.TaskLaunch
	Binding    string
	Generation uint64
	StoppedRow int64
	Stopped    bool
	Fresh      bool
	By         Asker
	StartRow   func(ctx context.Context, token claim.Token, mark int64) (int64, error)
}

var ErrStopMoved = errors.New("a stop recorded after the retry read the claim's stop mark holds the claim")

// ReadStoredStop raises the claim's stop mark to the mark the store holds. A stop the workflow records
// (store.QueueClaimStop) writes only the store, so a retry that took the mark from memory alone would
// keep reading a mark the store no longer holds, and each retry would be refused.
func (m *Machine) ReadStoredStop(ctx context.Context) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "ReadStoredStop"
	if err := m.rereadWait(); err != nil {
		return err
	}
	if m.deps.Store == nil {
		return nil
	}
	reading, cancel := m.bounded(ctx)
	stored, found, err := m.deps.Store.ReadClaim(reading, m.claim.Token)
	cancel()
	if err != nil {
		return fmt.Errorf("read the stored stop mark of claim %s: %w", m.claim.Token, err)
	}
	if found && stored.StoppedStartRow != 0 && (m.claim.StoppedStartRow == 0 || stored.StoppedStartRow > m.claim.StoppedStartRow) {
		m.claim.StoppedStartRow = stored.StoppedStartRow
	}
	return nil
}

// CheckTaskRetry asks what PrepareTaskRetry asks before the retry changes anything: whether the claim stands as
// the retry read it, whether the record still asks it for its step, and, for a new session, whether the claim
// runs no live process and whether another process holds its session and role.
func (m *Machine) CheckTaskRetry(ctx context.Context, r TaskRetry) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "CheckTaskRetry"
	if err := m.rereadWait(); err != nil {
		return err
	}
	return m.taskRetryRefusal(ctx, r, false)
}

func (m *Machine) taskRetryRefusal(ctx context.Context, r TaskRetry, pass bool) error {
	if !RunsNothingState(m.claim.State) || m.claim.Generation != r.Generation ||
		m.claim.StoppedStartRow != r.StoppedRow || m.claim.StopHolds() != r.Stopped || !m.holdsRetriedTask(r) {
		return &RefusedError{State: m.claim.State, Request: "retry the task launch",
			Reason: "the claim no longer stands as this retry read it: its stop, its generation or the launch it holds moved on; read the claim's state (`read_state`, or `legion claims list`), then send the retry again"}
	}
	if err := judgeStanding(ctx, m.claim.Token, pass); err != nil {
		return err
	}
	if !r.Fresh {
		return nil
	}
	if m.claim.Locator != nil && m.claim.ProcessEndedAt().IsZero() {
		return &RefusedError{State: m.claim.State, Request: "retry in a new session",
			Reason: "the claim has a process now, so its session was kept; read the claim's state (`read_state`, or `legion claims list`), then send the retry again"}
	}
	if _, err := forgottenBy(r.By); err != nil {
		return err
	}
	_, err := m.mayForget(ctx, "retry in a new session")
	return err
}

func (m *Machine) PrepareTaskRetry(ctx context.Context, r TaskRetry) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "PrepareTaskRetry"
	if err := m.rereadWait(); err != nil {
		return err
	}
	if err := m.taskRetryRefusal(ctx, r, true); err != nil {
		return err
	}
	why := ""
	if r.Fresh {
		forgot, err := forgottenBy(r.By)
		if err != nil {
			return err
		}
		why = forgot
	}
	if r.Launch != nil {
		m.log.Info("supervise: a retry a person or the controller asked starts a claim holding its task launch past the stop that ended it",
			"launch", r.Launch.Launch, "attempt", r.Launch.Attempt, "task", r.Launch.Task, "issue", r.Launch.Issue,
			"stoppedStartRow", m.claim.StoppedStartRow)
	} else {
		m.log.Info("supervise: a retry a person or the controller asked starts a worker whose task reconcile holds its next launch past the stop that ended it",
			"state", m.claim.State, "stoppedStartRow", m.claim.StoppedStartRow)
	}
	if err := m.startPastStop(ctx, r.StartRow); err != nil {
		return err
	}
	if len(m.claim.LaunchFailureTimes) > 0 {
		m.clearLaunchFailures()
		m.endLaunchFailureHold()
	}
	if IsGone(m.claim.State) {
		m.log.Info("supervise: a retry queues the failed or exhausted task worker again with its budgets whole, so that its task's next launch starts it",
			"cause", string(m.claim.FailureCause), "budgets", m.claim.Budgets)
		m.claim.State = StateQueued
		m.claim.Budgets, m.claim.PendingCause = Budgets{}, ""
		m.claim.Failure, m.claim.FailureCause, m.claim.FailedAt = "", "", time.Time{}
		m.claim.LeakCheckCause = ""
	}
	if r.Fresh {
		if m.claim.Session != "" {
			m.log.Info("supervise: a retry in a new session leaves the claim's recorded session behind before its task's next launch starts it",
				"by", string(r.By), "session", m.claim.Session, "state", m.claim.State)
			m.forgetSession(why)
		}
		m.claim.authorizeFreshCodexLaunch()
	}
	return m.persist(ctx)
}

func (m *Machine) startPastStop(ctx context.Context, startRow func(context.Context, claim.Token, int64) (int64, error)) error {
	if !m.claim.StopHolds() {
		return nil
	}
	mark := m.claim.StoppedStartRow
	if startRow == nil && m.deps.StopRow != nil {
		startRow = func(ctx context.Context, _ claim.Token, _ int64) (int64, error) { return m.deps.StopRow(ctx) }
	}
	if mark < 0 || startRow == nil {
		return m.liftStop(ctx)
	}
	row, err := startRow(ctx, m.claim.Token, mark)
	if errors.Is(err, ErrStopMoved) {
		return &RefusedError{State: m.claim.State, Request: "retry the task launch", Err: fmt.Errorf(
			"%w; that later stop holds the claim: read the claim's state (`read_state`, or `legion claims list`), then send the retry again", err)}
	}
	if err != nil {
		return fmt.Errorf("retry the task launch of %s: take the outbox row its start stands at past the stop mark %d: %w", m.claim.Token, mark, err)
	}
	if row <= mark {
		return m.liftStop(ctx)
	}
	m.log.Info("supervise: the retry starts the claim at an outbox row past its stop mark, which keeps refusing each start row queued before the stop",
		"stoppedStartRow", mark, "lastStartRow", m.claim.LastStartRow, "startRow", row)
	m.claim.LastStartRow = max(m.claim.LastStartRow, row)
	return nil
}

func (m *Machine) holdsRetriedTask(r TaskRetry) bool {
	held := m.claim.Pending
	if r.Launch == nil {
		return held == nil || held.TaskLaunch == nil
	}
	return held != nil && held.TaskLaunch != nil && *held.TaskLaunch == *r.Launch && held.ID == r.Binding
}

func (m *Machine) launchBudgetSpent() bool {
	return m.launchBudgetSpentAt(m.claim.Budgets.LaunchFailures)
}

func (m *Machine) launchBudgetSpentAt(failures int) bool {
	return m.exhausts() && failures >= m.deps.Limits.LaunchFailures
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
	return m.exhausts() && m.claim.Budgets.Deaths >= m.deps.Limits.LaunchFailures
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
	task, err := m.taskProcessHeld(ctx)
	if err != nil {
		return err
	}
	retires := m.claim.Budgets.PromptRetires + 1
	last := m.exhausts() && retires >= m.deps.Limits.PromptRetires
	if task {
		if err := m.endTaskProcessForRecovery(ctx, endRetired); err != nil {
			return fmt.Errorf("retire %s after %d prompt failures: %w", m.claim.Token, failures, err)
		}
	} else if last {
		m.recordEnd(ctx, endRetired, "", false, false, false)
	} else {
		if err := m.checkLaunch(ctx); err != nil {
			return fmt.Errorf("retire %s after %d prompt failures: %w", m.claim.Token, failures, err)
		}
		if err := m.stopProcess(ctx, endRetired); err != nil {
			return fmt.Errorf("retire %s after %d prompt failures: stop: %w", m.claim.Token, failures, err)
		}
	}
	m.claim.Budgets.PromptRetires = retires
	m.log.Warn("supervise: retired after prompt failures", "outcome", string(o), "promptFailures", failures,
		"relaunchCycle", retires, "limit", m.deps.Limits.PromptRetires)
	if last {
		m.claim.Budgets.PromptFailures = failures
		if task {
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
			return m.persistEndedClaim(ctx, StateExhausted, CausePromptRetiresExhausted, "prompt retirements ran out")
		}
		return m.exhaust(ctx, CausePromptRetiresExhausted, "prompt retirements ran out")
=======
			return m.persistFailedClaim(ctx, CausePromptRetiresExhausted, PromptRetiresRanOut)
		}
		return m.fail(ctx, CausePromptRetiresExhausted, PromptRetiresRanOut)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	}
	m.claim.Budgets.PromptFailures = 0
	if task {
		return m.queueEndedTaskProcess(ctx)
	}
	return m.launch(ctx, noEnd)
}

func (m *Machine) endSilentRun() bool {
	b := &m.claim.Budgets
	if b.PromptFailures == 0 {
		return false
	}
	m.log.Info("supervise: the agent answered, so its run of silent prompt failures ends",
		"promptFailures", b.PromptFailures, "promptRetires", b.PromptRetires)
	b.PromptFailures = 0
	return true
}

type taskAnswer struct {
	delivery string
	request  string
	issued   bool
	failed   bool
	why      string
}

func (m *Machine) settleAnswer(ctx context.Context, a taskAnswer) error {
	if a.failed && m.answersOutstanding(a) {
		m.disarm(TimerTurn)
	}
	ended := m.endSilentRun()
	i := -1
	if a.issued {
		i = m.issuedAt(a.delivery, a.request)
	}
	if i >= 0 {
		m.issued[i].Answered = true
	}
	p := m.claim.Pending
	if i < 0 || p == nil || p.ID != a.delivery {
		if ended {
			return m.persist(ctx)
		}
		return nil
	}
	kept := *p
	if a.failed {
		if a.why != "" {
			p.failedSend(m.deps.Clock.Now(), storetext.FarSideError(a.why))
		}
		p.AnsweredFailures++
	}
	if err := m.saved(m.claimWriteFailed(m.pendingWriteMethod(), m.putClaimAndPending(ctx))); err != nil {
		if j := m.issuedAt(a.delivery, a.request); j >= 0 {
			m.issued[j].Answered = false
		}
		p.AnsweredFailures, p.SendFailures = kept.AnsweredFailures, kept.SendFailures
		p.LastSendFailureAt, p.LastSendError = kept.LastSendFailureAt, kept.LastSendError
		return err
	}
	if a.failed {
		m.tellAnsweredFailures(ctx)
	}
	return nil
}

func (m *Machine) answersOutstanding(a taskAnswer) bool {
	armed, ok := m.timers[TimerTurn]
	return ok && armed.deliveryID == a.delivery && a.request != "" &&
		m.prompts.delivery == a.delivery && m.prompts.acked == a.request
}

const maxIssuedSends = 32

type issuedSend struct {
	delivery string
	IssuedSend
}

func (s issuedSend) same(other issuedSend) bool {
	return s.delivery == other.delivery && s.Request == other.Request && s.Generation == other.Generation
}

func (m *Machine) issuedWith(delivery, request string, generation uint64) []issuedSend {
	return capIssued(append(slices.Clone(m.issued), issuedSend{delivery: delivery, IssuedSend: IssuedSend{Request: request, Generation: generation}}))
}

func capIssued(sends []issuedSend) []issuedSend {
	if extra := len(sends) - maxIssuedSends; extra > 0 {
		return slices.Delete(sends, 0, extra)
	}
	return sends
}

func (m *Machine) issuedOf(delivery string) []IssuedSend {
	var sends []IssuedSend
	for _, s := range m.issued {
		if s.delivery == delivery {
			sends = append(sends, s.IssuedSend)
		}
	}
	return sends
}

func (m *Machine) restoreIssued(row *Delivery) {
	if row == nil {
		return
	}
	merged := make([]issuedSend, 0, len(m.issued)+len(row.IssuedSends))
	for _, s := range m.issued {
		if s.delivery != row.ID {
			merged = append(merged, s)
		}
	}
	for _, s := range row.IssuedSends {
		merged = append(merged, issuedSend{delivery: row.ID, IssuedSend: s})
	}
	for _, s := range m.issued {
		if s.delivery == row.ID && !slices.ContainsFunc(merged, s.same) {
			merged = append(merged, s)
		}
	}
	m.issued = capIssued(merged)
}

func (m *Machine) issuedAt(delivery, request string) int {
	if request == "" {
		return -1
	}
	key := issuedSend{delivery: delivery, IssuedSend: IssuedSend{Request: request, Generation: m.claim.Generation}}
	return slices.IndexFunc(m.issued, key.same)
}

func (m *Machine) issuedUnanswered(delivery, request string) bool {
	i := m.issuedAt(delivery, request)
	return i >= 0 && !m.issued[i].Answered
}

func (m *Machine) answerOf(delivery, request string) (a taskAnswer, repeat bool) {
	a = taskAnswer{delivery: delivery, request: request}
	i := m.issuedAt(delivery, request)
	switch {
	case i < 0:
		return a, false
	case m.issued[i].Answered:
		m.log.Info("supervise: the answer repeats one this daemon read already for the same send; it changes nothing",
			"delivery", delivery, "send", request)
		return a, true
	}
	a.issued = true
	return a, false
}

func (m *Machine) noteSendAnswered(a taskAnswer, earlier bool) {
	if s := m.send; s != nil && s.id == a.delivery {
		if !earlier {
			s.resulted = true
		}
		if a.failed && a.request != "" && s.request == a.request && s.generation == m.claim.Generation {
			s.failed = true
		}
		return
	}
	if s := m.lastSend; s != nil && a.request != "" && s.id == a.delivery && s.request == a.request && s.generation == m.claim.Generation {
		s.resulted = true
	}
}

var answeredNoticeUnwritten = storeFailureLines{
	failed:  "supervise: the notice that the far side keeps answering the pending task's sends with a failure was not written; it is told at the next sweep",
	stopped: "supervise: the daemon's stop cut short the notice that the far side keeps answering the pending task's sends with a failure; it is told at the next sweep after the start",
}

func (m *Machine) tellAnsweredFailures(ctx context.Context) {
	p := m.claim.Pending
	if p == nil || p.AnsweredTold || p.AnsweredFailures < m.deps.Limits.PromptFailures || m.deps.PromptAnswersReached == nil || m.refusal != nil {
		return
	}
	reason := fmt.Sprintf("The %s claim %s did not get its task %s: %d sends of this task have failed with an answer since it was queued. "+
		"A worker that answers is not stopped, so the daemon keeps the worker and sends the task again at each sweep.",
		m.claim.Role, m.claim.Token, p.ID, p.AnsweredFailures)
	if p.LastSendError != "" {
		reason += " The last failed send's error was: " + p.LastSendError
	}
	told := false
	err := m.writeClaim(ctx, func(ctx context.Context) (bool, error) {
		_, err := m.deps.Store.TellAnsweredFailures(ctx, m.claim.Token, m.forStore(*p), func(ctx context.Context) error {
			var err error
			told, err = m.deps.PromptAnswersReached(ctx, m.current(), reason)
			return err
		})
		return false, err
	})
	if err != nil {
		m.logStoreFailure(ctx, err, slog.LevelWarn, answeredNoticeUnwritten, "delivery", p.ID, "answeredFailures", p.AnsweredFailures)
		return
	}
	p.AnsweredTold = true
	if told {
		m.log.Warn("supervise: the far side keeps answering the pending task's sends with a failure; the issue's architect is told",
			"delivery", p.ID, "answeredFailures", p.AnsweredFailures)
	}
}
