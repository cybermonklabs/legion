package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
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
// message on the agent subject it is stored on (listenerDeliveryHandler, agentSubjectDelivery):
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
// names (lateForwardFailure) and the drain's wait for the forwards the lane handed over
// (roleLane.drain); a kept lane's forward takes roleForwardBound.
var listenerLaneForwardTimeout = listenerBuildDuration("laneForwardTimeoutBuild", laneForwardTimeoutBuild, roleForwardBound())

// exceptionPublishFailedLine is the line a delivery logs at ERROR when its delivery exception could
// not be published. The deployed publish-failure metric filter, which the deployment repository's
// listener infrastructure defines, matches it exactly, so every site that logs it uses this constant.
const exceptionPublishFailedLine = "listener exception publish failed"

// exceptionPublishInProcessLine is the line a delivery logs at WARN, in place of
// exceptionPublishFailedLine, when a clustered stream refused its delivery exception as still in
// process under an earlier publish under the same message id (bus.ErrDuplicateInProcess): an
// earlier publish of the same report (one event, recipient and reason, deliveryExceptionID), from
// this listener or another pod of the machine, is storing the one copy the stream keeps, so it is
// no failure the publish-failure alarm should count, and that filter, matching
// exceptionPublishFailedLine at ERROR, does not. It is no stored acknowledgement either: the
// failure still settles the ledger attempt where the outcome says so
// (exceptionFailureClearsAttempt), since that copy is not stored yet.
const exceptionPublishInProcessLine = "listener exception publish in process"

// ledgerUnavailableLine is the WARN a delivery logs when the delivery ledger could not be read or
// written: the durable lane then retries the message, while a core lane delivers without the
// ledger. A report this listener owes at the stream's last delivery retries nothing either
// (reportLedgerAttempt): the line then says retry false and last_delivery true.
const ledgerUnavailableLine = "delivery ledger unavailable"

// lastDeliveryDecidesLine is the WARN a report this listener owes logs at the stream's last
// delivery when the delivery ledger holds another pod's attempt of the pair, which below the last
// delivery the message would wait for (reportLedgerAttempt): the listener makes the report there
// under no attempt of its own, and the other pod may make the same report, which the stream stores
// once under the report's own id.
const lastDeliveryDecidesLine = "listener decides at the stream's last delivery a message another pod's attempt holds"

