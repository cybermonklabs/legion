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

// Budgets are a claim's retry counters, each a separate policy with its own reset point.
//
//   - LaunchFailures: launches that never became a working agent — a spawn or resume the runtime
//     refused, a process that died, one whose agent never registered or registered and never said
//     it was ready. Reset by the agent's ready: a registration alone proves nothing about the
//     next launch. A report that finds an agent already up running, while the relaunch of the
//     death it ends waits, drops that relaunch and resets the count as the relaunch's own ready
//     would have (dropOutlivedRelaunch). Every retry starts it over too, the workflow's own
//     included (retry), so the moments of the same failures are kept beside it
//     (Claim.LaunchFailureTimes), and those only a ready or a retry a person or the controller
//     asks clears: a claim the limit of whose launches failed within the hour waits out that hour
//     whatever retried it (launchFailuresFull).
//   - Deaths: processes that died after their agent was ready with work outstanding — a pending
//     task, or a turn the agent had begun and not ended, whether or not a task was behind it
//     (chargeDeath). The relaunch reaches ready again whatever killed the last process, so ready
//     cannot bound these; an agent that dies in its turn each time it is woken would otherwise be
//     relaunched for ever. The count ends with the work it was charged against: the task's retire
//     (retirePending) or a turn that ends normally (turnEnded), either of which says the agent got
//     through what it was doing. A death with no turn open and nothing pending is not counted: a
//     parked agent — idle, holding no task — that the environment kills now and then is relaunched
//     however often it happens. Bounded by the launch failure limit.
//   - PromptFailures: prompts the agent refused, acknowledged prompts that started no turn, and
//     prompts refused after their acknowledgement. A prompt lost to the transport, not sent for
//     want of a connection, or refused because the agent is in a turn of its own (Oh My Pi's busy
//     answer or the Claude Code bridge's, before or after its acknowledgement, or as a result that
//     ran no turn), is re-queued at no charge. Which events charge this budget, and the other two,
//     is one policy's (Charges, outcome.go). Reset by a started turn.
//   - PromptRetires: processes retired because PromptFailures ran out. Reset by a started turn,
//     never by the relaunch itself — a claim that keeps acknowledging and never turning runs out.
type Budgets struct {
	LaunchFailures int
	Deaths         int
	PromptFailures int
	PromptRetires  int
}

// Limits are where each budget runs out: three launch failures, three prompt failures, and two
// prompt retirements in the shipped daemon. The caller reads them from its configuration.
// LaunchFailures bounds Deaths as well: both count processes that did not survive.
type Limits struct {
	LaunchFailures int
	PromptFailures int
	PromptRetires  int
}

// Spent is whether a failure that left the claim's budgets at b spent any of them: one at or past
// its limit in l, deaths measured against the launch failure limit as chargeDeath measures them. A
// failure that spent none, a provider error's run of refused turns (turnOutcome) or a prompt
// refused at launch (promptRefused), failed the claim on its own account.
func (b Budgets) Spent(l Limits) bool {
	return spentAt(b.LaunchFailures, l.LaunchFailures) || spentAt(b.Deaths, l.LaunchFailures) ||
		spentAt(b.PromptFailures, l.PromptFailures) || spentAt(b.PromptRetires, l.PromptRetires)
}

func spentAt(count, limit int) bool { return limit > 0 && count >= limit }

// OneAttemptLeft is what b, the budgets a claim failed with, leaves the half-open retry of a
// production check's look (RequestRetry.OneAttemptLeft): each budget the failure spent (Spent) set
// one attempt short of its limit in l, and every other count as the failure left it, so one more
// failure of the same kind fails the claim again. A failure that spent none of them leaves nothing
// to keep, and the retry starts a fresh run, as every other retry does: the zero Budgets.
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

// FailureCause is the one word for what failed a claim, chosen by the site that fails it rather
// than read back out of the sentence that site writes (Claim.Failure): one sentence covers four
// different events today, and a reader of it cannot tell a dead process from an agent that never
// came up. The set is closed, so an agent choosing between a retry and an escalation reads a word
// it can decide on and the sentence stays for the person behind it.
//
// It answers a different question than Outcome, which is why the two are two types. An Outcome is
// one event and whether it charges a budget (Charges), and it is never stored. A FailureCause is
// what ended a claim, stored on the claim (Claim.FailureCause, Claim.PendingCause), and served as
// `failure.cause` and `pendingCause`. Many prompt outcomes share prompt_retires_exhausted.
// Other outcome-derived causes come from failureCause. The provider classifier reads the refusal
// code separately (classifyProviderError): it tells a refusal that clears, `cyber_policy` among
// them, from a failure that ends the claim.
type FailureCause string

