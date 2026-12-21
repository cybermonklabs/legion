package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

// roleForwardDedupePrefix marks an envelope already sent from the role arbiter, or the publish
// route, to its selected agent subject (contracts.RoleForwardDedupePrefix). A role lane that takes
// one again (an operator re-publishing a received frame) does not re-enter the arbiter with it,
// and a session's dedupe reads it as a forward. The durable decides the stored forward copy as a
// message on the agent subject it is stored on (listenerDeliveryHandler, storedForwardDelivery):
// the holder's consumer delivers it, and the listener holds it until that consumer takes it or
// reports the holder's wake when it did not.
const roleForwardDedupePrefix = contracts.RoleForwardDedupePrefix

// roleForwardTimeout bounds one role forward's wait for the stream's acknowledgement that it
// stored the forward, which is the whole of its outcome: no holder answers a receipt
// (startRoleForward).
const roleForwardTimeout = 2 * time.Second

// roleForwardBound is the wait a kept lane's forward gives the stream's acknowledgement, and a
// role lane's unless a test build set laneForwardTimeoutBuild (listenerLaneForwardTimeout):
// roleForwardTimeout, or storeRequestWait in a test build that set storeRequestWaitBuild
// (storeRequestWaitOr), the wait that build gives each answer of the server, so a listener process
// a row starts does not end a forward the row needs answered at 2 s of a loaded machine. The kept
// lane's forward goes through listenerDeliveryHandlerConfig's forwardRole (startRoleForward),
// which makes it with bus.Client.StartRequestStoredWithin under a context of this bound on the
// clock startRoleForward was built on (clock.Real in production). The publish route's forward
// waits the client's request wait instead (forwardWindow), which a test's own client sets too.
func roleForwardBound() time.Duration {
	return storeRequestWaitOr(roleForwardTimeout)
}

// laneForwardTimeoutBuild is a test build's window of a role lane forward, as time.ParseDuration
// reads it, which TestListenerSIGTERMIsAnOrderedShutdown sets with -ldflags
// "-X main.laneForwardTimeoutBuild=1000h" (heldWindowsListenerBinary), so the forward that test
// holds across the signal, and the role lane drain's wait for it, end when the test releases it
// and not 2 s into a step the test holds, however slowly a loaded machine runs the listener; no
// verdict reads the value. It is empty in every other build, and a build that set it to no
// positive duration stops at the start.
var laneForwardTimeoutBuild string

// listenerLaneForwardTimeout is the window of a role lane forward this binary runs with:
// laneForwardTimeoutBuild in a test build that set it, and otherwise roleForwardBound, which is
// roleForwardTimeout in every deployed build. It is the wait of the forward the role lane's
// forwarder starts (roleForwarder.publish), the wait the late-forward judgement of that forward
// names (forwardStoredLate) and the drain's wait for the forwards the lane handed over
// (roleLane.drain); a kept lane's forward takes roleForwardBound.
var listenerLaneForwardTimeout = listenerBuildDuration("laneForwardTimeoutBuild", laneForwardTimeoutBuild, roleForwardBound())

// exceptionPublishFailedLine is the line a delivery logs at ERROR when its delivery exception could
// not be published. The deployed publish-failure metric filter, which the deployment repository's
// listener infrastructure defines, matches it exactly, so every site that logs it uses this constant.
const exceptionPublishFailedLine = "listener exception publish failed"

func shouldNAKFanoutDelivery(sessionLive bool, err error) bool {
	return err != nil && sessionLive
}

