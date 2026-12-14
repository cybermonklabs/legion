package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// roleNameBound is how long after its claim's ready a launched session may still be without its
// role's Envoy name. A pane takes the name after its ready answers: at its first turn, or, when no
// turn comes, once the plugin's first-turn bound has passed, DEFAULT_CLAIM_FIRST_TURN_BOUND_MS, 30
// seconds (packages/pi-shared/src/claim-first-turn-bound.ts; the comment of ClaimSession,
// packages/pi-legion/src/claim-session.ts). So a publish the listener refuses because no session
// holds the role (notify.ErrNoHolder), or stores for a session other than the claim's
// (storedForAnotherSession, deliverHeld), while the claim has said it is ready and has started no
// turn since, is the name not taken yet rather than the role taking nothing: the row runs again at
// the end of this bound and does not climb its backoff (roleWaiting.awaitsName). From the bound
// on, even with no turn, a refusal is the role taking nothing, which climbs the backoff and is
// logged at Error after 30 minutes (roleWaiting.tookNothing).
const roleNameBound = 30 * time.Second

// waitLoggedAfter is how long a row waits for its role, or for an event of the daemon's own,
// before its wait is logged a second time: the one line above Info the wait writes between its
// start and its end (settle's logWait).
const waitLoggedAfter = 30 * time.Minute

// The lines of a wait (settle's logWait, and the ends of a wait: waitEnded, waitsEndedOnCommit):
// each run of a waiting row, at Info for the run that starts the wait and at Debug after it, the
// line settle writes for each run of a wait whose end the daemon does not record too, at its own
// levels; the 30-minute line of a role that said it was ready and took nothing, a fault nothing
// else shows, at Error; the 30-minute line of every other wait, at WARN; and the end of the wait,
// at Info, whether the row's run or a delete of the row ended it.
const (
	waitsLine           = "outbox row waits"
	roleTookNothingLine = "outbox row's role is ready and took nothing for 30 minutes"
	waitedLongLine      = "outbox row has waited 30 minutes"
	waitEndedLine       = "outbox row's wait ended"
)

// roleWaiting is the wait of a row that publishes to one role's topic, the controller's among
// them, and waits for that role to take it: what the row's run read of the role's claim and what
// its publish answered, which decide when the row runs again (roleWaitNext), what it waits for
// (record.OutboxWait.WaitFor) and how its wait is logged (logWait). Every executor of a kind that
// waits for its role (record.OutboxKind.WaitsForRole) returns one, through roleWait, for each
// failed publish that does not end its row in the executor (publishFailed), and controllerNotice
// for each wait of its read of the role's holder (controllerHolds), which publishes nothing, a
// failed read among them (holderReadFailed, through roleWaitAnswered). One such wait ends its row
// rather than wait: a publish the listener refused for the message itself (messageRefused). The
// gate's failure to read whether the claim holds its session (gateReadFailed) made no publish and
// is no wait: roleWait answers it as the run's failure.
type roleWaiting struct {
	// topic is the topic the row publishes to, and token the claim it is held to
	// (outbox.heldTopic): the claim the role topic names, the project's controller claim for the
	// controller's role topic under `controller: daemon` among them.
	topic string
	token claim.Token
	// held is whether topic is held to a claim of this daemon at all. It is false for the
	// controller's role topic under `controller: operator`, the operator's own controller's, which
	// no claim this daemon records can say is ready.
	held bool
	// view is the role's claim as the run read it (outbox.supervisedClaim), the zero view where
	// this daemon supervises none.
	view supervise.ClaimView
	// answer is the listener's last answer: this run's failed publish (publishFailed), its
	// refusal, its 5xx, or the failure to reach it or to read its answer; a held message's
	// publish it stored for a session other than the claim's (storedForAnotherSession); or a
	// controller notice's failed read of its role's holder (holderReadFailed), which published
	// nothing. It is nil where the listener took the publish or the run asked it nothing. The
	// gate's own refusal of a claim that records a session it does not hold (unheldSession)
	// published nothing, so it is no answer. launch is the claim's Generation when this run made the
	// one publish a not-ready launch or a non-release suspension allows (roleWaitGate), stored into
	// record.OutboxWait.WaitLaunch by roleWaitNext so a later run of the same launch publishes
	// nothing; 0 keeps the row's stored WaitLaunch as it is.
	answer error
	launch uint64
	// err is the wait itself, a wait.ErrWaiting, as the executor words it.
	err error
}

func (w roleWaiting) Error() string { return w.err.Error() }

func (w roleWaiting) Unwrap() error { return w.err }

// roleGate is what roleWaitGate decides before an executor of a kind that waits for its role
// (record.OutboxKind.WaitsForRole) publishes to its topic:
//   - view is the role's claim as this run read it (the zero view where this daemon supervises no
//     machine for it or topic is held to no claim of this daemon);
//   - ended is non-empty when the claim's state ends this row undelivered without publishing
//     (no machine for an ending kind, or a failed or retired claim for any kind that ends on one);
//   - wait is a roleWaiting when this run must publish nothing and wait instead (no machine for a
//     waiting kind, a failed or retired controller claim under `controller: daemon`, an
//     unregistered launch, a claim suspended before any launch, or a not-ready registered launch
//     or non-release suspension that this row has already published to in the claim's current
//     Generation).
//
// When ended is empty and wait is nil, the executor may publish.
type roleGate struct {
	view  supervise.ClaimView
	ended string
	wait  error
}