const (
	// CauseLaunchRefused: the runtime refused the launch until the launch budget ran out, or
	// refused it in a way no try changes, a system prompt past the start frame (launchTries,
	// promptRefused), with no other cause pending for the relaunch it refused.
	CauseLaunchRefused FailureCause = "launch_refused"
	// CauseDied: the process died until the deaths or the launch budget ran out (died, directly
	// and through relaunchAfterFailure).
	CauseDied FailureCause = "died"
	// CauseNeverRegistered: the agent did not register before its deadline, or registered and
	// never said it was ready, until the launch budget ran out (registrationDeadline). The one
	// word covers both, which is what the deadline itself does.
	CauseNeverRegistered FailureCause = "never_registered"
	// CauseStalePlugin: a relaunch onto the daemon's own plugin contract that ran out
	// (staleRegistration).
	CauseStalePlugin FailureCause = "stale_plugin"
	// CausePromptRetiresExhausted: the prompt retirements ran out (chargePrompt).
	CausePromptRetiresExhausted FailureCause = "prompt_retires_exhausted"
	// CauseProviderError: a provider error that cannot clear ended the claim's turn, as the
	// result of the prompt that turn ran says (providerErrored), or as the report of a turn that
	// ran no prompt of the daemon's says (unpromptedTurnEnded), which is the provider refusing to
	// run this session's turns: the one thing a reader of the word has to act on. A claim an
	// earlier daemon failed can carry it for a run of refused turns that reached the launch failure
	// limit, which fails no claim now (turnOutcome); the sentence beside the word says which it was.
	CauseProviderError FailureCause = "provider_error"
	// CauseCyberPolicy: OpenAI refused the session's content for cyber policy, or an Oh My Pi before
	// the pinned one held a request after such a refusal (Oh My Pi's class `cyber_policy`). No live
	// path writes it: such a refusal clears (classifyProviderError), and the task goes to the same
	// session again on the ladder. Within the refused request's fallback walk the pinned Oh My Pi
	// goes on to a model of another family where one is left; it cools no route for the refusal
	// itself and keeps nothing of it for any later request. A daemon before this one failed claims
	// under it and stored them as `provider_error` with claims.held_for beside it; migration
	// 20261205174728_release_cyber_policy_holds released them, and each reads back as failed under
	// CauseProviderError. The word stays in the API's closed set of causes (contract entry
	// 20261125174608, cyber-policy), which plugins of that contract read.
	CauseCyberPolicy FailureCause = "cyber_policy"
	// CauseAssignedHeadMoved: a reviewer's launch was refused because GitHub answers the pull
	// request its architect assigned at another head than the one assigned, past the bound of the
	// launch's wait for a new assignment (the daemon's readReviewBase), until the launch budget ran
	// out. failLaunch chooses it from the refusal's type (AssignedHeadMoved), never from its text,
	// and over any cause pending for the relaunch. It is the one failure an architect's assignment
	// of the head GitHub answers retries (internal/api's retryFailedReviewer). It arrived at
	// contract entry 20261213110235, review-assignment.
	CauseAssignedHeadMoved FailureCause = "assigned_head_moved"
	// CauseUnrecorded: the claim failed before the daemon recorded a cause. No live path writes
	// it; the migration that adds the column writes it for every stored failure whose sentence
	// does not say which event wrote it.
	CauseUnrecorded FailureCause = "unrecorded"
)

// FailureCauses is the closed set the constants above are, in the order they are declared: the
// roster of the set, which nothing in Go can read off the constants themselves. A cause added
// here with no word added to the `legion-api.ts` enum of the same set would make every strict
// plugin refuse the whole state body, so the two are pinned to each other through one file both
// suites read: `internal/api`'s TestFailureCausesGolden writes this list to
// `packages/contracts/fixtures/daemon-api/failure-causes.json`, and
// `packages/contracts/src/legion-api.test.ts` holds that file equal to `LEGION_FAILURE_CAUSES`.
// The roster itself is kept by hand beside the constants: a constant added above and left out of
// this list fails no test, so add every new cause here as well. What the fixture ties is this
// list to the enum, so a word added to one of those two alone fails one of the suites.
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

