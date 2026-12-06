package supervise

import (
	"context"
	"fmt"
	"slices"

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
//     would have (dropOutlivedRelaunch).
//   - Deaths: processes that died after their agent was ready with work outstanding — a pending
//     task, or a turn the agent had begun and not ended, whether or not a task was behind it
//     (chargeDeath). The relaunch reaches ready again whatever killed the last process, so ready
//     cannot bound these; an agent that dies in its turn each time it is woken would otherwise be
//     relaunched for ever. The count ends with the work it was charged against: the task's retire
//     (retirePending) or a turn that ends normally (turnEnded), either of which says the agent got
//     through what it was doing. A death with no turn open and nothing pending is not counted: a
//     parked agent — idle, holding no task — that the environment kills now and then is relaunched
//     however often it happens. Bounded by the launch failure limit.
//   - PromptFailures: acknowledged prompts that started no turn within the wait for it and drew no
//     answer (noTurn): the agent's silence. A prompt that failed with an answer is charged
//     nothing, because an agent that answers is live and a live worker is not stopped for prompt
//     failures: the agent refusing it, before or after its acknowledgement, or running no turn
//     for it; the shim refusing to adopt the working copy ahead of it; the busy answer of Oh My Pi
//     or of the Claude Code bridge. So is a prompt lost to the transport or not sent for want of a
//     connection. Each is re-queued. The sites that handle an answer ask no charge of it, whatever
//     outcome it carries, a refusal with no code among them; which events charge this budget where
//     it is asked, and the other two, is one policy's (Charges, outcome.go). Reset by a started
//     turn and by an answer (answeredLive), so a run of charges that stops the claim is one in
//     which its agent took no turn and answered nothing.
//   - PromptRetires: processes retired because PromptFailures ran out. Reset by a started turn
//     only, never by an answer and never by the relaunch itself, so the limit bounds the
//     retirements of a claim whose silent runs an answer now and then interrupts, as it bounds
//     those of a claim that keeps acknowledging and never turning.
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

// spentAt is whether count has reached limit, a limit of 0 being none.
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
// code separately to identify a policy hold (classifyProviderError).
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
	// CauseCyberPolicy: OpenAI refused the session's content for cyber policy, or Oh My Pi held a
	// request after such a refusal (Oh My Pi's class `cyber_policy`). No live path writes it: such
	// a refusal clears (classifyProviderError), since the turn goes on in the same session on the
	// next model of the chain and only the refused model's cooldown, which no prompt ends, decides
	// when the session goes back to it. A daemon before this one failed claims under it and stored
	// them as `provider_error` with claims.held_for beside it; migration
	// 20261205174728_release_cyber_policy_holds released them, and each reads back as failed under
	// CauseProviderError. The word stays in the API's closed set of causes (contract entry
	// 20261125174608, cyber-policy), which plugins of that contract read.
	CauseCyberPolicy FailureCause = "cyber_policy"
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
	CauseUnrecorded,
}