// endsWithoutClaim is whether kind ends undelivered (without publishing) when this daemon holds
// no supervising machine for its role's claim: notice (routed to a root architect with no
// machine), role_message (no pause holds a claim with no machine), and update_ask. Every other
// role-waiting kind waits for the owed start.
func endsWithoutClaim(kind record.OutboxKind) bool {
	return kind == record.OutboxKindNotice || kind == record.OutboxKindRoleMessage || kind == record.OutboxKindUpdateAsk
}

// publishesOncePerLaunch is whether a claim in view's state allows at most one publish of a row
// per Claim.Generation: a registered launch that has not said it is ready, or a claim suspended by
// any source other than the idle release (operator, controller, daemon, exit, unknown). A claim in
// such a state at Generation 0 has had no launch (supervise's writeTry raises the generation at
// each launch try), so no session of it can take a publish, and the gate allows none.
func publishesOncePerLaunch(view supervise.ClaimView) bool {
	return view.State == supervise.StateRegistered || (view.State == supervise.StateSuspended && !view.Released())
}

// roleWaitGate decides whether row, of a kind that waits for its role, may publish to topic at
// this run from the daemon's own claim record. Every executor calls it before publishing, after
// its own non-claim ends and waits (a notice's fence, a merge forward that no longer stands, a
// kept message's hour, a released role's deliveryWake, an update round check).
//
// By the claim's state:
//   - topic held to no claim of this daemon (`controller: operator`), or an outbox built without
//     a supervisor in a unit test: publish;
//   - no machine for the token: ending kinds (notice, role_message, update_ask) end undelivered
//     without publishing; the six waiting kinds wait (key claim:<token>);
//   - failed or retired: every kind but controller_notice ends undelivered without publishing;
//     controller_notice under `controller: daemon` waits (controllerKeeper retries a failed or
//     retired controller);
//   - unregistered launch (queued, launch_uncertain, launching, shim_connected): wait, publish
//     nothing (key claim:<token>);
//   - registered not ready, or suspended by any source other than the release: publish once for
//     the claim's Generation (when row.Wait.WaitLaunch != view.Generation), otherwise wait and
//     publish nothing (key claim:<token>); a claim suspended before its first launch (Generation
//     0) has no session to take the publish, so it publishes nothing and waits for the launch;
//   - released (no launch in progress): publish — callers that wake a released role themselves
//     already ran wakeForDelivery / deliveryWake before reaching the gate, so only a role the
//     daemon will not wake, a pause-held role_message, or a controller_notice reaches here;
//   - said ready (ready, working, idle): publish.
func (r *outbox) roleWaitGate(row record.OutboxRow, topic string) roleGate {
	token, held := r.heldTopic(topic)
	if !held || r.supervisor == nil {
		return roleGate{}
	}
	machine, found := r.supervisor.Machine(token)
	if !found {
		if endsWithoutClaim(row.Kind) {
			return roleGate{ended: "its role has no claim"}
		}
		return roleGate{wait: r.roleWait(topic, supervise.ClaimView{}, nil,
			wait.Errorf("outbox row %d (%s) for %s waits for %s's claim, whose start is owed", row.ID, row.Kind, row.Issue, token))}
	}
	view := machine.View()
	switch {
	case supervise.FailedOrRetired(view.State):
		if row.Kind == record.OutboxKindControllerNotice {
			return roleGate{view: view, wait: r.roleWait(topic, view, nil,
				wait.Errorf("outbox row %d (%s) for %s waits for %s, whose claim is %s, to start again",
					row.ID, row.Kind, row.Issue, token, view.State))}
		}
		return roleGate{view: view, ended: fmt.Sprintf("its role's claim is %s", view.State)}
	case supervise.Unregistered(view.State):
		return roleGate{view: view, wait: r.roleWait(topic, view, nil,
			wait.Errorf("outbox row %d (%s) for %s waits for %s's launch %d, which is %s, to register its session",
				row.ID, row.Kind, row.Issue, token, view.Generation, view.State))}
	case publishesOncePerLaunch(view) && view.Generation == 0:
		return roleGate{view: view, wait: r.roleWait(topic, view, nil,
			wait.Errorf("outbox row %d (%s) for %s waits for %s, which is %s and has had no launch, to launch",
				row.ID, row.Kind, row.Issue, token, view.State))}
	case publishesOncePerLaunch(view) && row.Wait.WaitLaunch == view.Generation:
		return roleGate{view: view, wait: r.roleWait(topic, view, nil,
			wait.Errorf("outbox row %d (%s) for %s already published to %s's launch %d (%s) and waits for it to say it is ready",
				row.ID, row.Kind, row.Issue, token, view.Generation, view.State))}
	default:
		return roleGate{view: view}
	}
}

// roleWait is the role wait (roleWaiting) of a row that publishes to topic, whose role's claim the
// run read as view, and whose publish answered answer: the publish's error, nil where the run made
// no publish. A failed publish (publishFailed) is marked as this run's publish, answer being the
// listener's last answer; the gate's own refusal (unheldSession) is not. A held message's publish
// that the listener stored for a session other than the claim's is handed here as such an answer
// too (storedForAnotherSession, deliverHeld). waiting is the wait itself (a wait.ErrWaiting) as the
// executor words it, which the role wait unwraps to, so settle and every reader of the error still
// read it as that wait. When the run published to a not-ready registered launch or non-release
// suspension, launch records view.Generation so roleWaitNext stores it into
// record.OutboxWait.WaitLaunch (the gate allows no such publish at Generation 0, so launch is never
// 0 for one).
//
// The gate's failure to read whether the claim holds its session (gateReadFailed) is no role wait:
// nothing was published, so no launch is marked as published to, and a store read stays a failure.
// roleWait answers it as it is, the run's failure, which settle logs as one (`outbox row failed`,
// at Error) and retries on the outbox's own backoff (fault.Backoff). Every executor that
// waits for a role hands each failure of its publish that its kind does not end on to roleWait,
// so this is the one place that answer is read.
func (r *outbox) roleWait(topic string, view supervise.ClaimView, answer, waiting error) error {
	var unread gateReadFailed
	if errors.As(answer, &unread) {
		return answer
	}
	w := r.newRoleWaiting(topic, view, waiting)
	if publishFailed(answer) {
		w.markPublished(answer)
	}
	return w
}

