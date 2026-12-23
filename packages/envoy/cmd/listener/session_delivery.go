package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// deliveryModeConsumer is the one mode a registration is answered
// (listenerwire.DeliveryAnswer.Mode): the listener holds the session's consumer, filtered on the
// session's agent subject and its stored followed topics, and relays it on the session's relay
// subject. A registration the listener cannot give a consumer is refused (deliveryRefusal), since
// no other path reaches a session.
const deliveryModeConsumer = "consumer"

// consumerPluginPackage and consumerPluginMinimumVersion name the release of Oh My Pi's plugin
// that first asked for the session's durable consumer, @sjawhar/pi-envoy 14.1.0
// (packages/pi-envoy/CHANGELOG.md, 14.1.0, "Consumer delivery"); every release before it receives
// from a plain NATS subscription, which this listener does not feed. A registration of that
// release or a later one is given a consumer whether or not it asks for one (readsUnaskedRelay),
// and noConsumerRemedy tells every other client that asks for none what it must do.
const (
	consumerPluginPackage        = "@sjawhar/pi-envoy"
	consumerPluginMinimumVersion = "14.1.0"
)

// sessionConsumerCallTimeout bounds the consumer calls that no client waits for: the calls of one
// relay restart, timed from when it holds its turn and the session's lock (sessionRelays.restart),
// the relays' list of every session consumer when this listener gains the durable binding
// (sessionRelays.listConsumers), the sweep's list (sessionConsumerSweep.pass), and the delete a
// reaped session's record, a deregistration or the sweep asks for, with the bucket read before it
// and the repair after it, timed from when it holds the session's lock (deleteConsumer). It also
// bounds the loop of a fenced filter write (storedFilterWrite), inside any earlier deadline of its
// ctx.
//
// It does not end a registration's consumer calls. The registration's budget bounds each of them
// and ends first: sendRequestBudget, 3.5 s from the request's arrival, which subscribeHandler takes
// (listenerDeps.registrationBudgetOr, unless a test set another budget).
//   - Each pass's read of the stream's identity and its create or update of the consumer
//     (consumerFor) also have registrationCallBudgetOr, timed from before the wait for the
//     session's lock. That bound is this timeout unless a test set another one.
//   - The repair after the session's entry is written (confirmRegistered) has the budget alone.
//   - The filter write that settles a registration the route did not answer (registerSession)
//     also has this timeout. So does an unsubscribe's filter write (refollow), inside its route's
//     sendRequestBudget.
const sessionConsumerCallTimeout = 5 * time.Second

// noGrantBackoff is how long, after a consumer call the server refused for want of a grant, every
// registration that asks for a consumer is refused no_grant without a call to the server; the next
// registration after it probes again. The backoff survives the refusal it once spared a session:
// without it a hub whose grant predates session consumers would have every heartbeat of every
// session call the server, and log a permissions violation there and here, for an answer this
// listener already knows.
const noGrantBackoff = 10 * time.Minute

// sessionConsumerDrain bounds the drain of the session-consumer connection at shutdown, inside
// what is left of the HTTP stop's budget.
const sessionConsumerDrain = 2 * time.Second

// deliveryRefusal is the answer to a registration the listener cannot give a session consumer.
// The registration is refused before anything is written, so it leaves no interest row and no
// session entry behind (subscribeHandler): a session nothing delivers to is not registered.
type deliveryRefusal struct {
	// status is 503 for a cause that may pass of itself - this listener holds no session-consumer
	// connection, or a consumer call failed - and 409 for one that will not: the registration
	// asked for no consumer, or its session id names none. The plugin's own half of this is
	// dispatch://INFRA-771: it starts with Envoy inbound unavailable, says so, and asks again at
	// each heartbeat.
	status int
	// Error and Reason are the body the route answers (listenerwire.DeliveryRefusal). Reason is
	// the refusal's cause, short and machine-readable, which envoy_registrations_refused_total
	// counts it under (registrationRefusals).
	Error  string
	Reason registrationRefusal
	// filtered is set on a refusal decided after a consumer call was sent (consumerFor): the call
	// that failed, which may have set the session consumer's filter to the plan it was made for,
	// and the read of the stream's end that failed after a call that set it. The registration that
	// is not answered then holds the filter to the row the bucket holds before it returns
	// (registerSession). Every other refusal is decided before anything is sent.
	filtered bool
	// unanswered holds the error of a registration whose consumer call brought no answer because
	// NATS is reconnecting (bus.ErrReconnecting), or its request was lost with the connection and
	// the connection was not back within the registration's budget
	// (bus.ErrRequestLostWithConnection); status, Error and Reason are then unset. Such a
	// registration is not refused by name, since the bus did not answer it. The route answers the
	// error as it answers store work the bus did not answer (registerSession, writeStoreError):
	// 503 with Retry-After: 1 under busUnansweredPrefix, followed by the call's error.
	unanswered error
}

// sessionDeliveryOutcome is what sessionDelivery.register did for one registration.
type sessionDeliveryOutcome struct {
	// answer is the registration answer's delivery field, nil when the answer carries none.
	answer *listenerwire.DeliveryAnswer
	// epoch is the plugin's epoch, recorded on the entry when the session is relayed.
	epoch string
	// consumerStart is the stream sequence the session's consumer starts at, recorded on the entry
	// beside the epoch: a stored message below it is in no consumer, which the topic fan-out counts
	// as a delivery that failed (fanoutDelivery, session.SessionEntry.ConsumerStart). A message
	// on the session's own agent subject is acknowledged while the session has a record, whatever
	// this start is (agentSubjectNeedsDelivery).
	consumerStart uint64
	// ackFloor is the stream sequence the session's consumer had everything acked through when
	// this registration's consumer call read it (bus.SessionConsumerStart.AckFloor). It is where
	// the consumer comes back if a delete on another listener took it away while this
	// registration ran (confirmRegistered): the last floor anyone read of it, so the session is
	// not offered again what it had acked by then.
	ackFloor uint64
	// heard is the registration's mark (sessionDelivery.mark), taken once its topics were stored
	// and its consumer created or updated, when the session is relayed.
	heard uint64
	// floor is what the registration's consumer call read of a consumer it found standing, which
	// the relay may prune its record to (relayConsumerFloor), and the zero floor where the call
	// created the consumer, which no start of the session's relay left standing, or where the
	// registration made no consumer call (registerUnchanged).
	floor relayConsumerFloor
	// toldResume is the registration's resume point whose gap this answer tells: its next sequence
	// is below the stream's first, and the session's entry records no telling of it
	// (consumerFor). The entry the registration writes records it (session.SessionEntry.ToldResumeGap),
	// so the next registration with the same point is told no gap from it. nil for an answer that
	// tells no resume point's gap.
	toldResume *session.ToldResumePoint
	// creating says the session's consumer create is still in flight (consumerCreate): the answer
	// names the start and gap that create was fixed at, and its landing, not this registration,
	// repairs the consumer and starts the relay (sessionDelivery.land).
	creating bool
	// warnings are the answer's warnings about delivery: the failure of the session's last create,
	// which this registration's create makes again (keptCreate.warning).
	warnings []string
}

// relayed reports whether the session's entry records consumer delivery (session.DeliveryConsumer):
// its consumer is held and the relay serves it, so the listener's durable skips each stored message
// on a followed topic that consumer holds. It is the answer's own mode, so the entry the
// registration writes and the answer the session reads can never say different things.
func (o sessionDeliveryOutcome) relayed() bool {
	return o.answer != nil && o.answer.Mode == deliveryModeConsumer
}

// sessionRelay is what the relay of session consumers hears from registrations, and, at the edge,
// from role claims through this listener.
type sessionRelay interface {
	// registered reports a registration of sessionID that recorded consumer delivery on its entry,
	// or, at the edge, a role claim refresh that wrote the session's record (api.go's roleSetHandler).
	// Either starts an ended relay run, and restarts at once one waiting to retry or paused on a
	// frame sent before heard: the registration's mark (sessionDelivery.mark), or the one a claim
	// takes once it recorded the session's admission (resumeHeld). A claim passes epochChanged false.
	// epochChanged is set when the entry it replaced did not hold consumer delivery with the same
	// epoch: the plugin connected anew, so the relay restarts the session's consumer at its ack
	// floor before it relays again, unless the relay's run restarted the consumer after heard,
	// the registration's mark (sessionDelivery.mark). floor is what the registration's consumer
	// call read of a consumer it found standing (sessionDeliveryOutcome.floor), and the zero floor
	// for a registration whose call created the consumer and for a claim.
	registered(sessionID string, epochChanged bool, heard uint64, floor relayConsumerFloor)
}

// sessionDelivery manages the session consumers (bus.SessionConsumers) for the listener's
// registrations: it creates each one a registration asks for, keeps its filter on the session's
// agent subject and stored followed topics as they change, and tells the relay of each
// registration, and at the edge of each role claim refresh. A nil sessionDelivery, or one
// without consumers, refuses every registration with
// consumer_error; main's listener has neither, since its start ends when the session-consumer
// connection fails, and only a test builds a listener without one.
type sessionDelivery struct {
	consumers *bus.SessionConsumers
	// checkCounters holds the caller-scoped series for consumer repairs.
	checkCounters productionCheckCounters
	// rewrites keeps entry rewrites independent of the request that found their cause; nil
	// means this delivery has no rewrite queue.
	rewrites          *sessionRewrites
	registrations     registrationMemory
	registrationWatch sync.Once
	// stream is the client whose read of the deployed stream's subjects decides which topics
	// /v1/interests/subscribe names in its warning that no stream subject captures them yet
	// (uncapturedTopics). It decides neither the topics a registration stores nor those a
	// consumer's filter carries (sessionConsumerFilter): neither asks the stream's subjects, so a
	// narrowing of the stream takes no topic out of either. main gives it the listener's own
	// client. nil judges the subjects this build compiles (bus.Client.DeployedStreamCaptures),
	// which only a test's listener does.
	stream *bus.Client
	logger *logging.Logger
	// relay hears each registration that records consumer delivery, and at the edge each role claim
	// refresh. A sessionDelivery with consumers has one (startSessionRelays sets it before /v1 opens,
	// and main's start ends when that relay cannot start), so a registration answered consumer is relayed.
	relay sessionRelay
	// admissions is, on an edge listener, the projects of the token each session's latest
	// registration or role claim here was admitted on (subscribeHandler and the claim's admitHeld,
	// api.go), which the relay holds the session's frames to (edge_frames.go). Every other listener
	// records none.
	admissions edgeAdmissions
	// consumerCounts counts the sessions this listener's relays found without a consumer and each
	// recreation of a session's consumer (sessionConsumerCounts); nil, which counts nothing, unless
	// main or a test sets it.
	consumerCounts *sessionConsumerCounts
	// outcomes counts what each delivery of this listener's relays came to, and the messages a
	// consumer delete took (tryDelete); nil, which counts nothing, unless main or a test sets
	// it before the relays start (startSessionRelays has its gauges follow them).
	outcomes *deliveryOutcomes
	// gaps is the gap marks of the relay (sessionRelays.gaps), which each registration's answer
	// settles (registrationGap); nil, which counts no gap, until startSessionRelays sets it.
	gaps *gapNotices
	// moves is the machine marks of the relay (sessionRelays.moves), which each registration whose
	// previous entry named another machine id sets before its entry write (registrationMove); nil,
	// which keeps no mark, until startSessionRelays sets it.
	moves *relayMoveMarks
	// heldStream is the stream's identity and first sequence the presence observer's last read found
	// (sessionRelays.holdStreamFront), every presenceInterval and never on a registration; nil until
	// one has.
	heldStream atomic.Pointer[heldStreamFront]
	// registrationsUnderWay is the registrations under way the relay's start causes read
	// (sessionRelays.registrations), which each registration begins and settles
	// (registrationMove); nil while relay logging is disabled or no relay has started.
	registrationsUnderWay *relayRegistrations
	// marks is the last mark taken (mark).
	marks atomic.Uint64
	// now is the clock of the no-grant backoff; time.Now unless a test sets it.
	now func() time.Time
	// clock is what this delivery's own consumer calls are bounded on: a registration's
	// (registrationCallBudgetOr in consumerFor), a session's delete (deleteConsumer) and a fenced
	// filter write (storedFilterWrite), each sessionConsumerCallTimeout unless a test set a
	// registration's, and it measures the time left for the shutdown drain (drain). It is nil in
	// production and clk reads it as clock.Real then; a test hands a clocktest.Fake here
	// (holdRouteBounds, or a rig's own), so how long a loaded machine takes over those calls is not
	// what answers them.
	clock clock.Clock
	// beforeRegister runs at the top of each register call, before the session's lock is taken and
	// the consumer's filter set; nil unless a test sets it. The window between a registration's
	// plan and its filter is where another writer's row lands and makes the plan's
	// compare-and-swap fail, and only a test that can write in that window can drive the re-plan,
	// and the filter the pass after it sets, of registerSession's loop. It runs for every pass of
	// one registration, so a test that counts its calls drives each pass of that registration on
	// its own.
	beforeRegister func()
	// afterRegisterFilter runs at the end of each register call that was given a consumer, under
	// the session's lock that call returns held and before registerPass writes the interest row
	// the filter was set from; nil unless a test sets it. The window between a registration's
	// filter and its row is the one that lock closes, and only a test that can run in that window
	// can prove a relay restart never narrows the filter back to a row the registration has not
	// written yet. It runs for every pass that holds a consumer, as beforeRegister runs for every
	// pass. A call made in it that takes the same session's lock waits for the registration's pass
	// to release it, so a test drives such a call from a goroutine of its own.
	afterRegisterFilter func()
	// beforeRepairPlan and afterRepairPlan run in each pass of a repair of a session's consumer
	// (repairRegistered), the first before that pass reads the bucket's newest record and
	// interest row and the second after that read and before the consumer call that writes what
	// they ask for; nil unless a test sets them. A registration on another listener that sets
	// this consumer's filter before the read and stores its row after it is what the repair's
	// write would put an older row's filter over, and only a test holding both ends of that read
	// can build that order and prove the write is fenced on the row it was built from
	// (fenceFilterWrite). Both run for every pass of one repair, so a test that takes the window
	// once drives the first pass alone.
	beforeRepairPlan func()
	afterRepairPlan  func()
	// beforeAnswer runs at the top of each answerRegistration, after the registration's entry is
	// written and before its known-session record's write and its answer; nil unless a test sets
	// it. The entry's write can start the session's relay run, whose first frame can go out before
	// the answer, and only a test that holds this window can send that frame first, and prove the
	// answer and the frame count the gap they both tell once (gapNotices).
	beforeAnswer func()
	// afterStoredRowRead runs in a write of the stored row's filter after the bucket's newest
	// interest row is read and before the consumer call that writes it: every pass of one
	// (storedFilterStep), and the relay restart's own first write, whose row the restart reads
	// (sessionRelays.storedFilter); nil unless a test sets it. A registration on another
	// listener that stores its row in that window is what the write puts an older row's filter
	// over, and only a test that can write there can build that order and prove the fence
	// corrects it (fenceFilterWrite). It runs for every such read, so a test that moves the row
	// once moves it under the first write alone.
	afterStoredRowRead func()
	// afterFilterUpdate runs in each pass of a write of the stored row's filter once the consumer
	// call that writes it has returned, whatever it answered, and before the pass reads that
	// answer (storedFilterStep); nil unless a test sets it. A test that makes the bucket
	// unreachable there makes the fence's read of the row fail after a write that landed.
	afterFilterUpdate func()
	// beforeConsumerDelete runs in a delete of a session's consumer once the session's record was
	// read and found gone and before the delete is sent, beforeDeleteRepair once the delete was
	// answered and before its repair (repairRegistered), and afterDeleteRepairFence once that
	// repair's fence has ended (deleteConsumer); each is given the session's id and is nil unless
	// a test sets it. They run under the session's lock, which the delete holds throughout, so
	// none may take that lock on this listener: the delete would wait for it, and it for the
	// delete. A registration another listener makes in the first is one that lands between the
	// delete's read and its delete, which the repair gives the consumer back to.
	beforeConsumerDelete   func(sessionID string)
	beforeDeleteRepair     func(sessionID string)
	afterDeleteRepairFence func(sessionID string)
	// afterLand runs on a create's goroutine once the landing of a create whose registration
	// answered before it ended has returned (runCreate, land), whatever it did; nil unless a test
	// sets it. Only a test that waits for that return can prove a landing for a session deleted
	// meanwhile started no relay and left no consumer. A test sets it before its first
	// registration, so no create's goroutine reads it while it is written.
	afterLand func(sessionID string)
	// registrationCallBudget bounds a registration's own consumer call (consumerFor), timed from
	// before it waits for the session's lock, inside the registration's budget
	// (listenerDeps.registrationBudget), which alone bounds the repair its confirm makes
	// (confirmRegistered). Zero is sessionConsumerCallTimeout, which every deployed build runs
	// with. It is a seam for a test whose own work runs inside that bound, as a session's consumer
	// lock it holds while it writes: such a test gives the call what is left of the test binary's
	// deadline here (budgetsUntilTheDeadline), so the bound does not count the test's work; a test
	// build of the listener's binary sets it from storeRequestWaitBuild.
	registrationCallBudget time.Duration
	// registrationLocks orders each session's registrations from planning and the cached told-gap
	// read through the answer's gap settlement. It is separate from locks: a registration takes
	// that consumer lock for each pass, and relay restarts never wait on its HTTP answer.
	registrationLocks sessionLocks
	// locks keeps the consumer calls made for one session one at a time: a registration's create or
	// filter update, an unsubscribe's filter update, the relay's restart at the ack floor, which
	// deletes the consumer and creates it again when a message awaits an ack, and the one delete
	// a reaped session's record, a deregistration, the sweep or the retry of a failed delete by
	// name asks for, which reads the bucket
	// under the lock, removes the consumer only where it holds no record of the session, and
	// gives it back to a session that registered meanwhile (deleteConsumer, repairRegistered).
	// An unsubscribe and a restart read the session's stored topics under the
	// lock; a registration filters on the plan it is about to store and holds the lock from that
	// filter through the plan's write and on through the write of its session entry
	// (registerPass), so a delete made on this listener runs wholly before such a
	// registration or wholly after it and never between its consumer and the entry that says the
	// session is registered. A delete on another listener takes no lock of this process, and the
	// bucket orders that one instead: each side reads what the other wrote once its own consumer
	// call is made, and whichever of the two acts last repairs (deleteConsumer,
	// confirmRegistered). So no call reads the row between a registration's filter and that
	// registration's write: a restart that did would set the filter back to a row without the topic
	// the registration is answered 200 for, and every message published on that topic until the
	// session's next heartbeat would be skipped. The consumer lock does not order a registration's
	// plan, which is read before that lock is taken (registerSession, api.go). This listener's
	// registrations also hold registrationLocks; a registration on another listener can still
	// outrun a pass's plan, which must then plan and filter again. A create
	// landing between that delete and create would start the consumer at that registration's own
	// position - its resume point, or else what the stream holds for the session - rather than at
	// the floor the restart read. Under the lock a restart that read the floor and failed after its
	// delete or create leaves that floor pending, and the next call that finds the consumer missing,
	// a registration's create or the relay's retry, creates it there
	// (bus.SessionConsumers.RestartAtFloor), so in this process no restart loses the session's
	// position. A registration's hold runs on past its consumer call, until the session's entry
	// is written (register, deleteConsumer), so a delete of this listener's, which reads that
	// entry from the leader of the bucket's stream, can read the bucket neither before that
	// write nor after the entry it reads was replaced. The lock and the
	// pending start are this listener's alone: a second
	// listener (a rolling deploy's other task, or the one a session re-registers through) can still
	// create the consumer in that window at the session's resume point, or at what the stream holds
	// for the session, or run its own restart's calls between this one's, and across two tasks the
	// delete's own read of the bucket narrows that window rather than closing it.
	locks sessionLocks
	// deleteMu guards the two fields below. deletes counts the consumer deletes running off a
	// deregistration's goroutine (deleteAfterAnswer), and deletesOff is set once the shutdown
	// has stopped starting them (awaitDeletes): the deletes run on the connection the shutdown
	// drains, so one started after that drain would reach a closed connection. The three are
	// read and written in session_consumer_delete.go alone, where the delete lifecycle is; a
	// field of this type is declared with the type.
	deleteMu   sync.Mutex
	deletes    inflight
	deletesOff bool
	// failed is the name of each session consumer whose delete failed, on every listener, and, on
	// a listener that runs the sweep's passes and has held the session consumers' grant, of each
	// session whose record's delete its session copy observed and it did not make, kept outside a
	// refusal episode (keepObserved). The next interval deletes each by that name with no list
	// (failedDeletes, retryFailedDeletes, session_consumer_delete.go).
	failed failedDeletes
	// noConsumerGrant is the configuration's word that this listener's NATS user holds none of the
	// session consumers' calls (config.Service.NoSessionConsumerGrant), set before the delivery is
	// used. A refusal episode then stands for the process's life (refusingAt), so every caller that
	// asks the episode sends no call and is answered as within any refusal episode. The callers that
	// ask no episode read it themselves (configuredNoGrant): the relays, which relay no session and
	// list no consumer, a filter write's pass, which answers as an update the server refused, and a
	// role claim's refresh, which keeps the session's machine.
	noConsumerGrant bool
	// grantMu guards the refusal episode below.
	grantMu sync.Mutex
	// noGrantUntil is when the registrations' calls may probe the grant again after a refusal for
	// want of it; zero while no refusal episode runs. noGrantLogged is set once the episode's one
	// warning is logged, so a hub without the grant costs one line per episode rather than one per
	// registration. A consumer call that succeeds ends the episode. grantedAt is when one last
	// succeeded, zero before the first (holdsConsumerGrant).
	noGrantUntil  time.Time
	noGrantLogged bool
	grantedAt     time.Time
	// grantProbeMu holds one probe of the grant at a time (holdsConsumerGrant), so callers that ask
	// together, a sweep and the handovers of claims granted at once, send one read between them.
	grantProbeMu sync.Mutex
	// createsMu guards the two maps below. creates holds each session whose consumer create is in
	// flight (consumerCreate), from the moment a registration fixes its start under the session's
	// lock until the create has landed or failed; kept holds the start of each session whose create
	// failed after its registration was answered, which its next registration creates it at
	// (keptCreate). Neither is a sessionLocks lock: a registration, a relay restart and a delete
	// read them under the session's lock, and the create's own goroutine writes them without it.
	createsMu sync.Mutex
	creates   map[string]*consumerCreate
	kept      map[string]keptCreate
}