// durableRetryDelay is how long the durable waits before it redelivers a message whose delivery
// asked for a retry: a topic fan-out to a live session that failed (fanoutDelivery), or a ledger
// that could not be read (ledgerAttempt). A message on an agent subject asks for it only when its
// ledger could not be read below the stream's last delivery (reportLedgerAttempt); one another pod's
// attempt holds waits until that attempt can be taken over (dedupe.Attempt.RetryIn), and one sent
// back for the agent wait waits agentWait at most.
const durableRetryDelay = 30 * time.Second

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
	// not acknowledge storing it inside timeout, and bus.ErrRequestLostWithConnection, from the
	// publish or from the wait (bus.Client.StartRequestStoredWithin, bus.PendingForward.Wait), means
	// the connection was lost before the publish's flush or the stream's acknowledgement came back:
	// a forward whose publish had gone out may have been stored, and its reply was lost with the
	// connection. Any other error, returned by the publish (a raw nats.ErrTimeout from its flush
	// included) or by the wait, means the forward is not known to have left this process.
	forwardRole roleForwardStart
	// roleForwards runs the role lane's forwards off its handler (roleForwarder); every delivery
	// path hands its forwards to it, so it is always set: wireRoleForwarder builds it from the
	// configuration it reports through, once that configuration is otherwise built, and main.go
	// and every test alike wire it there.
	roleForwards *roleForwarder
	registry     *store.Registry
	sessions     *session.SessionRegistry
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
	known     *session.KnownSessions
	machineID string
	// ledger is the delivery ledger every lane asks before it forwards a role-lane message to a
	// session, reports a refusal of one, or reports the wake of a session with no record: the
	// machine's shared one (dedupe.KV), or, for a listener that started without the listener
	// state bucket, this process's own until it joins its machine's lease and the shared one from
	// then on (dedupe.Joining, newDeliveryLedger). Every pod of the machine reads and writes the
	// shared one, so a pod that takes delivery over neither forwards again what the pod before it
	// delivered nor reports a refusal or a wake it already reported.
	ledger dedupe.Ledger
	// refusals is the refusal ledger the session relays keep each refused message's history in,
	// so the pod a session moves to ends the message with what the pod before it heard, and one
	// pod alone emits its refused_message_end event (sessionRelays.endMessage): the machine's
	// shared one (dedupe.KVRefusals) beside ledger's records, or this process's own until it joins
	// its machine's lease, as ledger is (dedupe.JoiningRefusals, newRefusalLedger).
	refusals dedupe.Refusals
	// ledgerReconnected waits, for at most ledgerReconnectWait and while ctx lasts, until the
	// ledger's own NATS connection is connected, and reports whether it is; nil on an edge
	// listener, which dials no lease connection and keeps its ledger in process (ledgerConnected).
	// The durable lane asks it before it retries a message whose ledger call failed, so a call
	// that failed in a reconnect's moment is made again at once rather than costing
	// durableRetryDelay.
	ledgerReconnected func(ctx context.Context) bool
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
	// keep (bus.KeptCopyDispatchKept); and stale, true for a copy no walk had claimed whose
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
	// relayUndeliverable counts the messages a session's client answered undeliverable
	// (envoy_relay_undeliverable_total, sessionRelays.markUndeliverable), under the label result:
	// stored for one whose dead letter the stream took, refused for one whose dead letter it
	// refused for good, not_addressed for one owed none, left for one whose relay run ended
	// before its dead letter was stored. Nil counts nothing.
	relayUndeliverable *metrics.Counter
	// relayRefusalEventsUnshared counts the refused_message_end events a relay emitted from what it
	// heard itself because the refusal ledger could not be read or written
	// (envoy_relay_refusal_events_unshared_total, sessionRelays.endMessage): the one case two pods
	// can each emit one message's end. Nil counts nothing.
	relayRefusalEventsUnshared *metrics.Counter
	// relayRefusalEventsUnpublished counts the refused_message_end events whose publish to the
	// stream failed (envoy_relay_refusal_events_unpublished_total, publishRefusedMessageEnd), under
	// the label cause: denied for a publish the NATS grant refuses, failed for any other. Nil counts
	// nothing.
	relayRefusalEventsUnpublished *metrics.Counter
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
	// takeoverFaults holds the takeover copy's test seams (takeoverFaultSet), shared by every copy
	// of this configuration - its routes, relays and sweep - and nil in main.go, which forces no
	// fault.
	takeoverFaults *takeoverFaultHooks
	// takeoverTerm bounds each write of the takeover passes run under this configuration
	// (takeoverWriteContext) by a receive term: it answers ctx held to the term the relays serve,
	// and false once that term is over or its loss deadline has passed (sessionRelays.termContext,
	// whose doc has the rule). main.go sets it on the copy the kept lane's sweep runs on, a
	// loop of the lease holder alone (holderLoops), and on no other: the claim route's passes run
	// on whichever pod serves the claim, with no term to end them.
	takeoverTerm func(context.Context) (context.Context, context.CancelFunc, bool)
	// consumerGrant answers whether this listener's NATS user holds the session consumers' calls,
	// which decides whether it runs takeover passes (passRecords). It is required, but it is refused
	// only when first asked, not when a handler is built: a configuration without it panics at its
	// first claim handover or sweep pass (holdsConsumerGrant). main.go makes it inside this
	// configuration's literal and sets its answer to its session delivery's holdsConsumerGrant once
	// that is open, so every copy of the configuration reads that one answer. A test rig sets an
	// answer of its own, and may set it again over an earlier one.
	consumerGrant *consumerGrantAnswer
	// keepPublish is the stored publish a keep (keepRoleMessage) and a takeover's copy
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
	// publishRefusedMessageEnd stores item, a refused_message_end event, on subject under msgID
	// (sessionRelays.publishRefusedMessageEnd): main and the delivery harness hand the client's
	// PublishStoredAs. Nil, as a relay set a row builds itself, publishes none.
	publishRefusedMessageEnd func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error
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
	// lane's core handler and the durable's, which the receive loop keeps across every
	// resubscribe - draws on the one budget. listenerDeliveryHandler refuses a config without one
	// rather than drawing a private set, since a set per handler would be a second budget beside
	// the first. A test that builds a config sets its own.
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
	// withdrawLateForward), the kept lane's own windows - a keep's (roleKeepPublishWindow,
	// keepRoleMessage), a handover's discovery of the role's lanes (roleKeepDrainWindow,
	// keptRoleLanes), its holder resolution (roleKeepHolderWindow) and a whole handover
	// (roleKeepHandoverWindow), but not a walk's or a lane-head read's (roleKeepDrainWindow, whose
	// doc says why) - the pauses a kept-lane handover waits between its walks
	// (roleKeepDrainBackoff, bus.KeptRoleClaimWindow),
	// the pause before a publish is made again under a message id the stream refused as still in
	// process (inProcessPause, publishPastInProcess) for the keep's publish (storeKeptRoleCopy), a
	// handover's copy to the successor (handOverDirectFrame) and a takeover's copy and withdrawal
	// mark (keepTakenRoleFrame, withdrawLateForward), and the kept-role sweep's loop, which reads
	// the time and waits for each pass on it (startKeptRoleSweep, startSweep). It is nil in main.go,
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
func (cfg listenerDeliveryHandlerConfig) holdsConsumerGrant(ctx context.Context) bool {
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
	answer atomic.Pointer[func(context.Context) bool]
	// refused says whether the user's refusal of those calls is known (setRefused): main.go
	// sets the session delivery's refusal episode (sessionDelivery.grantRefused), so a no that
	// a read with no answer gave can be told from the server's refusal.
	refused atomic.Pointer[func() bool]
}

// set makes holds the answer.
func (a *consumerGrantAnswer) set(holds func(context.Context) bool) { a.answer.Store(&holds) }

// setRefused makes refused what knownRefused reads.
func (a *consumerGrantAnswer) setRefused(refused func() bool) { a.refused.Store(&refused) }