type listenerDeliveryHandlerConfig struct {
	client *bus.Client
	// edge is the edge listener's own grant (edgeGrant, edge_nats.go), nil on every other
	// listener. The grant publishes no kept role lane (natsgrant.Edge), so an edge listener keeps
	// no role message for a role's next holder and hands no kept lane over (keepForNextHolder,
	// drainKeptRole, startKeptRoleSweep): the shared listeners' sweeps hand every lane over, a
	// role held at the edge among them. It publishes a delivery exception only on a lane the
	// grant holds (edgeGrant.publishesException). It publishes no agent or followed-topic wake
	// report, since the grant may not publish the wake topic (reportNoRecordWake, reportFollowedWakes).
	edge *edgeGrant
	// forwardRole publishes a role-lane envelope to the holder's agent subject under msgID, its
	// Nats-Msg-Id when not empty, and returns the wait for its outcome; main.go wires
	// startRoleForward(client, clock.Real()). The forward counts as delivered once the stream acknowledges
	// storing it, which is what its wait returns the acknowledgement for: the sequence of the copy
	// the stream holds under msgID, and Duplicate where an earlier forward stored it. The wait's
	// error wraps errEarlierAttemptInProcess (earlierAttemptInProcess) when the stream refused a
	// send of the forward as still in process under an earlier forward under msgID and timeout
	// ended, or a later send failed, before an answer named that forward's copy: a forward under
	// msgID reached the stream and may yet be stored, whether or not the error also wraps
	// bus.ErrForwardNotStored. Otherwise the wait's bus.ErrForwardNotStored means the stream did
	// not acknowledge storing it inside timeout, or before ctx was cancelled, and
	// bus.ErrRequestLostWithConnection, from the publish or from the wait
	// (bus.Client.StartRequestStoredWithin, bus.PendingForward.Wait), means the connection was lost
	// before the publish's flush or the stream's acknowledgement came back: a forward whose publish
	// had gone out may have been stored, and its reply was lost with the connection. Any other
	// error, returned by the publish (a raw nats.ErrTimeout from its flush included) or by the wait,
	// means the forward is not known to have left this process. A cancel of ctx ends the publish
	// where it is and the wait at once: the role lane passes its stop context
	// (roleForwarder.stopCtx), so a forward in flight at the stop does not run out its window.
	forwardRole roleForwardStart
	// roleForwards runs the role lane's forwards off its handler (roleForwarder); every delivery
	// path hands its forwards to it, so it is always set: wireRoleForwarder builds it from the
	// configuration it reports through, once that configuration is otherwise built, and main.go
	// and every test alike wire it there.
	roleForwards *roleForwarder
	registry     *store.Registry
	// claims is what the role lane reads a role's claim from (roleClaimStore): nil in the
	// listener, which reads registry, and a test's own where it stands in for a claim read that
	// does not answer.
	claims roles.ClaimStore
	// streamCaptures is what the role lane reads the deployed stream's capture of a forward's
	// subject with (readStreamCaptures): nil in the listener, which reads it through client, and a
	// test's own where it watches how that read ends.
	streamCaptures streamCapturesRead
	sessions       *session.SessionRegistry
	// followedWakes is shared by this listener's handlers, including a durable rebind: the
	// followed-topic reports of the current interval, and the one read of each woken session's
	// registry entry that interval's reports take their project from (followedWakeMemo.project).
	followedWakes *followedWakeMemo
	// wakesWithoutProject counts the wake reports the delivery paths decide that name no project
	// the listener knows (wakesWithoutProjectMetric): the durable's agent wakes
	// (reportNoRecordWake), the followed-topic wakes (reportFollowedWakes) and the sweep's role
	// wakes (raiseKeptRoleWake). main.go sets the counter its routes count on too
	// (listenerDeps.wakesWithoutProject); nil counts nothing.
	wakesWithoutProject *metrics.Counter
	// known is the known-session store a handover pass reads both sessions' last registrations
	// from (handoverStands), the store listenerDeps.known is; nil on a listener with no store,
	// whose handover passes copy nothing and end at their first judge, as on a store whose bucket
	// is not open, and in a test config that runs no handover record.
	known             *session.KnownSessions
	machineID         string
	dedupeCache       *dedupe.Cache
	attemptCache      *dedupe.Cache
	logger            *logging.Logger
	messagesReceived  *metrics.Counter
	messagesDelivered *metrics.Counter
	messagesNAKed     *metrics.Counter
	// fanoutUnresponsiveSkips counts the topic fan-outs this listener skipped because the session
	// that registered the interest is past the live window (fanoutDelivery): the message is stored
	// for that session all the same. It is not a failed delivery: the count says how much of a
	// box's traffic is going to sessions that have stalled, every message of it kept for the
	// session to read when it answers again.
	fanoutUnresponsiveSkips *metrics.Counter
	deliveryDuration        *metrics.Histogram
	// roleKeptExpired counts the kept role copies a walk dropped at the end of their keep windows
	// (envoy_role_kept_expired_total, keptRoleDroppedReport), whether or not a session held the
	// role, under two labels: kept_by, listener, dispatch_outbox for a copy Dispatch's outbox
	// kept (bus.KeptCopyOutbox), or dispatch_keep_for for a copy Dispatch asked the listener to
	// keep (bus.KeptCopyDispatchKept), a copy a Legion daemon asked a keep time for counting as
	// the listener's; and stale, true for a copy no walk had claimed whose
	// window ended more than an hour before the walk that dropped it (roleKeepStaleAfter).
	// A listener copy dropped with stale false is one whose sender is sent a dead letter when
	// its publish named one. A copy Dispatch answers for gets an expiry notice even when
	// stale, a copy of its delivery of a post (bus.KeptCopyDispatchDelivery) among them.
	// A reading that climbs says messages kept for roles go unread by any holder in their windows.
	roleKeptExpired *metrics.Counter
	// roleKeptExpiredUnaccounted counts the kept role copies a walk ended telling no one
	// (envoy_role_kept_expired_unaccounted_total): a copy the listener kept whose publish named no
	// source session (bus.KeptCopyUnanswered), owed no dead letter or expiry notice. The walk
	// logs at ERROR when the copy ends at its hour, on a delivery-mode refusal, or at a
	// terminal key conflict. An hour-end drop also increments roleKeptExpired.
	roleKeptExpiredUnaccounted *metrics.Counter
	// roleDeadLetters counts the dead letters a walk sent the sender of a kept copy it dropped
	// (envoy_role_dead_letters_total, endKeptCopyWithDeadLetter), under the label result: stored
	// for one the stream took, refused for one it refused for good, which is not sent again.
	roleDeadLetters *metrics.Counter
	// roleKeptExpiryNotices counts the expiry notices a walk sent Dispatch for a copy Dispatch
	// answers for that it dropped (envoy_role_kept_expiry_notices_total,
	// endKeptCopyWithExpiryNotice): a copy Dispatch's outbox kept, a copy of Dispatch's delivery
	// of a post, or a copy kept for a keep_for time. A walk drops one at the end of its keep
	// window, on a delivery-mode refusal or at a terminal key conflict. The result label is
	// stored for a notice the stream took, or refused for one it refused for good and is not sent again.
	roleKeptExpiryNotices *metrics.Counter
	// roleKeptUndecodable counts the kept copies a walk ended because no read can decode them
	// (envoy_role_kept_undecodable_total, judgeKeptRoleCopy).
	roleKeptUndecodable *metrics.Counter
	// roleKeptSweepWalked counts the kept copies the kept-role sweep's walks read
	// (envoy_role_kept_sweep_walked_total, walkKeptCopies), one stream read each. Each walk reads
	// from where the last completed pass left off through the newest kept copy at walk start.
	// A large increase each pass means the walk starts far behind the newest kept copy.
	roleKeptSweepWalked *metrics.Counter
	// roleKeptSweepPasses counts the kept-role sweep's completed passes
	// (envoy_role_kept_sweep_passes_total, keptRoleSweep.advance).
	roleKeptSweepPasses *metrics.Counter
	// roleKeptSweepHoldAge is the age, in seconds, of the kept copy the sweep's next walk starts at
	// because a lane the sweep cannot say is finished holds it there
	// (envoy_role_kept_sweep_hold_age_seconds, keptRoleSweep.advance), 0 when no copy holds the walk;
	// a pass sets it once it has completed. A copy can hold the walk for its keep window plus
	// one interval, so a reading past two hours can be normal for a copy kept up to three hours.
	// Past its keep window plus an hour, it is a lane no handover ends.
	roleKeptSweepHoldAge *metrics.Gauge
	// roleLateAcceptances counts the replacements stored late that recovery accepted after its
	// copy check (envoy_role_late_acceptances_total, passLateReplacement), under the label copy:
	// stored where the stream stored the replacement's takeover copy, stood where one already
	// stood. Each such replacement can reach the role's holder twice, or reach two sessions.
	roleLateAcceptances *metrics.Counter
	// roleRecoveryMarksPassed counts the marked replacements recovery's copy check sent it past
	// (envoy_role_recovery_marks_passed_total, passLateReplacement), a recovery run again from the
	// same original counting a replacement it passed before again. Each one a relay had sent its
	// holder is one more delivery of the message under one event id.
	roleRecoveryMarksPassed *metrics.Counter
	// takeoverFaults holds the takeover copy's test seams (takeoverFaultSet), shared by every copy
	// of this configuration - its routes, relays and sweep - and nil in main.go, which forces no
	// fault.
	takeoverFaults *takeoverFaultHooks
	// consumerGrant answers whether this listener's NATS user holds the session consumers' calls,
	// which decides whether it runs takeover passes (passRecords). It is required, but it is refused
	// only when first asked, not when a handler is built: a configuration without it panics at its
	// first claim handover or sweep pass (holdsConsumerGrant). main.go makes it inside this
	// configuration's literal and sets its answer to its session delivery's holdsConsumerGrant once
	// that is open, so every copy of the configuration reads that one answer. A test rig sets an
	// answer of its own, and may set it again over an earlier one.
	consumerGrant *consumerGrantAnswer
	// keepPublish is the stored publish a keep (keepRoleMessageAt) and a takeover's copy
	// (keepTakenRoleFrame) make onto a role's kept lane, and a handover makes onto the next
	// session's subject: main.go and the test configurations use bus.Client.PublishStoredAckKeptFor,
	// while a test that answers that publish itself replaces it on its copy.
	keepPublish keptRolePublish
	// publishDeadLetter stores a dead letter, item, on subject - the agent subject of the session
	// whose kept copy a walk dropped - under the Nats-Msg-Id msgID, and returns the stream's
	// refusal or failure; a duplicate the stream drops is no error (endKeptCopyWithDeadLetter).
	// main.go sets it to client.PublishStoredAs, and so does every test that builds a config,
	// while a test that must fail a dead letter's publish alone, with the cursor's writes going
	// through, replaces it on its copy.
	publishDeadLetter func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error
	// publishExpiryNotice stores notice, the expiry notice of a copy Dispatch answers for that a
	// walk dropped (an outbox copy, or a copy of Dispatch's delivery of a post), on its role's
	// expiry subject under the copy's own message id, and returns the stream's refusal or
	// failure; a duplicate the stream drops is no error (endKeptCopyWithExpiryNotice). main.go
	// sets it to client.PublishKeptCopyExpiry, and so does every test that builds a config, while
	// a test that stops a walk at the notice - before it, or after it and before the confirm -
	// replaces it on its copy.
	publishExpiryNotice func(ctx context.Context, notice bus.KeptCopyExpiry) error
	// unplaceableRetryWindow is the one wait a message on the agent subject of a session with no
	// record takes before this listener decides it (noRecordAgentDelivery,
	// decideNoRecordAgentMessage): hands it to a stopped Legion agent's daemon, or reports the
	// session's wake. It is also the wait a message takes before it comes back after a read of the
	// record that did not answer, or after a wake report the stream did not store. main.go reads it
	// from ENVOY_UNPLACEABLE_RETRY_WINDOW, defaulting to defaultUnplaceableRetryWindow. A window at
	// or below zero - what a caller that does not set this field asks for - is no wait: the message
	// is decided at the first delivery (agentWait).
	unplaceableRetryWindow time.Duration
	// consumerHold is how long a copy on a session's agent subject that the session's own consumer
	// holds is held in the stream before this listener reads whether that consumer took it
	// (decideConsumerCopy, consumer_hold.go). main.go sets consumerCopyHold. At or below zero -
	// what a caller that does not set this field asks for - it is consumerCopyHold (copyHold):
	// there is no configuration that holds nothing, since a copy acknowledged unheld is the wake
	// this hold exists to keep. A test that drives a held copy's next delivery itself sets a hold
	// no row waits out.
	consumerHold time.Duration
	// deferredUnplaceable is the set of agent messages this listener holds back for that wait
	// right now, the budget unplaceableDeferralCap bounds. It is required: main.go makes one and
	// sets it once, in its deliveryConfig, so every handler built from that config - the role
	// lane's core handler, the durable's, and the one the self-health rebind builds after a NATS
	// flap - draws on the one budget. listenerDeliveryHandler refuses a config without one rather
	// than drawing a private set, since a set per handler is a second budget beside the first on
	// the very rebind the set must survive. A test that builds a config sets its own.
	deferredUnplaceable *unplaceableDeferrals
	// roleKeepDrains holds one guard per role, so two drains of one role inside this listener do
	// not walk that role's kept lane together and read the same copy twice (drainKeptRole).
	// Across listeners the guard is the kept lane's cursor: each drain claims a copy by advancing
	// the cursor under a compare-and-swap before it forwards it, and the loser of that claim stops
	// (bus.ErrCursorMoved, roleKeepLaneCursor.write). It is required, as deferredUnplaceable is:
	// main.go makes one and sets it once, so every handler and every route built from that config
	// guards one set of roles. A test that builds a config sets its own.
	roleKeepDrains *roleKeepGuards
	// handoff hands an agent-subject message with no session record to the stopped Legion agent's
	// daemon in place of its wake (decideNoRecordAgentMessage); nil hands nothing off. Its Legion
	// agent registry is the one the delivery's agent and followed-topic wakes read a session's
	// project from where no hand-off read the entry (agentWakeProject); with none, those wakes read
	// no registry and are unread.
	handoff *legionHandoff
	// handoffGiveUpWindow bounds one hand-off that decision makes (offerAgentDeliveryToLegion):
	// its registry reads and its publish, retries of an id still in process included. A test that
	// runs a give-up out to its window shortens it on its copy; at or below zero it is
	// legionHandoffGiveUpWindow (handoffWindow), the bound main.go and the tests' delivery harness
	// (newListenerDeliveryHarnessOn) set.
	handoffGiveUpWindow time.Duration
	// handoffGiveUpClock sets the clock for that window. Nil uses the real clock.
	handoffGiveUpClock clock.Timeouts
	// now is the listener's clock, which a kept copy's age and the end of its keep window are measured
	// by, against the time the stream stored the copy: the keep's answer (storeKeptRoleCopy), the
	// handovers the claim route, the keep, a registration that makes a holder live again,
	// the session relay (sessionRelays.takeOverFrame) and a takeover pass (runTakeoverPass)
	// start (runKeptRoleDrain, and runTakenRoleDrain for a claim that lands) and the sweep's
	// (sweepKeptRoleLanes), and the sweep's repeated wake report, which it dates and names the
	// interval of (raiseKeptRoleWake). It is required: main.go sets it to time.Now, and so does
	// every test whose config reaches a read of it; a config a test builds only for a call that
	// takes its clock as an argument (judgeKeptRoleCopy) or reads none (handOverDirectFrame) leaves
	// it unset. A test that must cross a copy's keep window moves this clock, or hands a clock of
	// its own to the call it makes (drainKeptRole, handOverKeptRole, walkKeptRole,
	// judgeKeptRoleCopy), rather than waiting out the window, since the store time is the stream's
	// own and no caller chooses it.
	now func() time.Time
	// clock is what the delivery paths' own bounds and pauses are measured on: the role
	// holder's read bounds (listenerClaimReadTimeout for a claim read, roleHolderReadTimeout for
	// a session read) of each claim and session read the role lane, the kept lane and the
	// takeover passes make, the agent delivery's session read (deliverySessionReadTimeout), the
	// one attempt (wakeReportAttemptBound) of the agent delivery's wake report (storeAgentWake,
	// reportNoRecordWake) and of the sweep's repeated role wake report (publishSweptRoleWake,
	// raiseKeptRoleWake), the write window of each takeover and handover record
	// (takeoverRecordWindow), a pass's read of a known-session record (handoverReadBound,
	// recordedPrincipal), the window of the relay's copy to the kept lane (roleKeepPublishWindow,
	// relayCopyFrame) and of each withdrawal mark's publish (roleForwardTimeout,
	// publishWithdrawalMark), the read of a prompt frame's withdrawal fact (roleForwardTimeout,
	// readPromptWithdrawal) and each publish of that fact (roleForwardTimeout and its in-process
	// pause, publishPromptWithdrawal), the late frame's duplicate check, which publishes the
	// frame's takeover copy and reads the mark it met (roleForwardTimeout each,
	// lateFrameWithdrawn), the kept lane's own windows - a keep's (roleKeepPublishWindow,
	// keepRoleMessageAt), a handover's discovery of the role's lanes (roleKeepDrainWindow,
	// keptRoleLanes), its holder resolution (roleKeepHolderWindow) and a whole handover
	// (roleKeepHandoverWindow), but not a walk's or a lane-head read's (roleKeepDrainWindow, whose
	// doc says why) - the pauses a kept-lane handover waits between its walks
	// (roleKeepDrainBackoff, bus.KeptRoleClaimWindow),
	// the pause before a publish is made again under a message id the stream refused as still in
	// process (inProcessPause, publishPastInProcess) for the keep's publish (storeKeptRoleCopy), a
	// handover's copy to the successor (handOverDirectFrame) and a takeover's copy and withdrawal
	// mark (keepTakenRoleFrame, withdrawLateForward), the kept-role sweep's loop, which reads
	// the time and waits for each pass on it (startKeptRoleSweep, startSweep), and the role lane's
	// stop deadline: keepBy and the end of the handler's keeps at it (roleForwarder.keepHeldNow),
	// a parked message's end under it (keepHeld), a pinned message's share of it for its forward
	// once more (reforwardShare) and the drain's wait (roleLane.drain). It is nil in main.go,
	// and clk reads it as clock.Real then. A test that asserts one of those bounds or pauses sets a
	// clocktest.Fake here before it wires the role forwarder (wireRoleForwarder copies the
	// configuration), waits for the deadline armed on it (clocktest.Fake.AwaitArmedAt) and moves
	// the fake past it, rather than waiting it out on the machine's clock; every other bound, pause
	// and loop on this list then waits on that fake too, and ends only where the test moves it. A
	// test that only must not be ended by a bound its machine outlasted sets a clock whose bounds
	// nothing moves and whose pauses run on the machine's clock (heldBounds, in the role takeover
	// and role claim tests). A copy's age is measured on now, not on this clock.
	clock clock.Clock
	// keptScanMax is how many copies one walk of a role's kept lane reads (walkKeptRole), one
	// takeover pass reads from the previous holder's agent subject (runTakeoverPass), and the
	// sweep's read for a copy that wakes a role reads (raiseKeptRoleWake). At or below zero it
	// is roleKeepScanMax (keptScanBound), which main.go and every configuration that does not
	// set it hold. A test that must walk past the bound sets a few here rather than storing
	// hundreds of copies.
	keptScanMax int
	// keptDrainMax is how many kept copies one walk forwards (walkKeptRole). At or below zero it
	// is roleKeepDrainMax (keptDrainBound). A test that must hand over a lane longer than one
	// walk sets a few here.
	keptDrainMax int
	// withdrawalScans is how far each read for a frame's withdrawal mark that ran out its bound
	// read of the frame's kept lane (withdrawalMarkAfter), shared by every copy of this
	// configuration, so the next read for that frame goes on from there. main.go sets one; a
	// configuration with none keeps no progress, and every such read starts at its frame.
	withdrawalScans *withdrawalScans
}

