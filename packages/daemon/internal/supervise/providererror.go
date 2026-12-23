package supervise

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A turn that took its task and ended in a provider error, or with no answer of a model, does not
// retire that task. It is still owed, so it is published to the same session after a bounded
// delay, with no attempt limit.
//
// Two bounds and one count make that up, and this file holds all three.
const (
	// promptRetryFirst and promptRetryMax bound the ladder: 30 seconds before the first re-send,
	// doubling to at most 10 minutes (promptRetryDelay). internal/backoff is not it — it draws
	// from [step/2, step] and caps at 32 times its base, which this ladder's exactness forbids.
	promptRetryFirst = 30 * time.Second
	promptRetryMax   = 10 * time.Minute
	// providerErrorRunTold is the run of provider-error turns at which the run is handed, once, to
	// Deps.ProviderErrorRunReached. There is no hold and no attempt limit behind it: a chain's
	// bottom refusing deterministically costs one request every promptRetryMax.
	providerErrorRunTold = 6
)

// This code arrives in a refused turn's report (RequestTurnOutcome.Code). Oh My Pi declares it on
// RpcPromptError.code (packages/coding-agent/src/modes/rpc/rpc-types.ts of
// cybermonklabs/oh-my-pi at the pinned tag); pi-legion classifies a refused turn with the host's
// own `isCyberPolicyRefusal`, the classifier that sets that code (packages/pi-legion/src/turn-outcome.ts).
const (
	// codeCyberPolicy is OpenAI refusing the session's content for cybersecurity risk. Oh My Pi
	// sends it with retryable false and with whatever status a gateway relayed the refusal under, a
	// 503 or a 400 among them. It clears, as every model failure Oh My Pi falls back from does: the
	// refusal ends the request it answers, and that request's fallback walk goes on in the same
	// session to a model of another family in its chain, where one is left, passing over every
	// OpenAI model and every chat model whose family the catalog cannot tell; where none is left,
	// the turn ends refused. Oh My Pi cools no route for the refusal and keeps nothing of it for any
	// later request (RefusalWalk in packages/ai/src/refusal-walk.ts of cybermonklabs/oh-my-pi at the
	// pinned tag).
	// So it goes on the ladder whatever its status (classifyProviderError), and the cause names it, so the
	// notice at providerErrorRunTold says which refusal the run is made of.
	//
	// A daemon before this one failed the claim under CauseCyberPolicy instead and held it for a
	// decision. Migration 20261205174728_release_cyber_policy_holds released every claim so held:
	// each is a claim failed under CauseProviderError, as the column already said, retried as any
	// other.
	codeCyberPolicy = fault.CyberPolicy
)

// promptRetryDelay is the wait before the attempt-th send of a task a provider error took back,
// from attempt 1: 30 s, 60 s, 120 s, 240 s, 480 s, and 10 minutes from the sixth send on. There
// is no jitter — the ladder is one claim's own, not a herd's — and no attempt limit, so it
// flattens at the top rather than ending.
//
// The shift is clamped before it is taken, as internal/backoff clamps its own: five doublings of
// 30 seconds is already 16 minutes, past the cap, and a shift any wider than that leaves int64
// and comes back a negative wait, which arms the timer to fire at once and sends the task with no
// wait at all.
func promptRetryDelay(attempt int) time.Duration {
	return min(promptRetryFirst<<min(max(attempt-1, 0), 5), promptRetryMax)
}

// unpromptedTurnEnded judges a refused turn from its turn-outcome report (turnOutcome), whatever
// input started it — a task's Envoy card, a phase reminder the plugin sent, another Envoy message,
// a background job's result: the daemon sends no prompt, so the plugin reports every turn as one
// that ran none. It counts the turn in the claim's run of provider-error turns
// (providerErrorTurnEnded); a clean report ends that run in turnOutcome. A task the turn took is
// not this report's to keep: the worker stream says which run took it and whether that run's last
// answer failed, and that keeps it and publishes it again after the ladder's wait (taskErrored).
// So a refusal that can clear, or whose report carries no status, is counted and written down and
// nothing more here, and the notice at providerErrorRunTold says so. The cause is built from the status and the
// class the report carries (Code, pi-legion's reading of the refusal with the host's own
// classifier), so a cyber-policy refusal is named here and fails nothing, and the notice names no
// model, since a report carries none. Whether the report failed
// the claim is what the turn-outcome answer says (Machine.turnOutcomeFailed, HandleTurnOutcome).
//
// A refusal whose report reaches the daemon after the clean report of a later turn
// (cleanTurnAfter) is in no run the claim counts: the producer numbers a turn before it classes a
// refusal (packages/pi-legion/src/turn-outcome.ts), so the next turn's clean report can arrive
// first, and the run that refusal was part of ended at that clean turn. Such a refusal adds nothing
// to ProviderErrorRun and tells nothing (beforeCleanTurn), so it starts no run again that the clean
// report put back to zero, and a run already at providerErrorRunTold is not told twice. It is
// classified, logged, charged and written as any other, and one that cannot clear still fails the
// claim.
func (m *Machine) unpromptedTurnEnded(ctx context.Context, r RequestTurnOutcome) error {
	beforeClean := m.cleanTurnAfter(TurnOutcome{Generation: r.Generation, Sequence: r.Sequence})
	_, failed, err := m.providerErrorTurnEnded(ctx, providerErrorTurn{
		status: r.HTTPStatus, code: r.Code, beforeCleanTurn: beforeClean,
		line:  "supervise: a turn that ran no prompt of the daemon's ended in a provider error",
		attrs: []any{"generation", r.Generation, "sequence", r.Sequence, "code", r.Code},
		turn:  "a turn this claim's agent ran",
		next: "a task the last of them took goes to the agent again after the ladder's wait; " +
			"nothing else is sent again for it",
	})
	m.turnOutcomeFailed = failed
	if err != nil || failed {
		return err
	}
	return m.persist(ctx)
}