// holds is the answer. One asked before any is set is refused: a listener that answered no would
// run no takeover pass anywhere and say nothing, and one that answered yes would run passes its
// user may be refused, so a lost set in main.go fails at the first claim or sweep that asks.
func (a *consumerGrantAnswer) holds(ctx context.Context) bool {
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

type deliveryMessage struct {
	data []byte
	mode deliveryMode
	// msg is the NATS message: set for durableDelivery, which acknowledges it and reads its
	// subject.
	msg *nats.Msg
	// ctx is a durable message's handling context (durableReceiver): the receiver cancels it when
	// a shutdown's in-flight grace runs out, which aborts a delivery in flight. Nil on the core lanes.
	ctx context.Context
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

// cancelled reports whether the receiver cut this message's handling short. Whatever the
// handling had reached is then a retryable failure: the next holder of the lease delivers it.
func (message deliveryMessage) cancelled() bool {
	return message.ctx != nil && message.ctx.Err() != nil
}

// storedSeq is the stream sequence of a durable message, which decides whether a session's
// consumer holds it (session.SessionEntry.ConsumerHoldsStored): 0 for a core message, and
// for a durable one whose metadata will not parse, so such a message is delivered rather than left
// to a consumer that may not hold it.
func (message deliveryMessage) storedSeq() uint64 {
	if message.metadata == nil {
		return 0
	}
	return message.metadata.Sequence.Stream
}

// onAgentSubject reports whether this is a durable message stored on a session's agent subject,
// whatever topic its envelope keeps: a role forward's copy keeps the role's topic there, and is
// decided as a message on that subject (listenerDeliveryHandler, agentSubjectDelivery).
func (message deliveryMessage) onAgentSubject() bool {
	return message.mode == durableDelivery && strings.HasPrefix(message.msg.Subject, contracts.AgentTopicPrefix)
}

// lastDelivery reports whether this is the stream's last delivery of a durable message
// (consumerMaxDeliver): the server delivers it no more after this one, so a retry asked of it is
// no retry. A core message, and a durable one whose metadata will not parse, report false.
func (message deliveryMessage) lastDelivery() bool {
	return message.metadata != nil && message.metadata.NumDelivered >= consumerMaxDeliver
}

// finalize makes core delivery's loss-on-failure semantics explicit: only a
// durable JetStream message receives an acknowledgement or retry request. A role-lane message is
// core NATS, sent once to whoever was subscribed, so nothing acknowledges or retries it.
// A durable retry waits durableRetryDelay (30 s) before redelivery; a path whose own bound sets
// the pace of its retries asks for its delay through retryAfter.
func (message deliveryMessage) finalize(retry bool) {
	if retry {
		message.retryAfter(durableRetryDelay)
		return
	}
	if message.mode != durableDelivery {
		return
	}
	_ = message.msg.Ack()
}

// retryAfter asks the stream to redeliver this durable message after delay, for a path whose own
// bound sets the pace of its retries rather than finalize's standard one: the agent wait of a
// message to a session with no record, and the hold a copy takes for its session's consumer
// (consumerCopyHold). It asks at once when the receiver cancelled the message's handling on a
// shutdown, so the pod that takes the lease next delivers it first rather than after the messages
// behind it. Like finalize, it does nothing to a core message: nothing redelivers one, so there is
// no request to make.
func (message deliveryMessage) retryAfter(delay time.Duration) {
	if message.mode != durableDelivery {
		return
	}
	if message.cancelled() {
		delay = 0
	}
	_ = message.msg.NakWithDelay(delay)
}

// finish ends the handling of a message nothing more is delivered for: a retry after retryIn when
// a recipient asked for one (counted as a NAK), else an ack.
func (message deliveryMessage) finish(cfg listenerDeliveryHandlerConfig, retryIn time.Duration) {
	if retryIn > 0 {
		cfg.messagesNAKed.Inc()
		message.retryAfter(retryIn)
	} else {
		message.finalize(false)
	}
}

// durableHandler handles one message of the listener's durable under ctx, the message's handling
// context, and settles it: an ack, or a NAK for a retry.
type durableHandler func(ctx context.Context, msg *nats.Msg)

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
func jetStreamDeliveryHandler(cfg listenerDeliveryHandlerConfig) durableHandler {
	handler := listenerDeliveryHandler(cfg)
	return func(ctx context.Context, msg *nats.Msg) {
		// A hand-off (notifications.legion.<project>.agents.<session>) is the Legion daemon's to
		// read, and holds no envelope, so every listener's durable acknowledges it unread.
		if isLegionHandoffSubject(msg.Subject) {
			_ = msg.Ack()
			return
		}
		message := deliveryMessage{data: msg.Data, mode: durableDelivery, msg: msg, ctx: ctx}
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

// clearLedgerAttempt gives attempt up so a retry delivers its pair again. A clear the ledger
// cannot write leaves the attempted record behind, which this process's next attempt for the pair
// takes over, and logs that.
func clearLedgerAttempt(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, attempt dedupe.Attempt) {
	if err := cfg.ledger.Clear(attempt); err != nil {
		cfg.logger.Warn(ledgerUnavailableLine, slog.String("operation", "clear"), slog.String("topic", item.Topic), slog.String("event_id", item.EventID), slog.String("error", err.Error()))
	}
}

// ledgerAttempt asks the delivery ledger for (item, sessionID) before a delivery path acts on the
// pair, and logs and counts any skip: under the role lane's own line, `listener role dedupe
// skip`, for a role-lane message (contracts.RoleTopicPrefix) that is not a role forward's copy on
// its holder's agent subject (deliveryMessage.onAgentSubject). It returns the attempt the delivery
// settles and deliver=true when the listener goes on to deliver; otherwise retryIn > 0 asks the
// durable lane to retry the message after it, and zero to ack it.
//
//   - Delivered (already delivered) and InFlight (this process's attempt whose delivery may still
//     be running, or one a delivery kept) skip the pair, and the message is acked.
//   - Deferred (another pod's attempt, which may still be delivering) is retried on the durable lane
//     once that attempt can be taken over, and skipped on a core lane, which retries nothing.
//   - A ledger that cannot be read retries the message on the durable lane after durableRetryDelay;
//     a core lane delivers without the ledger, under the zero attempt, which settles nothing. The
//     durable lane first waits for the ledger's connection (ledgerReconnected) and asks once more,
//     so a call that failed while that connection was reconnecting costs no 30 s.
//
// A report this listener owes - a wake, a hand-off, a fan-out refusal's delivery exception - asks
// through reportLedgerAttempt instead, which retries nothing at the stream's last delivery.
func ledgerAttempt(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) (attempt dedupe.Attempt, deliver bool, retryIn time.Duration) {
	return askLedger(cfg, message, item, sessionID, false)
}

// reportLedgerAttempt is ledgerAttempt for a report this listener owes that the stream stores once
// under the report's own id, whichever pod publishes it: the wake of a message on a session's agent
// subject (agentWakeID), to a session with no record or whose record it could not read
// (decideAgentMessage) or of a copy its session's consumer holds whose decision reports the wake
// (reportConsumerCopyWake); the hand-off to a stopped Legion agent's daemon that the first of those
// may make instead (its one MsgId, offerAgentDeliveryToLegion); and the delivery exception of a
// recipient the fan-out refuses (fanoutDelivery), published under deliveryExceptionID as its
// Nats-Msg-Id on a lane the stream captures (publishDeliveryException). It answers as ledgerAttempt
// does below the stream's last delivery. At the last delivery (deliveryMessage.lastDelivery) it
// sends nothing back: the server delivers the message no more, so a message sent back there would
// end with no report and no line. A ledger that cannot be read, and another pod's attempt that may
// still be making the report (lastDeliveryDecidesLine), each have the listener make it there
// instead, under the zero attempt, which settles nothing and leaves the other pod's attempt for
// that pod to settle. That costs at most a second publish of the same report, which the stream
// stores once. A pair the ledger records delivered, and this process's own attempt, are still
// skipped there: the report was made, or this process kept the attempt of one it made or could
// not store.
func reportLedgerAttempt(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) (attempt dedupe.Attempt, deliver bool, retryIn time.Duration) {
	return askLedger(cfg, message, item, sessionID, message.lastDelivery())
}

// askLedger is ledgerAttempt, and reportLedgerAttempt where decideAtLast says the message is at the
// stream's last delivery and owes a report, which a deferral or an unreadable ledger then has made
// rather than retried.
func askLedger(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, decideAtLast bool) (attempt dedupe.Attempt, deliver bool, retryIn time.Duration) {
	durable := message.mode == durableDelivery
	attempt, err := cfg.ledger.Attempt(item.DedupeKey, sessionID)
	// Only the durable lane waits for the ledger's connection and asks again: every other ask
	// retries nothing, so it delivers under the zero attempt rather than waiting. The wait runs
	// on the message's own context, or the background one for a message that carries none.
	if err != nil && durable && cfg.ledgerReconnected != nil {
		ctx := message.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		if cfg.ledgerReconnected(ctx) {
			first := err
			if attempt, err = cfg.ledger.Attempt(item.DedupeKey, sessionID); err == nil {
				cfg.logger.Info("delivery ledger answered once its connection was back", slog.String("session_id", sessionID), slog.String("event_id", item.EventID), slog.String("first_error", first.Error()))
			}
		}
	}
	if err != nil {
		retry := durable && !decideAtLast
		attrs := []slog.Attr{slog.String("operation", "attempt"), slog.String("session_id", sessionID), slog.String("topic", item.Topic), slog.String("event_id", item.EventID), slog.Bool("retry", retry)}
		if decideAtLast {
			attrs = append(attrs, slog.Bool("last_delivery", true))
		}
		cfg.logger.Warn(ledgerUnavailableLine, append(attrs, slog.String("error", err.Error()))...)
		if retry {
			return dedupe.Attempt{}, false, durableRetryDelay
		}
		return dedupe.Attempt{}, true, 0
	}
	if attempt.Verdict == dedupe.Proceed {
		return attempt, true, 0
	}
	if attempt.Verdict == dedupe.Deferred && decideAtLast {
		cfg.logger.DeliveryLog(slog.LevelWarn, lastDeliveryDecidesLine, sessionID, item.Topic, item.EventID, "last_delivery",
			slog.String("dedupe_key", item.DedupeKey), slog.String("ledger", attempt.Verdict.String()))
		return dedupe.Attempt{}, true, 0
	}
	metricStatus, line, status := "dedupe", "listener dedupe skip", "dedupe"
	switch attempt.Verdict {
	case dedupe.InFlight:
		line, status = "listener attempt-dedupe skip", "skipped"
	case dedupe.Deferred:
		metricStatus, line, status = "deferred", "listener delivery deferred to another pod's attempt", "deferred"
		if durable {
			retryIn = attempt.RetryIn
		}
	}
	// A role-lane message's skip is logged under the role lane's own line. A role forward's copy
	// on its holder's agent subject keeps the role's topic, but it is decided as a message on that
	// subject (agentSubjectDelivery), so its skip keeps the lines every message there is logged by.
	if strings.HasPrefix(item.Topic, contracts.RoleTopicPrefix) && !message.onAgentSubject() {
		line = "listener role dedupe skip"
	}
	applyDeliveryOutcome(cfg, item, deliveryOutcome{
		sessionID:    sessionID,
		metricStatus: metricStatus,
		log: func(logger *logging.Logger) {
			logger.DeliveryLog(slog.LevelInfo, line, sessionID, item.Topic, item.EventID, status, slog.String("dedupe_key", item.DedupeKey), slog.String("ledger", attempt.Verdict.String()))
		},
	})
	return attempt, false, retryIn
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
		// the acknowledgement it replaces was made before them too (jetStreamDeliveryHandler). It
		// asks the delivery ledger only before a wake it reports (reportConsumerCopyWake): the hold
		// and a copy the consumer took write nothing.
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
		// subject is (agentSubjectDelivery), by the session the subject names rather than by the
		// role topic the envelope keeps, so a holder whose process had ended is woken for the
		// message it was forwarded.
		if message.onAgentSubject() && item.Topic != message.msg.Subject {
			agentSubjectDelivery(cfg, message, item, agentSubjectSession(message.msg.Subject))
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

// resolveCoreRoleHolder resolves the current live holder for a role-lane delivery
// (roles.ResolveHolder, which reads the role's claim record from the role bucket), applying the
// terminal outcome itself and reporting ok=false when there is nobody to deliver to. A resolution
// that found no live holder keeps the message for the role's next live holder first
// (keepRoleLaneMessage), in one decision for both give-up branches: roleKeptReason says which
// states a copy is kept for and under which reason - a role nobody claims, under
// roleKeptUnclaimed, and a claim whose holder is not live, under roleKeptLapsed with that holder
// named on the kept line - and a copy that was kept publishes no delivery exception, since the
// message is not lost.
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
// Every other case leaves its branch as it was before the kept lane: an unclaimed role whose keep
// failed is no_holder; a lapsed holder whose keep failed, a holder whose session read failed and a
// failed claim read whose keep failed are delivery_failed, each under a log line that names which
// it was. A holder that is not answering keeps its claim through all of them, kept copy or not:
// the lane takes nothing from it. Role delivery answers no caller, so it resolves under
// context.Background(), and each of its two reads is bounded on its own: the claim read by
// roleLaneClaims (listenerClaimReadTimeout) and the holder's session read by
// roleHolderSessions.Holder (roleHolderReadTimeout). A holder the session bucket holds no record
// for adds a read of its last-seen time from the last-seen bucket
// (session.SessionRegistry.LastSeen), whose handle bounds it by its own request wait
// (listenerStateRequestWait, as long as roleHolderReadTimeout, openLastSeen).
func resolveCoreRoleHolder(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, role string) (string, session.SessionEntry, bool) {
	resolved, err := roles.ResolveHolder(context.Background(), roleLaneClaims{cfg.registry, cfg.clk()}, roleHolderSessions{cfg.sessions, cfg.clk()}, role)
	sessionID := resolved.Holder
	// Every error the resolution returns is a *roles.ReadError naming the read that failed.
	// One that is not would still be a read that failed, so it is logged as the claim read with
	// its own error rather than left without a step to branch on.
	var failure *roles.ReadError
	if err != nil && !errors.As(err, &failure) {
		failure = &roles.ReadError{Step: roles.ClaimRead, Err: err}
	}
	if err == nil {
		if resolved.State == roles.Live {
			return sessionID, resolved.Entry, true
		}
		if reason, keepable := roleKeptReason(resolved); keepable && keepRoleLaneMessage(cfg, role, item, reason, sessionID) {
			return "", session.SessionEntry{}, false
		}
		if resolved.State == roles.Unclaimed {
			applyDeliveryOutcome(cfg, item, deliveryOutcome{
				metricStatus: "skipped",
				log: func(logger *logging.Logger) {
					logger.DeliveryLog(slog.LevelWarn, "listener role has no holder", "", item.Topic, item.EventID, "skipped")
				},
				exceptionReason: "no_holder",
			})
			return "", session.SessionEntry{}, false
		}
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelWarn, "listener role holder is not live", sessionID, item.Topic, item.EventID, "failed")
			},
			exceptionReason: "delivery_failed",
		})
		return "", session.SessionEntry{}, false
	}
	switch failure.Step {
	case roles.ClaimRead:
		if keepRoleLaneMessage(cfg, role, item, roleClaimUnread, "") {
			cfg.logger.Warn("listener role holder lookup failed, so the message was kept until a claim read answers",
				slog.String("role", role),
				slog.String("event_id", item.EventID),
				slog.String("error", failure.Err.Error()))
			return "", session.SessionEntry{}, false
		}
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.Error("listener role holder lookup failed", slog.String("role", role), slog.String("error", failure.Err.Error()))
			},
			exceptionReason: "delivery_failed",
		})
	case roles.SessionRead:
		// The holder's record could not be read, so nothing is known about its state and nothing
		// is taken from it.
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				logger.Error("listener role holder session lookup failed", slog.String("role", role), slog.String("session_id", sessionID), slog.String("error", failure.Err.Error()))
			},
			exceptionReason: "delivery_failed",
		})
	}
	return "", session.SessionEntry{}, false
}