// relaunchAfterFailure relaunches the same session after a process that did not survive, once its
// turn in the wake pacing has come (reserveWake). Whether o charges is the policy's (Charges).
// Where it does, one launch failure is counted (chargeLaunch) and the relaunch waits the backoff
// for the failures charged so far (backOff), or the claim fails when the budget is spent. Where it
// does not, nothing is counted and no backoff is waited (Charges says which ends those are): the
// backoff spaces out the failures charged against the claim, and this end is none of them. That
// relaunch is launch itself, on the caller's turn (launchAfter), with the one lifecycle check and
// the retry every launch has. A death is charged once however often its relaunch is raised
// (deathLaunchFailureCharged).
//
// A relaunch the tree lifecycle refuses (its cleanup reserved) is checked before the charge, so
// it costs none; one whose process is already stopped is relaunchRefused's. That check is a guard
// of this site's and no outcome question: it asks whether the tree may launch at all, which no
// event of the claim's answers. The retry relaunchRefused arms restores the machine's
// stale-plugin intent (retryHolding), so the kind that retry is recorded under is read off that
// same intent here (pluginIntent.waitsUnder, relaunchLater). No such intent is on the machine on
// this path today, since a relaunch after a failure is no relaunch of the stale-plugin lane, so
// the kind is the launch kind; it is read off the intent rather than written as the launch kind so
// that the two cannot drift apart.
//
// o is what failed the process this relaunch replaces, from the caller that saw it. Where the
// policy charges o, the cause derived from it (failureCause) is recorded on the claim before the
// charge: it is what the claim fails under when this budget runs out, and what a launch the
// runtime refuses on the way fails under too (launchTries, Claim.PendingCause). An outcome the
// policy charges nothing records no cause and leaves the one pending as it was: it fails nothing
// itself, so it has no word for the claim to fail under. The retry of a relaunch the lifecycle
// check refused carries the same outcome, which is why it is handed over in a closure rather than
// as the method value.
//
// ending is why the process the claim still records is let go, in the daemon's words, which the
// launch records with what that process ended (launch, letGo); noEnd where the caller let it go
// already (registrationDeadline), and the boot's replay of a decided death, whose let-go records
// nothing (relaunchRecordedDeath, recordEnd). It is the record's words and no outcome: what the
// policy reads is o alone.
//
// place is the place the caller already took for this relaunch in the wake pacing, as launchAfter
// takes it, and nil for every caller but the boot's replay of a recorded death
// (RecordedDeath.Place). The retry of a refused relaunch passes nil: it is raised anew, so it
// takes a place afresh.
func (m *Machine) relaunchAfterFailure(ctx context.Context, o runtime.Outcome, ending string, place *wakepace.Place) error {
	if !Charges(o) {
		return m.launchAfter(ctx, false, false, false, place, ending)
	}
	if err := m.checkLaunch(ctx); err != nil {
		return m.relaunchRefused(ctx, m.pluginRelaunch.waitsUnder(), func(ctx context.Context) error {
			return m.relaunchAfterFailure(ctx, o, ending, nil)
		}, err)
	}
	if failed, err := m.chargeRelaunch(ctx, o); failed {
		return err
	}
	return m.launchAfter(ctx, true, false, false, place, ending)
}