// roleWaitAnswered is the role wait of a run that published nothing to topic and still has an
// answer of the listener's, answer: a controller notice's failed read of its role's holder
// (holderReadFailed), the listener's answer in that notice's publish route. answer is the wait's,
// as a failed publish's is (roleWaiting.answer), so its lines name it as the listener's last answer
// and it decides what the row waits for and the level of its 30-minute line as a failed publish
// does (failedReady, waitsFor, tookNothing). No launch is marked as published to (markPublished),
// since nothing was published: a not-ready launch's one publish is still to come.
func (r *outbox) roleWaitAnswered(topic string, view supervise.ClaimView, answer, waiting error) error {
	w := r.newRoleWaiting(topic, view, waiting)
	w.answer = answer
	return w
}

// newRoleWaiting is the role wait of a run that publishes to topic, held to the claim heldTopic
// names, whose role's claim the run read as view, and whose wait is waiting: a run that published
// nothing, until markPublished marks its publish.
func (r *outbox) newRoleWaiting(topic string, view supervise.ClaimView, waiting error) roleWaiting {
	token, held := r.heldTopic(topic)
	return roleWaiting{topic: topic, token: token, held: held, view: view, err: waiting}
}

// markPublished marks w's run as one that made its publish, answer being the publish's failure
// (publishFailed) or nil where the listener took it, and records the claim's Generation as the
// launch published to where the claim is held to this daemon in a once-per-launch state
// (publishesOncePerLaunch). A failed publish is that launch's one: a 5xx or a connection the
// listener dropped can have stored it, and the claim's ready makes the row due at once.
func (w *roleWaiting) markPublished(answer error) {
	w.answer = answer
	if w.held && publishesOncePerLaunch(w.view) {
		w.launch = w.view.Generation
	}
}

// failedReady is whether the listener's last answer to this run (roleWaiting.answer), its failed
// publish or a controller notice's failed read of its role's holder, came while the role's claim
// said it was ready (supervise.SaidReady), the claim being one of this daemon's.
func (w roleWaiting) failedReady() bool {
	return w.held && w.answer != nil && supervise.SaidReady(w.view.State)
}

// turnSinceReady is whether the claim has started a turn since its last ready: a turn start that
// is not before the ready (supervise.Claim.LastTurnStart, LastReady).
func (w roleWaiting) turnSinceReady() bool {
	return !w.view.LastTurnStart.Before(w.view.LastReady)
}

// awaitsName is whether the refusal is the ready session not holding its role's name yet
// (roleNameBound): the listener answered that no session holds the role, or stored a held message
// for a session other than the claim's (storedForAnotherSession, which reads as
// notify.ErrNoHolder), while the claim said it was ready, has started no turn since, and now is
// still inside the bound after that ready. Such a row runs again at the bound's end, its step not
// raised, and waits for any change of the claim, a turn start among them.
func (w roleWaiting) awaitsName(now time.Time) bool {
	return w.failedReady() && errors.Is(w.answer, notify.ErrNoHolder) && !w.turnSinceReady() &&
		now.Before(w.view.LastReady.Add(roleNameBound))
}

// tookNothing is whether the wait is a ready role taking nothing, the fault the 30-minute line
// logs at Error: the listener's last answer to this run, a failed publish or a controller notice's
// failed read of its role's holder, came while the
// claim said it was ready (failedReady), whatever that answer was, and either a turn has started
// since that ready, or now is at or past roleNameBound after it, when even a session given no turn
// has taken its role's name.
func (w roleWaiting) tookNothing(now time.Time) bool {
	return w.failedReady() && (w.turnSinceReady() || !now.Before(w.view.LastReady.Add(roleNameBound)))
}

// waitsFor is the key of what the row waits for (record.OutboxWait.WaitFor), whose event makes it
// due at once (record.Store.ExpediteWaits): the claim's ready alone for an answer of the
// listener's to this run, a failed publish or a failed read of the role's holder, while the claim
// said it was ready, so a turn start or another change of a busy session does not cut the row's
// backoff short (record.WaitForReady); any change of the claim, its ready among them, while the
// claim has not said it is ready, the run has no such answer, or the ready session has not taken
// its role's name yet (record.WaitForClaim); and nothing for a topic held to no claim of this
// daemon, whose wait no event of this daemon ends.
func (w roleWaiting) waitsFor(now time.Time) string {
	switch {
	case !w.held:
		return ""
	case w.failedReady() && !w.awaitsName(now):
		return record.WaitForReady(w.token)
	default:
		return record.WaitForClaim(w.token)
	}
}

// eventWaiting is the wait of a row for an event this daemon records itself: key names the event
// (record.WaitForClaim and the other builders of a key), the write that records it makes the row
// due at once (record.Store.ExpediteWaits), and the row waits on the capped backoff until then
// (roleWaitNext).
type eventWaiting struct {
	key string
	// err is the wait itself, a wait.ErrWaiting, as the executor words it.
	err error
}