// roleTopicDelivery arbitrates a role-lane envelope to whichever session
// currently holds the role, forwarding it to the holder's agent subject,
// where the stream stores it for the holder's session consumer. An echo of
// the holder's own message is disposed of first, with no forward and no
// exception (beforeForward's own first rule). Then comes the delivery-ledger
// skip (ledgerAttempt): a duplicate of an envelope already forwarded, or
// already being forwarded by this pod or another of the machine's, is
// disposed of the same way. Only after it is the holder judged by the
// payload's delivery mode (beforeForward's deliveryModeVerdict, the rules the
// publish route applies too): a holder that does not advertise the envelope's
// own targeted delivery mode, or whose mode cannot be read unambiguously, is
// refused like a stale holder. Role forwarding needs that guard of its own
// because it never goes through /v1/messages/send, and the ordering matters:
// guarding before the ledger check would re-evaluate an already-delivered
// duplicate against the holder's *current* capabilities, which can have
// changed since the original successful forward, and misreport a delivered
// message as delivery_failed -- a false signal the Legion daemon treats as
// cause to probe and potentially resume the worker. Every branch ACKs: role
// lanes have no durable transit to retry against, so a failed forward is
// reported via a delivery exception instead of a NAK. The forward itself is
// handed to the role forwarder (roleForwarder.enqueue) and its outcome
// reported when it ends (finishRoleForward), so the role lane's handler
// returns without waiting for the stream.
func roleTopicDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope) {
	// An envelope the arbiter, or the publish route, already sent to its holder's agent subject
	// (roleForwardDedupePrefix) is not arbitrated again: the holder has it, and a lane that takes
	// the frame once more - an operator re-publishing it - disposes of it here.
	if strings.HasPrefix(item.DedupeKey, roleForwardDedupePrefix) {
		message.finalize(false)
		return
	}
	// A message the lane takes is a send its publisher made on NATS: one whose topic names a valid
	// role in the old form is counted here, once, as the lane takes it (store.Registry.ReadRole),
	// and not again where a retried resolution, the session relay or a takeover pass reads the
	// same topic (roleOfLaneTopic). No caller waits on the lane for an answer to warn.
	if lane, ok := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix); ok {
		cfg.registry.ReadRole(lane, roles.Valid)
	}
	if forward, ok := resolveRoleForward(cfg, message, item); ok {
		cfg.roleForwards.enqueue(forward)
	}
	message.finalize(false)
}