// admitHeld records the admission of r, sessionID's registration or role-claim refresh, that an
// edge listener's relay holds the session's frames to: the projects of its broker token
// (edgeAdmissions.admit), so its relay holds its frames to those projects and relays nothing to a
// session it admitted none of. A registration and a role-claim refresh each record the admission
// of their own token so the relay they start here has it before the session's next registration.
// It records nothing on every other listener, whose relay reads the session's replicated entry
// (privateWithholds), and nothing for a nil delivery (a listener built without one).
func (d *sessionDelivery) admitHeld(r *http.Request, sessionID string) {
	if d == nil {
		return
	}
	if projects, held := heldProjects(r); held {
		d.admissions.admit(sessionID, projects)
	}
}

// resumeHeld, at the edge, resumes sessionID's relay as a registration does, with a mark of its own
// (mark): a resume starts this replica's relay run for the session if it had ended for want of an
// admission, which the entry's change (a relayCheck) does not, and ends a pause on a frame sent
// before the claim. It is for the claim refresh that just recorded the session's
// admission (admitHeld). It does nothing for a request no edge listener admitted (heldProjects),
// which every listener but an edge one is: on a hub a run ends for want of a consumer or a grant
// (restartFailed), which a claim cannot cure, and a session the claim moves here has no run, which
// apply starts on the entry's change (run == nil). It does nothing for a nil delivery or one with
// no relay either.
func (d *sessionDelivery) resumeHeld(r *http.Request, sessionID string) {
	if d == nil || d.relay == nil {
		return
	}
	if _, held := heldProjects(r); held {
		d.relay.registered(sessionID, false, d.mark(), relayConsumerFloor{})
	}
}

// connectSessionDelivery opens the session-consumer connection (bus.ConnectSessionConsumers) on
// urls, with inactiveThreshold the threshold every consumer created on it carries: it is given
// here, at the connection, because the threshold must be in hand before the first consumer is
// created, and this is the one place every one of them comes from. main derives it from the
// deployment's own windows (inactiveThresholdFor). The connection is handed logger's own
// slog.Logger (logging.Logger.Slog) for the same reason, so the lines its creates write of a
// start they lowered to a resume record or clamped from past the stream's end to its first
// sequence are this listener's JSON, with its machine_id. stream is the listener's own client,
// whose read of the deployed stream's subjects decides only which topics a registration's answer
// warns that no stream subject captures (sessionDelivery.stream); no consumer filter is judged on
// it (sessionConsumerFilter). The connection takes stream's consumer naming mode
// (ENVOY_CONSUMER_NAMES, bus.WithConsumerNames), so the two never name a session's consumer
// apart. options are the connection's own beside its name and that mode: in edge mode, the
// listener's inbox prefix (edgeGrant.connectOptions), and, from main's start, the start's
// credential wait (startSessionDelivery, natsStart.options).
//
// Every session takes its messages from the consumer this connection manages, so a failure is
// the whole start's: main ends the process with it, as it does for the live topics lane. main
// opens it through startSessionDelivery, as a connect of the start, so a refusal of the
// credential, as a hub that has yet to reload a new nkey on every server makes, is waited out
// under the start's bound before it fails; any other failure ends the start as before.
func connectSessionDelivery(urls []string, inactiveThreshold time.Duration, stream *bus.Client, logger *logging.Logger, options ...bus.ConnectOption) (*sessionDelivery, error) {
	consumers, err := bus.ConnectSessionConsumers(urls, inactiveThreshold, logger.Slog(),
		append([]bus.ConnectOption{bus.WithConsumerNames(stream.ConsumerNames())}, options...)...)
	if err != nil {
		return nil, err
	}
	// A change of a consumer's filter that drops a subject the new filter does not contain, while
	// the stream holds messages on it from the consumer's position on, passes them over
	// (bus.SessionConsumers.SetNarrowed): a topic of the row the filter now leaves out, which an
	// earlier build's filter carried or a later registration turned into the fifth kind. Those
	// messages were counted for the session at their publish, so the loss is named here, at every
	// change that makes it (leftOutByNarrowing), a restart's once its delete landed and before its
	// create, and in the fresh naming mode once its fresh replacement is published: the dropped
	// subjects (topics), the messages on each (pending_by_topic), and their sum
	// (pending_passed_over). Each count is read on its subject just before the change, an
	// observation that a message stored on the subject or delivered from it between the read and
	// the change makes differ from the real loss by one. A restart whose delete went unanswered
	// and whose read back of the consumer failed too reports the loss with delete_confirmed false:
	// the delete may or may not have made it. A create where no consumer stands counts nothing,
	// since nothing records the filter of the one it replaces (SetNarrowed states the bound).
	consumers.SetNarrowed(func(sessionID string, passedOver map[string]uint64, confirmed bool) {
		topics := slices.Sorted(maps.Keys(passedOver))
		var sum uint64
		for _, pending := range passedOver {
			sum += pending
		}
		attrs := []slog.Attr{slog.String("session_id", sessionID), slog.Any("topics", topics),
			slog.String("from", leftOutByNarrowing), slog.Any("pending_by_topic", passedOver), slog.Uint64("pending_passed_over", sum)}
		if !confirmed {
			attrs = append(attrs, slog.Bool("delete_confirmed", false))
		}
		logger.Warn(filterLeftOutLine, attrs...)
	})
	// Logged here rather than where it was derived: this is where the first consumer that
	// carries it becomes possible, so a listener that reaches this line has consumers to carry
	// it and one whose connection failed logs no threshold at all.
	logger.Info("session consumer inactive threshold resolved; the server removes a session consumer this long after its last pull, which stands above the sweep's own bound",
		slog.String("inactive_threshold", inactiveThreshold.String()))
	return &sessionDelivery{consumers: consumers, stream: stream, logger: logger, now: time.Now}, nil
}

// close closes the session-consumer connection, if one is open.
func (m *sessionDelivery) close() {
	if m != nil && m.consumers != nil {
		m.consumers.Close()
	}
}

// clk is the clock this delivery's own consumer calls are bounded on (the clock field says which):
// the one a test gave m, and clock.Real otherwise, which every production listener is.
func (m *sessionDelivery) clk() clock.Clock {
	if m.clock == nil {
		return clock.Real()
	}
	return m.clock
}

// confirmRegistered makes sessionID's consumer what the bucket's newest record and interest row
// ask for once its registration has written the session's entry, under the lock that registration
// holds (registerPass): it creates the consumer again where a delete took it away, and sets its
// filter to the topics the newest row holds where the live one is not what those topics build. It
// is the registration's side of the invariant a session answered 200 with consumer delivery holds
// a consumer, filtered on the topics it was answered for, whatever delete raced it, on whatever
// listener.
//
// A consumer that exists is no confirmation of itself. A delete on another listener can take the
// consumer away between this registration's consumer call and its entry write and give it back
// from the record and the row an earlier registration wrote, which is a consumer without the
// topics this registration added: the session is answered 200 for them and receives nothing on
// them until its next heartbeat. That delete's own bucket read ran before this entry write, so it
// restored nothing or restored an older registration's topics; this read is after that write, so
// a delete that landed before it is repaired here, and one that lands after it reads the entry
// and the row this registration wrote and repairs itself (deleteConsumer).
//
// The repair goes through the bucket (registeredTarget) rather than through this registration's
// own topics: the record this registration wrote may itself have been deleted since, by a stop
// or a reaper pass that ran wholly after it, and a consumer created for a session the bucket no
// longer holds would stand until the stream's inactive threshold took it; and the newest row is
// the one every registration of that session was answered for, this one's and any another
// listener wrote since.
//
// The repair is the delete's own, down to the call (repairRegistered): the consumer's filters are
// judged by the call that writes them (bus.SessionConsumers.Ensure sends nothing where the live
// consumer is already what the row asks for), so this listener holds no second judgement of them
// and reads no consumer configuration of its own. ackFloor is the floor this registration's own
// consumer call read (bus.SessionConsumerStart.AckFloor), the last floor anyone read of the
// consumer, and it holds the start of a create as it does for the delete's repair; a consumer the
// stream holds keeps its own position whatever start the call names, so what a repair of it
// changes is the filter.
//
// ctx bounds the repair: it carries the registration's deadline and not its client's cancel
// (registerPass), so the repair ends inside the registration's budget (registrationBudgetOr), but
// for that budget's two gaps (subscribeHandler): each read of the connection's state made once ctx
// has ended can add up to 100 ms (bus.ConnLockWait), and a send or subscribe that meets a handshake
// begun just after its read waits for that attempt. The registration's answer waits for the repair.
//
// unlock is the release of the session's lock the registration holds. A repair whose read or call
// lost its connection (bus.ErrRequestLostWithConnection) is made again once the connection is
// back, inside ctx, with that lock released while it waits and taken again after it
// (relockAfterReconnect); unlock is left holding whatever release the caller makes on its way out.
func (m *sessionDelivery) confirmRegistered(ctx context.Context, d *listenerDeps, sessionID string, ackFloor uint64, unlock *func()) repairResult {
	if m == nil || m.consumers == nil {
		return repairResult{}
	}
	for {
		repair := m.repairRegistered(ctx, d, sessionID, ackFloor, repairAfterRegistration)
		if !m.relockAfterReconnect(ctx, sessionID, unlock, repair.lost) {
			return repair
		}
	}
}

// relockAfterReconnect is the one retry of a call this listener makes under a session's lock whose
// connection was lost (bus.ErrRequestLostWithConnection): it releases the lock *unlock holds, waits
// for that connection within ctx (bus.Reconnected), takes the lock again into *unlock within ctx
// once it is back (sessionLocks.lockWithin), and reports whether the caller makes its call again.
// For any other err, or nil, it does nothing and reports false. A loss of a call on a store's
// bucket handle waits for a reconnect-hook run to end (bus.Reconnected); a failed run also ends
// the wait, so a handle still on the closed connection may answer the loss again. The whole of it
// stays inside ctx: a registration, a relay restart or a repair of the session can take the lock while
// this waits for the connection, and one that holds it past ctx's end leaves this reporting false
// at that end rather than waiting for it. lockWithin takes a free lock whatever ctx is, so a lock
// taken once ctx has ended is let go again and answers false. A lock it released and did not take
// again leaves noUnlock in *unlock, so the caller's own release on its way out releases nothing
// twice.
func (m *sessionDelivery) relockAfterReconnect(ctx context.Context, sessionID string, unlock *func(), err error) bool {
	if !errors.Is(err, bus.ErrRequestLostWithConnection) {
		return false
	}
	(*unlock)()
	*unlock = noUnlock
	if !bus.Reconnected(ctx, err) {
		return false
	}
	relocked, lockErr := m.locks.lockWithin(ctx, sessionID)
	if lockErr != nil {
		return false
	}
	if ctx.Err() != nil {
		relocked()
		return false
	}
	*unlock = relocked
	return true
}

// registrationCallBudgetOr is the bound on a registration's own consumer call
// (registrationCallBudget): sessionConsumerCallTimeout unless a test set one.
func (m *sessionDelivery) registrationCallBudgetOr() time.Duration {
	if m.registrationCallBudget == 0 {
		return sendRequestBound(sessionConsumerCallTimeout)
	}
	return m.registrationCallBudget
}

// createBound is the bound of a create of a session's consumer sent on its own goroutine
// (sendCreate) and of its landing (land): sessionConsumerCallTimeout, or the registration's own
// consumer call budget when a test or a test build of the listener's binary set that longer
// (registrationCallBudget), so such a rig gives the create no shorter bound than the synchronous
// create had.
func (m *sessionDelivery) createBound() time.Duration {
	return max(sessionConsumerCallTimeout, m.registrationCallBudgetOr())
}