// clk is the clock cfg's own bounds and pauses are measured on: the one a test set, and
// clock.Real for a configuration built without one, which main.go's is.
func (cfg listenerDeliveryHandlerConfig) clk() clock.Clock {
	if cfg.clock == nil {
		return clock.Real()
	}
	return cfg.clock
}

// keptScanBound is how many copies one read of a kept lane or a takeover pass reads under cfg:
// keptScanMax where a test set one, and roleKeepScanMax otherwise.
func (cfg listenerDeliveryHandlerConfig) keptScanBound() int {
	if cfg.keptScanMax > 0 {
		return cfg.keptScanMax
	}
	return roleKeepScanMax
}

// keptDrainBound is how many kept copies one walk forwards under cfg: keptDrainMax where a test
// set one, and roleKeepDrainMax otherwise.
func (cfg listenerDeliveryHandlerConfig) keptDrainBound() int {
	if cfg.keptDrainMax > 0 {
		return cfg.keptDrainMax
	}
	return roleKeepDrainMax
}

// wireRoleForwarder builds the role forwarder every delivery path hands its forwards to and
// returns cfg carrying it. The forwarder keeps the configuration it is built from by value, so a
// caller wires it last, once every seam of cfg is set: a seam set after this is one the forwarder
// does not have. It has no loop to stop; the role lane's drain waits for the forwards it holds
// (roleLane.drain).
func wireRoleForwarder(cfg listenerDeliveryHandlerConfig) listenerDeliveryHandlerConfig {
	cfg.roleForwards = newRoleForwarder(cfg)
	return cfg
}

// holdsConsumerGrant is cfg.consumerGrant's answer (passRecords). A configuration without one is
// refused, since no answer a listener makes up for itself is the one main.go wires.
func (cfg listenerDeliveryHandlerConfig) holdsConsumerGrant(ctx context.Context) (bool, error) {
	if cfg.consumerGrant == nil {
		panic("listener configuration without its consumer-grant answer (consumerGrant)")
	}
	return cfg.consumerGrant.holds(ctx)
}

// consumerGrantAnswer is where every copy of a listener's configuration reads whether its NATS
// user holds the session consumers' calls (listenerDeliveryHandlerConfig.consumerGrant). main.go
// makes it inside the configuration's literal, which its role forwarder copies at once, and sets
// the answer once the session delivery it reads from is open, before /v1 opens, before the sweep
// starts and before the durable binds, which are its callers (passRecords, readsSessionConsumers).
// A later set replaces the answer for every copy; a test rig uses that to put its own session
// delivery's answer over the harness's.
type consumerGrantAnswer struct {
	answer atomic.Pointer[func(context.Context) (bool, error)]
	// refused says whether the user's refusal of those calls is known (setRefused): main.go
	// sets the session delivery's refusal episode (sessionDelivery.grantRefused), so a no that
	// a read with no answer gave can be told from the server's refusal.
	refused atomic.Pointer[func() bool]
}

// set makes holds the answer.
func (a *consumerGrantAnswer) set(holds func(context.Context) (bool, error)) { a.answer.Store(&holds) }

// setRefused makes refused what knownRefused reads.
func (a *consumerGrantAnswer) setRefused(refused func() bool) { a.refused.Store(&refused) }

// holds is the answer. One asked before any is set is refused: a listener that answered no would
// run no takeover pass anywhere and say nothing, and one that answered yes would run passes its
// user may be refused, so a lost set in main.go fails at the first claim or sweep that asks.
func (a *consumerGrantAnswer) holds(ctx context.Context) (bool, error) {
	holds := a.answer.Load()
	if holds == nil {
		panic("listener consumer-grant answer asked before main.go set it (consumerGrantAnswer.set)")
	}
	return (*holds)(ctx)
}

// knownRefused reports whether the server is known to refuse the user the session consumers'
// calls: the answer setRefused set, and false where none is set, since a no from holds alone may
// be a read that did not answer.
func (a *consumerGrantAnswer) knownRefused() bool {
	refused := a.refused.Load()
	return refused != nil && (*refused)()
}

type deliveryMode uint8

const (
	coreDelivery deliveryMode = iota
	durableDelivery
)

// durableRetryDelay is how long the server waits to deliver again a durable message whose
// delivery asked for a retry: a topic fan-out to a live session that failed (fanoutDelivery). A
// message on an agent subject never asks for it; it waits agentWait at most.
const durableRetryDelay = 30 * time.Second

type deliveryMessage struct {
	data []byte
	mode deliveryMode
	// msg is the NATS message: set for durableDelivery, which acknowledges it and reads its
	// subject.
	msg *nats.Msg
	// metadata is a durable message's JetStream metadata, read once by its handler: its stream
	// sequence, which says which session consumers hold it (storedSeq) and keys the slot that a
	// message held back for the agent wait or for a session's consumer takes, and its delivery
	// count, which says whether that wait is spent and whether this is the stream's last
	// delivery. It is nil for a core message, and for a durable one whose metadata will not
	// parse: such a message has nothing that bounds a wait, so an agent message reports its wake
	// at once (noRecordAgentDelivery), it is held for no consumer (decideConsumerCopy), and it is
	// in no consumer's window as far as this listener can tell (storedSeq 0).
	metadata *nats.MsgMetadata
	// heldForConsumer says that this listener held this message for a session's own consumer
	// and owes the consumer's decision at this delivery (decideConsumerCopy), as the set of
	// held-back messages reports it (unplaceableDeferrals.release). It is false for a core
	// message, for a durable one whose metadata will not parse, and for every delivery of a
	// listener that restarted since it held the message, which holds it again rather than
	// acknowledge a copy nobody may have read.
	heldForConsumer bool
	// consumerCopy is set for a durable message the durable's own gate judged a copy on a
	// session's agent subject that the session's consumer holds (durableHoldForConsumer): it is
	// decided by the hold and never by a delivery path (listenerDeliveryHandler).
	consumerCopy bool
}

// storedSeq is the stream sequence of a durable message, which decides whether a session's
// consumer holds it (session.SessionEntry.ConsumerHoldsStored): 0 for a core message, and for a
// durable one whose metadata will not parse, so such a message is delivered rather than left to a
// consumer that may not hold it.
func (message deliveryMessage) storedSeq() uint64 {
	if message.metadata == nil {
		return 0
	}
	return message.metadata.Sequence.Stream
}

// finalize makes core delivery's loss-on-failure semantics explicit: only a
// durable JetStream message receives an acknowledgement or retry request. A role-lane message is
// core NATS, sent once to whoever was subscribed, so nothing acknowledges or retries it.
// A retry takes the standard delay; a path that needs its own asks for it through finalizeAfter.
func (message deliveryMessage) finalize(retry bool) {
	if message.mode != durableDelivery {
		return
	}
	if retry {
		_ = message.msg.NakWithDelay(durableRetryDelay)
		return
	}
	_ = message.msg.Ack()
}

// finalizeAfter asks the stream to redeliver this message after delay, for a path whose own
// bound sets the pace of its retries rather than finalize's standard one: the agent wait of a
// message to a session with no record, and the hold a copy takes for its session's consumer
// (consumerCopyHold). Like finalize, it does nothing to a core message: nothing redelivers one,
// so there is no request to make.
func (message deliveryMessage) finalizeAfter(delay time.Duration) {
	if message.mode != durableDelivery {
		return
	}
	_ = message.msg.NakWithDelay(delay)
}

// jetStreamDeliveryHandler is the durable's handler. It reads the message's JetStream metadata
// once, for the paths that bound themselves by its delivery count and for the stream sequence that
// says which session consumers hold it. A message no session needs from the durable
// (durableNeedsDelivery) is acknowledged before it is decoded, each session that takes it another
// way counted as a skipped delivery, as the delivery paths count it. A copy a session's own
// consumer holds is decoded and decided by the hold alone (durableHoldForConsumer,
// consumer_hold.go), never by a delivery path.
//
// Right after the metadata is read, every delivery gives back the slot its message took when this
// listener held it back, before any path decides the message or takes a slot:
// the delivery itself is what freed the slot, not what this delivery decides to do with the
// message. So a session that registered during the wait, whose message is acknowledged here, does
// not leave its slot taken until it expires. The release is keyed on the message, so a delivery
// this listener never held back - a first one, or a redelivery an expired AckWait produced -
// gives nothing back, and it answers whether the message carries a consumer-hold mark, which the
// paths below read (deliveryMessage.heldForConsumer).
func jetStreamDeliveryHandler(cfg listenerDeliveryHandlerConfig) nats.MsgHandler {
	handler := listenerDeliveryHandler(cfg)
	return func(msg *nats.Msg) {
		// A hand-off (notifications.legion.<project>.agents.<session>) is the Legion daemon's to
		// read, and holds no envelope, so every listener's durable acknowledges it unread.
		if isLegionHandoffSubject(msg.Subject) {
			_ = msg.Ack()
			return
		}
		message := deliveryMessage{data: msg.Data, mode: durableDelivery, msg: msg}
		if metadata, err := msg.Metadata(); err == nil {
			message.metadata = metadata
			message.heldForConsumer = cfg.deferredUnplaceable.release(metadata.Sequence.Stream)
		}
		verdict, skipped := durableNeedsDelivery(cfg, msg.Subject, message.storedSeq(), message.heldForConsumer)
		switch verdict {
		case durableAcknowledge:
			for range skipped {
				cfg.messagesDelivered.Inc([2]string{"delivery_status", "skipped"})
			}
			_ = msg.Ack()
			return
		case durableHoldForConsumer:
			message.consumerCopy = true
		}
		handler(message)
	}
}

func coreNATSDeliveryHandler(cfg listenerDeliveryHandlerConfig) nats.MsgHandler {
	handler := listenerDeliveryHandler(cfg)
	return func(msg *nats.Msg) {
		handler(deliveryMessage{data: msg.Data, mode: coreDelivery})
	}
}

type deliveryExceptionPayload struct {
	OriginalTopic    string `json:"original_topic"`
	EventID          string `json:"event_id"`
	Reason           string `json:"reason"`
	RecipientSession string `json:"recipient_session,omitempty"`
	PayloadSummary   string `json:"payload_summary"`
	Payload          string `json:"payload"`
	DedupeKey        string `json:"dedupe_key"`
	Source           string `json:"source"`
	SourceSession    string `json:"source_session"`
}

func isControlTopic(topic string) bool {
	return strings.HasPrefix(topic, contracts.RoleTopicPrefix)
}

func isExceptionsTopic(topic string) bool {
	return strings.HasPrefix(topic, bus.ExceptionTopicPrefix)
}