// resolveRoleForward resolves the holder of item's role, judges the forward to it by the lane's
// rules (resolveCoreRoleHolder, beforeForward, and the delivery ledger's attempt for the pair,
// ledgerAttempt, asked as message's lane asks it), reports a refusal or a skip with the lane's own
// lines, and returns the forward to make, carrying the ledger attempt it claimed and stamped with
// when its resolution started (roleForward.resolvedAt), and whether to make one. The lane names its
// role in either form; the claim it resolves is the one that name is keyed by (roleOfLaneTopic,
// store.RoleClaimKeyOf): the bare name, or <project>.<role> for a free-form role under a project.
// A Legion role named under a project it does not work for reaches no holder
// (roleLaneProjectError): its claim is keyed on the bare name, so the lane of another project
// naming it would hand that project's message to the role's own project's holder. Such a message
// is reported as every role message that reaches no holder is, skipped with the delivery
// exception no_holder, so a publisher watching the lane's exceptions is told, before the ledger is
// asked anything, as a role with no holder is (resolveCoreRoleHolder).
func resolveRoleForward(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope) (roleForward, bool) {
	lane := strings.TrimPrefix(item.Topic, contracts.RoleTopicPrefix)
	if err := roleLaneProjectError(lane); err != nil {
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			metricStatus: "skipped",
			log: func(logger *logging.Logger) {
				logger.Warn("listener role lane refused a role named under a project it does not work for; no holder is sent it",
					slog.String("topic", item.Topic), slog.String("event_id", item.EventID), slog.String("error", err.Error()))
			},
			exceptionReason: "no_holder",
		})
		return roleForward{}, false
	}
	role, _ := roleOfLaneTopic(item.Topic)
	resolvedAt := cfg.now()
	sessionID, holder, ok := resolveCoreRoleHolder(cfg, item, role)
	if !ok {
		return roleForward{}, false
	}
	// The repeat is the delivery ledger's to report (ledgerAttempt below), not a cache's, so the
	// record beforeForward reads answers no here and its verdict is the echo's or the mode's.
	verdict := beforeForward(item, sessionID, holder, func(string, string) bool { return false })
	if verdict.kind == forwardEcho {
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "skipped",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener skip role echo", sessionID, item.Topic, item.EventID, "skipped")
			},
		})
		return roleForward{}, false
	}
	attempt, deliver, _ := ledgerAttempt(cfg, message, item, sessionID)
	if !deliver {
		return roleForward{}, false
	}
	if verdict.kind != forwardAllowed {
		// The echo is disposed of above and the repeat is the ledger's, so what is left is a
		// holder whose delivery modes refuse the payload, or whose modes cannot be read: both
		// are failed, counted and answered as every forward path answers them
		// (refusedRoleForwardOutcome), and both give this lane's attempt up so a re-send is
		// judged against the holder of the moment.
		outcome := refusedRoleForwardOutcome(verdict, item, sessionID, roleLaneRefusalLines, slog.LevelWarn)
		outcome.attempt, outcome.settle = attempt, settleClear
		applyDeliveryOutcome(cfg, item, outcome)
		return roleForward{}, false
	}
	return roleForward{item: item, sessionID: sessionID, attempt: attempt, resolvedAt: resolvedAt}, true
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