// repairAfterRegistration, repairAfterDelete and repairAfterCreate name what a repair of a
// session's consumer follows, which its log line carries: the registration that wrote the
// session's entry (confirmRegistered), the delete that took the consumer away (deleteConsumer), or
// the landing of a create its registration answered before it landed (land).
const (
	repairAfterRegistration = "registration"
	repairAfterDelete       = "delete"
	repairAfterCreate       = "create"
)

// repairRegistered makes sessionID's consumer what the bucket's newest record and interest row
// ask for (registeredTarget): one consumer call creates it where it is gone, sets its filter
// where the live one is not what the row builds, and sends nothing where it is already that,
// which is every repair of a session nothing raced (bus.SessionConsumers.Ensure, whose answer
// says which of the three it did). after names what this repair follows, for the log. It also
// reports whether a pass found the bucket holding no record of the session (registeredRecordGone),
// which the landing of a create reads as a session gone since its registration (land).
//
// The write is fenced on the interest row it was built from: a registration on another listener
// can store its row between this repair's read and its call, and an older row's filter landing
// over that registration's leaves the session answered 200 for a topic its consumer does not
// filter on, at the cost fenceFilterWrite's doc states.
//
// A pass that finds the bucket holding no record of the session ends the repair, and the fence
// with it: the record was deleted by a deregistration, a clean stop or a reaper pass, the same
// delete takes the consumer (deleteConsumer), and a session with no record
// has no next heartbeat to register
// again, so nothing is left to repair and nothing is left to repair it. The fence's line that
// leaves the filter to that heartbeat is wrong there, naming one that never comes, so the pass
// answers filterWriteSessionGone and the fence reports the one case that leaves something
// behind - a pass of this repair that wrote a filter before that delete - in a line of its own.
//
// After a delete (repairAfterDelete) the listener that answers the session's heartbeats, which
// may be another, need not hear what this repair did, so the session's entry is rewritten
// unchanged, which sends that listener to the full path through the revision it compares: a pass
// that builds no target, or whose create failed or did not answer, asks for that rewrite where it
// meets it (sessionRewrites), the rewrite's own leader read deciding whether the entry stands; and
// a repair whose pass created the consumer leaves the rewrite to the delete, which makes it once
// this returns (deleteConsumer), so it asks for none at a fence end left unconfirmed either. The
// steps of a repair after a registration, or after the landing of a create its registration
// answered before it landed (repairAfterCreate), ask for none: the registration's entry write moved
// the revision.
//
// The result records the last target revision, whether its consumer call was confirmed, whether
// any pass created a consumer, whether a pass found no record of the session (gone), the fence's
// end, and the first read or call of the repair whose connection was lost
// (bus.ErrRequestLostWithConnection), nil for every other end. Callers answer
// as before, but cannot retain an unconfirmed registration, and make a repair that lost its
// connection again on the new connection with the session's lock released while they wait
// (relockAfterReconnect): each pass reads the bucket's newest record and row, so the repair made
// again is the one the lost pass was.
//
// A failure is logged and returned: the caller's answer does not change, the record is deleted
// or not whatever this call did, and the session's next registration repairs the consumer again.
func (m *sessionDelivery) repairRegistered(ctx context.Context, d *listenerDeps, sessionID string, ackFloor uint64, after string) repairResult {
	var result repairResult
	var lost error
	// askAfterDelete asks for the rewrite of the session's entry where this repair follows a
	// delete (the doc above).
	askAfterDelete := func() {
		if after == repairAfterDelete {
			m.rewrites.ask(sessionID)
		}
	}
	result.err = fenceFilterWrite(ctx, m.logger, d.registry, sessionID, after, func() (uint64, filterWriteOutcome) {
		if m.beforeRepairPlan != nil {
			m.beforeRepairPlan()
		}
		want, found, err := m.registeredTarget(ctx, d, sessionID, ackFloor)
		lost = cmp.Or(lost, err)
		result.confirmed = false
		result.revision = want.revision
		// Only registeredTargetBuilt goes on to the write below; each of the three findings
		// that build no target leaves the fence something different (registeredFinding).
		switch found {
		case registeredRecordGone:
			m.registrations.mark(sessionID)
			askAfterDelete()
			// The session is gone: the bucket holds no record of it, so no heartbeat of it
			// registers again and nothing sets a filter this repair leaves. Whether a pass of
			// it left one is the fence's own to know and to report (filterWriteSessionGone).
			result.gone = true
			return 0, filterWriteSessionGone
		case registeredNoConsumerDelivery:
			// The record asks for no consumer of this session - a record an earlier build
			// left, which nothing delivers to (session.DeliveryConsumer) - so this repair has
			// nothing to write and the fence nothing to judge: it leaves no delivery a filter
			// is a window in.
			return 0, filterWriteSettled
		case registeredReadFailed:
			m.registrations.mark(sessionID)
			askAfterDelete()
			// What the bucket holds went unread, so this pass plans nothing and puts no filter
			// anywhere; what stands is what the pass before it left (registeredTarget).
			return 0, filterWriteNotMade
		}
		if m.afterRepairPlan != nil {
			m.afterRepairPlan()
		}
		start, err := m.consumers.Ensure(ctx, sessionID, want.filter, want.start)
		result.confirmed = err == nil
		result.created = result.created || start.Created
		switch {
		case err != nil:
			m.registrations.mark(sessionID)
			askAfterDelete()
			m.logger.Warn("listener could not repair the consumer of a session the bucket holds a record for",
				slog.String("session_id", sessionID), slog.String("after", after), slog.Any("filter", want.filter),
				slog.Uint64("consumer_start", want.start), slog.String("error", err.Error()))
			// A call the server answered changed nothing, so there is nothing for the fence to
			// hold; a call whose answer did not come back may have set this row's filter, and
			// the loop judges it as it judges a write that answered (consumerCallAnswered).
			if consumerCallAnswered(err) {
				return 0, filterWriteNotMade
			}
			lost = cmp.Or(lost, lostConnection(err))
		case start.Created:
			m.registrations.mark(sessionID)
			m.logger.Warn("listener created the consumer of a session the bucket holds a record for again",
				slog.String("session_id", sessionID), slog.String("after", after), slog.Any("filter", want.filter),
				slog.Uint64("consumer_start", want.start), slog.Uint64("ack_floor", ackFloor))
			m.consumerCounts.repaired(sessionID)
		case start.Updated:
			m.logger.Warn("listener set the filter of the consumer of a session to the topics the bucket holds for it",
				slog.String("session_id", sessionID), slog.String("after", after), slog.Any("filter", want.filter))
		default:
			// The call sent nothing because the consumer is already what this row asks for, so
			// no filter of an older row stands and the fence ends here, on whatever pass. This
			// is every repair of a session nothing raced, and it costs one bucket read fewer
			// than one that wrote.
			return 0, filterWriteSettled
		}
		return want.revision, filterWriteLanded
	})
	switch {
	case !filterLeftUnconfirmed(result.err):
	case after == repairAfterDelete && result.created:
		// The delete's own rewrite carries this end to the listener that answers the session.
		m.registrations.mark(sessionID)
	default:
		m.filterUnconfirmed(sessionID)
	}
	result.lost = cmp.Or(lost, lostConnection(result.err))
	return result
}

// repairResult is what a repair established, not merely whether its fence returned nil: a
// missing record also ends a fence, but confirms no registration. lost is the first read or call
// of the repair whose connection was lost (bus.ErrRequestLostWithConnection), the fence's own read
// of the row after a write among them, and nil for every other end: its caller makes the repair
// again once that connection is back (relockAfterReconnect). gone is set once a pass found the
// bucket holding no record of the session (registeredRecordGone), which the landing of a create
// reads as a session gone since its registration (land).
type repairResult struct {
	revision  uint64
	confirmed bool
	created   bool
	gone      bool
	err       error
	lost      error
}

// registeredConsumer is what the bucket's newest record and interest row of a session ask of its
// consumer: the repair of both sides writes it (repairRegistered).
type registeredConsumer struct {
	// filter is the subjects the consumer filters on, built from the row's topics
	// (sessionConsumerFilter); a consumer call reduces them to the filters the server holds.
	filter []string
	// start is the stream sequence a create starts the consumer at. A consumer the stream holds
	// keeps the position it has, whatever start says (bus.SessionConsumers.Ensure).
	start uint64
	// revision is the KV revision of the interest row filter was built from, which the write of
	// that filter is fenced on (fenceFilterWrite); 0 where the bucket holds no row.
	revision uint64
}

// registeredFinding is what registeredTarget found of a session's record and interest row, which
// is what a repair's pass answers its fence with (repairRegistered, filterWriteOutcome). The
// three findings that build no target are three different things to that caller and not one
// false: each answers the fence with an outcome of its own (filterWriteSessionGone,
// filterWriteSettled, filterWriteNotMade), since a session the bucket holds no record of is
// gone, and the heartbeat the fence's other line promises is one that session will not make.
type registeredFinding int

const (
	// registeredTargetBuilt is a record that records consumer delivery with the session's
	// interest row read beside it: the repair writes what the two ask of the consumer.
	registeredTargetBuilt registeredFinding = iota
	// registeredRecordGone is a bucket that holds no record of the session
	// (session.SessionRegistry.Refresh answering nats.ErrKeyNotFound): a clean stop or a reaper
	// pass deleted it, and that delete takes the session's consumer too. Nothing of this
	// session is left to repair, and nothing will repair it.
	registeredRecordGone
	// registeredNoConsumerDelivery is a record that records no consumer delivery
	// (session.DeliveryConsumer): a record an earlier build left, which nothing delivers to and
	// which names no consumer to repair. No registration at this head writes one, since a
	// registration this listener can give no consumer is refused by name and the handler then
	// writes nothing (register, consumerFor).
	registeredNoConsumerDelivery
	// registeredReadFailed is a read of the record or of the interest row that did not answer.
	// What the bucket holds is unknown, so the caller plans nothing and leaves the consumer as
	// it is.
	registeredReadFailed
)

// registeredTarget reads sessionID's record and interest row from the bucket and builds what they
// ask of its consumer. It answers which of the four it found (registeredFinding): the target,
// built from a record that records consumer delivery and the row read beside it; a bucket that
// holds no record of the session; a record that records no consumer delivery and so names no
// consumer to repair; or a read that did not answer, after which the bucket's ask is unknown.
// The caller leaves the consumer as it is for the three that build no target, and tells them
// apart in what it leaves the fence driving it (repairRegistered).
//
// A record the bucket does not hold is session.SessionRegistry.Refresh's nats.ErrKeyNotFound,
// which is also its answer for a delete or purge marker, for a record past its TTL and for a
// value this build cannot decode; every other failure of that read is a read that did not
// answer, ctx's end among them.
//
// Both reads are of the bucket and not of the cache (session.SessionRegistry.Refresh,
// store.Registry.RefreshAt), since the watch that fills the cache may not have delivered the
// registration this repair answers for yet, and a cache that has not is exactly the reader that
// would leave the session with no consumer, or with one filtered on topics a registration has
// replaced: a topic it was answered 200 for would be left out, and the session would receive
// nothing on it until its next heartbeat. The row read answers the revision it read at, which the
// write built from it is fenced on (fenceFilterWrite), since the bucket orders the writers this
// listener's lock does not.
//
// Both reads are direct gets, which is where that limit costs this repair (bus.KeyValue.Get
// states it and why this build leaves it standing): with ENVOY_NATS_REPLICAS above 1 a copy one
// write behind the bucket's leader answers no record, and the session is left without a
// consumer, or answers the interest row the registration this repair answers for replaced, and
// the consumer is filtered on the older row's topics. The session's next heartbeat registers
// again, writing both and asking for the consumer its own answer promises, so the cost is the
// messages published until that heartbeat. No test here reads a lagging copy: that takes a
// cluster, and these tests run one server.
//
// The start is the later of the start the record names (session.SessionEntry.ConsumerStart) and
// the sequence after ackFloor, the floor the caller read of the consumer that is gone: the
// record's start is the sequence that registration's own answer promised the session, so nothing
// the answer named is skipped, and the floor is what the session has acked since, so nothing it
// has acked is offered again. A caller that read no floor passes 0 - the stream held no such
// consumer when it looked, or the read failed - and the start is the record's own. A record
// naming no start leaves the start to the consumer call, which then creates the consumer at the
// first message the stream holds for the session (bus.SessionConsumers.Ensure). The start this
// passes is a caller's start to that call, so a create lowers it to the floor the session's
// resume record holds plus one when that is lower and that resume record names the stream's
// identity, and clamps a start past the sequence after the stream's last to the stream's first
// sequence, so a start an earlier build or a restored stream left on the session's entry past
// the stream's end creates no consumer past it.
//
// A read that failed is logged rather than returned as a finding: the caller's answer does not
// change, and the session's next registration confirms the consumer again. Its error comes back
// beside the finding when its connection was lost (bus.ErrRequestLostWithConnection), for the
// caller that makes the repair again on the new connection (repairRegistered), and nil otherwise.
// The line names the session, which is what an operator reading a pause in its delivery has to go
// on. A record the bucket does not hold and one that records no consumer delivery are the bucket's
// answers and no failure, so neither is logged here.
func (m *sessionDelivery) registeredTarget(ctx context.Context, d *listenerDeps, sessionID string, ackFloor uint64) (registeredConsumer, registeredFinding, error) {
	entry, err := d.sessions.Refresh(ctx, sessionID)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return registeredConsumer{}, registeredRecordGone, nil
	case err != nil:
		m.logger.Warn("listener could not read the record of a session whose consumer it is repairing",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return registeredConsumer{}, registeredReadFailed, lostConnection(err)
	case entry.Delivery != session.DeliveryConsumer:
		return registeredConsumer{}, registeredNoConsumerDelivery, nil
	}
	topics, revision, err := storedTopics(ctx, d.registry, sessionID)
	if err != nil {
		m.logger.Warn("listener could not read the topics of a session whose consumer it is repairing",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return registeredConsumer{}, registeredReadFailed, lostConnection(err)
	}
	start := entry.ConsumerStart
	if ackFloor > 0 {
		start = max(start, ackFloor+1)
	}
	filter, err := m.storedRowFilter(ctx, d.registry, sessionID, topics)
	if err != nil {
		m.logger.Warn("listener could not judge the topics of a session whose consumer it is repairing",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return registeredConsumer{}, registeredReadFailed, lostConnection(err)
	}
	return registeredConsumer{filter: filter, start: start, revision: revision}, registeredTargetBuilt, nil
}

// mark returns the next of the marks that order registrations against the relay's restarts and
// frames: a registration takes one once its topics are stored and its consumer created or updated,
// at the edge a role claim refresh takes one once it recorded the session's admission (resumeHeld),
// a relay restart takes one, under the session's lock, before it reads the session's topics and
// consumer, and a relay frame takes one before it is published (relayFrame.sentMark). A restart
// whose mark is above a registration's read everything that registration wrote, after the plugin
// subscribed the connection the registration names, so every frame it sent reaches that
// connection; and a frame whose mark is above a registration's went out after the plugin subscribed
// it, so the registration does not end a pause on that frame (relayRun.waitPause).
func (m *sessionDelivery) mark() uint64 { return m.marks.Add(1) }

// drain drains the session-consumer connection, so the acks the relays sent reach the server,
// within sessionConsumerDrain or what is left of ctx if that is less; with nothing left of ctx it
// closes the connection and says so at WARN, since an ack the connection had not yet sent is then
// lost and the server delivers its message again. The relays are stopped first
// (sessionRelays.stop).
func (m *sessionDelivery) drain(ctx context.Context) {
	if m == nil || m.consumers == nil {
		return
	}
	timeout := sessionConsumerDrain
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, deadline.Sub(m.clk().Now()))
	}
	if timeout <= 0 {
		m.consumers.Close()
		m.logger.Warn("session consumer connection closed without a drain: the shutdown's HTTP window was spent")
		return
	}
	if err := m.consumers.Drain(timeout); err != nil {
		m.logger.Warn("session consumer connection drain error", slog.String("error", err.Error()))
	}
}

// register gives a registration the session consumer every session is delivered through,
// filtered on topics, the topics the registration's interest row will hold. One this listener
// cannot give a consumer is refused by name, and the handler then writes nothing.
//
// It returns the session's lock still held, as the func that releases it, and its caller
// releases that func once it has written the row this filter was set from and the session entry
// that follows it (registerPass): a relay restart, which rebuilds the filter from the stored
// row, then runs wholly before or wholly after a registration's pass and never between its
// filter and its row. The lock (sessionLocks) is no re-entrant one, so the pass takes it once
// and the caller releases it once, on every path out of the pass. A registration refused before
// the lock was taken returns noUnlock, so the caller releases what it was given either way.
//
// told is the resume point the session's entry records as told (session.SessionEntry.ToldResumeGap),
// which consumerFor tells no gap from again.
func (m *sessionDelivery) register(ctx context.Context, d *listenerDeps, body listenerwire.SubscribeRequest, topics []string, wasStopped bool, told *session.ToldResumePoint) (sessionDeliveryOutcome, *deliveryRefusal, func()) {
	if m != nil && m.beforeRegister != nil {
		m.beforeRegister()
	}
	outcome, refusal, unlock := m.consumerFor(ctx, d, body, topics, wasStopped, told)
	if refusal == nil && m != nil && m.afterRegisterFilter != nil {
		m.afterRegisterFilter()
	}
	return outcome, refusal, unlock
}