// providerErrorTurn is one turn that ended in a provider error, as providerErrorTurnEnded counts
// it: the status, Oh My Pi's class of the failure and the model the error named (each zero where
// it named none), the warning line's message and its own attributes, the failure sentence's words
// for the turn, the notice's words for what the daemon does now, what runs before a failure, if
// anything, and whether the turn ran before a clean turn whose report has already arrived, which
// keeps it out of the run (unpromptedTurnEnded). A turn-outcome report carries the
// class only for a cyber-policy refusal.
type providerErrorTurn struct {
	status          int
	code            string
	model           string
	line            string
	attrs           []any
	turn            string
	next            string
	before          func(context.Context) error
	beforeCleanTurn bool
}

// providerErrorTurnEnded is what every turn that ended in a provider error does, whatever ran it
// (unpromptedTurnEnded), so that every such turn makes the claim's one run: the error
// classified once from the status and the class alone (classifyProviderError), one more turn in
// the run and the notice at providerErrorRunTold (tellOfProviderErrors), both skipped for a turn
// that ran before a clean turn whose report has arrived (t.beforeCleanTurn), the warning line,
// then t.before, then the charge of runtime.OutcomeProviderError, which the one policy waives for
// both kinds (chargePrompt, Charges), and, for an error that cannot clear, the claim's failure
// under the word that classification gives; the workflow decides how to handle that failure. It
// answers the cause, and whether it failed the claim; what a turn whose error can clear does next
// is its caller's.
func (m *Machine) providerErrorTurnEnded(ctx context.Context, t providerErrorTurn) (string, bool, error) {
	class := classifyProviderError(t.status, t.code)
	if !t.beforeCleanTurn {
		m.claim.ProviderErrorRun++
		m.tellOfProviderErrors(t.model, class.cause, t.next)
	}
	m.log.Warn(t.line, append(t.attrs, "httpStatus", t.status, "model", t.model, "providerErrorRun", m.claim.ProviderErrorRun)...)
	if t.before != nil {
		if err := t.before(ctx); err != nil {
			return class.cause, false, err
		}
	}
	// The site names the outcome and the policy charges it nothing (Charges): what bounds a run
	// of these turns, whatever input started them, is the claim's own count above, never the
	// prompt budget.
	if err := m.chargePrompt(ctx, runtime.OutcomeProviderError); err != nil {
		return class.cause, false, err
	}
	if class.fails == "" {
		return class.cause, false, nil
	}
	return class.cause, true, m.fail(ctx, class.fails, "a provider error that cannot clear ended "+t.turn+": "+class.cause)
}

// providerErrorRunOver puts the claim's run of provider-error turns back to zero for a turn that
// ended with none, whatever ran it (turnOutcome), and logs line with
// attrs and the run that ended. It answers whether the run moved, which is whether the claim owes
// a write for it.
func (m *Machine) providerErrorRunOver(line string, attrs ...any) bool {
	if m.claim.ProviderErrorRun == 0 {
		return false
	}
	m.log.Info(line, append(attrs, "providerErrorRun", m.claim.ProviderErrorRun)...)
	m.claim.ProviderErrorRun = 0
	return true
}

// providerErrorClass is one provider error as classifyProviderError decides it: cause, the words
// that name what ended the turn, and fails, the word the claim fails under for an error that
// cannot clear, so that the claim fails, the workflow decides how to handle that failure, and the
// ladder sends nothing again, and "" for one that can.
type providerErrorClass struct {
	cause string
	fails FailureCause
}