// refusedRoleForwardOutcome is what a forward to a role's holder is owed when it is not made. The
// kept lane's drain calls it for every refusal of beforeForward (keptRoleRefusalReport), and when
// the kept lane's ledger answers that the holder already took the copy (keptRoleForwardAttempt,
// which passes a forwardRepeat verdict of its own after it asked the ledger). The role lane
// (roleTopicDelivery) calls it only for a payload the holder's delivery modes refuse or cannot
// read: that lane answers an echo itself, and the delivery ledger reports its repeats. The publish
// route (sendToRole), which makes role forwards too, answers its refusals itself, 200 or 403
// (roleSend.settledBeforeForward). An echo of the holder's own message is skipped and a copy it
// already took is a dedupe, each counted and logged at INFO and neither reported to its sender; a
// payload its delivery modes do not take, and one whose mode cannot be read, are failed, counted,
// logged at failedLevel and answered with the delivery_failed a stale holder is answered with: the
// lane logs them at WARN, and the drain at ERROR for a copy whose end tells no one
// (keptRoleRefusalReport). extra is what the path adds to every line of its own, the drain's role
// among them. How the path settles its ledger attempt is the path's own (deliveryOutcome.settle).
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

// finishRoleForward reports a role forward's outcome, err from its publish or its wait, with attrs
// on its line: the kept lane's drain names the role and the time it kept the copy there, where the
// role lane's own forward adds nothing. A forward the stream acknowledged storing inside
// roleForwardTimeout is delivered, which is the whole of a forward's outcome: no holder answers a
// receipt (startRoleForward). One the stream did not acknowledge storing
// (bus.ErrForwardNotStored), or not known to have left this process -- the flush timed out or
// failed, the publish failed -- is delivery_failed like a stale holder or an
// unadvertised/unreadable delivery mode; no claim is no_holder. A failure gives the forward's
// ledger attempt up, so a re-send is forwarded again by whichever pod of the machine takes it; a
// delivered forward records the pair in the ledger, so no pod forwards it again. A failure whose
// window ended before the forward was published (bus.ErrWindowEndedBeforePublish) says so on its
// line, "window_ended_before_publish":true: the window ran out before this process made the
// publish, so nothing reached the holder's subject, where a flush or an acknowledgement that ran
// out of it may follow a forward the holder receives.
func finishRoleForward(cfg listenerDeliveryHandlerConfig, forward roleForward, err error, attrs ...slog.Attr) {
	item, sessionID := forward.item, forward.sessionID
	switch {
	case err == nil:
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			attempt:      forward.attempt,
			metricStatus: "delivered",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener role forwarded", sessionID, item.Topic, item.EventID, "delivered", attrs...)
			},
			settle: settleRecord,
		})
	default:
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			attempt:      forward.attempt,
			metricStatus: "failed",
			log: func(logger *logging.Logger) {
				failed := append(attrs, slog.String("error", err.Error()))
				if errors.Is(err, bus.ErrWindowEndedBeforePublish) {
					failed = append(failed, slog.Bool("window_ended_before_publish", true))
				}
				logger.DeliveryLog(slog.LevelError, "listener role forward failed", sessionID, item.Topic, item.EventID, "failed", failed...)
			},
			exceptionReason: "delivery_failed",
			settle:          settleClear,
		})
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
// (notifications.agent.<session> or notifications.agent.<PROJECT or _>.<session>,
// agentSubjectSession): one whose envelope's own topic names that session, and a copy a role
// forward stored on its holder's agent subject while its envelope keeps the role's topic, which
// is decided by the session the subject names (listenerDeliveryHandler). It reads the session
// (readAgentSession) and decides the message as every message on that subject is decided
// (decideAgentMessage). It asks the delivery ledger nothing first: the ledger is asked only for a
// message this listener answers for, once the session's record says it does.
//
// A stored forward copy asks the ledger under its own dedupe key, the forward's
// (roleForwardDedupePrefix and the role message's key), for the holder. No forward writes that
// pair: the role lane, the kept lane's drain and the publish route each record the role message's
// own key for the holder (finishRoleForward, keptRoleForwardAttempt, listenerDeps.confirm). So
// what the ledger holds for it is this path's own decision of the copy, and the forward's record
// never reads as a copy already decided, which would acknowledge it with its wake unreported.
func agentSubjectDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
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
//
// A message this listener answers for - a session with no record, or one whose record it could
// not read - asks the delivery ledger before it acts on it: a redelivery a lost ACK brings, or a
// copy another pod reads, is skipped rather than waited on, handed off or reported a second time,
// on this pod or the one that takes delivery over. The two routes this listener hands nothing to
// are settled before that ask and cost no ledger write at all: a session with a record, whose
// consumer's relay delivers the message, and a session another listener owns. A record of either
// would say this listener delivered a message it handed to nobody, and the relay, which asks the
// ledger for nothing, would be judged by it. The exception is a copy its session's consumer holds
// whose decision reports the session's wake - one held that the consumer did not take, or one
// that finds the hold's cap reached: it asks the ledger before that report as this path does here
// (decideConsumerCopy, reportConsumerCopyWake), and the hold and a copy the consumer took write
// nothing.
func decideAgentMessage(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, read agentSessionRead) {
	deliveryTimer := metrics.NewTimer()
	outcome := session.HandleAgentMessage(cfg.machineID, read.interest, read.err)
	switch outcome {
	case session.AgentOwnedElsewhere:
		// Every listener on the bus reads each inbox message from its own durable, and the
		// listener the row names decides it from its copy: a wake reported here would be one
		// more report for each listener that does not own the session.
		cfg.logger.DeliveryLog(slog.LevelDebug, "listener agent session owned by another listener", sessionID, item.Topic, item.EventID, "owned_elsewhere")
		message.finalize(false)
		return
	case session.AgentHasRecord:
		// The session's own consumer holds this message, or the consumer its next registration
		// starts will. A copy that consumer holds (SessionEntry.ConsumerHoldsStored) is held in
		// the stream until it takes it, and reported where it did not (decideConsumerCopy); one
		// no consumer of the session holds is acknowledged, and the relay of the consumer the
		// session's next registration starts delivers it. Neither asks the ledger here: this path
		// handed the message to nobody.
		if read.entry.ConsumerHoldsStored(message.storedSeq()) {
			decideConsumerCopy(cfg, message, item, sessionID, &deliveryTimer)
			return
		}
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "skipped",
			duration:     &deliveryTimer,
		})
		message.finalize(false)
		return
	}
	// Every route left reaches the session through this listener's report or not at all, so the
	// ledger is asked here, before the message is waited on or reported. At the stream's last
	// delivery the ask sends nothing back (reportLedgerAttempt): a ledger that cannot be read, or
	// another pod's attempt, has the message decided here under the zero attempt.
	attempt, deliver, retryIn := reportLedgerAttempt(cfg, message, item, sessionID)
	if !deliver {
		message.finish(cfg, retryIn)
		return
	}
	if message.cancelled() {
		// The receiver cut this message's handling short on a shutdown: no wait to start and no
		// report to make, but a retry for whichever pod holds the lease next. The attempt taken
		// above is given up, so the pod that takes the lease decides the message rather than
		// skipping it as one already on its way.
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener agent delivery cancelled at shutdown", sessionID, item.Topic, item.EventID, "retry")
		clearLedgerAttempt(cfg, item, attempt)
		cfg.messagesNAKed.Inc()
		message.finalize(true)
		return
	}
	if outcome == session.AgentNoRecord {
		noRecordAgentDelivery(cfg, message, item, sessionID, attempt)
		return
	}
	unreadAgentDelivery(cfg, message, item, sessionID, read.err, attempt)
}