// noUnlock releases nothing: it is the unlock a consumer call that refused a registration before
// it took the session's lock hands back.
func noUnlock() {}

// clientNamed names the client a registration came from, for the refusal above: its plugin
// package and build when it sent them (listenerwire.SubscribeRequest.Plugin, PluginVersion), and
// otherwise that it named none, which every build before those fields is. An operator reading the
// refusal needs the build to replace, and a session whose client names nothing at all is itself
// the finding.
func clientNamed(body listenerwire.SubscribeRequest) string {
	switch {
	case body.Plugin != "" && body.PluginVersion != "":
		return body.Plugin + " " + body.PluginVersion
	case body.Plugin != "":
		return body.Plugin + ", which names no version"
	case body.PluginVersion != "":
		return "a client naming version " + body.PluginVersion + " and no package"
	default:
		return "a client naming no plugin"
	}
}

// noConsumerRemedy says what the client of a registration refused not_requested must do, for the
// refusal below. That client is never @sjawhar/pi-envoy at or above consumerPluginMinimumVersion,
// which is given a consumer whether or not it asks (readsUnaskedRelay). An older pi-envoy, or one
// whose version this listener cannot date, is told the release to update to. Every other client is
// told to send the field, since only a build of its own can. Both answers name the plugin and
// version the registration carried, since an operator reading this refusal in the session's own
// transcript has nothing else to go on.
func noConsumerRemedy(body listenerwire.SubscribeRequest) string {
	named := clientNamed(body)
	if body.Plugin == consumerPluginPackage {
		return "update " + consumerPluginPackage + " to " + consumerPluginMinimumVersion +
			" or later, which this listener gives a consumer even when its registration asks for none (this registration came from " + named + ")"
	}
	return "update this client to a build that sends that field (this registration came from " + named +
		"); an Oh My Pi session needs " + consumerPluginPackage + " " + consumerPluginMinimumVersion + " or later"
}

// readsUnaskedRelay reports whether this listener gives the registration's client a consumer when
// the registration asks for none: @sjawhar/pi-envoy at or above consumerPluginMinimumVersion. Every
// such build opens its relay subject whenever it opens its agent subject, and hands each frame that
// arrives there to its consumer delivery, whether or not its registration asked for a consumer
// (receive in packages/envoy-client/src/consumer-delivery.ts, from 14.1.0 on). claude-envoy, and
// @sjawhar/pi-envoy from 17.8.0 on, ask at every registration they send, and send none while
// their relay subject is closed (registerWithRelay in
// packages/envoy-client/src/consumer-delivery.ts). The builds from 14.1.0 to 17.7.0 ask only
// while that subject is open, and those from 16.2.1 on only while no cursor of their replay
// engine is marked from_start. A pass that cannot reach NATS sets that mark, and only an answer of
// POST /v1/replay clears it, a route this listener does not serve. Refused, such a session would
// never register (dispatch://INFRA-3589, R21).
//
// Such a registration is given its consumer as if it had asked, with no epoch and no resume point.
// A consumer created for it starts where one with no resume point starts
// (bus.SessionConsumers.Ensure), which holds what is stored for the session and not yet acked. Its
// entry records the empty epoch, so its later heartbeats change no epoch and restart no relay.
// While its relay subject is closed the relay pauses, and the registration after that subject
// opens resumes it at the ack floor (sessionRelays.relay). The plugin can take a message on its
// agent subject twice, from the relay and from its core subscription, and its delivery dedupe
// shows it once (deliver in packages/pi-envoy/extensions/envoy.ts).
func readsUnaskedRelay(body listenerwire.SubscribeRequest) bool {
	return body.Plugin == consumerPluginPackage && versionAtLeast(body.PluginVersion, consumerPluginMinimumVersion)
}

// versionAtLeast reports whether version is floor or newer, both as major.minor.patch. A version
// that does not parse that way - a bundle commit, a build name, an empty field - is not: the
// refusal then names the upgrade, which is the answer that holds for a client this listener
// cannot date.
func versionAtLeast(version, floor string) bool {
	for i := range 3 {
		got, gotOK := versionPart(version, i)
		want, wantOK := versionPart(floor, i)
		if !gotOK || !wantOK {
			return false
		}
		if got != want {
			return got > want
		}
	}
	return true
}

// versionPart is the i-th dot-separated number of version, and whether it is one. A suffix on that
// number - a prerelease, a build - is left out of the comparison.
func versionPart(version string, i int) (int, bool) {
	parts := strings.Split(version, ".")
	if i >= len(parts) {
		return 0, false
	}
	digits := parts[i]
	if end := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }); end >= 0 {
		digits = digits[:end]
	}
	number, err := strconv.Atoi(digits)
	if err != nil {
		return 0, false
	}
	return number, true
}

// consumerFor creates the session's consumer when the stream holds none and otherwise updates it
// to the current filter, before the registration answers; it refuses a registration that asks for
// none, unless its client reads its relay subject unasked (readsUnaskedRelay), and one that this
// listener can give none. The consumer is created at the sequence after its
// resume point's seq when that point carries a seq, 0 included (which gives sequence 1), and names
// the stream's current identity. The consumer call lowers that start to the floor the session's
// resume record holds plus one when that is lower and the record names the same identity, and
// clamps a start past the sequence after the stream's last to the stream's first sequence: a
// resume point above what the session's last delete recorded creates the consumer at that record,
// which hands the session everything stored since, and one past the stream's end, with no record
// to lower it, creates it at the stream's first sequence, which hands it every message the stream
// holds on its filters (bus.SessionConsumers.Ensure). The answer's consumer_start and the session
// entry's start are the start the consumer was created at (bus.SessionConsumerStart.StartSeq), the
// lowered or clamped one included. A registration with no resume point, or one with no seq or
// naming another identity, starts at the resume record's floor plus one when the record matches
// this stream. Without that record, a session whose stored row was stopped starts at the stream's
// first sequence (bus.SessionConsumers.EnsureAfterStop). Otherwise it starts at the first message
// the stream holds on the session's own agent subject, or at the stream's end if it holds none
// (bus.SessionConsumers.Ensure).
// A resume point of the stream's identity whose seq is above the stream's last sequence is
// answered gap: true wherever its consumer starts - clamped to the stream's first sequence
// (bus.SessionConsumerStart.Clamped), lowered to the resume record's floor, or where the consumer
// the call found stands: the stream's sequences went back under that point, so messages stored
// after it may be gone. That last sequence is the one the read that gave the stream's identity
// holds, and a seq above it is held to a later read begun after that one - create's own reads
// again, for a start it clamped (bus.SessionConsumers.create), and otherwise one read made once
// the consumer call returns, or, for a create sent on its own goroutine, once its start is fixed
// and before it is sent (resumeGap) - so the answer reads the gap only when the seq is above that
// read's last sequence too or that read names another identity. A later read that fails refuses
// the registration. A seq at or below the stream's last sequence costs no later read and reads no
// gap of its own.
// A resume point with a non-empty stream_id other than the stream's is answered gap: true wherever
// its consumer starts: its seq counts another stream's messages. A consumer created below the
// stream's first sequence is answered gap: true too (bus.SessionConsumerStart.Gap): what it would
// have delivered from that start has aged out of the stream or been discarded. A consumer the call
// found keeps its own position, and its answer reads a gap only for a resume point of another
// stream or one past the stream's end.
// The filter is the topics the registration is about to store, so a message published on a newly
// followed topic once the registration is answered is the consumer's to deliver. It is a plan and
// not a row the bucket holds, so something judges it against the bucket afterwards every time:
// the repair that follows the session entry of a registration that is answered
// (confirmRegistered), and the settle of one that is not (registerSession).
//
// The answer tells a gap (listenerwire.DeliveryAnswer.Gap) where the consumer call reports one
// (bus.SessionConsumerStart.Gap), as when it creates the consumer below the stream's first
// sequence, and where the registration's resume point names the current stream and the next
// sequence that point is owed, its seq plus 1, is below the stream's first sequence, read with
// the stream's identity in one read, unless told,
// the point the session's entry records as told already, is that point. Such an answer names the
// point (sessionDeliveryOutcome.toldResume) for the entry to record, so a heartbeat that sends it
// again is told no gap from it, while another point, or one on another stream, is compared again.
// A registration with no resume point is told only the gap the consumer call reports: Ensure
// reports none for a consumer that exists.
//
// It returns the session's lock held over that filter, which the caller releases (register); a
// refusal decided before the lock was taken returns noUnlock. A refusal decided after the call
// was sent says the filter may be on the consumer (deliveryRefusal.filtered).
//
// In the fixed naming mode a registration that finds the session consumers' marker gate shut, after
// a reconnect whose hook has not yet read the cutover marker or while the client's recovery waits
// to read it again, reads the marker on the current connection itself (bus.Client.OpenMarker)
// before any consumer call, and is refused naming the marker only when that read does not open the
// gate. Each call the hub answers 503 err_code 10008 is sent again within ctx (retryLeaderless):
// the marker read, the stream read and the consumer's read, create or update. A create or update so
// answered may still have been made (bus.ErrConsumerWriteUnconfirmed), so once one has been, the
// registration's refusal says the filter may be on the consumer, whatever a later call answered.
//
// ctx bounds its calls: the route bounds every consumer call of one registration, and its store
// work, from when it takes the request, by sendRequestBudget (subscribeHandler).
//
// A read of the stream or a consumer call whose connection was lost
// (bus.ErrRequestLostWithConnection) is made again once the connection is back, inside the calls'
// own budget, and the session's lock is released while it waits (bus.Reconnected,
// relockAfterReconnect): a relay restart or a registration of the session waiting for that lock
// would otherwise wait the outage out behind this one. The consumer call is a create or an update
// to this registration's filter, so making it again after one whose answer the loss took is the
// call the registration would make anyway.
//
// In the fixed naming mode a create of a missing consumer does not hold the registration for as
// long as the hub takes over it (sendCreate): its start is fixed under the session's lock
// (bus.SessionConsumers.Prepare), the create is sent on a goroutine of its own, and a create
// still in flight after the grace is answered with that start and its gap, and lands on its own
// bound (land). While it is in flight, a registration of the session makes no consumer call and
// answers with that same start, and the gap that start and its own resume point give (resumeGap),
// so no second create is sent. A create that failed after its registration was answered is made
// again by the next registration, at the start that one was answered (keptCreate). d is the
// listener's stores, which the landing's repair reads; nil, only a test's, waits for the create as
// the fresh naming mode does.
func (m *sessionDelivery) consumerFor(ctx context.Context, d *listenerDeps, body listenerwire.SubscribeRequest, topics []string, wasStopped bool, told *session.ToldResumePoint) (sessionDeliveryOutcome, *deliveryRefusal, func()) {
	delivery := subscribeDelivery(body)
	if !delivery.Consumer && !readsUnaskedRelay(body) {
		// A registration that asks for no consumer, from a client that reads no relay frame it did
		// not ask for, asks for nothing this listener delivers. It is told so rather than left
		// registered and silent, with what to do about it (noConsumerRemedy, which says which
		// client each answer is for), since the session's own transcript is where whoever runs it
		// reads why its Envoy went quiet.
		return sessionDeliveryOutcome{}, &deliveryRefusal{
			status: http.StatusConflict,
			Error: fmt.Sprintf("%s asked for no session consumer: a session receives only what its own consumer holds, so register with delivery.consumer true; %s",
				body.SessionID, noConsumerRemedy(body)),
			Reason: refusedNotRequested,
		}, noUnlock
	}
	if _, ok := bus.SessionConsumerName(body.SessionID); !ok {
		return sessionDeliveryOutcome{}, &deliveryRefusal{
			status: http.StatusConflict,
			Error: fmt.Sprintf("%q names no session consumer: a session id holds no dot, star, angle bracket, slash or whitespace",
				body.SessionID),
			Reason: refusedInvalidSessionID,
		}, noUnlock
	}
	if m == nil || m.consumers == nil {
		return sessionDeliveryOutcome{}, &deliveryRefusal{
			status: http.StatusServiceUnavailable,
			Error:  "this listener holds no session-consumer connection, so it can give " + body.SessionID + " no consumer",
			Reason: refusedConsumerError,
		}, noUnlock
	}
	if m.grantRefused() {
		return sessionDeliveryOutcome{}, noGrantRefusal(body.SessionID), noUnlock
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, m.registrationCallBudgetOr())
	defer cancel()
	if err := m.retryLeaderless(ctx, body.SessionID, func() error { return m.consumers.OpenMarker(ctx) }); err != nil {
		return sessionDeliveryOutcome{}, m.refused(body.SessionID, err), noUnlock
	}
	var streamID string
	var firstSeq, lastSeq uint64
	if err := m.retryLeaderless(ctx, body.SessionID, func() (err error) {
		streamID, firstSeq, lastSeq, err = m.consumers.StreamIDAndSequences(ctx)
		for bus.Reconnected(ctx, err) {
			streamID, firstSeq, lastSeq, err = m.consumers.StreamIDAndSequences(ctx)
		}
		return err
	}); err != nil {
		return sessionDeliveryOutcome{}, m.refused(body.SessionID, lostWaitEnded(ctx, err)), noUnlock
	}
	var startSeq uint64
	var toldResume *session.ToldResumePoint
	epoch := delivery.Epoch
	resume := delivery.Resume
	if resume != nil && resume.Seq != nil && resume.StreamID == streamID {
		// The sequence after the resume point. The largest sequence has none, so it asks for the
		// largest start, which create judges past the stream's end, rather than wrapping to 0,
		// which asks for no start at all.
		startSeq = *resume.Seq
		if startSeq < math.MaxUint64 {
			startSeq++
		}
		point := session.ToldResumePoint{StreamID: streamID, Seq: *resume.Seq}
		if startSeq < firstSeq && (told == nil || *told != point) {
			toldResume = &point
		}
	}
	// The wait for the session's lock is the consumer call's own budget: a relay restart, a
	// consumer delete, a filter write or another registration of the session can hold the lock,
	// and a wait with no end would hold this registration past its budget and its client's
	// attempt. A lock not free within it is a registration refused before any call was sent, so
	// nothing was filtered and the registration settles nothing.
	unlock, err := m.locks.lockWithin(ctx, body.SessionID)
	if err != nil {
		return sessionDeliveryOutcome{}, m.lockRefused(body.SessionID, err), noUnlock
	}
	// While a create of this session's consumer is in flight, a registration makes no consumer
	// call: it answers with the start that create was fixed at, and the gap that start and this
	// registration's resume point give (resumeGap), and starts no second create. It took the
	// session's lock once the registration that started the create let it go, so it waited out at
	// most the rest of that registration's grace (sendCreate). It sent nothing, so a second read
	// that fails refuses it with nothing to settle.
	if creating := m.inFlight(body.SessionID); creating != nil {
		gap, err := m.resumeGap(ctx, body.SessionID, resume, toldResume, streamID, lastSeq, creating.start)
		if err != nil {
			return sessionDeliveryOutcome{}, m.refused(body.SessionID, err), unlock
		}
		return m.consumerAnswer(body.SessionID, streamID, epoch, creating.start, gap, true, toldResume), nil, unlock
	}
	filter := sessionConsumerFilter(body.SessionID, topics)
	kept := m.keptStart(body.SessionID)
	var start bus.SessionConsumerStart
	var create *bus.SessionConsumerCreate
	// mayHaveWritten records an update the hub answered 10008 on any attempt: the meta leader may
	// have made it, so no later answer, a read's or another 10008, takes it back.
	mayHaveWritten := false
	if err := m.retryLeaderless(ctx, body.SessionID, func() (err error) {
		start, create, err = m.consumers.Prepare(ctx, body.SessionID, filter, startSeq, kept.start, wasStopped)
		for m.relockAfterReconnect(ctx, body.SessionID, &unlock, err) {
			start, create, err = m.consumers.Prepare(ctx, body.SessionID, filter, startSeq, kept.start, wasStopped)
		}
		mayHaveWritten = mayHaveWritten || errors.Is(err, bus.ErrConsumerWriteUnconfirmed)
		return err
	}); err != nil {
		// A call the server answered - the grant it may not make, a consumer it refused - set no
		// filter, and the registration settles nothing for it: a hub without the grant would
		// otherwise call the server once per refused registration, which the no-grant backoff
		// exists to stop. A call whose answer did not come back, or an update answered 10008 on
		// any attempt (mayHaveWritten), may have set the plan's filter, and that one is settled
		// against the bucket's newest row before the registration answers (registerSession,
		// consumerCallAnswered).
		refusal := m.refused(body.SessionID, lostWaitEnded(ctx, err))
		refusal.filtered = mayHaveWritten || !consumerCallAnswered(err)
		return sessionDeliveryOutcome{}, refusal, unlock
	}
	// A wait for a lost connection let the session's lock go (relockAfterReconnect), and another
	// registration may have started a create meanwhile: this one then answers with that create's
	// start and sends none of its own.
	if creating := m.inFlight(body.SessionID); create != nil && creating != nil {
		gap, err := m.resumeGap(ctx, body.SessionID, resume, toldResume, streamID, lastSeq, creating.start)
		if err != nil {
			refusal := m.refused(body.SessionID, err)
			refusal.filtered = mayHaveWritten
			return sessionDeliveryOutcome{}, refusal, unlock
		}
		return m.consumerAnswer(body.SessionID, streamID, epoch, creating.start, gap, true, toldResume), nil, unlock
	}
	answered := start
	if create == nil {
		m.granted()
		// The session holds a consumer now, and one this call created for a session whose relay
		// found none is a consumer made again after it was lost (sessionConsumerCounts.registered).
		m.consumerCounts.registered(body.SessionID, start.Created)
	} else {
		answered = create.Start
	}
	// A create's gap is judged before it is sent, from the start Prepare fixed, which is the one
	// the create answers once it lands: a second read that fails then refuses the registration with
	// no create in flight, and a start kept for the session stays kept. The update of a consumer
	// the call found may have set the plan's filter, which that refusal settles
	// (deliveryRefusal.filtered); a create not yet sent set none.
	gap, err := m.resumeGap(ctx, body.SessionID, resume, toldResume, streamID, lastSeq, answered)
	if err != nil {
		refusal := m.refused(body.SessionID, err)
		refusal.filtered = create == nil || mayHaveWritten
		return sessionDeliveryOutcome{}, refusal, unlock
	}
	m.forgetKept(body.SessionID)
	if create == nil {
		// A consumer the call found holds a position of its own, which the call read with it: the
		// session's relay may prune its record to that floor where the consumer is the one its
		// start left standing (relayConsumerFloor). The call reports no stream identity for it, so
		// the floor names the one read above, the identity the answer names too.
		outcome := m.consumerAnswer(body.SessionID, streamID, epoch, start, gap, false, toldResume)
		if !start.Created {
			outcome.floor = relayConsumerFloor{streamID: streamID, created: start.CreatedAt, ackFloor: start.AckFloor, delivered: start.PriorDelivered}
		}
		// The lock the caller is handed is released once, on every path out of its pass
		// (registerPass): a session lock held by nobody would stop every later call for that
		// session, this listener's relay restarts among them.
		return outcome, nil, unlock
	}
	outcome, refusal := m.sendCreate(ctx, d, body.SessionID, streamID, epoch, gap, toldResume, create)
	if refusal != nil {
		// A registration answered the kept start before; its create failed again, and this
		// registration is refused, so the start stays kept for the next one.
		if kept.start > 0 {
			m.keepStart(body.SessionID, keptCreate{start: create.Start.StartSeq, cause: refusal.Error})
		}
		return sessionDeliveryOutcome{}, refusal, unlock
	}
	if kept.start > 0 {
		outcome.warnings = append(outcome.warnings, kept.warning(body.SessionID))
	}
	return outcome, nil, unlock
}