func (w eventWaiting) Error() string { return w.err.Error() }

func (w eventWaiting) Unwrap() error { return w.err }

// eventWait is the event wait (eventWaiting) of a row that waits for the event key names. waiting
// is the wait itself (a wait.ErrWaiting) as the executor words it, which the event wait unwraps to,
// so settle and every reader of the error still read it as that wait.
func eventWait(key string, waiting error) error {
	return eventWaiting{key: key, err: waiting}
}

// claimKeyWait is one refusal an outbox row meets at its claim's machine and waits out for any
// change of that claim (record.WaitForClaim): refusal is the error the row's run answers, matched
// with errors.Is, and holds reads from the claim's machine whether the condition the row waits on
// still holds. claimWait reads it to give the refusal the claim's key, and claimWaitEnded to
// recheck its condition once the row's retry has committed that key.
type claimKeyWait struct {
	refusal error
	holds   func(machine *supervise.Machine) bool
}

// claimKeyWaits is every refusal a row waits out on its claim's key, in the order claimWait and
// claimWaitEnded read them, so a refusal added here is given the key and rechecked alike. Each
// ends at a change of the claim the machine tells (supervise.Deps.ClaimChanged), which releases
// every row waiting on the claim's key (record.Store.ExpediteWaits); the one other end is the
// issue's move past the step a start that names no agent waits on (errStepSuspensionResolves).
// The machine publishes the claim a change leaves before it tells the change (supervise's
// unlock), so holds reads the claim as the machine last published it.
var claimKeyWaits = []claimKeyWait{
	// A task on its way to the agent, which the send's end settles. It is read first, ahead of
	// supervise.ErrDeliveryPending, which a refusal behind a pending task that waits for a send
	// carries as well (claimWait).
	{supervise.ErrTaskSending, func(m *supervise.Machine) bool { return m.View().SendInFlight }},
	// A suspension held for a turn, a launch or a compaction, which lands at its end.
	{supervise.ErrSuspendHeld, func(m *supervise.Machine) bool { return m.Published().SuspensionHeld }},
	// A suspension that holds, which a resume lifts.
	{supervise.ErrHeldByOperator, func(m *supervise.Machine) bool { return m.Published().RuleHolds() }},
	{supervise.ErrHeldByController, func(m *supervise.Machine) bool { return m.Published().RuleHolds() }},
	// A start whose claim the step preparation asked to suspend while it still runs
	// (prepareClaimForStep), which the suspension's landing ends: the claim then runs nothing.
	{errStepClaimRuns, func(m *supervise.Machine) bool { return !m.Published().RunsNothing() }},
	// A start that names no agent on a claim suspended for its step's agent
	// (startOnStepSuspension), which that agent's start ends: it brings the claim back and clears
	// the mark (supervise's revive). The issue's move past that step ends it too, and is no change
	// of the claim.
	{errStepSuspensionResolves, func(m *supervise.Machine) bool { return m.Published().StepSuspends() }},
	// A launch that waits for what its spec reads (supervise.ErrLaunchWaits), which the machine
	// tries again at its probe interval, each try at the claim's next generation (supervise's
	// relaunchAtProbe, writeTry). It holds while the retry the machine armed is that spec-read
	// retry (supervise.Claim.LaunchWaitsForReads), the fact the start's gate refuses on; a launch
	// left paced or held for its failed launches does not hold the start. The machine tells the
	// end of that retry as a change of the claim, also where the probe's launch ends with no try
	// at the same generation (supervise's claimChanged). During a try in flight the published
	// claim shows it false, so the recheck lets the row run. Only a start's run reads
	// Machine.Claim, which waits for the try's answer; a role row's run reads the published claim
	// (View) as it stands.
	{supervise.ErrLaunchWaits, func(m *supervise.Machine) bool { return m.Published().LaunchWaitsForReads }},
}

// claimWait is err, the answer of token's claim's machine to what an outbox row asked of it, as
// the row's event wait where that answer is a wait whose end the daemon records itself. A
// refusal of claimKeyWaits waits for any change of the claim (record.WaitForClaim). A change of
// the claim's pending delivery makes a delivery refused behind it (supervise.ErrDeliveryPending)
// due: a turn confirms it, or it is retired, dropped or replaced (supervise.PendingChanged).
// So the row waits for that change alone
// (record.WaitForPendingDelivery), whatever key it held before, and a relaunch, a failure, a ready
// or a turn start that leaves the pending delivery as it was does not cut its backoff short. The
// one such refusal that waits for a send carries supervise.ErrTaskSending as well: a delivery
// behind a pending task whose production check look or retro has ended while that task's send is
// in flight, which the machine would retire but finds on its way. claimKeyWaits is read first, so
// that refusal waits for the send's end through the claim's key (the send's end is no change of
// the pending delivery), and its next run retires the ended task and gives its own. A tree's
// reserved cleanup that the claim's admission or launch met (treelifecycle.ErrCleanupReserved)
// ends only at the next epoch of tree, the claim's tree, which admission opens
// (record.WaitForEpoch); so does the tree's confirmed cleanup (treelifecycle.ErrLifecycleClosed),
// which the admission or launch of a start meets between the confirmation and the promotion that
// opens that next epoch, and which is no failure of the row but the same wait, made one here.
// Every other answer is err as it is: a failure, or a wait whose end the daemon does not record,
// such as the Envoy listener's freeing of a role (supervise.ErrForgetWaitsForRole), which keeps
// the outbox's backoff.
func claimWait(token claim.Token, tree string, err error) error {
	switch {
	case errors.Is(err, treelifecycle.ErrCleanupReserved):
		return eventWait(record.WaitForEpoch(tree), err)
	case errors.Is(err, treelifecycle.ErrLifecycleClosed):
		return eventWait(record.WaitForEpoch(tree), wait.Errorf("%s waits for the next epoch of tree %s: %w", token, tree, err))
	}
	if _, ok := claimKeyWaitOf(err); ok {
		return eventWait(record.WaitForClaim(token), err)
	}
	if errors.Is(err, supervise.ErrDeliveryPending) {
		return eventWait(record.WaitForPendingDelivery(token), err)
	}
	return err
}