// deliveryExceptionEnvelope builds one exception envelope keyed to the original topic
// (ExceptionTopicPrefix+item.Topic). It is the one place the shape the Legion daemon's consumer
// decodes (packages/daemon/internal/daemon/notice_exceptions.go, roleLaneException) is written, so
// the delivery path (publishDeliveryException) and the publish route's unheld-role refusal
// (publishRefusalException, role_lane_refusal.go) cannot drift apart.
//
// Each exception is an event of its own: a new event id (id.New), and the dedupe key
// envoy.exception.<that id>. So no exception is named after the message it reports. Its
// SourceEventID, and its payload's event_id and dedupe_key, name that message.
//
// The exception carries the original machine payload, so a large original would make an envelope
// past the server's max payload, which NATS refuses whole (bus.ErrTooLarge). The delivery path has
// always carried it and keeps doing so; a caller that must not fail that way passes a bound, and a
// payload past it is left out rather than carried (payload_summary still names the message).
// bound 0 carries the payload whatever its size.
func deliveryExceptionEnvelope(item contracts.Envelope, reason, recipientSession string, bound int) (contracts.Envelope, error) {
	carried := item.Payload
	if bound > 0 && len(carried) > bound {
		carried = ""
	}
	payload, err := json.Marshal(deliveryExceptionPayload{
		OriginalTopic:    item.Topic,
		EventID:          item.EventID,
		Reason:           reason,
		RecipientSession: recipientSession,
		PayloadSummary:   item.PayloadSummary,
		Payload:          carried,
		DedupeKey:        item.DedupeKey,
		Source:           item.Source,
		SourceSession:    item.SourceSession,
	})
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("marshal delivery exception: %w", err)
	}
	exceptionID := id.New()
	exception := contracts.Envelope{
		EventID:        exceptionID,
		Source:         "envoy",
		SourceEventID:  item.EventID,
		Topic:          bus.ExceptionTopicPrefix + item.Topic,
		DedupeKey:      "envoy.exception." + exceptionID,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "delivery exception: " + reason,
		Payload:        string(payload),
		TraceID:        id.New(),
	}
	if err := exception.Validate(); err != nil {
		return contracts.Envelope{}, fmt.Errorf("validate delivery exception: %w", err)
	}
	return exception, nil
}

// publishDeliveryException publishes item's delivery exception for reason, on the transport its
// own lane takes (bus.Client.Publish, bus.Client.UsesCoreTransport): the stream stores the lane
// of a team topic, and a role lane's exception keeps core NATS, since no stream subject captures
// it. Every fanout refusal took core NATS until team topics were stored, which keeps nothing: the
// report of a team message reached only a reader subscribed at that moment, where the stream's
// copy reaches a session's consumer whenever that session comes back. No message on an agent
// subject raises one: the session's own consumer delivers it (agentSubjectDelivery).
//
// It runs inside a delivery handler, which has no request deadline of its own, so it keeps the
// publish's own bound and carries the original payload whatever its size.
func publishDeliveryException(client *bus.Client, item contracts.Envelope, reason, recipientSession string) error {
	exception, err := deliveryExceptionEnvelope(item, reason, recipientSession, 0)
	if err != nil {
		return err
	}
	if err := client.Publish(exception); err != nil {
		return fmt.Errorf("publish delivery exception: %w", err)
	}
	return nil
}

// deliveryOutcome bundles one delivery attempt's bookkeeping: the metrics
// label to record, the log line to emit, whether to publish a delivery
// exception (and how an exception-publish failure should be treated), and
// which cache entries to update. Each branch of the three delivery paths
// below produces one of these; applyDeliveryOutcome performs the mechanical
// side effects so they happen in exactly one place.
type deliveryOutcome struct {
	// sessionID keys the attempt/dedupe cache updates below; "" when this
	// outcome has none (e.g. a role that was never assigned a holder).
	sessionID string
	// metricStatus is the messagesDelivered "delivery_status" label; ""
	// skips the increment entirely.
	metricStatus string
	// duration, when non-nil, is observed against cfg.deliveryDuration under
	// metricStatus (only the direct-agent and fanout paths time attempts).
	duration *metrics.Timer
	// log renders this outcome's operator-facing line; nil emits nothing.
	log func(logger *logging.Logger)

	// exceptionReason, when non-empty, publishes a delivery exception via
	// publishDeliveryException for control topics. fanoutRefusal publishes one for this terminal
	// fanout outcome on any topic, each on the transport its own lane takes. An edge listener
	// withholds one whose lane its grant does not publish (edgeGrant.publishesException), and the
	// outcome is otherwise applied as it would be had the exception gone out.
	exceptionReason string
	fanoutRefusal   bool
	// exceptionFailureClearsAttempt: an exception-publish failure clears the
	// attempt-cache entry, independent of (and possibly in addition to)
	// clearAttempt below.
	exceptionFailureClearsAttempt bool

	// recordAttempt records the attempt-cache entry, before the exception below so that a failure
	// to publish it can clear the record again (exceptionFailureClearsAttempt).
	recordAttempt bool
	// clearAttempt unconditionally rolls back the attempt-cache record.
	clearAttempt bool
	// recordDedupe marks the dedupe-cache entry as sent.
	recordDedupe bool
	// retry is whether this outcome asks for the attempt to be retried
	// (NAKed).
	retry bool
}

// applyDeliveryOutcome performs the bookkeeping every delivery attempt
// shares — metrics, duration, logging, exception publication, and
// attempt/dedupe cache updates — and reports whether the attempt should be
// retried (NAKed).
func applyDeliveryOutcome(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, outcome deliveryOutcome) bool {
	if outcome.recordAttempt {
		cfg.attemptCache.Record(item.DedupeKey, outcome.sessionID)
	}
	if outcome.metricStatus != "" {
		cfg.messagesDelivered.Inc([2]string{"delivery_status", outcome.metricStatus})
		if outcome.duration != nil {
			outcome.duration.ObserveDuration(cfg.deliveryDuration, [2]string{"delivery_status", outcome.metricStatus})
		}
	}
	if outcome.log != nil {
		outcome.log(cfg.logger)
	}
	if outcome.exceptionReason != "" && !isExceptionsTopic(item.Topic) && (isControlTopic(item.Topic) || outcome.fanoutRefusal) {
		if !cfg.edge.publishesException(item) {
			cfg.edge.withhold(cfg.logger, item, outcome.exceptionReason)
		} else if err := publishDeliveryException(cfg.client, item, outcome.exceptionReason, outcome.sessionID); err != nil {
			cfg.logger.Error(exceptionPublishFailedLine, slog.String("error", err.Error()), slog.String("topic", item.Topic))
			if outcome.exceptionFailureClearsAttempt {
				cfg.attemptCache.Clear(item.DedupeKey, outcome.sessionID)
			}
		}
	}
	if outcome.clearAttempt {
		cfg.attemptCache.Clear(item.DedupeKey, outcome.sessionID)
	}
	if outcome.recordDedupe {
		cfg.dedupeCache.Record(item.DedupeKey, outcome.sessionID)
	}
	return outcome.retry
}

// listenerDeliveryHandler decodes and validates the envelope (decodeStoredEnvelope, the rules the
// relay of a session's consumer reads a stored message under too), then routes it to exactly one
// of the three delivery paths based on its topic: a role lane (arbitrated to whichever session
// currently holds the role), a direct agent subject, or the general interest fanout. Before all
// three, a copy left to a session's own consumer is decided by the hold alone
// (deliveryMessage.consumerCopy, consumer_hold.go): this listener delivers it to nobody, and what
// it owes is the session's wake where that consumer did not take it.
//
// cfg arrives by value, so every handler built from one config shares the set of agent messages
// held back for the agent wait and for the sessions' consumers, the guards one role's drains
// take, and the memo of the
// followed-topic wakes the stream stored (followedWakeMemo), only because each field is a
// pointer; a config without any of them is a programming error, refused here at construction
// rather than at the first wait, the first drain or the first followed-topic wake.
func listenerDeliveryHandler(cfg listenerDeliveryHandlerConfig) func(deliveryMessage) {
	if cfg.deferredUnplaceable == nil {
		panic("listener delivery handler built without its deferral set (deferredUnplaceable)")
	}
	if cfg.roleKeepDrains == nil {
		panic("listener delivery handler built without its kept-lane drain guards (roleKeepDrains)")
	}
	if cfg.followedWakes == nil {
		panic("listener delivery handler built without its followed-topic wake memo (followedWakes)")
	}
	return func(message deliveryMessage) {
		var item contracts.Envelope
		if err := decodeStoredEnvelope(message.data, &item); err != nil {
			cfg.logger.Error("listener decode failed", slog.String("error", err.Error()))
			message.finalize(false)
			return
		}
		// A copy on a session's agent subject that the session's own consumer holds is held in
		// the stream until that consumer takes it, and then acknowledged or reported
		// (decideConsumerCopy). It is decided here, before the lines and the counter below, where
		// the acknowledgement it replaces was made before them too (jetStreamDeliveryHandler),
		// and before the caches the paths below read: a copy this listener holds owes its
		// decision whatever a cache says of its key.
		if message.consumerCopy {
			decideConsumerCopy(cfg, message, item, agentSubjectSession(message.msg.Subject), nil)
			return
		}
		cfg.messagesReceived.Inc([2]string{"source", item.Source}, [2]string{"topic_prefix", metrics.TopicPrefix(item.Topic)})
		cfg.logger.Info("listener received", slog.String("source", item.Source), slog.String("source_session", item.SourceSession), slog.String("topic", item.Topic), slog.String("event_id", item.EventID), slog.String("payload_summary", item.PayloadSummary))
		// The stream captures every agent subject, so it also stores each forward a sender made to
		// a session's agent subject while keeping the envelope's own topic: a role message the
		// lane or the publish route forwarded to its holder. The stored copy is the holder's own,
		// delivered by the relay of its session consumer, so this listener delivers it to nobody
		// and never arbitrates it again; it is decided as every message on that session's agent
		// subject is (storedForwardDelivery), by the session the subject names rather than by the
		// role topic the envelope keeps, so a holder whose process had ended is woken for the
		// message it was forwarded.
		if message.mode == durableDelivery && strings.HasPrefix(message.msg.Subject, contracts.AgentTopicPrefix) && item.Topic != message.msg.Subject {
			storedForwardDelivery(cfg, message, item, agentSubjectSession(message.msg.Subject))
			return
		}
		switch {
		case strings.HasPrefix(item.Topic, contracts.RoleTopicPrefix):
			roleTopicDelivery(cfg, message, item)
		case strings.HasPrefix(item.Topic, contracts.AgentTopicPrefix):
			agentSubjectDelivery(cfg, message, item, agentSubjectSession(item.Topic))
		default:
			fanoutDelivery(cfg, message, item)
		}
	}
}

// roleLaneClaims is the claim side of the role lane's resolution (roles.ClaimStore): the claim
// reads of claims, direct gets of the role bucket, each bounded by listenerClaimReadTimeout on its
// own, timed on clock. The lane resolves under no deadline of its own (resolveCoreRoleHolder), so
// a bound on the claim read alone leaves the holder's session read the whole of its own bound
// (roleHolderSessions.Holder), where one bound around the resolution would leave the session read
// only what the claim read had not spent: a claim read answering late would fail a session read
// that would have answered in time, which the lane reports delivery_failed with the message
// neither forwarded nor kept.
type roleLaneClaims struct {
	claims roles.ClaimStore
	clock  clock.Timeouts
}