// fanoutDelivery delivers a general-topic envelope to every session that registered interest in
// it (registry.Match), aggregating per-recipient failures into a single NAK/ACK decision for the
// underlying message. The delivery ledger is asked only for a recipient this path refuses: after
// the echo check, the delivery-mode checks (judgeFollowedTopic) and the live-window skip, and once
// the recipient's resolution found no consumer of its own relaying the message, so that one
// `delivery_failed` holds across the copies of an event stored on several of the session's
// topics. A recipient whose own consumer relays the message is asked nothing at all: a record
// written here would have the relay's own copy of the next event under that key skipped as one
// the session already has. The message is retried after the longest wait any recipient asks for:
// durableRetryDelay for a failure, or until another pod's attempt can be taken over; at the
// stream's last delivery a refusal is reported whatever the ledger answers (reportLedgerAttempt).
// A session whose row matches the topic only through a topic its consumer filter leaves out, an
// earlier build's row, is no recipient and is skipped with its WARN line (skipLeftOutInterest),
// where it would otherwise be read as a session whose own consumer relays the message.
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

	var retryIn time.Duration
	var deadDeliveries int
	for _, interest := range items {
		if skipLeftOutInterest(cfg.logger, interest, item.Topic) {
			continue
		}
		verdict, target, _ := judgeFollowedTopic(cfg.sessions, interest.SessionID, item, mode, modeErr)
		if verdict == followedTopicEcho {
			// The echo is disposed of before the ledger is asked, as the role lane disposes of
			// one: a message the session published itself is no delivery to it.
			applyDeliveryOutcome(cfg, item, fanoutRefusalOutcome(interest.SessionID, item, verdict, mode, dedupe.Attempt{}, false))
			continue
		}
		// The echo rule and an unreadable delivery mode judge the message before the session's
		// own state does; what is left is a message this path would take (takeFollowedTopic), or
		// refuse on the session's entry. A session past the live window is answering nothing,
		// and a session receives what its own consumer holds and nothing else, so this path had
		// nothing to hand it in any case. Either way nothing here failed - the message stays in
		// the stream, its own consumer still holds the copy its relay pushes when it answers
		// again, and its record, its claims and its interests all stand - so this is a skip with
		// a status of its own and not a delivery failure, which would publish an exception and
		// NAK the message for a session that is simply slow. The state is the session record's
		// own age (session.SessionRegistry.Lookup) and never this cache's membership, which is
		// also why it is read here rather than taken from the entry the judgement returned.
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
		// One resolution per recipient decides every outcome below: it reads the entry the
		// judgement above returned for every verdict, its refusals among them, and makes no call
		// of its own. The capture is the deployed stream's as this pod last read its subjects
		// (DeployedStreamCaptures, no read of its own), where the session's consumer filter carries
		// every topic of the session's row a consumer can filter on, whatever those subjects say
		// (sessionConsumerFilter). So during a roll, until this pod reads the subjects again
		// (bus.streamSubjectsRefresh, a minute, or a read a judgement or a publish makes), a topic
		// only a newer build's subjects capture can be judged here as one no consumer relays while
		// the session's consumer does relay it, and so can a stored copy when a read of a narrowing
		// falls between the message's publish and this resolution: that resolution fails, the
		// delivery is logged failed and, for a session whose entry was read, NAKed for a later
		// try, while the session's consumer still hands the session the message once, so nothing
		// is lost or delivered twice.
		err := session.Resolve(item, interest.SessionID, target, message.storedSeq(), cfg.client.DeployedStreamCaptures(item.Topic))
		relayed := err == nil
		// A recipient whose own consumer relays this message is asked nothing: it is handed
		// nothing here, and the relay of that consumer settles nothing of its own. Nor is one
		// this path would have delivered to whose resolution failed, since that names a delivery
		// that was never made. What is left is a refusal this path reports itself, which is
		// asked so that an identical redelivery is one skip rather than a second exception, on
		// this pod or on another of the machine. At the stream's last delivery a ledger that
		// cannot be read, or another pod's attempt, sends nothing back: the exception is
		// published there, under its one id (reportLedgerAttempt).
		var attempt dedupe.Attempt
		if !relayed && verdict != takeFollowedTopic {
			var deliver bool
			var wait time.Duration
			if attempt, deliver, wait = reportLedgerAttempt(cfg, message, item, interest.SessionID); !deliver {
				retryIn = max(retryIn, wait)
				continue
			}
		}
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
			applyDeliveryOutcome(cfg, item, fanoutRefusalOutcome(interest.SessionID, item, verdict, mode, attempt, recorded))
			continue
		}
		deliveryTimer := metrics.NewTimer()
		if relayed {
			// The session's own consumer holds the message and the relay of that consumer
			// delivers it: this path delivers nothing and records nothing for it. A delivered
			// record written here would have the next copy of the same event skipped as one the
			// session already has, on the word of a path that handed it to nobody
			// (session.SessionEntry.ConsumerRelaysStored).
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
			attempt:      attempt,
			metricStatus: "failed",
			duration:     &deliveryTimer,
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelError, "listener delivery failed", interest.SessionID, item.Topic, item.EventID, "failed", slog.String("error", err.Error()))
			},
			// A resolution that failed is no delivery, so an attempt taken for this recipient is
			// given up with it and the retry delivers the pair again; a recipient this path
			// would have delivered to took none, and settling the zero attempt writes nothing.
			settle: settleClearIf(retryable),
			retry:  retryable,
		}) {
			retryIn = max(retryIn, durableRetryDelay)
		}
	}
	if deadDeliveries > 0 {
		cfg.logger.Info("listener skipped dead session deliveries", slog.String("topic", item.Topic), slog.Int("count", deadDeliveries))
	}
	message.finish(cfg, retryIn)
}