// claimKeyWaitOf is the first refusal of claimKeyWaits that err is, and whether it is one.
func claimKeyWaitOf(err error) (claimKeyWait, bool) {
	for _, w := range claimKeyWaits {
		if errors.Is(err, w.refusal) {
			return w, true
		}
	}
	return claimKeyWait{}, false
}

// claimWaitEnded rechecks the condition behind a refusal of claimKeyWaits (claimKeyWait.holds)
// after retry commits key as the row's subscription, and answers whether it no longer holds. A
// release before that commit may have found the row on another key; a release after it finds the
// new key, even if this read still finds the condition holding. A claim this daemon no longer
// supervises holds no such condition. The refusal is read from cause whatever wait gave the row
// the claim's key, so a launch that waits for its spec's reads is rechecked where a role row's
// wake met it too (deliveryWake's launchWait). Ordinary pending deliveries keep their own key and
// are not released by a send's end.
func (r *outbox) claimWaitEnded(key string, cause error) bool {
	if r.supervisor == nil {
		return false
	}
	token, ok := strings.CutPrefix(key, record.WaitForClaim(""))
	if !ok {
		return false
	}
	w, ok := claimKeyWaitOf(cause)
	if !ok {
		return false
	}
	machine, found := r.supervisor.Machine(claim.Token(token))
	return !found || !w.holds(machine)
}

// launchWait is waiting, the wait of a row for a launch of token's claim still to come, as the
// row's event wait for any change of that claim (record.WaitForClaim): for a row of a kind that
// waits for its role (record.OutboxKind.WaitsForRole), the launch its own run's wake asked of the
// released role (wakeForDelivery), a try of which the machine makes again at its probe interval
// while it waits for what its spec reads (supervise.ErrLaunchWaits), the start queued that brings
// the role back or a queued marked merger start (deliveryWake), the launch the wake pacing holds
// over no process (parkedWait), or a reviewer's relaunch at the head its record holds
// (reviewerAtRecordedHead); and for an unconditional start of the merger, the marked merger start
// still queued or its launch still owed (waitForMarkedMergerStart). That launch, its registration
// and its ready are each a change of the claim the machine tells (supervise.Deps.ClaimChanged), so
// each makes the row due at once, and its ready finds the row however far its backoff has climbed.
// Such a wait that names its moment (wait.Until) keeps it, so the row runs then at the latest.
func launchWait(token claim.Token, waiting error) error {
	return eventWait(record.WaitForClaim(token), waiting)
}

// machineBusyWait is waiting, the wait of a row whose run found the lock of token's claim's machine
// held by another section of that machine (supervise.ErrMachineBusy): an update ask's publish
// (updateAsk, supervise.Machine.PublishUpdateAsk) and a held message's read of the head its
// reviewer works at (reviewerAtRecordedHead, supervise.Machine.ReviewHeadHolds), neither of which
// waits for the lock, so the outbox never waits on a decision in flight. It is the row's event wait
// for any change of that claim (record.WaitForClaim).
// The machine marks the lock it refused (supervise's busyRefused), and the next section of the
// machine to end in unlock tells the daemon of that refusal (supervise's tellChanged,
// supervise.Deps.ClaimChanged), even where that section changed nothing of the claim, which makes
// the row due at once; the row waits its backoff until then. Such a wait that names its moment
// (wait.Until) keeps it, so the row runs then at the latest.
func machineBusyWait(token claim.Token, waiting error) error {
	return eventWait(record.WaitForClaim(token), waiting)
}

// issueStopWait is err, the store's answer to the authorization of a close or a release of
// issue's pod (store.Store.IssueSuspension, store.Store.IssueRelease), as the row's event wait
// where that answer is one of the store's waits: the issue's role stops still queued
// (store.ErrRoleStopsUnfinished), which their finishes end (record.WaitForRoleStops); a stored
// claim of the issue that may still hold a process (store.StoredClaimWait), which the claim's stop
// ends (record.WaitForClaim); and the release's workspace check still queued
// (store.ErrWorkspaceCheckUnfinished), which its finish ends (record.WaitForWorkspaceCheck). Every
// other answer is err as it is.
func issueStopWait(issue string, err error) error {
	var stored store.StoredClaimWait
	switch {
	case errors.Is(err, store.ErrRoleStopsUnfinished):
		return eventWait(record.WaitForRoleStops(issue), err)
	case errors.Is(err, store.ErrWorkspaceCheckUnfinished):
		return eventWait(record.WaitForWorkspaceCheck(issue), err)
	case errors.As(err, &stored):
		return eventWait(record.WaitForClaim(stored.Token), err)
	}
	return err
}