// LaunchHeldForFailures is whether a launch of c raised now would be held for its failed launches
// (launchFailuresFull), so that it takes no turn of the wake pacing: the boot reads it before it
// hands the unfinished launches and the recorded deaths it raises their places in the pacing
// (internal/daemon's placeRelaunches), since a place joined for a held launch spends a turn that
// leaving it does not give back. The claim's machine then holds the launch with no place, as it
// holds every other (waitOutLaunchFailures). charging is whether the launch raised will charge one
// launch failure first, at now: the boot's replay of a recorded death whose charge no raise made
// yet (deathLaunchFailureCharged). Read so, a death whose charge fills the hour is held, and one
// whose outcome the policy charges nothing (Charges) is given no place and joins the pacing at its
// own gate, which costs it only its place in line.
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

// Readmission is a person's re-admission of an issue, a move of it back to todo
// (record.Readmission): the issue, a tree's root or a child, and the sequence of that move in the
// issue's Dispatch event log, which Dispatch numbers per issue from 1, so a later move of an issue
// has a higher sequence than every earlier one. A start the re-admission produces carries it — the
// root's promotion and the return of its tree's members, the first phase of the re-admitted issue,
// and each start a person's todo on a held root makes, on its fact or on the later fact a wait of
// its start ends on (record.SuperviseRequest.Readmission) — and the claim the start reaches starts
// the hour of its failed launches over once for it (takeReadmission).
// The zero value is none.
type Readmission struct {
	Issue string
	Seq   int64
}

// Readmissions is what a claim remembers of the re-admissions it took (Claim.Readmissions): the
// sequence of the newest one of each issue, by the issue's key. A claim's starts carry the
// re-admissions of its own issue and of the root of its tree, which a member's return carries, so it
// holds at most those, and a tree it is carried into adds its root's. nil holds none. A value is
// never written in place, since the copies of a claim the machine hands out share it (With).
type Readmissions map[string]int64

// Took says whether the claim took r already, or a newer re-admission of r's issue, which r is
// older than: each re-admission resets a claim once, and one older than a reset the claim took is
// past already, whatever other issue's re-admission came between.
func (t Readmissions) Took(r Readmission) bool {
	taken, ok := t[r.Issue]
	return ok && r.Seq <= taken
}

// With is t with r taken as its issue's newest, a map of its own.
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

// TakeReadmission takes r, the person's re-admission a start carries, at the claim that start
// reaches, whatever the start's decision did (internal/daemon's outbox runs it once that decision
// is made). A claim running a process, or launching one outside a hold, is brought back by no
// decision, and a decision its source, its work or its admission refused takes nothing at its
// admission (takeReadmission): each takes r here, so a re-admission resets the hour of a claim's
// failed launches when its first start reaches the claim, and the failures counted after that
// stand. A later start of the same generation names the same re-admission — the workflow's revive
// of a failed architect and its restart of a failed owner name the one that opened the issue's
// generation (workflow's childArchitectStart) — and finds it taken. A start that names none, or a
// re-admission the claim took, leaves the claim as it stands and writes nothing. Where the
// claim's launch is held for its failed launches, the hold ends with the window
// (endLaunchFailureHold). It is a locked section of its own and ends in unlock.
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

// ForgetLaunchFailures empties the claim's window of failed launches (Claim.LaunchFailureTimes)
// for a retry asked outside the workflow that reaches the machine as the workflow's own: the API's
// retry of a failed or retired phase worker by a person or the controller starts the issue's phase
// again (internal/api's retryStart), and an architect's assignment of a review retries its failed
// reviewer (internal/api's reviewAssign); each reaches the claim as a RequestRetry, which leaves
// the window, so without this the retry asked would wait out the hour of the claim's failed
// launches. The caller runs it before the retry, so the start finds the window empty whenever it
// comes. by is who asked, the source of a person's or the controller's retry or the architect's
// claim, which the line names.
//
// A claim that counts no failed launch is left as it stands and written nowhere. Where the
// workflow's retry has held the claim's launch for the window since the caller read the claim
// failed (waitOutLaunchFailures), the hold ends with the window (endLaunchFailureHold). It is a
// locked section of its own and ends in unlock, as Retree is.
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