// resumeGap is the gap a registration of sessionID whose resume point is resume is answered for a
// consumer that starts at start, on the stream whose identity and last sequence the registration
// read as streamID and lastSeq (consumerFor): a resume point whose gap the answer tells
// (toldResume), a start below the stream's first sequence (bus.SessionConsumerStart.Gap), a start
// create clamped (bus.SessionConsumerStart.Clamped), a resume point of another stream, and a
// resume point of this stream past lastSeq that a second read, begun now, still finds past the
// stream's end or on another identity. That read is sent again on each answer 10008 within ctx
// (retryLeaderless), as the registration's first stream read is; its last error is returned, for
// which the caller refuses the registration rather than answer a gap it did not judge.
func (m *sessionDelivery) resumeGap(ctx context.Context, sessionID string, resume *listenerwire.SubscribeResume, toldResume *session.ToldResumePoint, streamID string, lastSeq uint64, start bus.SessionConsumerStart) (bool, error) {
	if toldResume != nil || start.Gap || start.Clamped || (resume != nil && resume.StreamID != "" && resume.StreamID != streamID) {
		return true, nil
	}
	if resume == nil || resume.Seq == nil || resume.StreamID != streamID || *resume.Seq <= lastSeq {
		return false, nil
	}
	// A resume point past the stream's end is a gap wherever the consumer starts, and the call
	// reports no clamp for a create the resume record lowered or a consumer it found. The point is
	// held to a second read, begun after the first, as create holds a start past its read's end to
	// its own later reads (bus.SessionConsumers.create), so a point the stream has reached by then is
	// never answered a gap.
	var newerID string
	var newerLastSeq uint64
	if err := m.retryLeaderless(ctx, sessionID, func() (err error) {
		newerID, newerLastSeq, err = m.consumers.StreamIDAndLastSequence(ctx)
		return err
	}); err != nil {
		return false, err
	}
	return newerID != streamID || *resume.Seq > newerLastSeq, nil
}

// consumerAnswer is the outcome of a registration of sessionID given its consumer, which starts
// at start on the stream streamID reads as, answered gap (resumeGap); creating says that
// consumer's create is still in flight (sessionDeliveryOutcome.creating), and toldResume is the
// resume point whose gap the answer tells, for the entry to record
// (sessionDeliveryOutcome.toldResume).
func (m *sessionDelivery) consumerAnswer(sessionID, streamID, epoch string, start bus.SessionConsumerStart, gap, creating bool, toldResume *session.ToldResumePoint) sessionDeliveryOutcome {
	return sessionDeliveryOutcome{
		answer: &listenerwire.DeliveryAnswer{
			Mode:          deliveryModeConsumer,
			Subject:       bus.DeliverSubject(sessionID),
			StreamID:      streamID,
			Gap:           &gap,
			ConsumerStart: start.StartSeq,
		},
		epoch:         epoch,
		consumerStart: start.StartSeq,
		ackFloor:      start.AckFloor,
		heard:         m.mark(),
		creating:      creating,
		toldResume:    toldResume,
	}
}

// consumerCreateGrace is how long a registration waits for the create of its session's missing
// consumer before it answers with the start that create was fixed at (sendCreate), unless less of
// the registration's budget is left. The hub answers a create in about 12 ms, and such a create is
// answered as before; one the hub holds for seconds (3,481 and 3,634 ms in the trace of
// dispatch://INFRA-8602) lands after the answer, on its own bound.
const consumerCreateGrace = 500 * time.Millisecond

// consumerCreateInfoShare is the end of a create's own bound (sessionConsumerCallTimeout) that
// its sends leave to the one read of the consumer after a create whose answer is unknown
// (runCreate), so that read has time of its own.
const consumerCreateInfoShare = time.Second

// consumerCreate is the create of a session's missing consumer in flight (sendCreate), from when
// its registration fixed its start under the session's lock until it has landed or failed.
type consumerCreate struct {
	// start is what the create answers once it lands, fixed before it was sent: every
	// registration of the session answers this start while the create is in flight, with the gap
	// it and that registration's resume point give (resumeGap).
	start bus.SessionConsumerStart
	// ends is the end of the create's own bound (createBound), which the create's log line names
	// to a delete that waits for it (awaitCreate).
	ends time.Time
	// done is closed once the create has landed or failed, with landed, err and unconfirmed set,
	// before its landing takes the session's lock (land): a delete that waits for it holding that
	// lock waits for the create and not for the landing.
	done   chan struct{}
	landed bus.SessionConsumerStart
	err    error
	// unconfirmed says the create's answer was unknown - 10008, a lost reply, its bound - and the
	// read after it found no consumer: it may still land, so a refusal of its registration says
	// the filter may be on the consumer (deliveryRefusal.filtered).
	unconfirmed bool
	// detached is set, under createsMu, once the registration that sent the create has answered
	// before the create ended, which leaves the landing to the create's goroutine (runCreate).
	detached bool
}

// keptCreate is the start a create of a session's consumer was fixed at, and its registration
// answered, when that create failed after the answer (land), and the failure. The session's next
// registration creates the consumer at that start (bus.SessionConsumers.Prepare's kept), so the
// session is never started later than it was told, and its answer warns of the failure.
type keptCreate struct {
	start uint64
	cause string
}

// warning is the answer's warning to sessionID's next registration that the create of its
// consumer failed after its last registration was answered, and why.
func (k keptCreate) warning(sessionID string) string {
	return fmt.Sprintf("the create of the consumer of %s failed after its last registration was answered (%s); this registration creates it again from stream sequence %d, the start that registration was answered",
		sessionID, k.cause, k.start)
}

// inFlight is the create of sessionID's consumer in flight, nil when there is none. A
// registration and a relay restart read it under the session's lock, which is where a create is
// put in flight (sendCreate), so neither starts a second create while one is in flight.
func (m *sessionDelivery) inFlight(sessionID string) *consumerCreate {
	if m == nil {
		return nil
	}
	m.createsMu.Lock()
	defer m.createsMu.Unlock()
	return m.creates[sessionID]
}

// keptStart is the start kept for sessionID's next create (keptCreate), the zero keptCreate when
// none is kept.
func (m *sessionDelivery) keptStart(sessionID string) keptCreate {
	m.createsMu.Lock()
	defer m.createsMu.Unlock()
	return m.kept[sessionID]
}

// keepStart keeps kept as the start of sessionID's next create.
func (m *sessionDelivery) keepStart(sessionID string, kept keptCreate) {
	m.createsMu.Lock()
	defer m.createsMu.Unlock()
	if m.kept == nil {
		m.kept = make(map[string]keptCreate)
	}
	m.kept[sessionID] = kept
}

// forgetKept drops the start kept for sessionID's next create: a registration found its consumer
// or fixed the start of a new create, or a delete found the session gone (tryDelete).
func (m *sessionDelivery) forgetKept(sessionID string) {
	m.createsMu.Lock()
	defer m.createsMu.Unlock()
	delete(m.kept, sessionID)
}

// sendCreate sends create, the create of sessionID's missing consumer at the start consumerFor
// fixed under the session's lock, on a goroutine of its own (runCreate) within its own bound,
// sessionConsumerCallTimeout, and puts it in flight. It waits for the create within the grace, the
// smaller of consumerCreateGrace and what is left of ctx, the registration's budget, still holding
// the session's lock, so a registration of the session that arrives meanwhile waits at most the
// rest of the grace and then finds the create in flight or ended. A create that ends within the
// grace is answered as before: one that landed with its start, one that failed with the refusal
// its answer is (refused). One still in flight after the grace is answered with the start it was
// fixed at, which is what it answers once it lands, and lands on its own (land); there is no third
// answer. Either answer carries gap, which consumerFor judged from that start before the send
// (resumeGap), and names toldResume, the resume point whose gap it tells. A caller with no stores
// (d nil), which only a test is, waits for the create to end, since the landing's repair reads
// them.
func (m *sessionDelivery) sendCreate(ctx context.Context, d *listenerDeps, sessionID, streamID, epoch string, gap bool, toldResume *session.ToldResumePoint, create *bus.SessionConsumerCreate) (sessionDeliveryOutcome, *deliveryRefusal) {
	// The bound is armed on the delivery's clock at a time this listener reads off that clock, so
	// ends, and the sends' end runCreate arms from it, are on the clock that ends them; a fake
	// clock's context reports no deadline of its own to read back.
	ends := m.clk().Now().Add(m.createBound())
	bounded, cancelBound := m.clk().WithDeadline(context.Background(), ends)
	createCtx, cancelShown := clock.WithShownDeadline(bounded)
	cancelCreate := func() {
		cancelShown()
		cancelBound()
	}
	creating := &consumerCreate{start: create.Start, ends: ends, done: make(chan struct{})}
	m.createsMu.Lock()
	if m.creates == nil {
		m.creates = make(map[string]*consumerCreate)
	}
	m.creates[sessionID] = creating
	m.createsMu.Unlock()
	go func() {
		defer cancelCreate()
		m.runCreate(createCtx, d, sessionID, create, creating)
	}()
	if d == nil {
		<-creating.done
	} else {
		grace, cancelGrace := m.clk().WithDeadline(ctx, m.clk().Now().Add(consumerCreateGrace))
		select {
		case <-creating.done:
		case <-grace.Done():
		}
		cancelGrace()
	}
	detached := false
	m.createsMu.Lock()
	select {
	case <-creating.done:
		delete(m.creates, sessionID)
	default:
		creating.detached, detached = true, true
	}
	m.createsMu.Unlock()
	switch {
	case detached:
		return m.consumerAnswer(sessionID, streamID, epoch, creating.start, gap, true, toldResume), nil
	case creating.err != nil:
		refusal := m.refused(sessionID, lostWaitEnded(ctx, creating.err))
		refusal.filtered = creating.unconfirmed
		return sessionDeliveryOutcome{}, refusal
	}
	m.granted()
	m.consumerCounts.registered(sessionID, creating.landed.Created)
	return m.consumerAnswer(sessionID, streamID, epoch, creating.landed, gap, false, toldResume), nil
}

// runCreate sends create within ctx, the create's own bound, on the create's goroutine: again
// after each answer 10008 (retryLeaderless), and again after a send whose connection was lost once
// that connection is back (bus.Reconnected), each time the same create
// (bus.SessionConsumerCreate.Send). These are the sends a registration's own create makes, so the
// create adds no hub call. A create whose answer is unknown - 10008 on its last send, a reply that
// did not come back, its bound, or a consumer another call created first - is settled by one read
// of the consumer within the end of the bound kept for it (consumerCreateInfoShare): a consumer
// the stream holds is a create that landed, which reports the consumer created (Created) unless
// another call made it: the server answered ErrConsumerExists, or the consumer starts at another
// start than the create's. It then records how the create ended and closes done; where the
// registration answered before that (detached), it takes the create out of flight, keeping the
// start of one that failed for the session's next registration (keptCreate) in the same step, so a
// registration finds either the create in flight or its kept start, and lands it.
func (m *sessionDelivery) runCreate(ctx context.Context, d *listenerDeps, sessionID string, create *bus.SessionConsumerCreate, creating *consumerCreate) {
	sendCtx, cancelSend := m.clk().WithDeadline(ctx, creating.ends.Add(-consumerCreateInfoShare))
	var landed bus.SessionConsumerStart
	// mayHaveWritten records a create the hub answered 10008 on any send: the meta leader may have
	// made it, so no later answer takes it back, and the read below settles it.
	mayHaveWritten := false
	err := m.retryLeaderless(sendCtx, sessionID, func() (err error) {
		landed, err = create.Send(sendCtx)
		for bus.Reconnected(sendCtx, err) {
			landed, err = create.Send(sendCtx)
		}
		mayHaveWritten = mayHaveWritten || errors.Is(err, bus.ErrConsumerWriteUnconfirmed)
		return err
	})
	cancelSend()
	unconfirmed := err != nil && (mayHaveWritten || errors.Is(err, jetstream.ErrConsumerExists) || !consumerCallAnswered(err))
	if unconfirmed {
		if info, infoErr := m.consumers.Info(ctx, sessionID); infoErr == nil {
			// A consumer another call created first is no recreation of this create's, so its
			// registration counts no lost consumer made again (consumerCounts.registered).
			created := !errors.Is(err, jetstream.ErrConsumerExists)
			landed, err, unconfirmed = create.Start, nil, false
			landed.CreatedAt = info.Created
			if start := info.Config.OptStartSeq; start != create.Start.StartSeq {
				// Another call created the consumer first, at a start of its own, which is
				// where the session's messages begin.
				m.logger.Warn("session consumer created by another call first, at a start of its own",
					slog.String("session_id", sessionID), slog.Uint64("fixed_start", create.Start.StartSeq), slog.Uint64("consumer_start", start))
				landed.StartSeq, landed.Gap, landed.AckFloor = start, false, start-1
				created = false
			}
			landed.Created = created
		}
	}
	m.createsMu.Lock()
	creating.landed, creating.err, creating.unconfirmed = landed, err, unconfirmed
	detached := creating.detached
	if detached {
		delete(m.creates, sessionID)
		if err != nil {
			if m.kept == nil {
				m.kept = make(map[string]keptCreate)
			}
			m.kept[sessionID] = keptCreate{start: creating.start.StartSeq, cause: err.Error()}
		}
	}
	close(creating.done)
	m.createsMu.Unlock()
	if detached {
		m.land(d, sessionID, creating)
		if m.afterLand != nil {
			m.afterLand(sessionID)
		}
	}
}