// finishedWaits is the keys of the waits row's finish ends (record.Store.ExpediteWaits), which
// finish makes due in the transaction that deletes the row: a role stop of the issue (a supervise
// row's suspend, step_stop, issue_close or release), which a close or a release of its pod waits
// for (record.WaitForRoleStops); the issue's workspace check, its issue_bundle row, which a
// release's teardown waits for (record.WaitForWorkspaceCheck); its branch, the issue_branch row,
// which the first start of a child's own architect waits for (record.WaitForBranch); and a notice,
// which the next notice to the same architect waits behind (record.WaitForRow, earlierNoticeFor's
// latest). Every other row ends no wait.
func finishedWaits(row record.OutboxRow) []string {
	switch row.Kind {
	case record.OutboxKindNotice:
		return []string{record.WaitForRow(row.ID)}
	case record.OutboxKindIssueBundle:
		return []string{record.WaitForWorkspaceCheck(row.Issue)}
	case record.OutboxKindIssueBranch:
		return []string{record.WaitForBranch(row.Issue)}
	case record.OutboxKindSupervise:
		payload, err := record.DecodeOutboxPayload(row)
		if request, ok := payload.(record.SuperviseRequest); err == nil && ok && roleStop(request.Op) {
			return []string{record.WaitForRoleStops(row.Issue)}
		}
	}
	return nil
}

// roleStop is whether op is one of the role stops a close and a release of an issue's pod wait for
// (store.RoleStopOps, the one list store's issueStopFences reads too): a suspend, a step stop, an
// issue close and a role stop of an idle release.
func roleStop(op record.SuperviseOp) bool {
	return slices.Contains(store.RoleStopOps, string(op))
}

// readyReleasedLine is the one line a release of a ready writes once its transaction commits
// (releaseChanged), naming the claims that said they are ready and the rows waiting for them that
// it made due.
const readyReleasedLine = "outbox rows released: their role is ready"

// releaseChanged makes due at once, in a transaction of its own, every row that waits for one of
// keys, which changes of this daemon's claims made happen (workflow's claimChanged): each claim's
// own key (record.WaitForClaim), its tree's (record.WaitForTreeClaims), its ready's where the
// change was the claim's ready (record.WaitForReady), and its pending delivery's where the change
// was of that delivery (record.WaitForPendingDelivery). A ready makes due every row that waits
// for its claim: a row the gate holds, that waits for the role's launch (launchWait) or for the
// role's name (record.WaitForClaim), and a row on the capped waits of a refusal while the claim
// said it was ready (record.WaitForReady), which only a ready makes due. A start behind the
// claim's pending delivery (record.WaitForPendingDelivery) is made due by a change of that
// delivery alone, never by a ready. Each row's step goes back to 0, a row a lane holds is marked
// woken so that its retry makes it due at once, and a catch-up the wake pacing holds to a moment
// still ahead of now keeps that moment, since its wait is the turn the operator's rate gave it and
// not the architect being away (record.Store.ExpediteWaits). The transaction owns the commit hooks
// the expedite registers (projectRecords), so each row's lane is woken once the rows are due.
//
// This is the one release of a ready: the end of the ready's decision tells the claim-change hook,
// and the ready route releases nothing of its own (claimReadyHook), so one ready makes a row due
// once. Where keys hold a ready, the release writes one line once it commits, naming the claims
// that said they are ready and the rows waiting for them that it made due (readyReleasedLine).
// Those rows are made due by a statement of their own, ahead of the rest, so the line names them
// alone. A claim changes at every turn, so no other change writes a line: each row it makes due
// writes its wait's lines as it runs (logWait).
//
// A row waits for the claim its last run read: a notice for the architect it was routed to then
// (noticeArchitect), so a notice whose routing moved to another architect since runs at its next
// step, at most RoleWaitBackoffMost later. A launch says it is ready before its session takes its
// role's Envoy name, so a row a ready releases can be refused because no session holds the role;
// it then waits for that name (roleWaiting.awaitsName), not for another ready.
func (r *outbox) releaseChanged(ctx context.Context, keys []string) error {
	// The claims whose ready is among keys, each read back through its key's one builder
	// (record.WaitForReady), and the keys of the rows each such ready makes due: its claim's and its
	// own.
	var readied []claim.Token
	var ready []string
	for _, key := range keys {
		if token, ok := strings.CutPrefix(key, record.WaitForReady("")); ok {
			readied = append(readied, claim.Token(token))
			ready = append(ready, record.WaitForClaim(claim.Token(token)), key)
		}
	}
	changed := keys
	if len(ready) > 0 {
		changed = slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return slices.Contains(ready, key) })
	}
	now := r.now()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		released, err := r.records.ExpediteWaits(ctx, tx, ready, now)
		if err != nil {
			return err
		}
		if _, err := r.records.ExpediteWaits(ctx, tx, changed, now); err != nil {
			return err
		}
		if len(released) > 0 {
			rows := make([]int64, len(released))
			for i, row := range released {
				rows[i] = row.ID
			}
			store.OnCommit(ctx, func() { r.log.Info(readyReleasedLine, "claims", readied, "rows", rows) })
		}
		return nil
	}); err != nil {
		return fmt.Errorf("release the outbox rows that wait for %v: %w", keys, err)
	}
	return nil
}