// classifyProviderError maps the turn policy's class to a claim failure and
// keeps its cause text for the claim's failure, the task sent again and the notice. Every
// transient turn counts toward the run whose sixth turn tells the controller.
//
// A cyber-policy refusal (codeCyberPolicy) is transient whatever its status, a
// 400 among them: Oh My Pi goes on with the refused turn on a model of its
// chain that cannot be OpenAI's, where it holds one, and cools no route for it.
// It is named by its class, so a run of them tells the controller which refusal
// it is made of.
func classifyProviderError(status int, code string) providerErrorClass {
	f := fault.ProviderTurn(status, code, nil)
	class := providerErrorClass{cause: f.Err.Error()}
	if f.Class == fault.Permanent {
		class.fails = failureCause(runtime.OutcomeProviderError)
	}
	return class
}

// providerErrorClears keeps the task on the claim and arms the next step of the ladder for it:
// the delivery counts one more send, carries the sentence the task sent again opens with
// (Delivery.ProviderErrorNote), and is written with the claim's run of provider-error turns in
// one transaction, through the machine's own write (putClaimAndDelivery) under its deadline. Both
// rows changed in memory first, so a failure the rule owes leaves the claim write owed and the
// delivery unsaved (claimWriteFailed, saved), and the repair writes both. Its timer's firing is
// what sends it (promptRetryDue); until then sendPending holds it, and a newer task queued
// meanwhile replaces it rather than waiting behind it (queue).
func (m *Machine) providerErrorClears(ctx context.Context, cause string) error {
	p := m.claim.Pending
	p.ProviderErrorRetries++
	p.ProviderErrorNote = providerErrorTask(cause)
	written := m.putClaimAndDelivery(ctx, m.stored(), *p)
	m.recorded(ctx, written)
	err := m.saved(m.claimWriteFailed("PutClaimAndDelivery", written))
	if err != nil && m.refusal != nil {
		return err
	}
	after := promptRetryDelay(p.ProviderErrorRetries)
	m.arm(TimerPromptRetry, after, p.ID)
	m.log.Info("supervise: this provider error can clear; the task goes to the same session again after a wait",
		"delivery", p.ID, "attempt", p.ProviderErrorRetries, "wait", after, "cause", cause)
	return err
}

// promptRetryDue is the ladder's wait over: the task is published to the same session again.
// What sendPending holds or drops rather than sends, it holds or drops here as well.
func promptRetryDue(m *Machine, ctx context.Context, _ Event) error {
	m.log.Info("supervise: the wait after a provider error is over; the task goes again",
		"delivery", pendingID(m.claim.Pending))
	return m.sendPending(ctx)
}

// providerErrorTask is the sentence a task taken back by a provider error is sent behind, as the
// relaunch's sentence is the one a task taken back from a turn its process could not finish is
// sent behind (relaunchSentence, interruptedTask). Another agent reads it, so it follows
// ASD-STE100: one instruction per sentence, and active voice.
func providerErrorTask(cause string) string {
	return "Your previous turn on this task stopped because of " + cause + ". Your work did not cause it. " +
		"The daemon sends you the task again. Read what that turn already did in your workspace and on the " +
		"issue's branch. Then continue the task."
}

// tellOfProviderErrors hands the claim's run of provider-error turns to
// Deps.ProviderErrorRunReached, once, when it reaches providerErrorRunTold. The run goes on past
// it, and another notice can go only after the run is back at zero (Claim.ProviderErrorRun says
// what puts it there). Who is told is that callback's to decide (internal/daemon's
// providerErrorRunReached). It is a notice rather than a hold, and it ends no run: R2 forbids an
// attempt limit. model is the model the failed request went to, and is empty when the error named
// none. next is what the daemon does about the turn that reached the count, in the caller's words:
// a task the last turn took goes to the agent again after the ladder's wait (taskErrored), and
// nothing else is sent again (providerErrorTurnEnded).
//
// The notice reports the decision's result, the run's count, so it waits for the claim write that
// records that count (awaitRecord, afterRecord.told): it goes once that write lands or fails owed
// (tellProviderErrorRun), and a write the store refuses drops it. The claim is then built again
// over the row, whose run is one turn short of the count, so the next such turn reaches the count
// again and tells the run once.
func (m *Machine) tellOfProviderErrors(model, cause, next string) {
	if m.claim.ProviderErrorRun != providerErrorRunTold || m.deps.ProviderErrorRunReached == nil {
		return
	}
	on := ""
	if model != "" {
		on = " on " + model
	}
	reason := fmt.Sprintf("%d turns in a row%s ended in %s; %s", m.claim.ProviderErrorRun, on, cause, next)
	m.awaitRecord(afterRecord{told: &providerErrorNotice{claim: m.current(), model: model, reason: reason}})
}