// land is the landing of a create whose registration answered before it ended (runCreate). A
// create that failed is logged at WARN, naming the session, the start its registration was
// answered and the cause; runCreate kept that start, and the session's next registration creates
// the consumer there and says why (keptCreate). A create that landed is repaired as a
// registration's confirm repairs its consumer (repairRegistered), under the session's lock and on
// a bound of its own (createBound): the registrations made while it was in flight
// skipped their confirm (registerPass), since that repair would have sent a second create. The
// lock serializes it with any registration's confirm, a relay restart and a delete. A repair that
// finds the session gone - a delete or a stop since the registration - does nothing more: no
// consumer call and no relay. Otherwise the relay starts once the lock is let go
// (sessionRelay.registered), so delivery begins only once the consumer is there, from the start the
// registration was answered.
func (m *sessionDelivery) land(d *listenerDeps, sessionID string, creating *consumerCreate) {
	if creating.err != nil {
		m.logger.Warn("session consumer create failed after its registration was answered; the session's next registration creates it at the start it was answered",
			slog.String("session_id", sessionID), slog.Uint64("consumer_start", creating.start.StartSeq), slog.String("error", creating.err.Error()))
		return
	}
	m.granted()
	m.consumerCounts.registered(sessionID, creating.landed.Created)
	unlock := m.locks.lock(sessionID)
	ctx, cancel := clock.WithShownTimeout(m.clk(), context.Background(), m.createBound())
	defer cancel()
	locked := bus.WithLockHeld(ctx)
	for {
		repair := m.repairRegistered(locked, d, sessionID, creating.landed.AckFloor, repairAfterCreate)
		if repair.gone {
			unlock()
			return
		}
		if !m.relockAfterReconnect(ctx, sessionID, &unlock, repair.lost) {
			break
		}
	}
	unlock()
	if m.relay != nil {
		m.relay.registered(sessionID, true, m.mark(), relayConsumerFloor{})
	}
}

// awaitCreate waits, under the session's lock its caller holds, for a create of sessionID's
// consumer in flight to end, within ctx, the delete's own budget: a delete that read the bucket
// first would leave the consumer the create lands behind it (tryDelete), and one that read it
// before a failed create kept its start would leave that start kept for a session that is gone
// (keptCreate). The create's own sends and its read end within its bound (createBound), which
// began before this delete took the lock, so the wait ends within that bound. The create closes
// done before its landing takes the session's lock (runCreate), so the two do not wait on each
// other.
func (m *sessionDelivery) awaitCreate(ctx context.Context, sessionID string) {
	creating := m.inFlight(sessionID)
	if creating == nil {
		return
	}
	m.logger.Info("session consumer delete waits for the create of the session's consumer in flight",
		slog.String("session_id", sessionID), slog.Time("create_ends", creating.ends))
	select {
	case <-creating.done:
	case <-ctx.Done():
	}
}

// jsClusterNotAvailable is nats-server's err_code for JSClusterNotAvailErr, the 503 "JetStream
// system temporarily unavailable" (server/jetstream_errors_generated.go).
const jsClusterNotAvailable = 10008

// leaderlessRetryFirst is the pause before a registration sends again a consumer call the hub
// answered 503 err_code 10008 (retryLeaderless); each later pause doubles the one before, up to
// leaderlessRetryMax. So a call the hub keeps answering so is sent at most seven times within a
// registration's budget (sendRequestBudget, 3.5 s).
const (
	leaderlessRetryFirst = 100 * time.Millisecond
	leaderlessRetryMax   = time.Second
)

// clusterUnavailable reports whether err holds nats-server's answer 503 err_code 10008, "JetStream
// system temporarily unavailable", as a consumer API answer (*jetstream.APIError) or a stored-message
// read's (*nats.APIError). nats-server v2.15.3 gives it, before the member that answers acts on the
// request (server/jetstream_api.go): to a consumer read or create, a stream read or a stored-message
// read (jsConsumerInfoRequest, jsConsumerCreateRequest, jsStreamInfoRequest, jsMsgGetRequest) at a
// member that has known no leader of the meta group for longer than lostQuorumInterval, 10 s
// (js.isLeaderless); and to a consumer read or a stored-message read at a member of the consumer's
// or the stream's own Raft group that knows that group to have no leader (js.isGroupLeaderless). It
// lasts until that group elects a leader. A read so answered changed nothing. A create or update so
// answered may still have been made, since every server takes the request and the meta leader may
// apply it while another member answers so (bus.ErrConsumerWriteUnconfirmed).
func clusterUnavailable(err error) bool {
	var answer *jetstream.APIError
	if errors.As(err, &answer) && answer.ErrorCode == jsClusterNotAvailable {
		return true
	}
	var stored *nats.APIError
	return errors.As(err, &stored) && stored.ErrorCode == jsClusterNotAvailable
}

// retryLeaderless makes call, a consumer call of sessionID's registration, and makes it again
// while the hub answers it 503 err_code 10008 (clusterUnavailable) and ctx, the registration's call
// budget, has not ended: first after leaderlessRetryFirst, then after twice the pause before, up to
// leaderlessRetryMax. Each such answer is logged at WARN. It returns call's last error, nil once a
// call succeeds, and the last 10008 answer when ctx ends during a pause, so a registration whose
// budget the hub's election outlasts is refused as before. A call that writes keeps its own record
// of a write so answered (consumerFor's mayHaveWritten), which a later answer does not undo. The
// pause is on the real clock: it bounds nothing, and ctx's deadline, on the delivery's clock (clk),
// ends it.
func (m *sessionDelivery) retryLeaderless(ctx context.Context, sessionID string, call func() error) error {
	pause := leaderlessRetryFirst
	for {
		err := call()
		if !clusterUnavailable(err) || ctx.Err() != nil {
			return err
		}
		m.logger.Warn("session consumer call answered that JetStream is temporarily unavailable; the registration sends it again",
			slog.String("session_id", sessionID), slog.String("error", err.Error()), slog.String("retry_in", pause.String()))
		if clock.Real().Sleep(ctx, pause) != nil {
			return err
		}
		pause = min(2*pause, leaderlessRetryMax)
	}
}

// lockRefused logs and answers the refusal of sessionID's registration whose wait for the
// session's lock ended with err, the consumer call's budget spent while another call held the
// lock: 503 consumer_error, sent before any consumer call. Both paths of a registration wait for
// the lock within that budget and refuse so (consumerFor, listenerDeps.registerUnchanged).
func (m *sessionDelivery) lockRefused(sessionID string, err error) *deliveryRefusal {
	m.logger.Warn("session consumer call not made: the session's lock was not free within the consumer call's budget; the registration is refused",
		slog.String("session_id", sessionID), slog.String("error", err.Error()))
	return &deliveryRefusal{
		status: http.StatusServiceUnavailable,
		Error:  "the session consumer of " + sessionID + " could not be read or created: another call held the session's lock for the whole of the consumer call's budget",
		Reason: refusedConsumerError,
	}
}

// noGrantRefusal is the refusal of sessionID's registration for want of the grant that manages
// session consumers, from a call the server refused or from the backoff that call started.
func noGrantRefusal(sessionID string) *deliveryRefusal {
	return &deliveryRefusal{
		status: http.StatusServiceUnavailable,
		Error:  "this listener may not manage session consumers, so it can give " + sessionID + " none",
		Reason: refusedNoGrant,
	}
}

// consumerLimitRefusal is the refusal of sessionID's registration because the stream already
// holds as many consumers as its max_consumers allows, so the server refuses to create this
// session's. It names the cap, since that is the one thing an operator reading the session's
// transcript has to change; the session itself can do nothing about it.
func consumerLimitRefusal(sessionID string) *deliveryRefusal {
	return &deliveryRefusal{
		status: http.StatusServiceUnavailable,
		Error: "the " + bus.Stream + " stream holds as many consumers as its max_consumers allows, so it can give " +
			sessionID + " none and that session receives nothing: raise the stream's max_consumers",
		Reason: refusedConsumerLimit,
	}
}