// publishFailed is whether err, what a role publish answered (outbox.publish, publishTo and
// publishKept), is a failed publish: every error the publish answers but the two of the gate's own
// that publish nothing, its refusal of a claim that records a session it does not hold
// (unheldSession) and its failure to read whether the claim holds it (gateReadFailed). So it is
// the listener's refusal whatever its status, a 5xx other than its 504 among them, and a publish
// that did not reach the listener or could not read its answer. Each executor of a kind that waits
// for its role ends its row on the refusals its kind ends on (a role message's no holder, holder
// capability and grant denial, a notice's capability and grant denial, an update ask's no holder),
// and makes every other failed publish a role wait (roleWait) on the capped backoff, logged by its
// wait with the failure as the listener's last answer: whether the next publish meets the same
// failure, the claim record cannot show. The one failed publish that does not wait is the
// listener's refusal of the message itself (messageRefused), whose role wait settle ends at that
// run. A failure that is no publish, a store read or a Dispatch read the executor makes before or
// after the publish, the gate's read of the claim's session among them (gateReadFailed, which
// roleWait answers as it is), stays the row's failure. A controller notice's failed read of its
// role's holder at the listener (holderReadFailed) is no publish either, but it is the listener's
// answer in that notice's publish route, so it waits as a failed publish does, its error being the
// listener's last answer (roleWaitAnswered).
func publishFailed(err error) bool {
	var unheld unheldSession
	var unread gateReadFailed
	return err != nil && !errors.As(err, &unheld) && !errors.As(err, &unread)
}

// messageRefused is whether err, what a run of a row of kind ended in, is a role wait whose publish
// the listener refused for the message itself (notify.ErrMessageRefused): a 400 or a 413 carrying
// the listener's own error, a field or a topic it does not take or a message larger than NATS takes
// whole, which it answers the same way however often the same message is sent. No claim, ready or
// session can take such a row, so it ends undelivered at that run, after that one publish, rather
// than wait on the capped backoff for ever (permanentRefusal, finishRefused): it takes no wait and
// writes no wait line, its end is one line at Error, and it runs no follow-up of its kind but a
// notice of a pod no path can read's end on the store's record of that read (refusedNoReaderEnd).
// Every executor that waits for its role (record.OutboxKind.WaitsForRole) carries that refusal as
// its role wait's answer (roleWait), which is where this reads it. A state row ends on the same
// refusal by its own rule (permanentRefusal), with a line of its own.
func messageRefused(kind record.OutboxKind, err error) bool {
	var role roleWaiting
	var refused notify.ErrMessageRefused
	return kind.WaitsForRole() && errors.As(err, &role) && errors.As(role.answer, &refused)
}

// roleWaitRun is whether the run of a row of kind that ended in err is a role wait or an event
// wait, or its kind waits for its role (record.OutboxKind.WaitsForRole) and its run waited. Such a
// row runs again on the capped backoff of its own wait (roleWaitNext), and is logged by its wait
// rather than by its attempts (logWait), unless settle ends it first as a failure no retry repairs
// (permanentRefusal): a role wait whose publish the listener refused for the message itself
// (messageRefused) is one. A failed publish that keeps its row is a role wait already
// (publishFailed), so what such a kind's run returns as a plain error is no publish's failure.
// Every other run keeps the outbox's backoff (fault.Backoff) and its lines.
func roleWaitRun(kind record.OutboxKind, err error) bool {
	var role roleWaiting
	var event eventWaiting
	if errors.As(err, &role) || errors.As(err, &event) {
		return true
	}
	return kind.WaitsForRole() && errors.Is(err, wait.ErrWaiting)
}

// roleWaitNext is when row runs again after a run that ended in cause, a wait of roleWaitRun's, at
// now, and the wait it keeps from then on: the row waits record.RoleWaitBackoff of its wait's
// step, and the step goes up by one. A role wait that read a ready other than the one the step
// counts from (record.OutboxWait.WaitReady) starts the step again from 0, so a relaunch's ready
// restarts the backoff even where the ready's own release of the row was lost to a restart; and a
// ready session that has not taken its role's name yet runs again at roleNameBound after its
// ready, its step not raised (roleWaiting.awaitsName). The key of what the row waits for is the
// wait's own (roleWaiting.waitsFor, eventWaiting's key), and none for any other wait. The moment
// the wait started and its 30-minute line are settle's (logWait), and the launch the row last
// published to (record.OutboxWait.WaitLaunch) is kept as the row holds it unless this run
// published to a not-ready launch or non-release suspension (roleWaiting.launch). A GitHub rate
// limit and a wait that names its moment still decide over this moment (retry).
func roleWaitNext(row record.OutboxRow, cause error, now time.Time) (time.Time, record.OutboxWait) {
	next := row.Wait
	next.WaitFor = ""
	var role roleWaiting
	var event eventWaiting
	switch {
	case errors.As(cause, &role):
		// The store keeps a moment to the microsecond, so the ready the step counts from is
		// compared at that grain.
		if !role.view.LastReady.Truncate(time.Microsecond).Equal(next.WaitReady.Truncate(time.Microsecond)) {
			next.WaitStep, next.WaitReady = 0, role.view.LastReady
		}
		next.WaitFor = role.waitsFor(now)
		if role.launch != 0 {
			next.WaitLaunch = role.launch
		}
		if role.awaitsName(now) {
			return role.view.LastReady.Add(roleNameBound), next
		}
	case errors.As(cause, &event):
		next.WaitFor = event.key
	}
	at := now.Add(record.RoleWaitBackoff(next.WaitStep))
	next.WaitStep++
	return at, next
}