// providerErrorNotice is the notice of a run of provider-error turns that reached
// providerErrorRunTold, held for the claim write that records the run's count (afterRecord.told):
// the claim as the turn that reached the count left it, the model the failed request went to, and
// the reason whoever is told is given (tellOfProviderErrors).
type providerErrorNotice struct {
	claim         Claim
	model, reason string
}

// tellProviderErrorRun hands n to Deps.ProviderErrorRunReached, now that the claim write that
// records the run's count has landed or failed owed (act).
func (m *Machine) tellProviderErrorRun(n providerErrorNotice) {
	if m.deps.ProviderErrorRunReached == nil {
		return
	}
	m.log.Warn("supervise: a run of turns that ended in a provider error; it is handed to ProviderErrorRunReached",
		"providerErrorRun", n.claim.ProviderErrorRun, "model", n.model, "reason", n.reason)
	m.deps.ProviderErrorRunReached(n.claim, n.reason)
}

// waitsForProviderError is whether the ladder's wait is armed for the delivery of this id.
// sendPending holds such a task until its timer fires; a task no wait names goes at once.
func (m *Machine) waitsForProviderError(delivery string) bool {
	a, armed := m.timers[TimerPromptRetry]
	return armed && a.deliveryID == delivery
}

// replaceable is whether a newer task takes this pending task's place rather than waiting behind
// it (queue). Two deliveries answer true. One is the task the ladder's wait stands for
// (waitsForProviderError), which the claim owes with nothing working it and with a wait that
// the next provider error only makes longer. R2 has a newer task replace it. The other is the
// daemon's own delivery of a relaunch's record (relaunchTask, queueRelaunch) while no publication
// of it stands (publicationStands): it holds no work of the claim's, only the record's sentence,
// which the newer task carries in front of itself while the record is untold (Delivery.message).
// Once it is published, the agent may take its card at its next step, and the newer task waits
// for it as for any task's.
//
// Every other untaken task waits for its turn, the task a provider error took back on a claim
// the operator stopped among them: the ladder's wait went with the claim's timers (letGo), and
// the claim still owes that task, so the phase's restart task waits behind it until the turn
// the retry's fresh session takes on it retires it (R3, scripts/e2e/provider-error-retry.sh
// step 5). An update round's ask is never the newer task here: the daemon publishes it to the
// role's Envoy topic (internal/daemon's openPodUpdate) and queues no task for it. A task whose
// publish is in flight is never replaced either. A task a turn took is no question for this: queue
// retires it and has the newer task name it (Delivery.Replaces).
//
// The mark ends at the send it allows, so it does not outlive it: the timer that fires the
// ladder's wait is deleted before its action runs (machine.go's Handle). Without that, the
// window between the task's publish and the agent's take of its card would answer true — the
// send is over, the task is not taken yet — so a newer task would take the place of a task already
// in the agent's session: the take of that card would name a publication the claim holds no more,
// and settle nothing, with the outbox row that gave the task already recorded as delivered. The
// relaunch's delivery is held to the same rule by its publication, which stands until its card is
// taken or the bound for its take runs out (publicationStands).
func (m *Machine) replaceable(p *Delivery) bool {
	if !p.ConfirmedAt.IsZero() || m.send != nil {
		return false
	}
	return m.waitsForProviderError(p.ID) || (relaunchTask(p.ID) && !m.publicationStands(p))
}

// replaceOwedTask has a newer task take the place of a pending delivery a newer task replaces
// (replaceable) — the task a provider error took back, or the daemon's own unprompted delivery of
// a relaunch's record — and reports whether it did. Both places a newer task arrives at a claim
// that holds one run it: the task queue is given (queue), and the operator's task that runs a
// launch the pacing parked (runParkedLaunchNow). A pending task no newer one replaces is replaced
// by neither, and each caller answers that its own way, so this reports it rather than deciding
// it. The delivery it replaces is the one the claim holds (m.claim.Pending), which is the one
// either caller could mean, and a claim holding none replaces none.
//
// The replaced task's row ends as any other retirement ends it, and the question a restart armed
// for that task is answered in the same step (dropPending), so the task that takes its place is
// never taken for the running turn's.
//
// Nothing is logged here: what the two callers have to say of a replacement differs, so each
// writes its own line when this reports one.
func (m *Machine) replaceOwedTask(ctx context.Context) (bool, error) {
	pending := m.claim.Pending
	if pending == nil || !m.replaceable(pending) {
		return false, nil
	}
	if err := m.dropPending(ctx); err != nil {
		return false, err
	}
	return true, nil
}