// refused is the refusal of a registration whose consumer call for sessionID failed with err:
// every cause but one may pass of itself, so those are 503. A refusal for want of a grant starts
// the no-grant backoff (noGrantBackoff), or extends the episode running (grantRefusal). The one
// that cannot pass is a filter whose request the bus refuses for its size (bus.ErrTooLarge): the
// same registration is refused the same way at every retry, so it is a 413 naming the filter's
// size and the bound, which no client retries. A call lost with its connection or failed because
// NATS is reconnecting is no refusal by name (deliveryRefusal.unanswered).
func (m *sessionDelivery) refused(sessionID string, err error) *deliveryRefusal {
	if m.grantRefusal("create or update a session consumer", sessionID, err) {
		return noGrantRefusal(sessionID)
	}
	if errors.Is(err, bus.ErrTooLarge) {
		m.logger.Warn("the session consumer's filter is too large for the bus; the registration is refused",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return &deliveryRefusal{
			status: http.StatusRequestEntityTooLarge,
			Error: fmt.Sprintf("the session consumer of %s cannot be created or updated: %s. A wildcard topic that covers many of the topics makes the filter smaller",
				sessionID, err),
			Reason: refusedTooLarge,
		}
	}
	if consumerLimitReached(err) {
		// No backoff, unlike no_grant: the cap refuses only the creates, so a session whose
		// consumer the stream already holds is still answered, and a listener-wide backoff would
		// refuse those sessions too. The server answers each refused create as an ordinary API
		// error, with no permissions violation logged on either side, and the stream drops below
		// its cap the moment an operator raises max_consumers or an idle consumer is removed
		// (bus.SessionConsumerInactiveThreshold), so every heartbeat asks again and the session is
		// answered as soon as there is room. One WARN per refused registration is what the
		// consumer_error arm this takes over from already logged.
		m.logger.Warn("the stream holds as many consumers as its max_consumers allows; the registration is refused until max_consumers is raised",
			slog.String("session_id", sessionID), slog.String("stream", bus.Stream), slog.String("error", err.Error()))
		return consumerLimitRefusal(sessionID)
	}
	if unanswered(err) {
		// The bus did not answer, so the route answers and logs the error as it does for store
		// work the bus did not answer (registerSession), and the client reads the call's own
		// failure, the reconnect or the lost request, after busUnansweredPrefix.
		return &deliveryRefusal{unanswered: fmt.Errorf("give %s its session consumer: %w", sessionID, err)}
	}
	// One switch decides each kind of refusal's log level, its line and the registration's text
	// together, so a kind added here cannot get one of them from another kind.
	level, line := slog.LevelWarn, "session consumer call failed; the registration is refused"
	refusal := "the session consumer of " + sessionID + " could not be read or created"
	// The fresh mode refuses a session whose selection state is lost or unproven rather than create
	// its consumer from a guess: an ERROR, since an operator's recovery is what ends it
	// (consumernames' README, "Recovery").
	const selectionRefused = "session consumer selection refused; the registration is refused"
	switch {
	case errors.Is(err, bus.ErrMarkerUnread):
		// The fixed mode's gate is shut on the connection: the registration's own read of the
		// cutover marker (bus.Client.OpenMarker) failed, said the cutover is done or did not answer
		// within the registration's budget, or the connection reconnected after that read. The
		// next registration reads it again. It comes first because that read's own error, an
		// absent or malformed sentinel among them, is wrapped in it, and the fresh mode's cases
		// below would read those as the fresh mode's lost selection state.
		line = "session consumer naming has not read the cutover marker on this connection; the registration is refused"
		refusal = "no read of the cutover marker " + consumernames.SentinelKey + " of the selection bucket " + consumernames.SessionBucket +
			" on this listener's NATS connection since it last connected has said the cutover left the store unconverted, so " + sessionID + " gets no consumer until one does"
	case errors.Is(err, consumernames.ErrMalformedRecord):
		// The key holds something other than its record, which only an operator's repair ends:
		// name the key and the bucket, so the session's transcript says what to repair.
		level, line = slog.LevelError, selectionRefused
		refusal = "the key " + sessionID + " of the selection bucket " + consumernames.SessionBucket +
			" holds no selection record of its own, so " + sessionID + " gets no consumer until an operator repairs that key"
	case errors.Is(err, consumernames.ErrUnexpectedConsumer):
		// An open operation's candidate that is not as this listener creates it, which only an
		// operator's repair of the key ends: name the consumer, so the transcript says which.
		level, line = slog.LevelError, selectionRefused
		refusal = "the session consumer of " + sessionID + " that the selection bucket " + consumernames.SessionBucket +
			" names as its candidate is not as this listener creates it (" + err.Error() + "), so " + sessionID +
			" gets no consumer until an operator repairs that key"
	case errors.Is(err, consumernames.ErrCutoverNotRun) || consumernames.IsSelectionStateLost(err) || errors.Is(err, consumernames.ErrNoSafeStart):
		level, line = slog.LevelError, selectionRefused
	}
	m.logger.LogEvent(level, line, slog.String("session_id", sessionID), slog.String("error", err.Error()))
	return &deliveryRefusal{
		status: http.StatusServiceUnavailable,
		Error:  refusal,
		Reason: refusedConsumerError,
	}
}

// grantRefusal reports whether err is the server's refusal of a consumer call for want of a
// grant, and when it is, starts the backoff that episode runs under (noGrantBackoff) or extends
// the one running, and logs the episode's one warning. doing names the call that met the
// refusal and sessionID the session it was for, "" for a call that is for all of them. Every
// path that calls the server asks here - a registration's create or update, a deregistration's
// or the sweep's delete, the sweep's own list - so a listener whose NATS user may not manage
// session consumers at all, Dispatch's and every host's, costs one line and one probe per
// episode rather than one of each per call.
func (m *sessionDelivery) grantRefusal(doing, sessionID string, err error) bool {
	if !consumerGrantRefused(err) {
		return false
	}
	m.grantMu.Lock()
	m.noGrantUntil = m.now().Add(noGrantBackoff)
	first := !m.noGrantLogged
	m.noGrantLogged = true
	m.grantMu.Unlock()
	if !first {
		return true
	}
	attrs := []slog.Attr{
		slog.String("doing", doing),
		slog.String("error", err.Error()),
		slog.String("probe_again_in", noGrantBackoff.String()),
	}
	if sessionID != "" {
		attrs = append(attrs, slog.String("session_id", sessionID))
	}
	m.logger.Warn("the NATS user may not manage session consumers; every registration is refused until the grant carries them, and a consumer already on the stream goes, once its session's record is gone, by the sweep of a shared listener that holds the grant, or at the server's inactive threshold", attrs...)
	return true
}

// consumerGrantRefused reports whether err is the server's refusal of a consumer call for want of a
// grant. bus.ErrConsumerNotGranted always wraps bus.ErrPublishDenied, so the one test covers both.
func consumerGrantRefused(err error) bool {
	return errors.Is(err, bus.ErrPublishDenied)
}

// consumerLimitReached reports whether err is the server's refusal of a consumer create because
// the stream holds as many consumers as its max_consumers allows (bus.ErrConsumerLimitReached,
// which bus wraps around the server's jetstream.ErrMaximumConsumersLimit).
func consumerLimitReached(err error) bool {
	return errors.Is(err, bus.ErrConsumerLimitReached)
}

// grantRefused reports whether a refusal episode runs now (refusingAt): the configuration says the
// user holds no grant, or a refusal for want of a grant was met less than noGrantBackoff ago. A
// registration is then answered no_grant without asking the server.
func (m *sessionDelivery) grantRefused() bool {
	m.grantMu.Lock()
	defer m.grantMu.Unlock()
	return m.refusingAt(m.now())
}

// configuredNoGrant reports whether the configuration says this listener's NATS user holds none of
// the session consumers' calls (noConsumerGrant). A delivery that is nil, which only a test builds
// (listenerDeps.consumers), says no.
func (m *sessionDelivery) configuredNoGrant() bool {
	return m != nil && m.noConsumerGrant
}

// refusingAt reports whether a refusal episode runs at now: the configuration says the user holds
// no grant (noConsumerGrant), or a refusal for want of a grant was met less than noGrantBackoff
// before it (grantRefusal). It is the one test of the episode, which grantRefused and grantKnown
// both read; the caller holds grantMu.
func (m *sessionDelivery) refusingAt(now time.Time) bool {
	return m.noConsumerGrant || (!m.noGrantUntil.IsZero() && now.Before(m.noGrantUntil))
}

// granted caches a successful consumer operation the server answered and ends a refusal episode,
// so a later refusal is logged again. A cleanup that makes no consumer request must not call it.
func (m *sessionDelivery) granted() {
	m.grantMu.Lock()
	m.noGrantUntil = time.Time{}
	m.noGrantLogged = false
	m.grantedAt = m.now()
	m.grantMu.Unlock()
}

// consumerGrantHeld reports whether the server has answered a consumer API request on this
// listener's session-consumer connection (bus.SessionConsumers.ConsumerCallAnswered). keepObserved
// keeps an observed delete's name only once it has. natsgrant.Listener and natsgrant.ListenerHost,
// and the grants built on them, allow these calls; a host or Dispatch user is refused every one.
func (m *sessionDelivery) consumerGrantHeld() bool {
	return m != nil && m.consumers != nil && m.consumers.ConsumerCallAnswered()
}

// grantKnown is the grant's answer while one stands, under one hold of grantMu: no while a refusal
// episode runs (refusingAt), yes within noGrantBackoff of a consumer call that succeeded; known is
// false when neither stands and the server must be asked.
func (m *sessionDelivery) grantKnown() (holds, known bool) {
	m.grantMu.Lock()
	defer m.grantMu.Unlock()
	now := m.now()
	if m.refusingAt(now) {
		return false, true
	}
	if !m.grantedAt.IsZero() && now.Sub(m.grantedAt) < noGrantBackoff {
		return true, true
	}
	return false, false
}

// holdsConsumerGrant reports whether this listener's NATS user may make the session consumers'
// calls, which a takeover pass needs, and the durable's hold of a message for a session's consumer
// and its read of that consumer (readsSessionConsumers), and which Dispatch's user and every
// host's hold none of (listenerDeliveryHandlerConfig.consumerGrant). It answers from grantKnown while an answer stands,
// with no call: a registration of a listener that relays sessions keeps the yes fresh. Otherwise it
// asks the server with one bounded consumer list (bus.SessionConsumers.ProbeConsumerCalls).
// A refusal starts an episode as any consumer call's does, so a listener whose user holds none of
// the calls is refused that list once per episode, and an answer counts as a call that succeeded.
// The listener beside envoy-dispatch, whose configuration says its user holds none
// (noConsumerGrant), is answered no with no call at all. A read that did not
// answer is no answer: its error is returned, which the takeover pass's caller logs, and a loss of
// the connection among them is waited for with the role's guard let go and the records read again
// (handOverTakenRole). Callers hold grantProbeMu from entry, so those that ask together take one
// answer. A delivery with no consumer connection manages no session consumer, and answers no.
func (m *sessionDelivery) holdsConsumerGrant(ctx context.Context) (bool, error) {
	if m == nil || m.consumers == nil {
		return false, nil
	}
	m.grantProbeMu.Lock()
	defer m.grantProbeMu.Unlock()
	if holds, known := m.grantKnown(); known {
		return holds, nil
	}
	err := m.consumers.ProbeConsumerCalls(ctx)
	switch {
	case err == nil:
		m.granted()
		return true, nil
	case m.grantRefusal("list session consumers, to learn whether a takeover pass may run and whether the durable may hold and read a message for a session's consumer", "", err):
		return false, nil
	}
	return false, fmt.Errorf("read the session consumers' grant: %w", err)
}

// refollow sets the filter of sessionID's consumer to its stored interest topics after a change
// that removed some (an unsubscribe), when the session's entry records consumer delivery; a
// session whose entry records none, an entry the previous build wrote, or whose consumer is gone,
// is left alone, and its next registration sets the filter. Every other failure than the one
// below is logged, not returned: the consumer then still delivers a topic the session no longer
// follows, and the plugin drops a frame no followed topic matches.
//
// The one failure it returns is a write whose last pass went unanswered because NATS is
// reconnecting, or the request was lost with its connection and the connection was not back within
// its budget (unanswered, storedFilterWrite), with the fence's end after it where
// storedFilterWrite names one. Every other end storedFilterWrite answers - a budget that had ended
// before the write began, the session's lock not free within the budget, the fence's own ends - is
// logged there and not returned here. The route answers the unanswered call as store work the bus
// did not answer (writeStoreError), as a registration's consumer call that fails the same way is
// answered (deliveryRefusal.unanswered).
// envoy-client's retry removes the same topics again and sets the filter; a caller whose retry
// finds the topics already gone, as Dispatch's unsubscribeSession does, calls this route no more,
// and the filter waits for the session's next registration. ctx bounds the write:
// it is the route's request context, bounded by sendRequestBudget from when the route took the
// request.
//
// The topics are read from the bucket, not from the cache, and under the session's lock, as
// register's consumer call is made under it: the lock orders this listener's own calls, so a
// registration here that stored more topics and wrote its filter first is not overwritten with
// the set read before it, and the bucket read is what carries a registration on another
// listener, whose row this listener's watch need not have delivered yet. The write is fenced on
// the row it was built from; that fence, the session's lock, the call budget and the listener
// that holds no session consumers at all are storedFilterWrite's, since each of its callers
// needs the same four.
//
// The session's known-session record is not this function's: it names the topics the session
// follows, which an unsubscribe changes whatever the session's entry records, while this filter
// names the ones its consumer carries. Each call site writes the record itself
// (recordFollowedTopics).
func (m *sessionDelivery) refollow(ctx context.Context, d *listenerDeps, sessionID string) error {
	entry, err := d.sessions.Get(sessionID)
	if err != nil || entry.Delivery != session.DeliveryConsumer {
		return nil
	}
	if err := m.storedFilterWrite(ctx, d.registry, sessionID, filterAfterUnsubscribe); unanswered(err) {
		return fmt.Errorf("set the filter of %s's session consumer: %w", sessionID, err)
	}
	return nil
}

// refollowStrict is refollow for a registration refused for a private project's topic
// (dropRefusedStored), whose 403 holds only if the consumer no longer filters on the topic the
// row lost: every failure of the filter write is its error (strictFilterWrite), a lock that was not
// free and an update the server refused among them, so the route answers the retryable 503 and the
// client's next registration repairs the filter. A listener that holds no session consumers has no
// filter to repair. Every other caller keeps refollow, which leaves such a failure to the session's
// next heartbeat.
func (m *sessionDelivery) refollowStrict(ctx context.Context, d *listenerDeps, sessionID string) error {
	entry, err := d.sessions.Get(sessionID)
	if err != nil || entry.Delivery != session.DeliveryConsumer {
		return nil
	}
	if err := m.strictFilterWrite(ctx, d.registry, sessionID, filterAfterUnsubscribe); err != nil && !errors.Is(err, errNoSessionConsumers) {
		return fmt.Errorf("set the filter of %s's session consumer: %w", sessionID, err)
	}
	return nil
}

// recordFollowedTopics brings sessionID's known-session record up to date with the topics its
// interest row now holds in the bucket (storedTopics), which is what a publish counts its
// recipients against (session.KnownSessions): every route that changes a session's interests
// calls it, so a topic a session has left stops being counted. The record is about the topics the
// session follows, not about the consumer's filter, so nothing here reads the entry's delivery
// mode, and a listener with no session-consumer connection writes it too; the filter is
// refollow's, beside this.
//
// The rest of the record is the session's entry, as the registration wrote it, and its principal
// is kept as the registration wrote it, since this write carries none
// (session.KnownSessions.RecordWithin). A session the registry holds no entry for writes nothing:
// it is stopped or gone, and a stop keeps the record it had (deleteSessionHandler). A listener
// whose known-session bucket is not open writes nothing either. A failed write is this WARN and
// nothing else: the route answers whatever the write did; a route that must answer the failure
// calls writeFollowedTopics. sent is the caller's series, which the record's write is passed
// (session.KnownSessions.RecordWithin), nil for none.
func recordFollowedTopics(ctx context.Context, d *listenerDeps, sessionID string, sent bus.Sent, logger *logging.Logger) {
	if err := writeFollowedTopics(ctx, d, sessionID, sent); err != nil {
		logger.Warn("known-session record not written after an interest change",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}

// writeFollowedTopics is recordFollowedTopics with its failure answered, not logged: a read of the
// session's interests or a write of its record that failed is the error.
func writeFollowedTopics(ctx context.Context, d *listenerDeps, sessionID string, sent bus.Sent) error {
	entry, err := d.sessions.Get(sessionID)
	if err != nil {
		return nil
	}
	topics, _, err := storedTopics(ctx, d.registry, sessionID)
	if err != nil {
		return fmt.Errorf("read the session's interests: %w", err)
	}
	return d.known.RecordWithin(ctx, session.KnownSession{
		SessionID:    sessionID,
		Title:        entry.Title,
		Capabilities: entry.Capabilities,
		Topics:       topics,
	}, sent)
}

// sessionLocks holds one lock per session id, kept only while somebody holds or waits for it.
type sessionLocks struct {
	mu    sync.Mutex
	locks map[string]*sessionLock
}

type sessionLock struct {
	// token holds one value while somebody holds the lock: taking it is a send and releasing it a
	// receive, so a wait for it can end with a context as well (lockWithin), which a sync.Mutex
	// cannot.
	token chan struct{}
	// users counts the callers holding or waiting for the lock, under sessionLocks.mu.
	users int
}

// lock takes sessionID's lock, waiting as long as it takes, and returns the func that releases it.
func (l *sessionLocks) lock(sessionID string) (unlock func()) {
	held := l.join(sessionID)
	held.token <- struct{}{}
	return l.releaser(sessionID, held)
}

// lockWithin is lock waiting no longer than ctx: it answers ctx's error, holding nothing and no
// longer counted among the lock's callers, only when the lock is held by another call when it asks
// and is not freed before ctx ends, so a caller that gave up waits on nobody and nobody waits on
// it. A free lock is taken whatever ctx is.
func (l *sessionLocks) lockWithin(ctx context.Context, sessionID string) (unlock func(), err error) {
	held := l.join(sessionID)
	select {
	case held.token <- struct{}{}:
		return l.releaser(sessionID, held), nil
	default:
	}
	select {
	case held.token <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-held.token
			l.leave(sessionID, held)
			return nil, err
		}
		return l.releaser(sessionID, held), nil
	case <-ctx.Done():
		l.leave(sessionID, held)
		return nil, ctx.Err()
	}
}

// join counts a caller in on sessionID's lock, creating the lock for its first caller.
func (l *sessionLocks) join(sessionID string) *sessionLock {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.locks == nil {
		l.locks = map[string]*sessionLock{}
	}
	held := l.locks[sessionID]
	if held == nil {
		held = &sessionLock{token: make(chan struct{}, 1)}
		l.locks[sessionID] = held
	}
	held.users++
	return held
}

// releaser is the func that releases held, sessionID's lock, and counts its caller out.
func (l *sessionLocks) releaser(sessionID string, held *sessionLock) func() {
	return func() {
		<-held.token
		l.leave(sessionID, held)
	}
}

// leave counts a caller of held, sessionID's lock, out, and forgets the lock once nobody holds or
// waits for it.
func (l *sessionLocks) leave(sessionID string, held *sessionLock) {
	l.mu.Lock()
	defer l.mu.Unlock()
	held.users--
	if held.users == 0 {
		delete(l.locks, sessionID)
	}
}

// sessionConsumerFilter is the subjects sessionID's consumer filters on: its agent subject in the
// old form (contracts.LegacyAgentSubject), and every one of topics, the topics of the session's
// interest row, whatever the deployed stream captures. It reads no subjects of the deployed
// stream, so every build of the filter - a registration's (consumerFor), each rebuild from the
// stored row (storedRowFilter: storedFilterStep, sessionRelays.storedFilter, registeredTarget)
// and both passes of a fenced write - builds the same filter from the same row, and a narrowing of
// the stream, a hub move's quiesce or an operator's edit, takes no topic out of it. nats-server
// takes a filter subject no stream subject captures, on a create and on an update (bus.CanFilterOn
// states where), and delivers on it once the stream captures it, so a message stored on a topic of
// the row after a narrowing ends reaches the session (internal/bus's
// TestASessionConsumerKeepsANarrowedFilterSubjectOnAThreeCopyStream). A topic only a newer build's
// subjects capture, which this build stores on the session's row while the two builds run, is in
// the filter too, and so is one no stream subject captures yet, which /v1/interests/subscribe
// stores with a warning (uncapturedTopics). A topic left out until a subject captures it would be
// lost: the consumer keeps its position through a filter write and moves past a message its filter
// does not match as soon as it looks for its next one, at a pull request or a message on its agent
// subject (fenceFilterWrite's doc states that cost), so a message stored before the next
// registration widened the filter would never be delivered. A Legion controller's notice lane
// (notifications.legion.<project>.controller, where a Legion daemon of an earlier release
// publishes) is one of the row's topics only while the session holds that project's controller
// role. A session whose role claim was freed while it was away registers again without the lane,
// and gets the lane back only once it claims the role again, at the consumer's position then, so
// a notice stored on the lane while it was away is not delivered to it (the loss of 2026-11-23).
// A current daemon publishes controller notices to the controller's role topic instead, which
// reaches the role's live holder as a forward on its agent subject. SessionConsumers filters on
// every form of each subject the list names, reduced to filters that do not overlap
// (bus.SessionConsumerFilters).
//
// These kinds of topic are left out, though the row may store them:
//
//   - a topic the server would refuse as a filter subject (bus.CheckFilterSubject: an empty token,
//     as in a GitHub topic that spells a repository name with a dot, or a `>` before the last
//     token): with it in the list the server refuses the whole call and the session gets no
//     consumer at all, and no message can reach such a subject anyway;
//   - a role lane or the exception lane of one (bus.RoleLane): the stream never stores either, and
//     a role message reaches its holder as a forward on the holder's agent subject;
//   - a topic with a `*` or `>` token that reaches a private stream subject other than the
//     session's own (wildcardReachesAnotherSession), such as notifications.> or
//     notifications.agent.*.<another session>, which would hand the session another's messages. A
//     registration never stores one (store.MergedTopics), but an earlier build's row can still
//     hold one until a write of the row drops it. A literal topic is never of this kind, so a
//     controller notice lane the session holds stays;
//   - a topic that does not begin with the literal bus.NotificationTopicPrefix: a literal one
//     matches nothing the stream stores, and one with a wildcard first token, such as
//     *.team.foo, which matches notifications.team.foo too, would merge with a notification topic
//     it overlaps (notifications.team.*) into a filter over every subject;
//   - every wildcard topic that fed a filter of the reduction of the rest
//     (bus.SessionConsumerReduction) that reaches another session's private subjects
//     (leaveOutLeakingMerges): the reduction replaces two overlapping filters neither contains with
//     their common prefix and `>`, so two wildcards that each pass the private rule alone, such as
//     notifications.envoy.exceptions.foo.* and notifications.envoy.exceptions.*.bar, which an
//     earlier build's row may hold, would reduce to notifications.envoy.exceptions.>.
//
// The last two kinds are no topic the session can follow as its row spells it, so none of them
// leaves silently: sessionFilter returns each with what made it go (filterLeftOut), a
// registration keeps it out of the row it stores and names it in its answer and a WARN line
// (planWithoutLeftOut, subscribeHandler), a rebuild from a stored row an earlier build wrote
// logs the same line (storedRowFilter), a publish counts no session as a recipient through such a
// topic of a row or a known-session record an earlier build stored (recipientCounts), and the
// durable path skips such a session for a message it matches only through one, with the same line
// once per session and topic in fanoutLeftOutLogWindow (skipLeftOutInterest).
func sessionConsumerFilter(sessionID string, topics []string) []string {
	filter, _ := sessionFilter(sessionID, topics)
	return filter
}

// sessionFilter is sessionConsumerFilter of topics, and the topics of topics it leaves out by its
// fourth and fifth kinds, each with what made it go: those outside bus.NotificationTopicPrefix in
// the order of topics, then those leaveOutLeakingMerges leaves out, in the order it finds them.
//
// A topic of GitHub's lane whose kind token is a wildcard (notifications.github.acme.widgets.>)
// is followed as the filters of each kind but those a session gets only by naming them
// (contracts.GithubSessionTopics), after the rest is decided, so what is left out is named as the
// row spells it: the CI kind's copies carry each CI delivery's body whole, the busiest subjects of
// the lane, and the Event Streams events are ones a session would not read, so a session follows
// either kind only by naming it (notifications.github.acme.widgets.ci.>, ….stream.>).
func sessionFilter(sessionID string, topics []string) ([]string, []filterLeftOut) {
	filter, leftOut := sessionFilterUnexpanded(sessionID, topics)
	expanded := make([]string, 0, len(filter))
	for _, topic := range filter {
		if !strings.HasPrefix(topic, contracts.GithubTopicPrefix) {
			expanded = append(expanded, topic)
			continue
		}
		expanded = append(expanded, contracts.GithubSessionTopics(topic)...)
	}
	return expanded, leftOut
}

// sessionFilterLeftOut is what sessionFilter leaves out of topics, read without its GitHub
// expansion, which leaves nothing out.
func sessionFilterLeftOut(sessionID string, topics []string) []filterLeftOut {
	_, leftOut := sessionFilterUnexpanded(sessionID, topics)
	return leftOut
}

// sessionFilterUnexpanded is sessionFilter with its topics of GitHub's lane as the row spells
// them, before contracts.GithubSessionTopics expands their wildcard kind.
func sessionFilterUnexpanded(sessionID string, topics []string) ([]string, []filterLeftOut) {
	filter := make([]string, 0, len(topics)+1)
	filter = append(filter, contracts.LegacyAgentSubject(sessionID))
	var leftOut []filterLeftOut
	for _, topic := range topics {
		if bus.CheckFilterSubject(topic) != nil || bus.RoleLane(topic) || wildcardReachesAnotherSession(sessionID, topic) {
			continue
		}
		if bus.IsTaskSubagentAgentTopic(topic) && bus.ReachesPrivateStreamSubject(sessionID, topic, nil) {
			continue
		}
		if !strings.HasPrefix(topic, bus.NotificationTopicPrefix) {
			leftOut = append(leftOut, filterLeftOut{topic: topic})
			continue
		}
		filter = append(filter, topic)
	}
	filter, merges := leaveOutLeakingMerges(sessionID, filter)
	return filter, append(leftOut, merges...)
}

// wildcardReachesAnotherSession reports whether topic, a topic of sessionID's interest row, has a
// `*` or `>` token and reaches a private stream subject that is not the session's own
// (bus.ReachesPrivateStreamSubject, read with no roles). The session's own agent subject in the
// new form under a wildcard project (notifications.agent.*.<session>) is its own and does not. A
// literal topic never does here: the rule read with no roles counts a controller notice lane as
// private whatever the session holds, and the row keeps such a lane only while its claim names the
// session (store.MergedTopics), which is the rule's own reading with the session's roles.
func wildcardReachesAnotherSession(sessionID, topic string) bool {
	return hasWildcardToken(topic) && bus.ReachesPrivateStreamSubject(sessionID, topic, nil)
}

// hasWildcardToken reports whether topic has a `*` or `>` token.
func hasWildcardToken(topic string) bool {
	tokens := strings.Split(topic, ".")
	return slices.Contains(tokens, "*") || slices.Contains(tokens, ">")
}

// leaveOutLeakingMerges is filter without the wildcard topics that fed a filter of its reduction
// (bus.SessionConsumerReduction, the filter set the consumer carries, forms of each topic
// included) that has a wildcard token and reaches a private stream subject other than
// sessionID's own, and those topics with what made each go. The reduction tracks, for each filter
// it makes, the topics whose forms went into it (bus.ReducedSessionFilter.Fed): a filter that is
// one topic's form as it came is that topic's own, and one the reduction merged was fed by every
// topic a form of which went into that merge or a merge before it. So a merge that reaches
// another session takes out exactly the wildcard topics that fed it, through a chain of merges and
// through a topic's other form (contracts.TopicForms) alike, and a topic the merged filter only
// contains, such as notifications.envoy.exceptions.notifications.github.> beside the pair
// notifications.envoy.exceptions.foo.* and notifications.envoy.exceptions.*.bar, fed nothing and
// stays.
//
// A literal topic is never left out: it overlaps another topic only when that one contains it,
// so it merges with nothing as it is spelled, and the only wildcard forms a literal has, the old
// form of an agent subject or of its exception lane read under every project
// (notifications.agent.*.<session>), name only the subjects that literal names. Such a form that
// reaches another session, the form of another session's agent subject an earlier build's row
// left, is that literal's own filter and leaves nothing out. Every merge has a wildcard topic
// among what fed it, since two literals' forms never overlap without one containing the other.
//
// Each pass reduces the filter, leaves out every topic so found, and reduces again, until a pass
// finds none: each pass that finds one leaves out at least one wildcard topic, so the loop ends,
// and a row with no such filter is reduced once and left as it is.
func leaveOutLeakingMerges(sessionID string, filter []string) ([]string, []filterLeftOut) {
	var leftOut []filterLeftOut
	for {
		var found []filterLeftOut
		isFound := func(topic string) bool {
			return slices.ContainsFunc(found, func(left filterLeftOut) bool { return left.topic == topic })
		}
		for _, reduced := range bus.SessionConsumerReduction(filter) {
			if !hasWildcardToken(reduced.Subject) || !bus.ReachesPrivateStreamSubject(sessionID, reduced.Subject, nil) {
				continue
			}
			for _, topic := range reduced.Fed {
				if !hasWildcardToken(topic) || isFound(topic) {
					continue
				}
				mates := slices.DeleteFunc(slices.Clone(reduced.Fed), func(other string) bool { return other == topic })
				found = append(found, filterLeftOut{topic: topic, merged: reduced.Subject, mates: mates})
			}
		}
		if len(found) == 0 {
			return filter, leftOut
		}
		leftOut = append(leftOut, found...)
		filter = slices.DeleteFunc(slices.Clone(filter), isFound)
	}
}

// filterLeftOut is a topic of a session's interest row that its consumer filter leaves out by the
// fourth or fifth kind sessionConsumerFilter names, with what made it go. merged is "" for a topic
// that does not begin with the literal bus.NotificationTopicPrefix (the fourth kind); for a
// wildcard topic of the fifth kind it is the filter of the reduction that topic fed, which reaches
// another session's private subjects, and mates the other topics that fed it, in the order of the
// filter.
type filterLeftOut struct {
	topic  string
	merged string
	mates  []string
}

// filterLeftOutLine is the WARN line the listener writes for each topic a session's consumer
// filter leaves out by the fourth or fifth kind (logFilterLeftOut).
const filterLeftOutLine = "listener left a topic out of the session's consumer filter"

// The values of the from attribute of filterLeftOutLine: the path that left the topic out.
const (
	leftOutByRegistration = "registration"
	leftOutOfStoredRow    = "stored_row"
	leftOutByFanout       = "fanout"
	// leftOutByNarrowing is the line of a change of a consumer's filter, an update or a restart at
	// the ack floor, that passed over messages on subjects it dropped: it names them as topics,
	// with the messages read on each (pending_by_topic) and their sum (connectSessionDelivery).
	leftOutByNarrowing = "narrowing"
)

// kind is the kind attribute of filterLeftOutLine: no_notifications_prefix for the fourth kind,
// merges_into_private for the fifth.
func (l filterLeftOut) kind() string {
	if l.merged == "" {
		return "no_notifications_prefix"
	}
	return "merges_into_private"
}

// equal reports whether l and other leave out the same topic for the same reason, the same mates
// included.
func (l filterLeftOut) equal(other filterLeftOut) bool {
	return l.topic == other.topic && l.merged == other.merged && slices.Equal(l.mates, other.mates)
}

// warning is the sentence a registration's answer names l's topic in (subscribeHandler): that it
// was not registered for sessionID, and why.
func (l filterLeftOut) warning(sessionID string) string {
	switch {
	case l.merged == "":
		return fmt.Sprintf("%s was not registered: the consumer filter of %s carries only topics that begin with the literal %s, since the stream stores nothing outside it and a topic with a wildcard first token could widen the filter through its reduction; follow a topic that begins with %s instead",
			l.topic, sessionID, bus.NotificationTopicPrefix, bus.NotificationTopicPrefix)
	case len(l.mates) == 0:
		return fmt.Sprintf("%s was not registered: the consumer filter of %s would carry it as %s, which reaches another session's private stream subjects",
			l.topic, sessionID, l.merged)
	default:
		return fmt.Sprintf("%s was not registered: the consumer filter of %s would merge it with %s into %s, which reaches another session's private stream subjects, so each wildcard topic of that merge is left out; follow topics that do not overlap instead",
			l.topic, sessionID, strings.Join(l.mates, ", "), l.merged)
	}
}

// logFilterLeftOut writes filterLeftOutLine at WARN for each of leftOut, naming sessionID, the
// topic, its kind, the merged filter of the fifth kind, and from, the path that left it out.
func logFilterLeftOut(logger *logging.Logger, sessionID string, leftOut []filterLeftOut, from string) {
	if logger == nil {
		return
	}
	for _, left := range leftOut {
		logger.Warn(filterLeftOutLine, leftOutAttrs(sessionID, left, from)...)
	}
}

// leftOutAttrs is the attributes of filterLeftOutLine for left, a topic of sessionID's row, left
// out by the path from.
func leftOutAttrs(sessionID string, left filterLeftOut, from string) []slog.Attr {
	attrs := []slog.Attr{slog.String("session_id", sessionID), slog.String("topic", left.topic), slog.String("kind", left.kind()), slog.String("from", from)}
	if left.merged != "" {
		attrs = append(attrs, slog.String("merged", left.merged))
	}
	return attrs
}

// fanoutLeftOutLogWindow is how often the durable path logs filterLeftOutLine for one session and
// one left-out topic of its row (skipLeftOutInterest): once per ten minutes. A live session's row
// holds such a topic only as an earlier build stored it, and the session's next registration, at
// its next heartbeat (90 s by default), takes the topic out, so each such row is named once.
//
// A departed session's row still matches on its machine until the interest reaper stops or
// deletes it (store.Registry.Reap, a pass every 5 minutes), which it does once the later of the
// row's last write and the session's last heartbeat is older than store.InterestReapAllowance,
// 15 minutes, and the session reads not live (sessionMayBeLive). That gives two cases. Where the
// session bucket has a 5-minute maximum age (WithSessionMaxAge), the session's record lapses 5
// minutes after its last registration, it then reads not live, and the row stops matching 15 to
// 20 minutes after its last heartbeat: one listener names it at most twice. Where the deployment
// sets a maximum age past the gone horizon (WithSessionMaxAge), the record stands and notGone
// holds the session live until session.GoneHorizon, an hour after its last registration: the row
// stops matching 60 to 65 minutes after it, and one listener names it at most seven times. In
// either case a busy topic costs at most six lines an hour for one session and topic, where a
// line per message would flood the log, and every such row is named at least once.
const fanoutLeftOutLogWindow = 10 * time.Minute

// registrationLeftOutLogWindow is how often a registration logs filterLeftOutLine for one session
// and one topic it leaves out (subscribeHandler): once an hour. A plugin sends every topic it
// follows again on each heartbeat (SESSION_HEARTBEAT_MS, 90 s), so a followed topic of the fourth
// or fifth kind would log a line every 90 s for as long as the session runs; and no heartbeat
// path reads the answer's warnings (pi-envoy's subscribe tool alone shows them, when a caller
// names a topic by hand), so the line tells the operator and the answer tells nobody more by
// being repeated. Each registration answered 200 names the topic in its warnings, and one answered
// a 503 names none (subscribeHandler).
const registrationLeftOutLogWindow = time.Hour

// leftOutLogPruneAt is the size at which a limiter drops the entries older than its window, which
// allow no longer reads, so its memory follows the pairs logged in the last window and not every
// pair logged since the listener started.
const leftOutLogPruneAt = 1024

// leftOutLogLimiter remembers when a path last logged each session and left-out topic, and lets
// it log one again once window has passed.
type leftOutLogLimiter struct {
	window time.Duration
	mu     sync.Mutex
	last   map[[2]string]time.Time
	// now is the limiter's clock, time.Now when nil; a test sets it, with a fresh last, through
	// isolate, under mu, since the handlers that log read both as they run.
	now func() time.Time
}

// allow reports whether sessionID's topic may be logged now, and records now when it may: it may
// when that session and topic were not logged within the limiter's window.
func (l *leftOutLogLimiter) allow(sessionID, topic string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.now != nil {
		now = l.now()
	}
	key := [2]string{sessionID, topic}
	if at, logged := l.last[key]; logged && now.Sub(at) < l.window {
		return false
	}
	if l.last == nil {
		l.last = make(map[[2]string]time.Time)
	}
	if len(l.last) >= leftOutLogPruneAt {
		for pair, at := range l.last {
			if now.Sub(at) >= l.window {
				delete(l.last, pair)
			}
		}
	}
	l.last[key] = now
	return true
}

// isolate gives the limiter the clock now and a memory of its own, with nothing logged yet, and
// returns the func that puts back the clock and the memory it had. A test isolates the limiter it
// reads, so a run sees none of the entries an earlier run or another test stored, whose times its
// moved clock would otherwise read as inside the window.
func (l *leftOutLogLimiter) isolate(now func() time.Time) (restore func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	previousNow, previousLast := l.now, l.last
	l.now, l.last = now, nil
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.now, l.last = previousNow, previousLast
	}
}

// fanoutLeftOutLogs is the one limiter of this process's durable path, and registrationLeftOutLogs
// the one of its registrations: every handler built from any configuration shares them, as they
// share the stream and the buckets they read.
var (
	fanoutLeftOutLogs       = leftOutLogLimiter{window: fanoutLeftOutLogWindow}
	registrationLeftOutLogs = leftOutLogLimiter{window: registrationLeftOutLogWindow}
)

// logFilterLeftOutLimited is logFilterLeftOut for the topics limiter lets through
// (leftOutLogLimiter.allow).
func logFilterLeftOutLimited(logger *logging.Logger, limiter *leftOutLogLimiter, sessionID string, leftOut []filterLeftOut, from string) {
	if logger == nil {
		return
	}
	for _, left := range leftOut {
		if limiter.allow(sessionID, left.topic) {
			logger.Warn(filterLeftOutLine, leftOutAttrs(sessionID, left, from)...)
		}
	}
}

// skipLeftOutInterest reports whether the stored message on subject is one interest's session is
// no recipient of: interest's row matches subject only through topics the session's consumer
// filter leaves out by its fourth or fifth kind (carriedFor), which a row an earlier build stored
// can hold until the session's next registration takes them out. Its consumer does not carry the
// message, so the durable path must not take it for a session whose consumer relays it; it skips
// the session, and says so: for each such topic of the row that matches subject, it logs
// filterLeftOutLine from fanout with the subject, at most once per session and topic within
// fanoutLeftOutLogWindow (fanoutLeftOutLogs). Both places the durable path judges an interest
// call it: durableNeedsDelivery, which acknowledges a message every matching session's consumer
// holds before decoding it, and fanoutDelivery. The row's left-out topics come from the cache the
// publish count shares (filterLeftOuts), so a busy topic reduces each such row once.
func skipLeftOutInterest(logger *logging.Logger, interest store.Interest, subject string) bool {
	if carriedFor(interest.SessionID, interest.Topics, subject) {
		return false
	}
	leftOut := filterLeftOuts.of(interest.SessionID, interest.Topics)
	for _, left := range leftOut {
		if !slices.ContainsFunc(contracts.TopicForms(left.topic), func(form string) bool { return bus.SubjectContains(form, subject) }) {
			continue
		}
		if logger != nil && fanoutLeftOutLogs.allow(interest.SessionID, left.topic) {
			logger.Warn(filterLeftOutLine, append(leftOutAttrs(interest.SessionID, left, leftOutByFanout), slog.String("subject", subject))...)
		}
	}
	return true
}

// filterTakes reports whether sessionFilter keeps topic on its own (bus.CanFilterOn): a filter
// subject the server takes (bus.CheckFilterSubject), no role lane or exception lane of one
// (bus.RoleLane), and a topic that begins with the literal bus.NotificationTopicPrefix, whether or
// not a stream subject captures it yet. What the deployed stream captures plays no part: the
// filter holds a stored topic whatever the stream captures now (sessionConsumerFilter). It leaves
// out the two kinds that turn on more than the topic: a wildcard reaching a private stream
// subject, which the row's rule leaves out with the controller roles the session holds
// (store.LaneHolders.Keeps), and a wildcard that fed a merge reaching another session's subjects,
// which only the whole row tells (sessionFilter, carriedFor).
func filterTakes(topic string) bool {
	return bus.CanFilterOn(topic)
}

// storedRowFilter is the filter of sessionID's consumer built from topics, its interest row as
// read from registry: sessionConsumerFilter of the topics the row's rule keeps
// (store.LaneHolders.Keeps), so it leaves out each topic reaching a private stream subject that is
// not the session's own (another session's inbox, a failed-delivery lane, a controller notice lane
// whose role the session does not hold, a wildcard reaching one) as well as each kind
// sessionConsumerFilter leaves out. It counts each topic of the filter that is in the old form of
// its name (store.Registry.CountStoredLegacyTopics): a stored row read into a filter is a reader
// of the old form for as long as the row holds one. Every read of a stored row into a filter comes
// through here (registeredTarget, storedFilterStep, sessionRelays.storedFilter); a registration's
// own plan does not, since the subscribe route judged its topics and counted their old forms as it
// took them (store.MergedTopics). A row is a record any writer of the bucket can store, so the
// rule a registration applies is applied to what is read here again: a row under the session's own
// key that names another session's inbox would otherwise put that session's messages in this
// session's consumer at its next restart. The claims of the controller roles whose lanes the row
// names are read from the role bucket stream's leader within ctx (store.Registry.ReadLaneHolders),
// and an error is returned for a read that did not answer or failed: the caller builds no filter
// then. A topic the filter leaves out by its fourth or fifth kind is one a registration of this
// build keeps out of the row (planWithoutLeftOut), so the row that holds one is an earlier build's
// or another writer's, and each is logged (filterLeftOutLine, from stored_row) until the session's
// next registration takes it out of the row and names it. A nil m, which only a test calls it on,
// logs nothing. It asks nothing of the deployed stream's subjects (sessionConsumerFilter).
func (m *sessionDelivery) storedRowFilter(ctx context.Context, registry *store.Registry, sessionID string, topics []string) ([]string, error) {
	holders, err := registry.ReadLaneHolders(ctx, topics)
	if err != nil {
		return nil, fmt.Errorf("decide whether %s holds a controller notice lane: %w", sessionID, err)
	}
	kept := slices.DeleteFunc(slices.Clone(topics), func(topic string) bool { return !holders.Keeps(sessionID, topic) })
	filter, leftOut := sessionFilter(sessionID, kept)
	if m != nil {
		logFilterLeftOut(m.logger, sessionID, leftOut, leftOutOfStoredRow)
	}
	registry.CountStoredLegacyTopics(sessionID, filter)
	return filter, nil
}