// chargeRelaunch counts o, an outcome the policy charges (Charges), against the launch budget,
// recording its cause on the claim (Claim.PendingCause), and fails the claim where that count spends
// the budget. It answers whether it failed the claim, and the failure's error. It is
// relaunchAfterFailure's count, and the whole of a registration deadline's whose count spends the
// budget: that deadline ends its process rather than replacing it, so no lifecycle check stands
// between its own check and the failure (registrationDeadline).
func (m *Machine) chargeRelaunch(ctx context.Context, o runtime.Outcome) (bool, error) {
	cause := failureCause(o)
	// Whether the count spends the budget is read before the count is made, by the one rule the
	// registration deadline reads too (relaunchSpends). A death an earlier raise of this relaunch
	// charged is in the count already: this raise counts nothing, and fails the claim only where
	// that count spent the budget.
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

// deathLaunchFailureCharged is whether cause is a death whose launch failure an earlier raise of
// the same relaunch has already charged. A death's relaunch is raised as often as that one death
// is: by the report that decided it (died), by the sweep's next report of the same death, where
// the lifecycle check refused the relaunch before (relaunchRefused keeps such a claim over its
// dead process and arms no retry), and by the boot's replay of the death after a restart
// (relaunchRecordedDeath). A report read as from outside the pod is one of those reports: the
// first judgement of a process stands, so judge sends such a report over a death died judged to
// died (judgedDeath). The first of them that passes the lifecycle check charges the launch
// failure, and the others charge none. What says the charge was made is the cause it records
// (Claim.PendingCause), over an end the claim holds decided (Claim.DeathCharged): died clears
// the cause in the decision that charges the death, and the charge sets it to died in the same
// claim write as the count. So a write the claim makes while the relaunch waits — a task a start
// queues meanwhile — stores the two together, and a restart reads either both or neither.
func (m *Machine) deathLaunchFailureCharged(cause FailureCause) bool {
	return cause == CauseDied && m.claim.DeathCharged && m.claim.PendingCause == CauseDied
}

// chargeLaunch counts one launch failure where the policy charges o (Charges), and reports whether
// the launch budget is spent. It is the count both launch-budget sites make: a process that did not
// survive (relaunchAfterFailure) and a launch the runtime refused (launchTries, which retries in
// its own loop rather than relaunching).
func (m *Machine) chargeLaunch(o runtime.Outcome) bool {
	if !Charges(o) {
		return false
	}
	m.claim.Budgets.LaunchFailures++
	return m.launchBudgetSpent()
}

func (m *Machine) launchBudgetSpent() bool {
	return m.launchBudgetSpentAt(m.claim.Budgets.LaunchFailures)
}

// launchBudgetSpentAt is whether a count of launch failures spends the launch budget.
func (m *Machine) launchBudgetSpentAt(failures int) bool {
	return failures >= m.deps.Limits.LaunchFailures
}

// relaunchSpends is whether the count of o after a failure (chargeRelaunch) spends the launch
// budget, and so fails the claim rather than relaunch it, read before anything of the count is
// made: it is the one rule of it, which chargeRelaunch reads before it counts. The registration
// deadline reads it before it stops anything: a deadline whose count fails the claim writes that
// failure before its process is stopped, as every failure does, and one that relaunches stops its
// process first, the relaunch's claim write being its record (registrationDeadline,
// suspendProcess).
func (m *Machine) relaunchSpends(o runtime.Outcome) bool {
	if !Charges(o) {
		return false
	}
	if m.deathLaunchFailureCharged(failureCause(o)) {
		return m.launchBudgetSpent()
	}
	return m.launchBudgetSpentAt(m.claim.Budgets.LaunchFailures + 1)
}

// chargeDeath counts a process that died after its agent was ready with work outstanding, and
// reports whether those deaths have reached the limit. Whether the death charges is the policy's
// (Charges, asked of o); whether there is anything to charge it against is this function's guard,
// which is no outcome question: a claim not yet ready owes nothing a death could
// cost, and neither does one with no work outstanding. Work is outstanding when the claim holds a
// task, and also when a turn of the agent's was open at the death — the claim's last turn started
// and has not ended — since a turn an Envoy message began does the issue's work with no task
// behind it, and a root architect killed six times inside its turns was relaunched for ever
// because each death found nothing pending. A death with no turn open and nothing pending is a
// parked agent the environment killed, which is not counted however often it happens.
//
// The daemon's own delivery of a relaunch's record is no task (HoldsTask): it is the sentence of
// what the last let-go ended, which a parked agent is given at every ready that finds it holding
// nothing, so a parked agent killed again before it read it holds that and nothing else, and its
// death is not counted either.
//
// The death ends the turn it interrupted (Claim.LastTurnEnd), as the controller keeper's end of a
// turn open past its bound does (endTurnPastBound) and a compaction's start does for a turn whose
// end was never dated (compactStart): a turn whose agent died would otherwise stay open until one
// of those, and every later death of the relaunched agent — idle, with nothing pending — would be
// charged against it, failing a claim that is doing nothing wrong. Each death after this one is
// judged on the turn it finds, as the first was.
func (m *Machine) chargeDeath(o runtime.Outcome) bool {
	if slices.Contains(unready, m.claim.State) {
		return false
	}
	open := m.turnOpen()
	task := HoldsTask(m.claim.Pending)
	if !task && !open {
		return false
	}
	// This is the death budget's only question of the policy. died asks it of the outcome its end
	// names (endOutcome), so an end the policy charges nothing costs no death whatever state the
	// claim is in, and a change to Charges decides this budget as it decides every other.
	// TestTheDeathBudgetChargesWhatTheOutcomePolicySays holds it.
	if !Charges(o) {
		return false
	}
	m.claim.Budgets.Deaths++
	m.claim.LastTurnEnd = m.deps.Clock.Now()
	m.log.Warn("supervise: the agent died with work outstanding", "outcome", string(o), "deaths", m.claim.Budgets.Deaths,
		"limit", m.deps.Limits.LaunchFailures, "pending", pendingID(m.claim.Pending), "turnOpen", open)
	return m.claim.Budgets.Deaths >= m.deps.Limits.LaunchFailures
}

// turnOpen is whether the agent began a turn it has not ended: the claim is working, which is the
// state a turn's start puts it in and its end takes it out of, or the claim's recorded turn times
// say so. Both are persisted, so the answer survives the restart that rebuilt the machine, and
// the times answer for a claim whose state has already moved on.
func (m *Machine) turnOpen() bool {
	_, open := m.claim.OpenTurn()
	return m.claim.State == StateWorking || open
}

// chargePrompt counts one silent prompt failure where the policy charges o (Charges), and charges
// nothing where it does not. It has two callers: the wait for an acknowledged prompt's turn
// running out with no answer (noTurn, through promptFailed), whose OutcomeNoTurnStarted, the
// agent's silence, is the one outcome that charges, and a turn a provider error ended
// (providerErrorTurnEnded), whose OutcomeProviderError the policy waives. No site that handles
// the far side's answer to a prompt asks it anything, whatever outcome the answer carries
// (Budgets). At the limit the process is retired — suspended, the session kept — and the same
// session relaunched, or, once retirements run out too, the claim fails with its prompt count
// left at the limit, under the prompt budget's own word: what ran out is the retirements,
// whichever event spent the last of them (CausePromptRetiresExhausted).
//
// Three guards here are not outcome questions, and stay this function's. A
// relaunch the tree lifecycle refuses is checked before the suspension so the process is kept
// (checkLaunch): it asks whether the tree may launch at all. A retirement while an operator's
// suspension is held is that suspension's stop instead, charged nothing (suspendHeld): the
// operator decided what becomes of the process. And the last retirement fails the claim (fail)
// rather than relaunching it, which is the budget running out, not an event's charge. A retirement
// that relaunches and whose suspension fails charges nothing: the next failure reaches the limit
// again and tries the retirement again. The last retirement writes the claim failed first, and a
// stop the runtime then refuses is logged at Error (stopRefusedLine) and sets stopUnconfirmed: the
// claim stays failed, and nothing tries the stop again (stopRecorded).
//
// The retirement's stop is where the process is let go, so that is where what it ended is
// recorded, under the retirement's own cause (endRetired, letGo). A retirement that relaunches
// stops its process first and relaunches it in the same decision, the relaunch's claim write being
// its record, whichever write that is (suspendProcess): the revocation of the process's capability
// and the stop of its session's registration follow that write once it lands or fails owed, and a
// write the store refuses makes neither. The launch that follows lets nothing go. The last
// retirement ends the process rather than replacing it, so it stops nothing first: it records the
// retirement's end and fails the claim over its live process, the failure written before that
// process is stopped (fail), so a failure the store refuses stops nothing.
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
	// A silent charge can meet a held suspension: a compaction leaves the wait for an
	// acknowledged prompt's turn armed (compactStart), a suspension that arrives under it is held
	// (holdSuspension), and where the runtime refuses that hold's stop at the compaction's end the
	// claim is given back ready or idle with the hold kept and the wait still armed (compactEnded),
	// so the wait's end charges the prompt with the hold standing (noTurn). A retirement there
	// would let the process go and drop the hold with it (letGo), relaunching a claim its
	// suspension was to stop.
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

// answeredLive is the far side's answer to a prompt that reached no turn: the shim refused the
// adoption ahead of it or the start of the working copy at the issue's branch, or the agent refused
// it or ran no turn for it, busy or not. The answer says the agent is live, so it is charged
// nothing whatever outcome it carries — a refusal with no code (runtime.OutcomeUnrecognised) among
// them, which the policy would charge were it asked (Charges), and no answer site asks it — and it
// ends the run of silent charges the claim holds (Budgets). It leaves the retirements earlier runs
// cost, which only a started turn clears. The task waits for the next sweep, hello, turn end or
// ready, as every retry does.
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

// answeredFailure is a send of the pending task that the far side answered with a failure and
// no turn: the shim refused to adopt the working copy ahead of it or to start it at the issue's
// branch, or the agent refused it, before or after its acknowledgement, or ran no turn for it. It
// is charged nothing and ends the run of silent charges (answeredLive). It is counted all the
// same, per pending task: when the count reaches the prompt-failure limit the issue's architect is
// told that the task keeps failing while its worker is kept (Deps.PromptAnswersReached), the
// escalation that stands in for a retirement and a failed claim. The count is of the task's
// answered failures since it was queued or a turn last took it (confirmCarrying), and nothing else
// resets it: a busy answer, a transport loss, an identity failure, a mark of the start at the
// branch the store could not read or write, or a silent charge between two of them leaves it as
// it is. A new task, or a turn that takes this one, starts the count again, so a task can be told
// of again after a turn; so does a daemon restart, since the count is memory only. why is the far
// side's text as the store keeps it.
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

// tellPromptAnswers tells the issue's architect, through the daemon, that p's sends keep failing
// with an answer, naming the claim, the task and the last answer.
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