// RoleClaim reads role's claim within ctx and listenerClaimReadTimeout (roleHolderReadTimeout in
// every deployed build), whichever ends first.
func (c roleLaneClaims) RoleClaim(ctx context.Context, role string) (store.RoleClaim, error) {
	readCtx, cancel := clock.WithShownTimeout(c.clock, ctx, listenerClaimReadTimeout)
	defer cancel()
	return c.claims.RoleClaim(readCtx, role)
}

// roleClaimStore is the store the role lane reads a role's claim from: cfg.claims where a test
// set one, and the registry otherwise.
func (cfg listenerDeliveryHandlerConfig) roleClaimStore() roles.ClaimStore {
	if cfg.claims != nil {
		return cfg.claims
	}
	return cfg.registry
}

// readStreamCaptures reads whether the deployed stream captures subject, within window and ctx:
// through cfg.streamCaptures where a test set one, and the client otherwise
// (bus.Client.ReadDeployedStreamCaptures).
func (cfg listenerDeliveryHandlerConfig) readStreamCaptures(ctx context.Context, subject string, window time.Duration) (captures, read bool) {
	if cfg.streamCaptures != nil {
		return cfg.streamCaptures(ctx, subject, window)
	}
	return cfg.client.ReadDeployedStreamCaptures(ctx, subject, window)
}

// roleResolution is how the role lane's resolution of a message's holder ended
// (resolveCoreRoleHolder).
type roleResolution int

const (
	// roleHolderLive: the role has a live holder, and the message goes on to its forward.
	roleHolderLive roleResolution = iota
	// roleMessageEnded: the resolution ended the message and reported it - kept on the role's kept
	// lane, or given up under a rule no other attempt changes.
	roleMessageEnded
	// roleMessageHeld: a read or a keep failed on NATS, so the listener does not know where the
	// message stands, and the lane holds it for another attempt (roleForwarder.hold).
	roleMessageHeld
)

// keepFailureHolds reports whether a keep that kept nothing (keepRoleLaneMessage) leaves the
// message held for another attempt: a keep that failed on NATS does, and one that a rule refuses
// however often it runs does not - a role token no claim can name (errRoleNotKeepable) and an edge
// listener, which keeps nothing (errEdgeKeepsNothing), the keep's own rules, and every rule NATS
// refuses a publish under (busRefusesForGood), the one list a forward ends on too
// (roleForwardEnded). So the publish route answers an edge's keep its no-holder 404, as it answers
// every keep a rule refuses (roleSend.noHolder), and not the 503 that has its sender send again.
func keepFailureHolds(err error) bool {
	return !errors.Is(err, errRoleNotKeepable) && !errors.Is(err, errEdgeKeepsNothing) && !busRefusesForGood(err)
}

// resolveCoreRoleHolder resolves the current live holder for a role-lane delivery
// (roles.ResolveHolder, which reads the role's claim record from the role bucket) and says how the
// resolution ended: roleHolderLive with the holder and its session entry; roleMessageEnded once it
// has applied the message's end itself; or roleMessageHeld with the error of the NATS step that
// failed, for the caller to hold the message (deliverRoleMessage). A resolution that found no live
// holder keeps the message for the role's next live holder first (keepRoleLaneMessage), in one
// decision for both give-up branches: roleKeptReason says which states a copy is kept for and
// under which reason - a role nobody claims, under roleKeptUnclaimed, and a claim whose holder is
// not live, under roleKeptLapsed with that holder named on the kept line - and a copy that was
// kept publishes no delivery exception, since the message is not lost.
//
// A claim read that did not answer forwards nothing and keeps the message too, under
// roleClaimUnread: a read that failed is no evidence that the role has no holder, nor that it has
// whichever holder a copy of the bucket names, and the lane is a core subscription with no
// redelivery, so a kept copy is how the message waits for a read that answers. Every kept copy
// goes only to a live holder: the handover the keep starts resolves the holder again and forwards
// the copy where that holder is live, and the kept-role sweep hands every lane over again each
// pass (sweepKeptRoleLanes). A handover that finds no live holder, the holder lapsed among the
// cases, forwards nothing (handOverKeptRole), so the copy then waits on the lane, with no delivery
// exception published for it, until a handover - a claim's, a keep's, the sweep's, that of the
// registration that makes a holder live again (subscribeHandler), or that of the claim route's
// refresh of a claimant that was not live (roleSetHandler) - finds a live holder: the holder
// answering again, or a successor that claimed the role. The walk that handover makes forwards
// the copy while it is inside its keep window (keptCopyWindow); once it is older, the first
// walk that reads it drops it, with a holder or without one, and reports the drop. It sends
// its sender a dead letter when one is owed or such a copy's expiry notice to Dispatch
// (judgeKeptRoleCopy).
//
// A keep that failed on NATS (keepFailureHolds), and a holder's session read that failed, end
// nothing: the listener knows of no copy of the message, so the message is held. A keep that a
// rule refuses leaves its branch as it was before the kept lane: an unclaimed role is no_holder,
// and a lapsed holder and a failed claim read are delivery_failed, each under a log line that
// names which it was, ended by held's rule for a refusal (roleForwarder.endRefused): a message an
// earlier answer of which left a stored copy possible publishes no exception, and at the stop ends
// under the stop rule. A holder that is not answering keeps its claim through all of them, kept
// copy or not: the lane takes nothing from it. Role delivery answers no caller, so it resolves
// under ctx, the context deliverRoleMessage's caller gave it: the forwarder's stop context
// (roleForwarder.stopCtx) for a delivery off the lane's handler, and context.Background() for the
// lane's handler, which the lane's own drain waits for. Each of its two reads is bounded on its own
// - the claim read by roleLaneClaims (listenerClaimReadTimeout) and the holder's session read by
// roleHolderSessions.Holder (roleHolderReadTimeout) - and the keep by roleKeepPublishWindow, and
// the stop cuts a step under the stop context that is running. A read or keep the stop cut is one
// that failed on NATS, so the message is held, and the hold parks it (roleForwarder.hold). A held
// resolution that made a keep also returns that keep's own failure, its last value, for the caller
// to record on the message it holds (roleHeld.keepAnswered); one that held on a read alone returns
// nil there, since no read stores anything.
//
// A refused keep that ends its message under the stop rule logs its failure at DEBUG, so the stop
// rule's line is the message's one ERROR (roleForwarder.resolutionKeepLevel).
func resolveCoreRoleHolder(ctx context.Context, cfg listenerDeliveryHandlerConfig, item contracts.Envelope, role string, held roleHeld) (sessionID string, holder session.SessionEntry, resolution roleResolution, cause, keepErr error) {
	resolved, err := roles.ResolveHolder(ctx, roleLaneClaims{cfg.roleClaimStore(), cfg.clk()}, roleHolderSessions{cfg.sessions, cfg.clk()}, role)
	sessionID = resolved.Holder
	// Every error the resolution returns is a *roles.ReadError naming the read that failed.
	// One that is not would still be a read that failed, so it is logged as the claim read with
	// its own error rather than left without a step to branch on.
	var failure *roles.ReadError
	if err != nil && !errors.As(err, &failure) {
		failure = &roles.ReadError{Step: roles.ClaimRead, Err: err}
	}
	if err == nil {
		if resolved.State == roles.Live {
			return sessionID, resolved.Entry, roleHolderLive, nil, nil
		}
		// The keep's refusal, when a keep was made, is what the refusal's end names.
		if reason, keepable := roleKeptReason(resolved); keepable {
			keepErr = keepRoleLaneMessage(ctx, cfg, role, item, reason, sessionID, cfg.roleForwards.resolutionKeepLevel(held))
			if keepErr == nil {
				return "", session.SessionEntry{}, roleMessageEnded, nil, nil
			}
			if keepFailureHolds(keepErr) {
				return sessionID, session.SessionEntry{}, roleMessageHeld, keepErr, keepErr
			}
		}
		if resolved.State == roles.Unclaimed {
			cfg.roleForwards.endRefused(item, held, keepErr, deliveryOutcome{
				metricStatus: "skipped",
				log: func(logger *logging.Logger) {
					logger.DeliveryLog(slog.LevelWarn, "listener role has no holder", "", item.Topic, item.EventID, "skipped")
				},
				exceptionReason: "no_holder",
			})
			return "", session.SessionEntry{}, roleMessageEnded, nil, nil
		}
		cfg.roleForwards.endRefused(item, held, keepErr, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelWarn, "listener role holder is not live", sessionID, item.Topic, item.EventID, "failed")
			},
			exceptionReason: "delivery_failed",
		})
		return "", session.SessionEntry{}, roleMessageEnded, nil, nil
	}
	switch failure.Step {
	case roles.ClaimRead:
		keepErr = keepRoleLaneMessage(ctx, cfg, role, item, roleClaimUnread, "", laneKeepFailureEndedAtError)
		if keepErr == nil {
			cfg.logger.Warn("listener role holder lookup failed, so the message was kept until a claim read answers",
				slog.String("role", role),
				slog.String("event_id", item.EventID),
				slog.String("error", failure.Err.Error()))
			return "", session.SessionEntry{}, roleMessageEnded, nil, nil
		}
		if keepFailureHolds(keepErr) {
			return "", session.SessionEntry{}, roleMessageHeld, fmt.Errorf("%w; the keep after it: %w", failure.Err, keepErr), keepErr
		}
		cfg.roleForwards.endRefused(item, held, keepErr, deliveryOutcome{
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.Error("listener role holder lookup failed", slog.String("role", role), slog.String("event_id", item.EventID),
					slog.String("error", failure.Err.Error()), slog.String("keep_error", keepErr.Error()))
			},
			exceptionReason: "delivery_failed",
		})
	case roles.SessionRead:
		// The holder's record could not be read, so nothing is known about its state and nothing
		// is taken from it; the message waits for a read that answers.
		return sessionID, session.SessionEntry{}, roleMessageHeld, failure.Err, nil
	}
	return "", session.SessionEntry{}, roleMessageEnded, nil, nil
}

// resolutionKeepLevel is the level of the failure line of the keep resolveCoreRoleHolder makes for
// held: the lane's own (laneKeepFailure) while the listener runs, and DEBUG
// (laneKeepFailureEndedAtError) once it has stopped, for a message an earlier answer of which left
// a stored copy possible (roleHeld.copyPossible), as keepHeld's keep at the stop is: a refusal then
// ends the message under the stop rule (endRefused), whose line is the one ERROR of its end. It
// reads the stop once the keep has failed, so a stop that came while the keep ran counts.
func (f *roleForwarder) resolutionKeepLevel(held roleHeld) keepFailureLevel {
	return func(err error) slog.Level {
		if held.copyPossible() && f.stopped() {
			return laneKeepFailureEndedAtError(err)
		}
		return laneKeepFailure(err)
	}
}

// roleTopicDelivery takes a role-lane envelope from the lane's core subscription. An envelope the
// arbiter, or the publish route, already sent to its holder's agent subject
// (roleForwardDedupePrefix) is not arbitrated again: the holder has it, and a lane that takes the
// frame once more - an operator re-publishing it - disposes of it here. Every other envelope is
// delivered (deliverRoleMessage), dated by the listener's clock as the lane takes it, which is what
// the bound on holding it counts from (roleHoldBound). Every branch ACKs: role lanes have no
// durable transit to retry against, so the lane holds a message it could not finish itself
// (roleForwarder.hold), and reports one a rule refused via a delivery exception instead of a NAK.
func roleTopicDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope) {
	if strings.HasPrefix(item.DedupeKey, roleForwardDedupePrefix) {
		message.finalize(false)
		return
	}
	// A message the lane takes is a send its publisher made on NATS: one whose topic names a valid
	// role in the old form is counted here, once, as the lane takes it (store.Registry.ReadRole),
	// and not again where a held message's next delivery, the session relay or a takeover pass reads
	// the same topic (roleOfLaneTopic). No caller waits on the lane for an answer to warn.
	if lane, ok := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix); ok {
		cfg.registry.ReadRole(lane, roles.Valid)
	}
	deliverRoleMessage(cfg.roleForwards.handlerCtx, cfg, item, roleHeld{since: cfg.now()})
	message.finalize(false)
}