// logWait logs one run of row that ended in err, a wait of roleWaitRun's, by the row's wait rather
// than by its attempts, and answers the wait the row keeps from this run on. The first run that
// waits writes one Info line, `outbox row waits`, and starts the wait
// (record.OutboxWait.WaitSince). The first run at or after waitLoggedAfter from
// that start writes one line more and marks it written (WaitLogged): at Error, roleTookNothingLine,
// where the listener's last answer to this run, its failed publish or a controller notice's failed
// read of its role's holder, came while the claim said it was ready and the role has had its chance
// to take the row (roleWaiting.tookNothing), and at WARN, waitedLongLine, for every other wait: a
// claim that has not said it is ready, a ready session that has not taken its role's name yet, a
// topic held to no claim of this daemon, an event. The level is read at that run, since the line is
// written once. Every other run writes `outbox row waits` at Debug. Each line names the row's
// issue, its kind, its attempts, the role or the event it waits for, and the listener's last
// answer (roleWaiting.answer), where there is one. Both marks are on the row, so a daemon restarted
// in the wait writes neither line again; settle reads them to log a run's whole error at Info only
// beside the start's line and the 30-minute line.
func (r *outbox) logWait(ctx context.Context, row record.OutboxRow, err error, kept string) record.OutboxWait {
	now := r.now().UTC()
	next := row.Wait
	fields := append([]any{"row", row.ID, "kind", row.Kind, "issue", row.Issue, "attempts", row.Attempts}, waitFields(err)...)
	fields = append(fields, "error", kept)
	var role roleWaiting
	switch {
	case next.WaitSince.IsZero():
		next.WaitSince = now
		r.log.Log(ctx, slog.LevelInfo, waitsLine, fields...)
	case !next.WaitLogged && !now.Before(next.WaitSince.Add(waitLoggedAfter)):
		next.WaitLogged = true
		fields = append(fields, "waited", now.Sub(next.WaitSince).String())
		if errors.As(err, &role) && role.tookNothing(now) {
			r.log.Log(ctx, slog.LevelError, roleTookNothingLine, fields...)
		} else {
			r.log.Log(ctx, slog.LevelWarn, waitedLongLine, fields...)
		}
	default:
		r.log.Log(ctx, slog.LevelDebug, waitsLine, fields...)
	}
	return next
}

// waitFields is what a wait's lines name of what err waits for: the claim of a role wait, or its
// topic where that is held to no claim of this daemon, with the listener's last answer
// (roleWaiting.answer), where there is one, kept as the row keeps a far side's text; the key of an
// event wait; and nothing for any other wait, whose error says what it waits for.
func waitFields(err error) []any {
	var role roleWaiting
	var event eventWaiting
	switch {
	case errors.As(err, &role):
		fields := []any{"topic", role.topic}
		if role.held {
			fields = []any{"role", string(role.token)}
		}
		if role.answer != nil {
			fields = append(fields, "answer", storetext.FarSideError(role.answer.Error()))
		}
		return fields
	case errors.As(err, &event):
		return []any{"event", event.key}
	}
	return nil
}

// waitEndedOnCommit logs, once the transaction of ctx commits, that the wait of row ended with
// the row (waitEnded), where the row was waiting: the run that finishes the row, delivered or not
// (outbox.finish, finishRefused).
func (r *outbox) waitEndedOnCommit(ctx context.Context, row record.OutboxRow) {
	if row.Wait.WaitSince.IsZero() {
		return
	}
	store.OnCommit(ctx, func() {
		waitEnded(r.log, record.WaitingRow{ID: row.ID, Kind: row.Kind, Issue: row.Issue, Attempts: row.Attempts,
			WaitSince: row.Wait.WaitSince}, r.now(), "its run")
	})
}

// waitsEndedOnCommit logs, once the transaction of ctx commits, that the wait of each of rows
// ended (waitEnded): rows a delete took out of the outbox without running them, by is what deleted
// them, and now is the moment of the delete. A row that was not waiting (record.WaitingRow's
// WaitSince zero) ended no wait and logs nothing. A delete made outside a commit scope has no
// commit to wait for, so its lines are written at once.
func waitsEndedOnCommit(ctx context.Context, log *slog.Logger, rows []record.WaitingRow, by string, now time.Time) {
	var waited []record.WaitingRow
	for _, row := range rows {
		if !row.WaitSince.IsZero() {
			waited = append(waited, row)
		}
	}
	if len(waited) == 0 {
		return
	}
	ended := func() {
		for _, row := range waited {
			waitEnded(log, row, now, by)
		}
	}
	if !store.CommitScoped(ctx) {
		ended()
		return
	}
	store.OnCommit(ctx, ended)
}

// waitEnded is the one line that a row's wait ended, at Info:
// the row, its kind and issue, its attempts, how long it waited from the start of its wait to now,
// and by what it ended: its run, or the delete that took it out of the outbox.
func waitEnded(log *slog.Logger, row record.WaitingRow, now time.Time, by string) {
	if log == nil {
		log = slog.Default()
	}
	log.Info(waitEndedLine, "row", row.ID, "kind", row.Kind, "issue", row.Issue, "attempts", row.Attempts,
		"waited", now.Sub(row.WaitSince).String(), "endedBy", by)
}

// droppedStarts is the wake's starts the cancel or the decline of a release deleted
// (store.ReleaseCancelled.DroppedStarts), as the rows whose waits waitsEndedOnCommit ends.
func droppedStarts(starts []store.DroppedStart) []record.WaitingRow {
	rows := make([]record.WaitingRow, len(starts))
	for i, start := range starts {
		rows[i] = record.WaitingRow{ID: start.ID, Kind: record.OutboxKind(start.Kind), Issue: start.Issue,
			Attempts: start.Attempts, WaitSince: start.WaitSince}
	}
	return rows
}