// deliverRoleMessage arbitrates a role message to whichever session currently holds the role,
// forwarding it to the holder's agent subject, where the stream stores it for the holder's session
// consumer. held is the message's place among the messages the lane holds: no attempts for one
// the lane just took, and the attempts so far for one it held (roleForwarder.hold), whose slot
// this delivery carries on and frees when the message ends here. Before forwarding it judges the
// message by beforeForward, the rules the publish route applies too, with the dedupe and attempt
// caches as its record of what the holder already took: an echo of the holder's own message and a
// duplicate of an envelope already forwarded (or already being forwarded) are disposed of with no
// forward and no exception, and a holder that does not advertise the envelope's own targeted
// delivery mode, or whose mode cannot be read unambiguously, is refused like a stale holder. Role
// forwarding needs that guard of its own because it never goes through /v1/messages/send. The
// forward itself is handed to the role forwarder (roleForwarder.enqueue) and its outcome reported
// when it ends (roleForwarder.finish), so the role lane's handler returns without waiting for the
// stream. A resolution that failed on NATS holds the message instead (roleForwarder.hold), with the
// answer of the keep it made, if any, recorded on the message for the stop rule
// (roleHeld.keepAnswered).
//
// The lane names its role in either form; the claim it resolves is the one that name is keyed by
// (roleOfLaneTopic, store.RoleClaimKeyOf): the bare name, or <project>.<role> for a free-form role
// under a project. A Legion role named under a project it does not work for reaches no holder
// (roleLaneProjectError): its claim is keyed on the bare name, so the lane of another project
// naming it would hand that project's message to the role's own project's holder. Such a message
// is reported as every role message that reaches no holder is, skipped with the delivery exception
// no_holder, so a publisher watching the lane's exceptions is told, before anything else - a keep
// at the stop among it - can hand it to that holder.
//
// A held message a forward of which may have been stored (roleHeld.pinned) is that forward once
// more, to the same holder under the same Nats-Msg-Id, so the stream drops it when the first was
// stored, whoever holds the role now - while the pinned holder's session still has a record
// (pinnedHolderStands), whose consumer delivers a copy stored on its subject. It carries the
// resolution of the forward that set the pin (roleHeld.resolvedAt), by which the forwarder judges
// it as it judged that first forward: a copy stored past its fence is withdrawn as a late one
// (judgeStoredForward). A relay can outlive the loss of its session record, but the listener cannot
// rely on that holder receiving the copy. Settlement and the claim and withdrawal checks decide
// whether the pin can drop: the pinned forward is made once more and its answer judged
// (roleForwarder.settleBeforeTheDrop, judgeStoredForward). A copy a takeover copies to the role's
// holder ends the message forwarded; one withdrawn first drops the pin, with an INFO line, and the
// holder is resolved again, which reaches the role's live holder or keeps the message for the next,
// as its only copy. A read of that record that did not answer, a forward once more whose outcome
// is unknown again, or a claim that still names the pinned holder, which reads its own subject
// once its record is back, holds the message again, pin and all. A read that finds no record but
// ends strictly past the hold bound makes no forward once more: settleBeforeTheDrop holds the
// message at its bound, pin and all.
//
// A held message a keep of which may have stored it (roleHeld.keepPendingMsgID) makes that keep
// again, under the same message id, before any resolution (roleForwarder.resumePendingKeep): a
// copy that stands is the message's keep, whose handover reaches the role's holder, and one a
// handover already handed out or whose window ended was its delivery, so no forward to a live
// holder, and no keep under the next :after: id, goes beside it.
//
// Once the listener is stopping (roleForwarder.stopHolding), a message the lane just took is kept
// on its role's kept lane at once, with no resolution and no slot to wait for
// (roleForwarder.keepHeld), so the lane's drain takes every message its subscription holds within
// its window; a held message parks, as every held message does at the stop, and is kept once the
// lane has drained (roleForwarder.keepWhenTheLaneHasDrained). ctx is what the delivery's NATS steps
// - the pinned holder's session read, the resolution's reads and its keep - run under, and its
// caller chooses it by where the delivery runs. The lane's handler (roleTopicDelivery), which the
// lane's own drain waits for, passes context.Background(). Every delivery off the handler - a held
// message's retry from its hold's timer, a queued forward its holder's worker resolves again
// because its resolution grew too old (roleForwarder.publish), and a message whose stored copy
// was withdrawn (roleForwarder.finishStored) - passes the forwarder's stop context
// (roleForwarder.stopCtx), which the drain does not wait past: the stop cuts the step it is in, the
// message is held, and the hold parks it, so it ends under the stop's deadline with its own line,
// rather than after the drain's wait with none.
func deliverRoleMessage(ctx context.Context, cfg listenerDeliveryHandlerConfig, item contracts.Envelope, held roleHeld) {
	if err := roleLaneProjectError(strings.TrimPrefix(item.Topic, contracts.RoleTopicPrefix)); err != nil {
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			metricStatus: "skipped",
			log: func(logger *logging.Logger) {
				logger.Warn("listener role lane refused a role named under a project it does not work for; no holder is sent it",
					slog.String("topic", item.Topic), slog.String("event_id", item.EventID), slog.String("error", err.Error()))
			},
			exceptionReason: "no_holder",
		})
		cfg.roleForwards.releaseHeld(held)
		return
	}
	if cfg.roleForwards.stopped() {
		if held.attempts > 0 {
			cfg.roleForwards.keepWhenTheLaneHasDrained(item, held.pinned, held, nil)
			return
		}
		cfg.roleForwards.keepHeld(cfg.roleForwards.handlerCtx, item, held, roleKeptAtShutdown, nil, time.Time{})
		return
	}
	if held.pinned != "" {
		stands, err := pinnedHolderStands(ctx, cfg, held.pinned)
		if err != nil {
			cfg.roleForwards.hold(item, held.pinned, held, err)
			return
		}
		if stands {
			cfg.attemptCache.Record(item.DedupeKey, held.pinned)
			cfg.roleForwards.enqueue(held.pinnedForward(item))
			return
		}
		if !cfg.roleForwards.settleBeforeTheDrop(ctx, item, held) {
			return
		}
		cfg.logger.DeliveryLog(slog.LevelInfo, rolePinDroppedLine, held.pinned, item.Topic, item.EventID, roleHeldDeliveryStatus,
			slog.Int("attempts", held.attempts))
		held.unpin()
	}
	if held.keepPendingMsgID != "" {
		cfg.roleForwards.resumePendingKeep(ctx, item, held)
		return
	}
	role, _ := roleOfLaneTopic(item.Topic)
	resolvedAt := cfg.now()
	sessionID, holder, resolution, cause, keepErr := resolveCoreRoleHolder(ctx, cfg, item, role, held)
	switch resolution {
	case roleMessageHeld:
		held.keepAnswered(keepErr)
		cfg.roleForwards.hold(item, sessionID, held, cause)
		return
	case roleMessageEnded:
		cfg.roleForwards.releaseHeld(held)
		return
	}
	verdict := beforeForward(item, sessionID, holder, func(key, recipient string) bool {
		return cfg.dedupeCache.Seen(key, recipient) || cfg.attemptCache.Seen(key, recipient)
	})
	if verdict.kind != forwardAllowed {
		var why error
		if verdict.refusal != "" {
			why = errors.New(verdict.refusal)
		}
		cfg.roleForwards.endRefused(item, held, why, refusedRoleForwardOutcome(verdict, item, sessionID, roleLaneRefusalLines, slog.LevelWarn))
		cfg.roleForwards.releaseHeld(held)
		return
	}
	cfg.attemptCache.Record(item.DedupeKey, sessionID)
	cfg.roleForwards.enqueue(roleForward{item: item, sessionID: sessionID, resolvedAt: resolvedAt, held: held})
}

// roleLaneProjectError is why a role lane named in the form that names a project
// (notifications.role.<KEY>.<role>) reaches no holder, or nil: a Legion role works for the
// project its own name gives (contracts.RoleClaimOf), and its claim is keyed on the bare name, so
// a lane of another project naming it, or of no project, would reach the holder of the role's own
// project. The role lane drops such a message and the publish route refuses it, as POST
// /v1/roles/set refuses the claim. A lane in the old form (the role alone) and a free-form role
// under any project key have none.
func roleLaneProjectError(lane string) error {
	_, err := contracts.RoleClaimOf(lane)
	return err
}

// roleForwardRefusalLines are one forward path's lines for each refusal beforeForward can return.
// The role lane and the kept lane's drain each have their own wording - a copy the drain passed
// over is not the message the lane just took - and nothing else about a refusal differs between
// them, so each passes its lines to the one judgement both make (refusedRoleForwardOutcome).
type roleForwardRefusalLines struct {
	echo             string
	repeat           string
	modeUnreadable   string
	modeUnadvertised string
}

// roleLaneRefusalLines are the role lane's lines for a forward beforeForward refused.
var roleLaneRefusalLines = roleForwardRefusalLines{
	echo:             "listener skip role echo",
	repeat:           "listener role dedupe skip",
	modeUnreadable:   "listener role delivery mode cannot be read unambiguously",
	modeUnadvertised: "listener role holder does not advertise delivery mode",
}

// refusedRoleForwardOutcome is what a forward to a role's holder that beforeForward refused is
// owed, for either path that makes one: the role lane (roleTopicDelivery) and the kept lane's
// drain (keptRoleRefusalReport). An echo of the holder's own message is skipped and a copy it
// already took is a dedupe, each counted and logged at INFO and neither reported to its sender; a
// payload its delivery modes do not take, and one whose mode cannot be read, are failed, counted,
// logged at failedLevel and answered with the delivery_failed a stale holder is answered with: the
// lane logs them at WARN, and the drain at ERROR for a copy whose end tells no one
// (keptRoleRefusalReport). extra is what the path adds to every line of its own, the drain's role
// among them.
func refusedRoleForwardOutcome(verdict forwardVerdict, item contracts.Envelope, sessionID string, lines roleForwardRefusalLines, failedLevel slog.Level, extra ...slog.Attr) deliveryOutcome {
	outcome := deliveryOutcome{sessionID: sessionID}
	line, level, attrs := "", failedLevel, extra
	switch verdict.kind {
	case forwardEcho:
		line, level, outcome.metricStatus = lines.echo, slog.LevelInfo, "skipped"
	case forwardRepeat:
		line, level, outcome.metricStatus = lines.repeat, slog.LevelInfo, "dedupe"
		attrs = append(attrs, slog.String("dedupe_key", item.DedupeKey))
	case forwardModeUnreadable:
		line, outcome.metricStatus, outcome.exceptionReason = lines.modeUnreadable, "failed", "delivery_failed"
	case forwardModeUnadvertised:
		line, outcome.metricStatus, outcome.exceptionReason = lines.modeUnadvertised, "failed", "delivery_failed"
		attrs = append(attrs, slog.String("mode", verdict.mode))
	}
	status := outcome.metricStatus
	outcome.log = func(logger *logging.Logger) {
		logger.DeliveryLog(level, line, sessionID, item.Topic, item.EventID, status, attrs...)
	}
	return outcome
}

// finishRoleForward reports a role forward's end, err from its publish or its wait, with attrs on
// its line: the kept lane's drain names the role and the time it kept the copy there, where the
// role lane's own forward adds nothing. A forward the stream acknowledged storing inside
// roleForwardTimeout is delivered, which is the whole of a forward's outcome: no holder answers a
// receipt (startRoleForward). The role lane hands it only a forward that ended: one whose stored
// copy is the message's delivery (roleForwarder.finishStored, judgeStoredForward), or one an
// error ends for good (roleForwardEnded) - NATS's refusal of the publish under a rule every
// attempt meets (busRefusesForGood: a refused envelope or subject, a denied subject, or the
// stream's refusal of the message itself), or no acknowledgement, or no responders, for a subject
// a read of the deployed stream says it does not capture - which is failed, and delivery_failed
// like a stale holder or an unadvertised/unreadable delivery mode; no claim is no_holder. A refusal
// of a message an earlier answer of which left a stored copy possible (roleHeld.copyPossible: a
// pin, or mayBeStored) publishes no exception: the refusal proves nothing of that copy, which its
// holder may read, so a possibly stored copy is never reported lost; at the stop
// such a message ends under the stop rule instead (roleForwarder.endForward). Every other failure
// ends nothing - any other answer of the stream, a no-responders answer for a subject it captures,
// a lost acknowledgement, a spent window - and the lane's forwarder holds the message for another
// attempt instead (roleForwarder.finish). A failure clears the attempt, so a re-send is forwarded
// again; a delivered forward records the dedupe entry.
func finishRoleForward(cfg listenerDeliveryHandlerConfig, forward roleForward, err error, attrs ...slog.Attr) {
	item, sessionID := forward.item, forward.sessionID
	switch {
	case err == nil:
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "delivered",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener role forwarded", sessionID, item.Topic, item.EventID, "delivered", attrs...)
			},
			recordDedupe: true,
		})
	default:
		outcome := deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "failed",
			clearAttempt: true,
		}
		attrs = append(attrs, slog.String("error", err.Error()))
		if forward.held.copyPossible() {
			attrs = append(attrs, slog.Bool("copy_possible", true))
		} else {
			outcome.exceptionReason = "delivery_failed"
		}
		outcome.log = func(logger *logging.Logger) {
			logger.DeliveryLog(slog.LevelError, "listener role forward failed", sessionID, item.Topic, item.EventID, "failed", attrs...)
		}
		applyDeliveryOutcome(cfg, item, outcome)
	}
}

// deliverySessionReadTimeout is delivery's own bound on its read of the target session from the
// bucket. It is the role paths' bound (roleHolderReadTimeout, role_holder.go) today without being
// tied to it, and it can be looser than the send route's (sendSessionReadTimeout) because no HTTP
// caller is waiting on this read: the cost of waiting is a message held, not a request kept open,
// and the alternative - taking the cache's miss for an answer - ACKs the message away.
const deliverySessionReadTimeout = 2 * time.Second

// deliverySessionReadBound is the bound agentSubjectDelivery gives its read of the target
// session: deliverySessionReadTimeout, or storeRequestWait in a test build that set
// storeRequestWaitBuild (storeRequestWaitOr), so a listener process a row starts does not end a
// read the row needs answered at 2 s of a loaded machine.
func deliverySessionReadBound() time.Duration {
	return storeRequestWaitOr(deliverySessionReadTimeout)
}

// agentSubjectDelivery decides a message on sessionID's agent subject, in either form
// (notifications.agent.<session> or notifications.agent.<PROJECT or _>.<session>), whose envelope's
// own topic names that session. It first reads this listener's caches under the envelope's dedupe
// key: a key already delivered to the session, or already on its way to it, is skipped. It then
// reads the session (readAgentSession), records the attempt, and decides the message as every
// message on that subject is decided (decideAgentMessage).
func agentSubjectDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
	if cfg.dedupeCache.Seen(item.DedupeKey, sessionID) {
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "dedupe",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener dedupe skip", sessionID, item.Topic, item.EventID, "dedupe", slog.String("dedupe_key", item.DedupeKey))
			},
		})
		message.finalize(false)
		return
	}
	if cfg.attemptCache.Seen(item.DedupeKey, sessionID) {
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "dedupe",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener attempt-dedupe skip", sessionID, item.Topic, item.EventID, "skipped", slog.String("dedupe_key", item.DedupeKey))
			},
		})
		message.finalize(false)
		return
	}
	read := readAgentSession(cfg, item, sessionID)
	cfg.attemptCache.Record(item.DedupeKey, sessionID)
	decideAgentMessage(cfg, message, item, sessionID, read)
}

// storedForwardDelivery decides a copy a role forward stored on sessionID's agent subject while
// its envelope keeps the role's topic (listenerDeliveryHandler) as every message on that subject is
// decided (decideAgentMessage), by the session the subject names. It reads neither cache and
// records no attempt: the copy's dedupe key is the forward's own (roleForwardDedupePrefix), and
// what the caches hold under the envelope's key is the forwarding route's record of what it
// forwarded, not what this path hands anyone, so a copy read as already taken would be
// acknowledged with its wake unreported.
func storedForwardDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
	decideAgentMessage(cfg, message, item, sessionID, readAgentSession(cfg, item, sessionID))
}

// agentSessionRead is what decideAgentMessage decides a message on a session's agent subject on:
// the session's interest row (nil when there is none) and its record, with the record read's
// error (readAgentSession).
type agentSessionRead struct {
	interest *store.Interest
	entry    session.SessionEntry
	err      error
}

// readAgentSession reads sessionID's interest row and its record. The record is read from the
// session bucket itself, as the send route reads it: this listener's cache trails the bucket it
// follows, and is still being refilled after its bus connection came back, so a session registered
// a moment ago, or one this listener has not read again since the reconnect, is in the bucket
// before it is in the cache. nats.ErrKeyNotFound is the bucket's own word that no record exists,
// and the answer for a record past the gone horizon (notGone). Any other error is a read that did
// not answer: it says nothing about the session, so it is neither a record nor the lack of one.
//
// A read that did not answer is logged here at WARN, at each delivery that made it, with the bound
// it was given and its error: the message's own line of it (unreadAgentDelivery) is logged once
// however many deliveries the failing read spans, and a message another listener's row names
// writes none. The cache answers a session it holds with no read and a session the bucket holds no
// record of is no record, so the line is a read that did not answer within its bound, never one a
// healthy bus writes per message.
func readAgentSession(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, sessionID string) agentSessionRead {
	var read agentSessionRead
	if interest, err := cfg.registry.Get(context.Background(), sessionID); err == nil {
		read.interest = &interest
	}
	readBound := deliverySessionReadBound()
	read.entry, _, read.err = liveSessionEntry(context.Background(), cfg.clk(), cfg.sessions, sessionID, readBound, notGone, cfg.sessions.Refresh)
	if read.err != nil && !errors.Is(read.err, nats.ErrKeyNotFound) {
		cfg.logger.Warn("listener agent delivery could not read the session's record within its bound",
			slog.String("session_id", sessionID),
			slog.String("event_id", item.EventID),
			slog.Duration("bound", readBound),
			slog.String("error", read.err.Error()))
	}
	return read
}

// decideAgentMessage decides a message on sessionID's agent subject from read. The session's own
// consumer delivers every such message, relayed by the listener that owns the session, so this
// path delivers nothing: it acts on what session.HandleAgentMessage answers. A session another
// listener's row names is that listener's to decide, so this one acknowledges the message
// silently. A session whose record says its own consumer holds the copy has it held in the stream
// until that consumer takes it, and the copy's wake reported where it did not
// (decideConsumerCopy); a record that names no such consumer is acknowledged as a skip, since the
// consumer the session's next registration starts delivers the copy. A session with no record
// waits once and is then decided (noRecordAgentDelivery, decideNoRecordAgentMessage): a stopped
// Legion agent the Legion agent registry names, whose project answers, has the message handed to
// its daemon with no wake, and any other session gets one wake report. That holds also when the
// session's row names this listener, as a released Legion role's row does until the reaper stops
// or deletes it. A stopped row names no listener and leaves the decision to the record. A read of
// the record that did not answer sends the message back for the wait, and the stream's last
// delivery decides it as one with no record (unreadAgentDelivery).
func decideAgentMessage(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, read agentSessionRead) {
	deliveryTimer := metrics.NewTimer()
	switch session.HandleAgentMessage(cfg.machineID, read.interest, read.err) {
	case session.AgentOwnedElsewhere:
		// Every listener on the bus reads each inbox message from its own durable, and the
		// listener the row names decides it from its copy: a wake reported here would be one
		// more report for each listener that does not own the session.
		cfg.logger.DeliveryLog(slog.LevelDebug, "listener agent session owned by another listener", sessionID, item.Topic, item.EventID, "owned_elsewhere")
		message.finalize(false)
	case session.AgentHasRecord:
		// The session's own consumer holds this message, or the consumer its next registration
		// starts will. A copy that consumer holds (SessionEntry.ConsumerHoldsStored) is held in
		// the stream until it takes it, and reported where it did not (decideConsumerCopy); one
		// no consumer of the session holds is acknowledged. Either way any attempt recorded for
		// it is rolled back and no dedupe key is written: this path handed the message to nobody,
		// and a record of it would have the next copy of the same event, or a redelivery of this
		// one, skipped as already taken or already on its way.
		if read.entry.ConsumerHoldsStored(message.storedSeq()) {
			decideConsumerCopy(cfg, message, item, sessionID, &deliveryTimer)
			return
		}
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "skipped",
			duration:     &deliveryTimer,
			clearAttempt: true,
		})
		message.finalize(false)
	case session.AgentNoRecord:
		noRecordAgentDelivery(cfg, message, item, sessionID)
	default:
		unreadAgentDelivery(cfg, message, item, sessionID, read.err)
	}
}

// followedTopicRules is what a message on a topic a session follows is judged against
// (judgeFollowedTopic): the session entries, the dedupe cache of what each session already took,
// and the attempt cache of what is already on its way to it.
type followedTopicRules struct {
	sessions     *session.SessionRegistry
	dedupeCache  *dedupe.Cache
	attemptCache *dedupe.Cache
}

func (cfg listenerDeliveryHandlerConfig) followedTopicRules() followedTopicRules {
	return followedTopicRules{sessions: cfg.sessions, dedupeCache: cfg.dedupeCache, attemptCache: cfg.attemptCache}
}

// followedTopicVerdict is what a delivery path does with a message on a topic a session follows.
type followedTopicVerdict uint8

const (
	// takeFollowedTopic: deliver the message to the session.
	takeFollowedTopic followedTopicVerdict = iota
	// followedTopicDeduped: a copy under this dedupe key already reached the session.
	followedTopicDeduped
	// followedTopicAttempted: a copy under this dedupe key is already on its way to it.
	followedTopicAttempted
	// followedTopicEcho: the session published the message itself.
	followedTopicEcho
	// followedTopicModeUnreadable: the envelope's targeted delivery mode cannot be read
	// unambiguously, so no session can be shown to advertise it.
	followedTopicModeUnreadable
	// followedTopicModeNotAdvertised: the session's live entry does not advertise the mode.
	followedTopicModeNotAdvertised
)

// judgeFollowedTopic is the durable path fan-out's (fanoutDelivery) judgement of a message on a
// topic sessionID follows: the verdict the session's own state earns the message -- a copy it
// already took, an echo of its own message, a delivery mode it does not advertise or one that
// cannot be read, or the message it is given -- and then the attempt cache, which the fan-out
// alone reads as a refusal. A copy the session already took is refused by the dedupe cache, and
// one already on its way to it by the attempt cache; both are keyed on the envelope's dedupe key,
// so one upstream event published on several of a session's topics (contracts/normalize.go)
// reaches it once.
//
// The refusals are ranked, each outranking the ones below it. The dedupe cache's outranks every
// other: the session has the message already, so nothing else about this copy is worth weighing,
// and it is the one verdict an attempt record does not override. The attempt record comes next,
// which is why it is read after the verdict the session's own state earns and replaces it: a copy
// read while a delivery of the same event, or an exception for it, is in flight is one
// attempt-dedupe skip rather than a second delivery or a second exception. An echo of the
// session's own message outranks the two mode refusals, being refused whether or not an entry was
// read at all. A mode that cannot be read unambiguously outranks a mode the entry does not
// advertise, since a mode nobody can name cannot be matched against any entry.
//
// mode is the delivery mode the envelope targets, "" when it targets none, and modeErr the failure
// of reading it (payloadDeliveryMode): both are read once per message rather than once per
// recipient.
//
// It returns the session's live entry whenever one was read, for every verdict and not only the
// ones judged against it: a caller that delivers through the entry does not read it again, and
// the fan-out decides from it whether the session's own consumer relays this message, which it
// must know for a refusal as much as for a delivery (fanoutDelivery). It returns the error behind
// a mode refusal too, for the caller to report.
func judgeFollowedTopic(rules followedTopicRules, sessionID string, item contracts.Envelope, mode string, modeErr error) (followedTopicVerdict, *session.SessionEntry, error) {
	var target *session.SessionEntry
	if entry, err := rules.sessions.Get(sessionID); err == nil {
		target = &entry
	}
	verdict := takeFollowedTopic
	var err error
	switch {
	case rules.dedupeCache.Seen(item.DedupeKey, sessionID):
		verdict = followedTopicDeduped
	case item.SourceSession != "" && item.SourceSession == sessionID:
		verdict = followedTopicEcho
	case modeErr != nil:
		verdict, err = followedTopicModeUnreadable, modeErr
	// No entry is no refusal: the delivery path decides what to do with a session it cannot
	// read, and a mode nobody advertises cannot be judged against an entry there is none of, so
	// the mode test below is reached only for a session whose entry was read.
	case target != nil && mode != "" && !hasCapability(target.Capabilities, mode):
		verdict, err = followedTopicModeNotAdvertised, errors.New("the session does not advertise delivery mode "+mode)
	}
	if verdict != followedTopicDeduped && rules.attemptCache.Seen(item.DedupeKey, sessionID) {
		return followedTopicAttempted, target, nil
	}
	return verdict, target, err
}

// fanoutRefusalOutcome is how the fan-out reports a refusal judgeFollowedTopic returned, each
// under the line and the metric status it has always had. recorded says whether an attempt record
// of this refusal is one to leave behind: a mode refusal of a session this path resolved and
// delivers to itself records the attempt, so an identical redelivery inside the attempt window is
// the attempt-dedupe skip above rather than a second exception, and so does one of a session
// whose entry this path read and nothing reaches, the recipient this path alone reports. A
// refusal whose resolution found no entry at all, and one of a session whose own consumer relays
// the message, records nothing and gives that dedupe up. A record of a refusal is written only
// together with the exception that reports it. A refusal the caches themselves made records
// nothing either way.
func fanoutRefusalOutcome(sessionID string, item contracts.Envelope, verdict followedTopicVerdict, mode string, recorded bool) deliveryOutcome {
	switch verdict {
	case followedTopicDeduped:
		return deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "dedupe",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener dedupe skip", sessionID, item.Topic, item.EventID, "dedupe", slog.String("dedupe_key", item.DedupeKey))
			},
		}
	case followedTopicAttempted:
		return deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "dedupe",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener attempt-dedupe skip", sessionID, item.Topic, item.EventID, "skipped", slog.String("dedupe_key", item.DedupeKey))
			},
		}
	case followedTopicEcho:
		return deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "skipped",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener skip echo", sessionID, item.Topic, item.EventID, "skipped")
			},
		}
	case followedTopicModeUnreadable:
		return deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelWarn, "listener delivery mode cannot be read unambiguously", sessionID, item.Topic, item.EventID, "failed")
			},
			exceptionReason:               "delivery_failed",
			fanoutRefusal:                 true,
			recordAttempt:                 recorded,
			exceptionFailureClearsAttempt: recorded,
		}
	default:
		return deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelWarn, "listener subscriber does not advertise delivery mode", sessionID, item.Topic, item.EventID, "failed", slog.String("mode", mode))
			},
			exceptionReason:               "delivery_failed",
			fanoutRefusal:                 true,
			recordAttempt:                 recorded,
			exceptionFailureClearsAttempt: recorded,
		}
	}
}

// fanoutDelivery delivers a general-topic envelope to every session that
// registered interest in it (registry.Match), aggregating per-recipient
// failures into a single NAK/ACK decision for the underlying message. A session whose row matches
// the topic only through a topic its consumer filter leaves out, an earlier build's row, is no
// recipient and is skipped with its WARN line (skipLeftOutInterest), where it would otherwise be
// read as a session whose own consumer relays the message.
// Before settling the message it waits for any followed-topic wake reports to be stored.
func fanoutDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope) {
	items := cfg.registry.Match(cfg.machineID, item.Topic)
	if reportFollowedWakes(cfg, message, item, items) {
		cfg.messagesNAKed.Inc()
		message.finalize(true)
		return
	}
	if len(items) == 0 {
		// No interests is no failure: listenerDeliveryHandler routes every role and agent topic
		// elsewhere, so a fanout topic is never a control topic and owes no delivery exception,
		// and the message is ACKed with nothing to retry.
		cfg.logger.Info("listener no matching interests", slog.String("topic", item.Topic))
		message.finalize(false)
		return
	}
	mode, modeErr := payloadDeliveryMode(item.Payload)

	var failed bool
	var deadDeliveries int
	for _, interest := range items {
		if skipLeftOutInterest(cfg.logger, interest, item.Topic) {
			continue
		}
		verdict, target, _ := judgeFollowedTopic(cfg.followedTopicRules(), interest.SessionID, item, mode, modeErr)
		// The caches, the echo rule and an unreadable delivery mode judge the message before the
		// session's own state does, as they always have; what is left is a message this path
		// would push, or refuse on the session's entry. A session past the live window is
		// answering nothing, and a session receives what its own consumer holds and nothing else,
		// so this path had nothing to hand it in any case. Either way nothing here failed - the
		// message stays in the stream, its own consumer still holds the copy its relay pushes
		// when it answers again, and its record, its claims and its interests all stand - so this
		// is a skip with a status of its own and not a delivery failure, which would publish an
		// exception and NAK the message for a session that is simply slow. The state is the
		// session record's own age (session.SessionRegistry.Lookup) and never this cache's
		// membership, which is also why it is read here rather than taken from the entry the
		// judgement returned.
		if verdict == takeFollowedTopic || verdict == followedTopicModeNotAdvertised {
			if targetEntry, targetState := cfg.sessions.Lookup(interest.SessionID); targetState == session.Unresponsive {
				cfg.fanoutUnresponsiveSkips.Inc()
				applyDeliveryOutcome(cfg, item, deliveryOutcome{
					sessionID:    interest.SessionID,
					metricStatus: "unresponsive",
					log: func(logger *logging.Logger) {
						logger.DeliveryLog(slog.LevelInfo, "listener skip unresponsive session", interest.SessionID, item.Topic, item.EventID, "unresponsive", slog.Int64("last_seen", targetEntry.UpdatedAt))
					},
				})
				continue
			}
		}
		deliveryTimer := metrics.NewTimer()
		// One resolution per recipient decides every outcome below: it reads the entry the
		// judgement above returned for every verdict, its refusals among them, and makes no call
		// of its own. The capture is the deployed stream's as the listener's client last read it,
		// so a topic only a newer build's subjects capture is one the session's consumer relays;
		// that consumer's filter holds every topic of the session's row whatever the deployed
		// stream captures (sessionConsumerFilter). A read of a narrowing that falls between the
		// message's publish and this resolution judges the stored copy uncaptured, so this path
		// logs listener delivery failed and NAKs it for a session whose entry it holds, while the
		// session's consumer still hands the session the message once.
		err := session.Resolve(item, interest.SessionID, target, message.storedSeq(), cfg.client.DeployedStreamCaptures(item.Topic))
		relayed := err == nil
		// Refusals are decided before the take case, since the session whose own consumer relays
		// the message is one this path still reports a refusal of: that relay judges nothing it
		// publishes, and the plugin drops a frame whose delivery mode it cannot read without a
		// word.
		if verdict != takeFollowedTopic {
			// The attempt is recorded only where this path is the one report of the refusal: a
			// session whose entry it read and nothing reaches, since a session receives what
			// its own consumer delivers and nothing else. A refusal whose resolution found no
			// entry at all records nothing -- the record would name a delivery this path never
			// made -- and one of a session whose own consumer holds the message records nothing
			// either: the relay of that consumer carries it, not this path.
			recorded := target != nil && !relayed
			applyDeliveryOutcome(cfg, item, fanoutRefusalOutcome(interest.SessionID, item, verdict, mode, recorded))
			continue
		}
		if relayed {
			// The session's own consumer holds the message and the relay of that consumer
			// delivers it: this path delivers nothing and records nothing for it, its refusals
			// included. A dedupe key written here would have the next copy of the same event
			// skipped as one the session already has, on the word of a path that handed it to
			// nobody (session.SessionEntry.ConsumerRelaysStored).
			applyDeliveryOutcome(cfg, item, deliveryOutcome{
				sessionID:    interest.SessionID,
				metricStatus: "skipped",
				duration:     &deliveryTimer,
			})
			continue
		}
		// Every resolution that did not relay failed: a session receives what its own consumer
		// delivers and nothing else, so session.Resolve answers either that relay or an error
		// (session.ErrNoSessionRecord), and this path has no third outcome to deliver.
		retryable := shouldNAKFanoutDelivery(target != nil, err)
		if !retryable {
			deadDeliveries++
		}
		if applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    interest.SessionID,
			metricStatus: "failed",
			duration:     &deliveryTimer,
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelError, "listener delivery failed", interest.SessionID, item.Topic, item.EventID, "failed", slog.String("error", err.Error()))
			},
			// A resolution that failed records no attempt, so there is none to clear for the
			// session whose entry is still to come; the field stands for the retry this outcome
			// asks for.
			clearAttempt: retryable,
			retry:        retryable,
		}) {
			failed = true
		}
	}
	if deadDeliveries > 0 {
		cfg.logger.Info("listener skipped dead session deliveries", slog.String("topic", item.Topic), slog.Int("count", deadDeliveries))
	}
	if failed {
		cfg.messagesNAKed.Inc()
		message.finalize(true)
	} else {
		message.finalize(false)
	}
}
