package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

const deliveryModeConsumer = "consumer"

const (
	consumerPluginPackage        = "@sjawhar/pi-envoy"
	consumerPluginMinimumVersion = "14.1.0"
)

const sessionConsumerCallTimeout = bus.SessionConsumerCallTimeout

// noGrantBackoff is how long, after a consumer call the server refused for want of a grant, every
// registration that asks for a consumer is refused no_grant without a call to the server; the next
// registration after it probes again. The backoff survives the refusal it once spared a session:
// without it a hub whose grant predates session consumers would have every heartbeat of every
// session call the server, and log a permissions violation there and here, for an answer this
// listener already knows.
const noGrantBackoff = 10 * time.Minute

const sessionConsumerDrain = 2 * time.Second

type deliveryRefusal struct {
	status     int
	Error      string
	Reason     refusal.Cause
	filtered   bool
	unanswered error
}

type sessionDeliveryOutcome struct {
	answer            *listenerwire.DeliveryAnswer
	epoch             string
	consumerStart     uint64
	consumerCreatedAt time.Time
	stay              uint64
	ackFloor          uint64
	heard             uint64
	streamFirst       uint64
	streamLast        uint64
	floor             relayConsumerFloor
	// toldResume is the registration's resume point whose gap this answer tells: its next sequence
	// is below the stream's first, and the session's entry records no telling of it
	// (consumerFor). The entry the registration writes records it (session.SessionEntry.ToldResumeGap),
	// so the next registration with the same point is told no gap from it. nil for an answer that
	// tells no resume point's gap.
	toldResume *session.ToldResumePoint
	creating   bool
	createLate bool
	made       bool
	wasStopped bool
	pastEnd    bool
	warnings   []string
	look       *consumerLook
}

func (o sessionDeliveryOutcome) relayed() bool {
	return o.answer != nil && o.answer.Mode == deliveryModeConsumer
}

type sessionRelay interface {
	registered(sessionID string, epochChanged bool, heard uint64, floor relayConsumerFloor)
	recordDirectSendOrigin(attempt bus.DirectSendAttempt, publication bus.DirectSendPublication) <-chan struct{}
	pathChanged(sessionID string)
	cameBack(sessionID string, changed bool)
}

type sessionDelivery struct {
	consumers              *bus.SessionConsumers
	paths                  *sessionpath.Records
	sessions               *session.SessionRegistry
	handedOver             sessionWork
	returned               sessionWork
	checkCounters          productionCheckCounters
	rewrites               *sessionRewrites
	registrations          registrationMemory
	registrationWatch      sync.Once
	stream                 *bus.Client
	logger                 *logging.Logger
	relay                  sessionRelay
	admissions             edgeAdmissions
	consumerCounts         *sessionConsumerCounts
	outcomes               *deliveryOutcomes
	gaps                   *gapNotices
	moves                  *relayMoveMarks
	looks                  *consumerLooks
	heldStream             atomic.Pointer[heldStreamFront]
	registrationsUnderWay  *relayRegistrations
	marks                  atomic.Uint64
	now                    func() time.Time
	clock                  clock.Clock
	beforeRegister         func()
	afterRegisterFilter    func()
	beforeRepairPlan       func()
	afterRepairPlan        func()
	beforeAnswer           func()
	afterStoredRowRead     func()
	afterFilterUpdate      func()
	beforeConsumerDelete   func(sessionID string)
	beforeDeleteRepair     func(sessionID string)
	afterDeleteRepairFence func(sessionID string)
	afterLand              func(sessionID string)
	relayPublish           func(ctx context.Context, msg *nats.Msg) error
	registrationCallBudget time.Duration
	interestRowHeld        *metrics.Counter
	rowsHeld               interestRowsHeld
	registrationLocks      sessionLocks
	// locks keeps the consumer calls made for one session one at a time: a registration's create or
	// filter update, an unsubscribe's filter update, the relay's restart at the ack floor, which
	// updates the consumer or deletes it and creates it again, and the one delete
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
	// a registration's create or the relay's retry, creates it there, or at an earlier start that the
	// registration asks for (bus.SessionConsumers.RestartAtFloor), so in this process no restart
	// loses the session's position. A registration's hold runs on past its consumer call, until the
	// session's entry is written (register, deleteConsumer), so a delete of this listener's, which reads that
	// entry from the leader of the bucket's stream, can read the bucket neither before that
	// write nor after the entry it reads was replaced. The lock and the
	// pending start are this listener's alone: a second
	// listener (a rolling deploy's other task, or the one a session re-registers through) can still
	// create the consumer in that window at the session's resume point, or at what the stream holds
	// for the session, or run its own restart's calls between this one's, and across two tasks the
	// delete's own read of the bucket narrows that window rather than closing it. A restart closes it
	// from both sides: it creates the consumer no later than a registration made meanwhile was
	// promised (owedSince), and that registration's repair makes a consumer that starts later again
	// (repairRegistered).
	locks           sessionLocks
	deleteMu        sync.Mutex
	deletes         inflight
	deletesOff      bool
	failed          failedDeletes
	noConsumerGrant bool
	grantMu         sync.Mutex
	noGrantUntil    time.Time
	noGrantLogged   bool
	grantedAt       time.Time
	grantProbe      chan struct{}
	// createsMu protects consumer creates that outlive the session lock, and the
	// failures that the next registration warns of.
	createsMu      sync.Mutex
	creates        map[string]*consumerCreate
	createFailures map[string]createFailure
}

func (d *listenerDeps) admitHeld(r *http.Request, sessionID string) (ended func()) {
	projects, held := heldProjects(r)
	if !held || d.consumers == nil {
		return func() {}
	}
	registered := d.consumers.admissions.admitUnstored(sessionID, projects)
	return func() {
		registered()
		if d.consumers.admissions.admitClaimedMeanwhile(sessionID, func(projects []string) (uint64, bool) { return d.storedWith(sessionID, projects) }) {
			d.consumers.resumeHeld(r, sessionID)
		}
	}
}

func (d *listenerDeps) withdrawHeld(r *http.Request, sessionID string) {
	if _, held := heldProjects(r); held && d.consumers != nil {
		d.consumers.admissions.withdrawUnstored(sessionID)
	}
}

func (d *listenerDeps) admitStored(r *http.Request, sessionID string) {
	if projects, revision, stored := d.storedAsHeld(r, sessionID); stored {
		d.consumers.admissions.admitAt(sessionID, projects, revision)
	}
}

func (d *listenerDeps) admitClaimant(r *http.Request, sessionID string, landed bool) {
	if projects, revision, stored := d.storedAsHeld(r, sessionID); stored {
		d.consumers.admissions.admitClaim(sessionID, projects, revision, landed)
	}
}

func (d *listenerDeps) storedAsHeld(r *http.Request, sessionID string) (projects []string, revision uint64, stored bool) {
	projects, held := heldProjects(r)
	if !held || d.consumers == nil {
		return nil, 0, false
	}
	revision, stored = d.storedWith(sessionID, projects)
	return projects, revision, stored
}

func (d *listenerDeps) storedWith(sessionID string, projects []string) (revision uint64, stored bool) {
	entry, revision, found := d.sessions.CachedWithRevision(sessionID)
	return revision, found && sameProjects(entry.TokenProjects().Received(), projects)
}

func (d *sessionDelivery) resumeHeld(r *http.Request, sessionID string) {
	if d == nil || d.relay == nil {
		return
	}
	if _, held := heldProjects(r); held {
		d.relay.registered(sessionID, false, d.mark(), relayConsumerFloor{})
	}
}

var sessionAckWaitBuild string

var listenerSessionAckWait = listenerBuildDuration("sessionAckWaitBuild", sessionAckWaitBuild, 0)

var sessionPullStallBuild string

var listenerSessionPullStall = listenerBuildDuration("sessionPullStallBuild", sessionPullStallBuild, 0)

func connectSessionDelivery(urls []string, inactiveThreshold time.Duration, stream *bus.Client, logger *logging.Logger, options ...bus.ConnectOption) (*sessionDelivery, error) {
	consumers, err := bus.ConnectSessionConsumers(urls, inactiveThreshold, logger.Slog(), options...)
	if err != nil {
		return nil, err
	}
	if listenerSessionAckWait > 0 {
		consumers.SetAckWait(listenerSessionAckWait)
	}
	if listenerSessionPullStall > 0 {
		consumers.SetPullStall(listenerSessionPullStall)
	}
	if stream != nil {
		stream.ReadSessionConsumersThrough(consumers)
	}
	consumers.SetNarrowed(func(sessionID string, dropped []string, confirmed bool) {
		attrs := []slog.Attr{slog.String("session_id", sessionID), slog.Any("topics", dropped),
			slog.String("from", leftOutByNarrowing)}
		if !confirmed {
			attrs = append(attrs, slog.Bool("delete_confirmed", false))
		}
		logger.Warn(filterLeftOutLine, attrs...)
	})
	logger.Info("session consumer inactive threshold resolved; the server removes a session consumer this long after its last pull, which stands above the sweep's own bound",
		slog.String("inactive_threshold", inactiveThreshold.String()))
	return &sessionDelivery{consumers: consumers, stream: stream, logger: logger, now: time.Now, grantProbe: make(chan struct{}, 1)}, nil
}

func (m *sessionDelivery) close() {
	if m != nil && m.consumers != nil {
		m.consumers.Close()
	}
}

func (m *sessionDelivery) clk() clock.Clock {
	if m == nil || m.clock == nil {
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
// judged by the call that writes them (bus.SessionConsumers.EnsureNoLater sends nothing where the
// live consumer is already what the row asks for), so this listener holds no second judgement of them
// and reads no consumer configuration of its own. floor is what this registration's own
// consumer call read (bus.SessionConsumerStart), the last floor anyone read of the consumer, and
// it holds the start of a create as it does for the delete's repair. The consumer that the record
// names keeps its own position, so what a repair of it changes is the filter. A consumer that starts
// later than the record's start is another call's, such as a relay's restart on another listener,
// and is made again (bus.SessionConsumers.EnsureNoLater).
//
// ctx bounds the repair: it carries the registration's deadline and not its client's cancel
// (registerPass), so the repair ends inside the registration's budget (registrationBudgetOr), but
// for that budget's two gaps (subscribeHandler): each read of the connection's state made once ctx
// has ended can add up to 100 ms (bus.ConnLockWait), and a send or subscribe that meets a handshake
// begun just after its read waits for that attempt. The registration's answer waits for the repair.
//
// In the fixed naming mode, where a consumer is created again under the name it was deleted
// under, one gap stays open. nats-server v2.15.1 can refuse the create of a one-copy consumer that
// the delete of a same-name consumer just preceded, with code 500 and err_code 10012: a late state
// write of the deleted consumer's flusher renames away the o.dat.tmp that the create wrote
// (testnats.AwaitConsumerStored). The same race can also let the create succeed with the old
// consumer's state. repairRegistered, which this call and deleteConsumer both run, does not retry
// that create. The registration is answered 200 whatever the repair did. The session's relay
// pauses until the session's next heartbeat creates the consumer again, which comes within one
// heartbeat interval (contracts.SessionHeartbeat, 90 s, unless the client's ENVOY_HEARTBEAT_MS
// sets another). The registration's own create, sent before this call (sendCreate), can meet the
// same race and is not retried either: its caller is answered 503 consumer_error before the row or
// the entry is written, or, where NATS refuses the create only after consumerCreateGrace, 200 with
// its start, which the session's record then promises (promisedStart). The fresh naming mode creates
// each consumer under a new name, so it never meets the race.
//
// unlock is the release of the session's lock the registration holds. A repair whose read or call
// lost its connection (bus.ErrRequestLostWithConnection) is made again once the connection is
// back, inside ctx, with that lock released while it waits and taken again after it
// (relockAfterReconnect); unlock is left holding whatever release the caller makes on its way out.
func (m *sessionDelivery) confirmRegistered(ctx context.Context, d *listenerDeps, sessionID string, floor repairFloor, unlock *func()) repairResult {
	if m == nil || m.consumers == nil {
		return repairResult{}
	}
	for {
		repair := m.repairRegistered(ctx, d, sessionID, floor, repairAfterRegistration)
		if repair.created && !repair.gone {
			if m.bindingHeld() {
				m.relay.registered(sessionID, false, m.mark(), relayConsumerFloor{})
			}
			m.rewriteAfterCreate(ctx, d, sessionID)
		}
		if !m.relockAfterReconnect(ctx, sessionID, unlock, repair.lost) {
			return repair
		}
	}
}

func (m *sessionDelivery) noteLostTopics(ctx context.Context, sessionID string, steps []bus.SessionConsumerStep, held, follows []string) {
	for _, step := range steps {
		lost := step.LostTopics(held, follows)
		if len(lost) == 0 || !m.mayHavePassed(ctx, step, lost) {
			continue
		}
		m.logger.Warn("a session's consumer had stopped following topics of its interest row; the session is told that messages may be missing",
			slog.String("session_id", sessionID), slog.Any("topics", lost))
		m.gaps.oweTopicGap(sessionID)
		m.registrations.mark(sessionID)
		return
	}
}

func (m *sessionDelivery) followedBefore(ctx context.Context, d *listenerDeps, sessionID string, steps []bus.SessionConsumerStep, planned, follows []string) []string {
	if !slices.ContainsFunc(steps, func(step bus.SessionConsumerStep) bool {
		return slices.ContainsFunc(step.LostTopics(follows, follows), func(topic string) bool { return !slices.Contains(planned, topic) })
	}) {
		return planned
	}
	row, err := d.registry.ReadInterestFromLeader(ctx, sessionID)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return follows
	}
	return sessionConsumerFilter(sessionID, row.Topics)
}

func (m *sessionDelivery) mayHavePassed(ctx context.Context, found bus.SessionConsumerStep, topics []string) bool {
	if found.Passed {
		return true
	}
	if _, stored, err := m.stream.FirstStoredAfter(ctx, found.StartSeq-1, bus.SessionConsumerFilters(nil, topics)); err != nil || stored {
		return true
	}
	_, firstSeq, err := m.consumers.StreamIDAndFirstSequence(ctx)
	return err != nil || firstSeq > found.StartSeq
}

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

func (m *sessionDelivery) registrationCallBudgetOr() time.Duration {
	if m.registrationCallBudget == 0 {
		return sendRequestBound(sessionConsumerCallTimeout)
	}
	return m.registrationCallBudget
}

func (m *sessionDelivery) createBound() time.Duration {
	return max(sessionConsumerCallTimeout, m.registrationCallBudgetOr())
}

const (
	repairAfterRegistration = "registration"
	repairAfterDelete       = "delete"
	repairAfterCreate       = "create"
)

// repairRegistered makes sessionID's consumer what the bucket's newest record and interest row
// ask for (registeredTarget): one consumer call creates it where it is gone, makes it again where
// another call's consumer starts later than the record's start, sets its filter where the live one
// is not what the row builds, and sends nothing where it is already that, which is every repair of
// a session nothing raced (bus.SessionConsumers.EnsureNoLater, whose answer says which of these it
// did). after names what this repair follows, for the log. It also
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
// this returns (deleteConsumer), so it asks for none at a fence end left unconfirmed either.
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
func (m *sessionDelivery) repairRegistered(ctx context.Context, d *listenerDeps, sessionID string, floor repairFloor, after string) repairResult {
	var result repairResult
	var lost error
	askAfterDelete := func() {
		if after == repairAfterDelete {
			m.rewrites.ask(sessionID)
		}
	}
	result.err = fenceFilterWrite(ctx, m.logger, d.registry, sessionID, after, nil, func() (uint64, filterWriteOutcome) {
		if m.beforeRepairPlan != nil {
			m.beforeRepairPlan()
		}
		want, found, err := m.registeredTarget(ctx, d, sessionID, floor, after)
		lost = cmp.Or(lost, err)
		result.confirmed = false
		result.revision = want.revision
		switch found {
		case registeredRecordGone:
			m.registrations.mark(sessionID)
			askAfterDelete()
			result.gone = true
			return 0, filterWriteSessionGone
		case registeredNoConsumerDelivery:
			return 0, filterWriteSettled
		case registeredHeld:
			return 0, filterWriteHeld
		case registeredReadFailed:
			m.registrations.mark(sessionID)
			askAfterDelete()
			return 0, filterWriteNotMade
		}
		if m.afterRepairPlan != nil {
			m.afterRepairPlan()
		}
		var start bus.SessionConsumerStart
		if want.noPlace {
			start, err = m.consumers.EnsurePlaced(ctx, sessionID, want.filter)
		} else {
			start, err = m.consumers.EnsureNoLater(ctx, sessionID, want.filter, want.start)
		}
		look := consumerLook{by: lookRepair, steps: start.Steps, start: start}
		if after == repairAfterDelete {
			look.by = lookRepairAfterDelete
		}
		m.looks.look(sessionID, look)
		m.noteLostTopics(ctx, sessionID, start.Steps, want.filter, want.filter)
		result.confirmed = err == nil
		result.created = result.created || start.Created
		switch {
		case err != nil:
			m.registrations.mark(sessionID)
			askAfterDelete()
			m.logger.Warn("listener could not repair the consumer of a session the bucket holds a record for",
				slog.String("session_id", sessionID), slog.String("after", after), slog.Any("filter", want.filter),
				slog.Uint64("consumer_start", want.start), slog.String("error", err.Error()))
			if consumerCallAnswered(err) {
				return 0, filterWriteNotMade
			}
			lost = cmp.Or(lost, lostConnection(err))
		case start.Created:
			m.registrations.mark(sessionID)
			m.logger.Warn("listener created the consumer of a session the bucket holds a record for again",
				slog.String("session_id", sessionID), slog.String("after", after), slog.Any("filter", want.filter),
				slog.Uint64("consumer_start", want.start), slog.Uint64("ack_floor", floor.seq))
			m.consumerCounts.clear(sessionID)
		case start.Updated:
			m.logger.Warn("listener set the filter of the consumer of a session to the topics the bucket holds for it",
				slog.String("session_id", sessionID), slog.String("after", after), slog.Any("filter", want.filter))
		default:
			return 0, filterWriteSettled
		}
		return want.revision, filterWriteLanded
	})
	switch {
	case !filterLeftUnconfirmed(result.err):
	case after == repairAfterDelete && result.created:
		m.registrations.mark(sessionID)
	default:
		m.filterUnconfirmed(sessionID)
	}
	result.lost = cmp.Or(lost, lostConnection(result.err))
	return result
}

type repairResult struct {
	revision  uint64
	confirmed bool
	created   bool
	gone      bool
	err       error
	lost      error
}

type repairFloor struct {
	seq     uint64
	created time.Time
}

type registeredConsumer struct {
	filter   []string
	start    uint64
	revision uint64
	noPlace  bool
}

type registeredFinding int

const (
	registeredTargetBuilt registeredFinding = iota
	registeredRecordGone
	registeredNoConsumerDelivery
	registeredHeld
	registeredReadFailed
)

// registeredTarget reads sessionID's record and interest row from the bucket and builds what they
// ask of its consumer. It answers what it found (registeredFinding): the target, built from a
// record that records consumer delivery and the row read beside it; a bucket that holds no record
// of the session; a record that records no consumer delivery and so names no consumer to repair; a
// row missing while the session is not gone, which the read held; or, as registeredReadFailed, a
// session that is not known to be on the path this listener serves, or a read that did not answer,
// after which the bucket's ask is unknown. The caller leaves the consumer as it is for each finding
// that builds no target, and tells them apart in what it leaves the fence driving it
// (repairRegistered).
//
// A record the bucket does not hold is session.SessionRegistry.RefreshFromLeader's nats.ErrKeyNotFound,
// which is also its answer for a delete or purge marker, for a record past its TTL and for a
// value this build cannot decode; every other failure of that read is a read that did not
// answer, ctx's end among them.
//
// Both reads are of the bucket and not of the cache (session.SessionRegistry.RefreshFromLeader,
// store.Registry.RefreshAt), since the watch that fills the cache may not have delivered the
// registration this repair answers for yet, and a cache that has not is exactly the reader that
// would leave the session with no consumer, or with one filtered on topics a registration has
// replaced: a topic it was answered 200 for would be left out, and the session would receive
// nothing on it until its next heartbeat. The row read answers the revision it read at, which the
// write built from it is fenced on (fenceFilterWrite), since the bucket orders the writers this
// listener's lock does not.
//
// The record is read at the bucket's leader, since it decides the start: a copy behind the leader
// can answer the record of an earlier registration, whose later start would skip messages that the
// newest registration asked for again. The interest row's read is a direct get, whose limit
// bus.KeyValue.Get states: with ENVOY_NATS_REPLICAS above 1 a copy one write behind the bucket's
// leader answers the row that the registration this repair answers for replaced, and the consumer
// is filtered on the older row's topics. The session's next heartbeat registers again, writing both
// and asking for the consumer its own answer promises, so the cost is the messages published until
// that heartbeat.
//
// The start is the later of the start the record names (session.SessionEntry.ConsumerStart) and
// the sequence after floor, which the caller read of the consumer that is gone: the
// record's start is the sequence that registration's own answer promised the session, so nothing
// the answer named is skipped, and the floor is what the session has acked since, so nothing it
// has acked is offered again. The floor counts only where the record names the creation time of the
// consumer it was read from (session.SessionEntry.ConsumerOrder): a session whose record names
// another consumer may have asked for what lies between its start and the floor again. So a floor
// read from no consumer never counts, nor does any floor where the record names no creation time,
// and the start is then the record's own, which offers the session again what it has acked since. A
// record naming no start leaves the start to the consumer call, which then creates the consumer at
// the first message the stream holds for the session (bus.SessionConsumers.EnsureNoLater). The start
// this passes is a caller's start to that call, so a create lowers it to the floor the session's
// resume record holds plus one when that is lower and that resume record names the stream's
// identity, or without such a record to the oldest stored message that the session is owed, and
// clamps a start past the sequence after the stream's last to the stream's first
// sequence, so a start an earlier build or a restored stream left on the session's entry past
// the stream's end creates no consumer past it.
//
// A read that failed is logged rather than returned as a finding: the caller's answer does not
// change, and the session's next registration confirms the consumer again. Its error comes back
// beside the finding when its connection was lost (bus.ErrRequestLostWithConnection), for the
// caller that makes the repair again on the new connection (repairRegistered), and nil otherwise.
// The line names the session, which is what an operator reading a pause in its delivery has to go
// on. A record the bucket does not hold and one that records no consumer delivery are the bucket's
// answers and no failure, so neither is logged here. An interest row missing while the session is
// not gone holds the repair as registeredHeld, logged by holdForMissingRow as a repair after
// after: a target built from it would filter the consumer on the agent subject alone, or create it
// so.
func (m *sessionDelivery) registeredTarget(ctx context.Context, d *listenerDeps, sessionID string, floor repairFloor, after string) (registeredConsumer, registeredFinding, error) {
	side := m.askSide(ctx, sessionID, nil)
	if side.Side != sessionpath.Old {
		return registeredConsumer{}, registeredReadFailed, nil
	}
	entry, err := d.sessions.RefreshFromLeader(ctx, sessionID)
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
	if err := m.takeReturn(ctx, d, sessionID, side.Back.Stay); err != nil {
		m.logger.Warn("listener could not take the topics of a session that came back from the record of its moves",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return registeredConsumer{}, registeredReadFailed, lostConnection(err)
	}
	topics, revision, read, err := m.readRebuildRow(ctx, d.registry, d.sessions, sessionID, repairWriter(after), false)
	switch {
	case err != nil:
		m.logger.Warn("listener could not read the topics of a session whose consumer it is repairing",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return registeredConsumer{}, registeredReadFailed, lostConnection(err)
	case read == rebuildSessionGone:
		return registeredConsumer{}, registeredRecordGone, nil
	case read == rebuildHeld:
		return registeredConsumer{}, registeredHeld, nil
	}
	entry = m.ofStay(sessionID, entry)
	start := entry.ConsumerStart
	order, named := entry.ConsumerOrder(floor.created)
	floorCounts := named && order == 0
	switch {
	case floorCounts && side.NoPlace:
		start = floor.seq + 1
	case floorCounts:
		start = max(start, floor.seq+1)
	}
	filter, err := m.storedRowFilter(ctx, d.registry, sessionID, topics)
	if err != nil {
		m.logger.Warn("listener could not judge the topics of a session whose consumer it is repairing",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return registeredConsumer{}, registeredReadFailed, lostConnection(err)
	}
	return registeredConsumer{filter: filter, start: start, revision: revision, noPlace: side.NoPlace && !floorCounts}, registeredTargetBuilt, nil
}

func (m *sessionDelivery) mark() uint64 { return m.marks.Add(1) }

func (m *sessionDelivery) publishRelayFrame(ctx context.Context, msg *nats.Msg, bound bus.ConsumerBound) error {
	if m.relayPublish != nil {
		return m.relayPublish(ctx, msg)
	}
	return m.consumers.Publish(ctx, msg, bound)
}

func (m *sessionDelivery) drain(ctx context.Context) {
	if m == nil || m.consumers == nil {
		return
	}
	defer m.looks.forgetAll()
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

func (m *sessionDelivery) register(ctx context.Context, d *listenerDeps, body listenerwire.SubscribeRequest, plan store.InterestPlan, told *session.ToldResumePoint, asked sessionAsked) (sessionDeliveryOutcome, *deliveryRefusal, func()) {
	if m != nil && m.beforeRegister != nil {
		m.beforeRegister()
	}
	outcome, refusal, unlock := m.consumerFor(ctx, d, body, plan, told, asked)
	if refusal == nil && m != nil && m.afterRegisterFilter != nil {
		m.afterRegisterFilter()
	}
	return outcome, refusal, unlock
}

func noUnlock() {}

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

func noConsumerRemedy(body listenerwire.SubscribeRequest) string {
	named := clientNamed(body)
	if body.Plugin == consumerPluginPackage {
		return "update " + consumerPluginPackage + " to " + consumerPluginMinimumVersion +
			" or later, which this listener gives a consumer even when its registration asks for none (this registration came from " + named + ")"
	}
	return "update this client to a build that sends that field (this registration came from " + named +
		"); an Oh My Pi session needs " + consumerPluginPackage + " " + consumerPluginMinimumVersion + " or later"
}

func readsUnaskedRelay(body listenerwire.SubscribeRequest) bool {
	return body.Plugin == consumerPluginPackage && versionAtLeast(body.PluginVersion, consumerPluginMinimumVersion)
}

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
// listener can give none. While it is not known which path serves the session, it creates and updates
// nothing. A session whose last move left no place starts at the oldest message that the stream holds,
// whatever its resume point names (prepareFor). Else the consumer is created at the sequence after its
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
// first sequence. Otherwise it starts at the first message
// the stream holds on one of the session's own subjects, or at the stream's end if it holds none
// (bus.SessionConsumers.Ensure). Without that record, each of these starts, a resume point's
// included, is lowered to the oldest stored message that the session is owed
// (bus.SessionConsumers.SetOwed).
// A resume point of the stream's identity whose seq is above the stream's last sequence is
// answered gap: true wherever its consumer starts - clamped to the stream's first sequence
// (bus.SessionConsumerStart.Clamped), lowered to the resume record's floor, or where the consumer
// the call found stands - once the stream is known to have lost messages: its sequences went back
// under that point, so messages stored after it may be gone. An end of a stream of several copies
// can be an old one, so the seq is judged as a consumer's position is, from reads made after the
// consumer call returns, or, for a create sent on its own goroutine, after its start is fixed and
// before it is sent (resumeGap, bus.SessionConsumers.LostClientPosition). While nothing tells an old
// end from a loss, the answer reads no gap, and the start that a loss brings about tells it: a later
// registration's, or the relay's (sessionRelays.relayNATS). Such a read that fails refuses the
// registration. A seq at or below the stream's last sequence costs no later read and reads no gap of
// its own.
// A resume point with a non-empty stream_id other than the stream's is answered gap: true wherever
// its consumer starts: its seq counts another stream's messages. A consumer created below the
// stream's first sequence is answered gap: true too (bus.SessionConsumerStart.Gap): what it would
// have delivered from that start has aged out of the stream or been discarded. A consumer the call
// found keeps its own position, and its answer reads a gap only for a resume point of another
// stream or one that the stream lost, or where the consumer had lost a topic of the stored row
// (noteLostTopics). The exception is a consumer that starts later than the session asks for
// (owedBefore): a relay's restart can make one after the session's stop, and a create can land
// after the session asked for an earlier start than it has. So where the bucket holds no
// registration of the session, or one that was answered before it knew its consumer, the consumer
// is made again at the start that the session asks for. The start that such a registration was
// answered counts as asked for in each registration after it, until one knows its consumer
// (promisedStart). A session that asks for no start, and that the bucket holds no registration of,
// asks for the one after its resume record's floor (returnStart).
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
// A registration with no resume point is told only the gap the consumer call reports, which is
// none for a consumer that exists, and the gap that a lost topic leaves owed
// (gapNotices.owesTopicGap).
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
// (bus.SessionConsumers.PrepareAt), the create is sent on a goroutine of its own, and a create
// still in flight after the grace is answered with that start and its gap, and lands on its own
// bound (land). While it is in flight, a registration of the session makes no consumer call and
// answers with that same start, or with the earlier one that it asks for (startNoLater), and the
// gap that start and its own resume point give (resumeGap), so no second create is sent. A create
// that brought no answer is told the same way (startingAnswer), unless a look at the consumer finds
// one that starts early enough. The next registration recovers a failed create at the answered start
// (promisedStart), adopting a consumer that appeared meanwhile or creating it, and warns of the
// failure (createFailure). d is the listener's stores, which the landing's repair reads; nil, only a
// test's, waits for the create as the fresh naming mode does.
//
// Whether a start or a resume point below the stream's first sequence is a gap is for
// sessionRelays.frontGap to say, as it is for every other place that compares the two.
func (m *sessionDelivery) consumerFor(ctx context.Context, d *listenerDeps, body listenerwire.SubscribeRequest, plan store.InterestPlan, told *session.ToldResumePoint, asked sessionAsked) (result sessionDeliveryOutcome, refused *deliveryRefusal, release func()) {
	delivery := subscribeDelivery(body)
	if !delivery.Consumer && !readsUnaskedRelay(body) {
		return sessionDeliveryOutcome{}, &deliveryRefusal{
			status: http.StatusConflict,
			Error: fmt.Sprintf("%s asked for no session consumer: a session receives only what its own consumer holds, so register with delivery.consumer true; %s",
				body.SessionID, noConsumerRemedy(body)),
			Reason: refusal.NotRequested,
		}, noUnlock
	}
	if _, ok := bus.SessionConsumerName(body.SessionID); !ok {
		return sessionDeliveryOutcome{}, &deliveryRefusal{
			status: http.StatusConflict,
			Error: fmt.Sprintf("%q names no session consumer: a session id must be non-empty valid UTF-8 and contain no dots, wildcards (* or >), slashes, backslashes, whitespace, or control characters",
				body.SessionID),
			Reason: refusal.InvalidSessionID,
		}, noUnlock
	}
	if m == nil || m.consumers == nil {
		return sessionDeliveryOutcome{}, &deliveryRefusal{
			status: http.StatusServiceUnavailable,
			Error:  "this listener holds no session-consumer connection, so it can give " + body.SessionID + " no consumer",
			Reason: refusal.ConsumerError,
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
	gapFirst := firstSeq
	var back bus.SessionReturn
	defer func() {
		result.stay = back.Stay
		result.streamFirst = gapFirst
		result.streamLast = lastSeq
		result.wasStopped = plan.WasStopped
	}()
	relays := m.expiryRelays()
	var startSeq uint64
	var toldResume *session.ToldResumePoint
	epoch := delivery.Epoch
	resume := delivery.Resume
	if resume != nil && resume.Seq != nil && resume.StreamID == streamID {
		startSeq = *resume.Seq
		if startSeq < math.MaxUint64 {
			startSeq++
		}
		point := session.ToldResumePoint{StreamID: streamID, Seq: *resume.Seq}
		if relays.frontGap(body.SessionID, streamID, *resume.Seq, firstSeq, confirmedGap(body)) && !relays.frontTold(body, point, firstSeq, told) {
			toldResume = &point
		}
	}
	startGap := func(start bus.SessionConsumerStart) bus.SessionConsumerStart {
		start.Gap = start.Unplaced || start.Gap && relays.frontGap(body.SessionID, streamID, start.AckFloor, start.FirstSeq, confirmedGap(body))
		if start.Gap {
			gapFirst = max(gapFirst, start.FirstSeq)
		}
		return start
	}
	unlock, err := m.locks.lockWithin(ctx, body.SessionID)
	if err != nil {
		return sessionDeliveryOutcome{}, m.lockRefused(body.SessionID, err), noUnlock
	}
	back = m.returnOf(body.SessionID)
	promised, err := m.promisedStart(ctx, d, body.SessionID)
	if err != nil {
		return sessionDeliveryOutcome{}, m.refused(body.SessionID, lostWaitEnded(ctx, err)), unlock
	}
	if promised > 0 && (startSeq == 0 || promised < startSeq) {
		startSeq = promised
	}
	startSeq = back.NotBefore(streamID, startSeq)
	if _, creating := m.consumerCreating(body.SessionID); creating && startSeq == 0 {
		if startSeq, err = m.returnStart(ctx, d, body.SessionID, streamID); err != nil {
			return sessionDeliveryOutcome{}, m.refused(body.SessionID, lostWaitEnded(ctx, err)), unlock
		}
	}
	if start, creating := m.startInFlight(body.SessionID); creating {
		if refused := m.startsElsewhere(ctx, d, body.SessionID, plan.Topics, asked); refused != nil {
			return sessionDeliveryOutcome{}, refused, unlock
		}
		start = m.toldStart(body.SessionID, start, startSeq)
		gap, err := m.resumeGap(ctx, body.SessionID, resume, toldResume, streamID, lastSeq, startGap(start))
		if err != nil {
			return sessionDeliveryOutcome{}, m.refused(body.SessionID, err), unlock
		}
		return m.consumerAnswer(body.SessionID, streamID, epoch, start, gap, true, toldResume), nil, unlock
	}
	filter, held := sessionConsumerFilter(body.SessionID, plan.Topics), sessionConsumerFilter(body.SessionID, plan.Held)
	if m.consumers.CreateUnderWay(body.SessionID) {
		if refused := m.startsElsewhere(ctx, d, body.SessionID, plan.Topics, asked); refused != nil {
			return sessionDeliveryOutcome{}, refused, unlock
		}
		look, cancelLook := clock.WithShownTimeout(m.clk(), ctx, consumerCreateGrace)
		info, err := m.consumers.Info(look, body.SessionID)
		cancelLook()
		if consumerGrantRefused(err) {
			return sessionDeliveryOutcome{}, m.refused(body.SessionID, err), unlock
		}
		start, underWay := m.consumers.StartUnderWay(body.SessionID)
		start = m.toldStart(body.SessionID, start, startSeq)
		if underWay && (err != nil || startsLate(info.Config.OptStartSeq, start)) {
			gap, err := m.resumeGap(ctx, body.SessionID, resume, toldResume, streamID, lastSeq, startGap(start))
			if err != nil {
				return sessionDeliveryOutcome{}, m.refused(body.SessionID, err), unlock
			}
			return m.startingAnswer(body.SessionID, streamID, epoch, start, gap, toldResume), nil, unlock
		}
	}
	var start bus.SessionConsumerStart
	var create *bus.SessionConsumerCreate
	mayHaveWritten := false
	var look *consumerLook
	ensure := func() (err error) {
		var stands bool
		start, create, stands, err = m.prepareFor(ctx, d, body.SessionID, plan.Topics, filter, startSeq, promised > 0, plan.WasStopped, asked, back.Stay)
		look = &consumerLook{by: lookRegistration, steps: start.Steps}
		if err != nil || create != nil || start.Created || stands {
			return err
		}
		owed := asked.lastPass.owedOf(start, startSeq)
		if owed == 0 {
			owed, err = m.owedBefore(ctx, d, body.SessionID, streamID, start, startSeq)
		}
		if err == nil && owed > 0 {
			start, err = m.consumers.EnsureNoLater(ctx, body.SessionID, filter, owed)
			look.by, look.steps = lookRepair, append(look.steps, start.Steps...)
		}
		mayHaveWritten = mayHaveWritten || err != nil
		return err
	}
	prepare := func() error {
		err := ensure()
		locked := bus.WithLockHeld(ctx)
		m.noteLostTopics(locked, body.SessionID, look.steps, m.followedBefore(locked, d, body.SessionID, look.steps, held, filter), filter)
		if err != nil {
			m.unregistered(body.SessionID, look)
		}
		return err
	}
	if err := m.retryLeaderless(ctx, body.SessionID, func() error {
		err := prepare()
		for m.relockAfterReconnect(ctx, body.SessionID, &unlock, err) {
			err = prepare()
		}
		mayHaveWritten = mayHaveWritten || errors.Is(err, bus.ErrConsumerWriteUnconfirmed)
		return err
	}); err != nil {
		if refusal := asked.refusal(body.SessionID, err); refusal != nil {
			refusal.filtered = mayHaveWritten
			return sessionDeliveryOutcome{}, refusal, unlock
		}
		refusal := m.refused(body.SessionID, lostWaitEnded(ctx, err))
		refusal.filtered = mayHaveWritten || !consumerCallAnswered(err)
		return sessionDeliveryOutcome{}, refusal, unlock
	}
	answered := start
	if create == nil {
		m.granted()
		m.consumerCounts.clear(body.SessionID)
	} else if start, creating := m.startInFlight(body.SessionID); creating {
		start = m.toldStart(body.SessionID, start, startSeq)
		gap, err := m.resumeGap(ctx, body.SessionID, resume, toldResume, streamID, lastSeq, startGap(start))
		if err != nil {
			refusal := m.refused(body.SessionID, err)
			refusal.filtered = mayHaveWritten
			return sessionDeliveryOutcome{look: look}, refusal, unlock
		}
		return m.consumerAnswer(body.SessionID, streamID, epoch, start, gap, true, toldResume), nil, unlock
	} else {
		answered = create.Start
	}
	gap, err := m.resumeGap(ctx, body.SessionID, resume, toldResume, streamID, lastSeq, startGap(answered))
	if err != nil {
		refusal := m.refused(body.SessionID, err)
		refusal.filtered = create == nil || mayHaveWritten
		return sessionDeliveryOutcome{look: look}, refusal, unlock
	}
	failure, failed := m.forgetCreateFailure(body.SessionID)
	if promised > 0 {
		failure.start = min(failure.start, promised)
	}
	if create == nil {
		outcome := m.consumerAnswer(body.SessionID, streamID, epoch, start, gap, false, toldResume)
		outcome.look, look.start = look, start
		if !start.Created {
			outcome.floor = relayConsumerFloor{streamID: streamID, created: start.CreatedAt, ackFloor: start.AckFloor, delivered: start.PriorDelivered}
			if outcome.pastEnd = max(startSeq, start.AckFloor+1, start.PriorDelivered+1) > lastSeq+1; outcome.pastEnd {
				m.consumers.DoubtEnd(ctx, body.SessionID, start)
			}
		}
		if failed {
			outcome.warnings = append(outcome.warnings, failure.warning(body.SessionID))
		}
		return outcome, nil, unlock
	}
	outcome, refusal := m.sendCreate(ctx, d, body.SessionID, streamID, epoch, gap, toldResume, create, look.steps)
	if refusal != nil {
		if failed {
			m.keepCreateFailure(body.SessionID, failure)
		}
		return outcome, refusal, unlock
	}
	if failed {
		outcome.warnings = append(outcome.warnings, failure.warning(body.SessionID))
	}
	return outcome, nil, unlock
}

// The leader's copy of the record decides, since a later registration at another listener can have
// found the consumer that the cached one still promises.
func (m *sessionDelivery) promisedStart(ctx context.Context, d *listenerDeps, sessionID string) (uint64, error) {
	if d == nil {
		return 0, nil
	}
	if cached, _, found := d.sessions.CachedWithRevision(sessionID); !found || m.ofStay(sessionID, cached).PromisedStart() == 0 {
		return 0, nil
	}
	entry, err := d.sessions.RefreshFromLeader(ctx, sessionID)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0, nil
	}
	return m.ofStay(sessionID, entry).PromisedStart(), err
}

// returnStart is the start of a session that asks for none and has no consumer registration: the one
// after its resume record's floor, as a new consumer of it would get. A create that is under way, or
// that the server made after the session's stop, can start later. Where the session has such a
// registration the answer is 0, since that one's consumer keeps the session's place. The bucket's leader
// is asked, since the session's stop and its next registration can be at two listeners.
func (m *sessionDelivery) returnStart(ctx context.Context, d *listenerDeps, sessionID, streamID string) (uint64, error) {
	if d == nil {
		return 0, nil
	}
	entry, err := d.sessions.RefreshFromLeader(ctx, sessionID)
	if errors.Is(err, nats.ErrKeyNotFound) || err == nil && entry.Delivery != session.DeliveryConsumer {
		return m.consumers.RecordedStart(ctx, sessionID, streamID)
	}
	return 0, err
}

func (m *sessionDelivery) owedBefore(ctx context.Context, d *listenerDeps, sessionID, streamID string, found bus.SessionConsumerStart, asked uint64) (uint64, error) {
	if d == nil {
		return 0, nil
	}
	if asked == 0 {
		cached, _, _ := d.sessions.CachedWithRevision(sessionID)
		if order, named := m.ofStay(sessionID, cached).ConsumerOrder(found.CreatedAt); named && order == 0 {
			return 0, nil
		}
		start, err := m.returnStart(ctx, d, sessionID, streamID)
		if start >= found.StartSeq {
			start = 0
		}
		return start, err
	}
	if found.StartSeq <= asked {
		return 0, nil
	}
	entry, err := d.sessions.RefreshFromLeader(ctx, sessionID)
	if errors.Is(err, nats.ErrKeyNotFound) || err == nil && (entry.Delivery != session.DeliveryConsumer || m.ofStay(sessionID, entry).PromisedStart() > 0) {
		return asked, nil
	}
	return 0, err
}

func (m *sessionDelivery) resumeGap(ctx context.Context, sessionID string, resume *listenerwire.SubscribeResume, toldResume *session.ToldResumePoint, streamID string, lastSeq uint64, start bus.SessionConsumerStart) (bool, error) {
	if toldResume != nil || start.Gap || start.Clamped || (resume != nil && resume.StreamID != "" && resume.StreamID != streamID) {
		return true, nil
	}
	if resume == nil || resume.Seq == nil || resume.StreamID != streamID || *resume.Seq <= lastSeq {
		return false, nil
	}
	var lost bool
	err := m.retryLeaderless(ctx, sessionID, func() (err error) {
		lost, err = m.consumers.LostClientPosition(ctx, sessionID, streamID, *resume.Seq)
		return err
	})
	return lost, err
}

func (m *sessionDelivery) consumerAnswer(sessionID, streamID, epoch string, start bus.SessionConsumerStart, gap, creating bool, toldResume *session.ToldResumePoint) sessionDeliveryOutcome {
	return sessionDeliveryOutcome{
		answer: &listenerwire.DeliveryAnswer{
			Mode:          deliveryModeConsumer,
			Subject:       bus.DeliverSubject(sessionID),
			StreamID:      streamID,
			Gap:           &gap,
			ConsumerStart: start.StartSeq,
		},
		epoch:             epoch,
		consumerStart:     start.StartSeq,
		consumerCreatedAt: start.CreatedAt,
		ackFloor:          start.AckFloor,
		heard:             m.mark(),
		creating:          creating,
		made:              start.Created && !start.Adopted && !creating,
		toldResume:        toldResume,
	}
}

func (m *sessionDelivery) startingAnswer(sessionID, streamID, epoch string, start bus.SessionConsumerStart, gap bool, toldResume *session.ToldResumePoint) sessionDeliveryOutcome {
	outcome := m.consumerAnswer(sessionID, streamID, epoch, start, gap, true, toldResume)
	outcome.createLate = true
	outcome.warnings = append(outcome.warnings, fmt.Sprintf("consumer for %s is still starting: its create was sent and brought no answer yet. Its messages from stream sequence %d on follow once the server has made it.",
		sessionID, start.StartSeq))
	return outcome
}

const consumerCreateGrace = 500 * time.Millisecond

const consumerCreateInfoShare = time.Second

type consumerCreate struct {
	start       bus.SessionConsumerStart
	steps       []bus.SessionConsumerStep
	ends        time.Time
	done        chan struct{}
	landed      bus.SessionConsumerStart
	err         error
	unconfirmed bool
	detached    bool
}

// createFailure is the failure of a create whose registration was answered start: the create failed
// after the answer (land) or was cut off before it (sendCreate). The answer of the session's next
// registration warns of it. The start itself is promised by the session's record (promisedStart).
type createFailure struct {
	start uint64
	cause string
}

// warning is the answer's warning to sessionID's next registration that the create of its
// consumer failed after its last registration was answered, and why.
func (f createFailure) warning(sessionID string) string {
	return fmt.Sprintf("consumer create for %s failed after its registration was answered (%s). The answered start was stream sequence %d.",
		sessionID, f.cause, f.start)
}

func (m *sessionDelivery) inFlight(sessionID string) *consumerCreate {
	if m == nil {
		return nil
	}
	m.createsMu.Lock()
	defer m.createsMu.Unlock()
	return m.creates[sessionID]
}

func (m *sessionDelivery) startInFlight(sessionID string) (start bus.SessionConsumerStart, creating bool) {
	create := m.inFlight(sessionID)
	if create == nil {
		return bus.SessionConsumerStart{}, false
	}
	return create.start, true
}

func startsLate(consumer uint64, answered bus.SessionConsumerStart) bool {
	return answered.StartSeq > 0 && consumer > answered.StartSeq
}

// startNoLater is start for a session that asks for an earlier one, asked. The session's record then
// promises asked, and the create's landing (land) or the session's next registration (promisedStart)
// makes the consumer again there. A start of 0 is that of a create whose session has moved to another
// path since (bus.SessionConsumers.NoteStart), so it promises nothing.
func startNoLater(start bus.SessionConsumerStart, asked uint64) bus.SessionConsumerStart {
	if asked > 0 && (start.StartSeq == 0 || asked < start.StartSeq) {
		start.StartSeq, start.AckFloor, start.Gap = asked, asked-1, asked < start.FirstSeq
	}
	return start
}

func (m *sessionDelivery) toldStart(sessionID string, start bus.SessionConsumerStart, asked uint64) bus.SessionConsumerStart {
	start = startNoLater(start, asked)
	if from := m.returnOf(sessionID).NotBefore(start.StreamID, start.StartSeq); from > start.StartSeq {
		start.StartSeq, start.AckFloor, start.Gap = from, from-1, from < start.FirstSeq
	}
	return start
}

func (m *sessionDelivery) consumerCreating(sessionID string) (start bus.SessionConsumerStart, creating bool) {
	if start, creating := m.startInFlight(sessionID); creating || m == nil {
		return start, creating
	}
	return m.consumers.StartUnderWay(sessionID)
}

func (m *sessionDelivery) keepCreateFailure(sessionID string, failure createFailure) {
	m.createsMu.Lock()
	defer m.createsMu.Unlock()
	m.keepCreateFailureLocked(sessionID, failure)
}

func (m *sessionDelivery) keepCreateFailureLocked(sessionID string, failure createFailure) {
	if m.createFailures == nil {
		m.createFailures = make(map[string]createFailure)
	}
	m.createFailures[sessionID] = failure
}

func (m *sessionDelivery) createFailureOf(sessionID string) createFailure {
	m.createsMu.Lock()
	defer m.createsMu.Unlock()
	return m.createFailures[sessionID]
}

func (m *sessionDelivery) forgetCreateFailure(sessionID string) (failure createFailure, failed bool) {
	m.createsMu.Lock()
	defer m.createsMu.Unlock()
	failure, failed = m.createFailures[sessionID]
	delete(m.createFailures, sessionID)
	return failure, failed
}

func (m *sessionDelivery) sendCreate(ctx context.Context, d *listenerDeps, sessionID, streamID, epoch string, gap bool, toldResume *session.ToldResumePoint, create *bus.SessionConsumerCreate, steps []bus.SessionConsumerStep) (sessionDeliveryOutcome, *deliveryRefusal) {
	ends := m.clk().Now().Add(m.createBound())
	bounded, cancelBound := m.clk().WithDeadline(context.Background(), ends)
	createCtx, cancelShown := clock.WithShownDeadline(bounded)
	cancelCreate := func() {
		cancelShown()
		cancelBound()
	}
	creating := &consumerCreate{start: create.Start, steps: append(slices.Clone(steps), create.SentStep()), ends: ends, done: make(chan struct{})}
	if d != nil {
		gone, _, _ := d.sessions.CachedWithRevision(sessionID)
		creating.start.PriorCreated = gone.ConsumerCreatedAt
	}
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
		outcome := m.consumerAnswer(sessionID, streamID, epoch, create.Start, gap, true, toldResume)
		outcome.look = &consumerLook{by: lookRegistration, steps: creating.steps}
		return outcome, nil
	case creating.err != nil:
		if start, underWay := m.consumers.StartUnderWay(sessionID); underWay {
			start = m.toldStart(sessionID, start, create.Start.StartSeq)
			m.keepCreateFailure(sessionID, createFailure{start: start.StartSeq, cause: creating.err.Error()})
			outcome := m.startingAnswer(sessionID, streamID, epoch, start, gap, toldResume)
			outcome.look = creating.look()
			return outcome, nil
		}
		refusal := m.refused(sessionID, lostWaitEnded(ctx, creating.err))
		refusal.filtered = creating.unconfirmed
		return sessionDeliveryOutcome{look: creating.look()}, refusal
	}
	m.granted()
	m.consumerCounts.clear(sessionID)
	var outcome sessionDeliveryOutcome
	if creating.landed.CreatedAt.IsZero() && m.consumers.CreateUnderWay(sessionID) {
		outcome = m.startingAnswer(sessionID, streamID, epoch, creating.landed, gap, toldResume)
	} else {
		outcome = m.consumerAnswer(sessionID, streamID, epoch, creating.landed, gap, false, toldResume)
	}
	outcome.look = creating.look()
	return outcome, nil
}

func (c *consumerCreate) look() *consumerLook {
	<-c.done
	return &consumerLook{by: lookRegistration, steps: c.steps, start: c.landed}
}

func (m *sessionDelivery) unregistered(sessionID string, look *consumerLook) {
	if m == nil || look == nil {
		return
	}
	attempts := *look
	attempts.findsNothing = true
	m.looks.look(sessionID, attempts)
}

// runCreate sends create within ctx, the create's own bound, on the create's goroutine: again
// after each answer 10008 (retryLeaderless), and again after a send whose connection was lost once
// that connection is back (bus.Reconnected), each time the same create
// (bus.SessionConsumerCreate.Send). The bus refuses that second send where the lost one had left
// (bus.ErrSessionConsumerCreating). These are the sends a registration's own create makes, so the
// create adds no hub call. A create whose answer is unknown - 10008 on its last send, a reply that
// did not come back, its bound, or a consumer another call created first - is settled by one read
// of the consumer within the end of the bound kept for it (consumerCreateInfoShare): a consumer
// the stream holds is a create that landed, which reports the consumer created (Created) unless
// another call made it: the server answered ErrConsumerExists, or the consumer starts at another
// start than the create's. Such a consumer's earlier start becomes the registration's. A later one
// does not: the registration keeps its own start and names no consumer, so that the repair after it
// makes the consumer again there. It then records how the create ended and closes done; where the
// registration answered before that (detached), it takes the create out of flight, keeping the
// failure of one that failed for the session's next registration (createFailure) in the same step, so
// a registration finds either the create in flight or its failure, and lands it.
func (m *sessionDelivery) runCreate(ctx context.Context, d *listenerDeps, sessionID string, create *bus.SessionConsumerCreate, creating *consumerCreate) {
	sendCtx, cancelSend := m.clk().WithDeadline(ctx, creating.ends.Add(-consumerCreateInfoShare))
	var landed bus.SessionConsumerStart
	mayHaveWritten := false
	send := func() (err error) {
		landed, err = create.Send(sendCtx)
		return err
	}
	err := m.retryLeaderless(sendCtx, sessionID, func() error {
		err := send()
		for bus.Reconnected(sendCtx, err) {
			err = send()
		}
		mayHaveWritten = mayHaveWritten || errors.Is(err, bus.ErrConsumerWriteUnconfirmed)
		return err
	})
	cancelSend()
	unconfirmed := err != nil && (mayHaveWritten || errors.Is(err, jetstream.ErrConsumerExists) || !consumerCallAnswered(err))
	if unconfirmed {
		if info, infoErr := m.consumers.Info(ctx, sessionID); infoErr == nil {
			created := !errors.Is(err, jetstream.ErrConsumerExists)
			landed, err, unconfirmed = create.Start, nil, false
			landed.CreatedAt = info.Created
			if start := info.Config.OptStartSeq; start != create.Start.StartSeq {
				m.logger.Warn("session consumer created by another call first, at a start of its own",
					slog.String("session_id", sessionID), slog.Uint64("fixed_start", create.Start.StartSeq), slog.Uint64("consumer_start", start))
				created = false
				create.Disown()
				if start > create.Start.StartSeq {
					landed.CreatedAt = time.Time{}
				} else {
					landed.StartSeq, landed.Gap, landed.AckFloor = start, false, start-1
				}
			}
			landed.Created, landed.Adopted = created, true
		}
	}
	m.createsMu.Lock()
	creating.landed, creating.err, creating.unconfirmed = landed, err, unconfirmed
	m.looks.calls(sessionID)
	detached := creating.detached
	if detached {
		delete(m.creates, sessionID)
		if err != nil {
			m.keepCreateFailureLocked(sessionID, createFailure{start: creating.start.StartSeq, cause: err.Error()})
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

func (m *sessionDelivery) land(d *listenerDeps, sessionID string, creating *consumerCreate) {
	if creating.err != nil {
		m.logger.Warn("session consumer create failed after its registration was answered. Its next registration reports the failure",
			slog.String("session_id", sessionID), slog.Uint64("consumer_start", creating.start.StartSeq), slog.String("error", creating.err.Error()))
		if creating.unconfirmed && m.relay != nil {
			m.relay.registered(sessionID, false, m.mark(), relayConsumerFloor{})
		}
		return
	}
	m.granted()
	unlock := m.locks.lock(sessionID)
	m.consumerCounts.clear(sessionID)
	ctx, cancel := clock.WithShownTimeout(m.clk(), context.Background(), m.createBound())
	defer cancel()
	locked := bus.WithLockHeld(ctx)
	floor := repairFloor{seq: creating.landed.AckFloor, created: creating.landed.CreatedAt}
	for {
		repair := m.repairRegistered(locked, d, sessionID, floor, repairAfterCreate)
		if repair.gone {
			unlock()
			return
		}
		if !m.relockAfterReconnect(ctx, sessionID, &unlock, repair.lost) {
			break
		}
	}
	heard := m.mark()
	unlock()
	if m.relay != nil {
		m.relay.registered(sessionID, true, heard, relayConsumerFloor{})
	}
	m.rewriteAfterCreate(ctx, d, sessionID)
}

func (m *sessionDelivery) rewriteAfterCreate(ctx context.Context, d *listenerDeps, sessionID string) {
	if m.bindingHeld() {
		return
	}
	_, outcome, err := d.sessions.RewriteUnchanged(ctx, sessionID, m.checkCounters.SessionConsumerRepairRewrites)
	if outcome != session.RewriteLanded && outcome != session.RewriteEntryGone {
		logRewriteFailed(m.logger, sessionID, outcome, err)
		m.rewrites.ask(sessionID)
	}
}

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

const jsClusterNotAvailable = 10008

const (
	leaderlessRetryFirst = 100 * time.Millisecond
	leaderlessRetryMax   = time.Second
)

func clusterUnavailable(err error) bool {
	var answer *jetstream.APIError
	if errors.As(err, &answer) && answer.ErrorCode == jsClusterNotAvailable {
		return true
	}
	var stored *nats.APIError
	return errors.As(err, &stored) && stored.ErrorCode == jsClusterNotAvailable
}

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

func (m *sessionDelivery) lockRefused(sessionID string, err error) *deliveryRefusal {
	m.logger.Warn("session consumer call not made: the session's lock was not free within the consumer call's budget; the registration is refused",
		slog.String("session_id", sessionID), slog.String("error", err.Error()))
	return &deliveryRefusal{
		status: http.StatusServiceUnavailable,
		Error:  "the session consumer of " + sessionID + " could not be read or created: another call held the session's lock for the whole of the consumer call's budget",
		Reason: refusal.ConsumerError,
	}
}

func noGrantRefusal(sessionID string) *deliveryRefusal {
	return &deliveryRefusal{
		status: http.StatusServiceUnavailable,
		Error:  "this listener may not manage session consumers, so it can give " + sessionID + " none",
		Reason: refusal.NoGrant,
	}
}

func consumerLimitRefusal(sessionID string) *deliveryRefusal {
	return &deliveryRefusal{
		status: http.StatusServiceUnavailable,
		Error: "the " + bus.Stream + " stream holds as many consumers as its max_consumers allows, so it can give " +
			sessionID + " none and that session receives nothing: raise the stream's max_consumers",
		Reason: refusal.ConsumerLimit,
	}
}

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
			Reason: refusal.TooLarge,
		}
	}
	if consumerLimitReached(err) {
		m.logger.Warn("the stream holds as many consumers as its max_consumers allows; the registration is refused until max_consumers is raised",
			slog.String("session_id", sessionID), slog.String("stream", bus.Stream), slog.String("error", err.Error()))
		return consumerLimitRefusal(sessionID)
	}
	if unanswered(err) {
		return &deliveryRefusal{unanswered: fmt.Errorf("give %s its session consumer: %w", sessionID, err)}
	}
	level, line := slog.LevelWarn, "session consumer call failed; the registration is refused"
	message := "the session consumer of " + sessionID + " could not be read or created"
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
		message = "no read of the cutover marker " + consumernames.SentinelKey + " of the selection bucket " + consumernames.SessionBucket +
			" on this listener's NATS connection since it last connected has said the cutover left the store unconverted, so " + sessionID + " gets no consumer until one does"
	case errors.Is(err, bus.ErrOldStreamEnd):
		message = "NATS names an end of the stream before the position of " + sessionID +
			", so it gets no consumer until it is known whether the stream lost messages: register again"
	case errors.Is(err, consumernames.ErrMalformedRecord):
		level, line = slog.LevelError, selectionRefused
		message = "the key " + sessionID + " of the selection bucket " + consumernames.SessionBucket +
			" holds no selection record of its own, so " + sessionID + " gets no consumer until an operator repairs that key"
	case errors.Is(err, consumernames.ErrUnexpectedConsumer):
		level, line = slog.LevelError, selectionRefused
		message = "the session consumer of " + sessionID + " that the selection bucket " + consumernames.SessionBucket +
			" names as its candidate is not as this listener creates it (" + err.Error() + "), so " + sessionID +
			" gets no consumer until an operator repairs that key"
	case errors.Is(err, consumernames.ErrCutoverNotRun) || consumernames.IsSelectionStateLost(err) || errors.Is(err, consumernames.ErrNoSafeStart):
		level, line = slog.LevelError, selectionRefused
	}
	m.logger.LogEvent(level, line, slog.String("session_id", sessionID), slog.String("error", err.Error()))
	return &deliveryRefusal{
		status: http.StatusServiceUnavailable,
		Error:  message,
		Reason: refusal.ConsumerError,
	}
}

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

func consumerGrantRefused(err error) bool {
	return errors.Is(err, bus.ErrPublishDenied)
}

func consumerLimitReached(err error) bool {
	return errors.Is(err, bus.ErrConsumerLimitReached)
}

func (m *sessionDelivery) grantRefused() bool {
	m.grantMu.Lock()
	defer m.grantMu.Unlock()
	return m.refusingAt(m.now())
}

func (m *sessionDelivery) configuredNoGrant() bool {
	return m != nil && m.noConsumerGrant
}

func (m *sessionDelivery) refusingAt(now time.Time) bool {
	return m.noConsumerGrant || (!m.noGrantUntil.IsZero() && now.Before(m.noGrantUntil))
}

func (m *sessionDelivery) granted() {
	m.grantMu.Lock()
	m.noGrantUntil = time.Time{}
	m.noGrantLogged = false
	m.grantedAt = m.now()
	m.grantMu.Unlock()
}

func (m *sessionDelivery) consumerGrantHeld() bool {
	return m != nil && m.consumers != nil && m.consumers.ConsumerCallAnswered()
}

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

func (m *sessionDelivery) holdsConsumerGrant(ctx context.Context) (bool, error) {
	if m == nil || m.consumers == nil || m.noConsumerGrant {
		return false, nil
	}
	select {
	case m.grantProbe <- struct{}{}:
	case <-ctx.Done():
		return false, fmt.Errorf("read the session consumers' grant: %w", ctx.Err())
	}
	defer func() { <-m.grantProbe }()
	if holds, known := m.grantKnown(); known {
		return holds, nil
	}
	err := m.consumers.ProbeConsumerCalls(ctx)
	switch {
	case err == nil:
		m.granted()
		return true, nil
	case m.grantRefusal("list session consumers, to learn whether a takeover pass may run, whether the durable may hold and read a message for a session's consumer, and whether the role claim reaper may look at what a holder left unread", "", err):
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
	if err := m.storedFilterWrite(ctx, d.registry, d.sessions, sessionID, filterAfterUnsubscribe); unanswered(err) {
		return fmt.Errorf("set the filter of %s's session consumer: %w", sessionID, err)
	}
	return nil
}

func (m *sessionDelivery) refollowStrict(ctx context.Context, d *listenerDeps, sessionID string) error {
	entry, err := d.sessions.Get(sessionID)
	if err != nil {
		return nil
	}
	return m.refollowStrictOf(ctx, d, sessionID, entry)
}

// refollowStrictOf is refollowStrict for entry, a registration of sessionID that the caller read: a
// filter write that lands no filter is answered as an error, whatever answered it, and only a
// listener that holds no session consumers writes none without one.
func (m *sessionDelivery) refollowStrictOf(ctx context.Context, d *listenerDeps, sessionID string, entry session.SessionEntry) error {
	if entry.Delivery != session.DeliveryConsumer {
		return nil
	}
	if err := m.strictFilterWrite(ctx, d.registry, d.sessions, sessionID, filterAfterUnsubscribe); err != nil && !errors.Is(err, errNoSessionConsumers) {
		return fmt.Errorf("set the filter of %s's session consumer: %w", sessionID, err)
	}
	return nil
}

type interestMutation struct {
	sent           bus.Sent
	mayHaveWritten atomic.Bool
}

func (m *interestMutation) Inc(labels ...[2]string) {
	m.mayHaveWritten.Store(true)
	if m.sent != nil {
		m.sent.Inc(labels...)
	}
}

// removalReconciles says whether reconcileRemoval writes the session's record after a removal that
// ended with err: after every removal that may have written the row.
func removalReconciles(err error, mutation *interestMutation) bool {
	return err == nil || mutation.mayHaveWritten.Load() && !storeAnswer(err)
}

func reconcileRemoval(ctx context.Context, d *listenerDeps, sessionID string, own leaderAnswer, removal store.InterestRemoval, err error, mutation *interestMutation) error {
	if !removalReconciles(err, mutation) {
		return nil
	}
	return reconcileTopicsOf(ctx, d, sessionID, own, mutation.sent, removalChangedRow(removal) || err != nil, nil)
}

func recordFollowedTopics(ctx context.Context, d *listenerDeps, sessionID string, sent bus.Sent, rowChanged bool, logger *logging.Logger) {
	warnTopicsUnrecorded(logger, sessionID, reconcileFollowedTopics(ctx, d, sessionID, sent, rowChanged, nil))
}

func warnTopicsUnrecorded(logger *logging.Logger, sessionID string, err error) {
	if err != nil {
		logger.Warn("known-session record not written after an interest change",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}

func removalChangedRow(removal store.InterestRemoval) bool {
	return removal.TookTopic || len(removal.Removed) > 0
}

func (d *listenerDeps) followedBeforeRemoval(ctx context.Context, sessionID string) (before session.KnownSession, unread error) {
	ctx, cancel := d.clk().WithTimeout(ctx, knownRecordLeaderRead)
	defer cancel()
	before, unread = d.known.ReadWhole(ctx, sessionID)
	if unread != nil {
		before, _ = d.known.Get(sessionID)
	}
	return before, unread
}

func (d *listenerDeps) restoredTopics(sessionID string, topics []string, before session.KnownSession, unread error, logger *logging.Logger) *session.RestoredTopics {
	if len(topics) == 0 {
		return nil
	}
	if unread != nil {
		logger.Warn("listener gives topics back to a known-session record with the starts that its own copy holds, because the bucket's leader did not answer before they were taken off",
			slog.String("session_id", sessionID), slog.Any("topics", topics), slog.String("error", unread.Error()))
	}
	return &session.RestoredTopics{Allowed: d.allowedByRecord(topics), Before: before}
}

func (d *listenerDeps) allowedByRecord(topics []string) func(session.KnownSession) []string {
	return func(record session.KnownSession) []string {
		if !record.ScopeRecorded() {
			return nil
		}
		projects := session.TokenProjects{Named: record.ScopeProjects(), Refused: record.ScopeRefusedProjects()}.Received()
		hold := d.privateProjects.storageHold(projects)
		var repositories []string
		complete := false
		if d.repositories != nil {
			repositories, complete = d.repositories.standing(projects)
		}
		return slices.DeleteFunc(slices.Clone(topics), func(topic string) bool {
			if d.repositories != nil && strings.HasPrefix(topic, contracts.GithubTopicPrefix) {
				return !complete || !repositoryOfTopicAmong(repositories, topic)
			}
			refused, err := hold.topicRefused(record.SessionID, topic)
			return err != nil || refused
		})
	}
}

func reconcileFollowedTopics(ctx context.Context, d *listenerDeps, sessionID string, sent bus.Sent, rowChanged bool, restored *session.RestoredTopics) error {
	return reconcileTopicsOf(ctx, d, sessionID, leaderAnswer{}, sent, rowChanged, restored)
}

// leaderAnswer is a session's registration as the session bucket's leader answered it. read says that
// the leader answered: entry is then its registration, or the zero entry where it holds none. A zero
// leaderAnswer is one that no read of the leader made.
type leaderAnswer struct {
	entry session.SessionEntry
	read  bool
}

// readLeaderAnswer asks the session bucket's leader for sessionID's registration.
func readLeaderAnswer(ctx context.Context, sessions *session.SessionRegistry, sessionID string) leaderAnswer {
	entry, _, err := sessions.ReadEntry(ctx, sessionID)
	return leaderAnswer{entry: entry, read: err == nil}
}

// reconcileTopicsOf writes sessionID's known-session record after a change of its topics. It judges
// the registration that the session bucket's leader holds: own, where the caller read the leader
// (sessionMutationHidden, the Dispatch endpoint's unfollow of a session's own follows,
// removeGithubTopics), and otherwise a read of the leader that a write which changes the record's
// topics or moves its last_seen makes (ReconcileTopicsReadingWithin). A copy that lags the heartbeat
// the leader holds would take a session that runs for one that stopped, and leave the record's
// last_seen where it was, and a copy that missed a stop the leader holds would take a session that
// stopped for one that runs, and move last_seen to now, as a check of rights that takes topics from
// a session that is gone would. A leader read that fails gives no registration, so last_seen stays.
// Where the caller stored topics again (restored), the leader is read again: a registration it no
// longer holds gives no time (ReconcileTopicsGoneWithin), and the record still takes back the topics
// that restored allows it.
func reconcileTopicsOf(ctx context.Context, d *listenerDeps, sessionID string, own leaderAnswer, sent bus.Sent, rowChanged bool, restored *session.RestoredTopics) error {
	entry, gone := own.entry, false
	if restored != nil {
		switch stored, found, err := d.sessions.ReadEntry(ctx, sessionID); {
		case err != nil:
		case found:
			entry = stored
		default:
			gone = true
		}
	}
	judged := false
	readRow := func(ctx context.Context) ([]string, bool, error) {
		judged = true
		row, _, err := d.registry.RefreshAtLeader(ctx, sessionID)
		switch {
		case err == nil:
			return row.Topics, true, nil
		case !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, store.ErrMalformedInterest):
			return nil, false, fmt.Errorf("read the session's interests: %w", err)
		}
		topics, _, read, cause, delivery, err := d.consumers.judgeMissingRow(ctx, d.registry, d.sessions, sessionID)
		switch {
		case err != nil:
			return nil, false, fmt.Errorf("read the session's interests: %w", err)
		case read == rebuildSessionGone:
			return nil, false, nil
		case read == rebuildHeld:
			return nil, false, fmt.Errorf("read the session's interests: %w", &interestRowHeldError{cause: cause, delivery: delivery})
		}
		return topics, true, nil
	}
	var err error
	switch {
	case gone:
		err = d.known.ReconcileTopicsGoneWithin(ctx, sessionID, entry, rowChanged, readRow, sent, restored)
	case own.read || restored != nil:
		err = d.known.ReconcileTopicsWithin(ctx, sessionID, entry, rowChanged, readRow, sent, restored)
	default:
		copied, _ := d.sessions.Get(sessionID)
		err = d.known.ReconcileTopicsReadingWithin(ctx, sessionID, copied, func(ctx context.Context) session.SessionEntry {
			return readLeaderAnswer(ctx, d.sessions, sessionID).entry
		}, rowChanged, readRow, sent, restored)
	}
	if err == nil && !judged {
		_, _, err = readRow(ctx)
	}
	return err
}

var (
	errAdmissionUnconfirmed       = errors.New("the listener could not confirm the admitted known-session record after this registration's row write: the record moved, or its leader read failed or ran past its bound")
	errRecordOriginUnfenced       = errors.New("the known-session record's ordinary-source origin does not fence this registration's row mutation")
	errRecordDoesNotEstablish     = errors.New("the leader's full known-session record does not establish this registration")
	errRecordTopicsNotEstablished = errors.New("the leader's full known-session record does not establish the requested topics")
)

func registrationCompletionCode(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, errRecordOriginUnfenced), errors.Is(err, errRecordDoesNotEstablish), errors.Is(err, errRecordTopicsNotEstablished),
		errors.Is(err, session.ErrBucketReplacedSince):
		return listenerwire.CodeStoreConflict
	case storeAnswered(ctx, err):
		return storeAnswerCode(err)
	default:
		return listenerwire.CodeBusUnanswered
	}
}

func completeRegisteredTopics(ctx context.Context, d *listenerDeps, requested session.KnownSession, admission session.Admission, prove, admissionAfterRow bool, sent bus.Sent) error {
	var rowTopics []string
	judged := false
	readRow := func(ctx context.Context) ([]string, bool, error) {
		judged = true
		row, _, err := d.registry.RefreshAtLeader(ctx, requested.SessionID)
		if err != nil {
			return nil, false, fmt.Errorf("read the session's interest row from the bucket's leader: %w", err)
		}
		rowTopics = row.Topics
		return rowTopics, true, nil
	}
	if err := d.known.ReconcileTopicsWithin(ctx, requested.SessionID, session.SessionEntry{}, false, readRow, sent, nil); err != nil {
		return err
	}
	if !judged {
		if _, _, err := readRow(ctx); err != nil {
			return err
		}
	}
	if !prove {
		return nil
	}
	if !admissionAfterRow {
		return errAdmissionUnconfirmed
	}
	held, _, origin, found, err := d.known.ReadFullWithin(ctx, requested.SessionID, admission)
	if err != nil {
		return err
	}
	if origin <= admission.Revision() {
		return errRecordOriginUnfenced
	}
	brokerToken, _ := requested.ScopeCredential()
	projects := session.TokenProjects{Named: requested.ScopeProjects(), Refused: requested.ScopeRefusedProjects()}
	if !found || !held.PrincipalRecorded || held.Principal != requested.Principal || !held.ScopeHolds(projects, brokerToken, requested.KeyThumbprint) {
		return errRecordDoesNotEstablish
	}
	if _, _, err := readRow(ctx); err != nil {
		return err
	}
	for _, topic := range requested.Topics {
		if slices.Contains(rowTopics, topic) && !slices.Contains(held.Topics, topic) {
			return errRecordTopicsNotEstablished
		}
	}
	return nil
}

type sessionLocks struct {
	mu    sync.Mutex
	locks map[string]*sessionLock
}

type sessionLock struct {
	token chan struct{}
	users int
}

func (l *sessionLocks) lock(sessionID string) (unlock func()) {
	held := l.join(sessionID)
	held.token <- struct{}{}
	return l.releaser(sessionID, held)
}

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

func (l *sessionLocks) releaser(sessionID string, held *sessionLock) func() {
	return func() {
		<-held.token
		l.leave(sessionID, held)
	}
}

func (l *sessionLocks) leave(sessionID string, held *sessionLock) {
	l.mu.Lock()
	defer l.mu.Unlock()
	held.users--
	if held.users == 0 {
		delete(l.locks, sessionID)
	}
}

// sessionConsumerFilter is the topics of sessionID's interest row that its consumer filters on,
// every one of topics whatever the deployed stream captures, beside the session's own subjects
// (bus.SessionOwnSubjects), which SessionConsumers adds itself. It reads no subjects of the deployed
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
// every form of each subject the list names, reduced to filters that do not overlap, and on the
// session's own per-session forms beside them (bus.SessionConsumerFilters).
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
//     names no canonical topic, and one with a wildcard first token, such as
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

func sessionFilterLeftOut(sessionID string, topics []string) []filterLeftOut {
	_, leftOut := sessionFilterUnexpanded(sessionID, topics)
	return leftOut
}

func sessionFilterUnexpanded(sessionID string, topics []string) ([]string, []filterLeftOut) {
	filter := make([]string, 0, len(topics))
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

func wildcardReachesAnotherSession(sessionID, topic string) bool {
	return hasWildcardToken(topic) && bus.ReachesPrivateStreamSubject(sessionID, topic, nil)
}

func hasWildcardToken(topic string) bool {
	tokens := strings.Split(topic, ".")
	return slices.Contains(tokens, "*") || slices.Contains(tokens, ">")
}

func leaveOutLeakingMerges(sessionID string, filter []string) ([]string, []filterLeftOut) {
	own := bus.SessionOwnSubjects(sessionID)
	var leftOut []filterLeftOut
	for {
		var found []filterLeftOut
		isFound := func(topic string) bool {
			return slices.ContainsFunc(found, func(left filterLeftOut) bool { return left.topic == topic })
		}
		for _, reduced := range bus.SessionConsumerReduction(own, filter) {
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

type filterLeftOut struct {
	topic  string
	merged string
	mates  []string
}

const filterLeftOutLine = "listener left a topic out of the session's consumer filter"

const (
	leftOutByRegistration = "registration"
	leftOutOfStoredRow    = "stored_row"
	leftOutByFanout       = "fanout"
	leftOutByNarrowing    = "narrowing"
)

func (l filterLeftOut) kind() string {
	if l.merged == "" {
		return "no_notifications_prefix"
	}
	return "merges_into_private"
}

func (l filterLeftOut) equal(other filterLeftOut) bool {
	return l.topic == other.topic && l.merged == other.merged && slices.Equal(l.mates, other.mates)
}

func (l filterLeftOut) warning(sessionID string) string {
	switch {
	case l.merged == "":
		return fmt.Sprintf("%s was not registered: the consumer filter of %s carries only topics that begin with the literal %s, since every topic a session follows has its canonical name there and a topic with a wildcard first token could widen the filter through its reduction; follow a topic that begins with %s instead",
			l.topic, sessionID, bus.NotificationTopicPrefix, bus.NotificationTopicPrefix)
	case len(l.mates) == 0:
		return fmt.Sprintf("%s was not registered: the consumer filter of %s would carry it as %s, which reaches another session's private stream subjects",
			l.topic, sessionID, l.merged)
	default:
		return fmt.Sprintf("%s was not registered: the consumer filter of %s would merge it with %s into %s, which reaches another session's private stream subjects, so each wildcard topic of that merge is left out; follow topics that do not overlap instead",
			l.topic, sessionID, strings.Join(l.mates, ", "), l.merged)
	}
}

func logFilterLeftOut(logger *logging.Logger, sessionID string, leftOut []filterLeftOut, from string) {
	if logger == nil {
		return
	}
	for _, left := range leftOut {
		logger.Warn(filterLeftOutLine, leftOutAttrs(sessionID, left, from)...)
	}
}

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
// session bucket's maximum age is past the gone horizon - the age `envoy-infra buckets` creates
// the bucket with (session.BucketMaxAge, two hours), or one the deployment sets
// (WithSessionMaxAge) - the record stands and notGone holds the session live until
// session.GoneHorizon, an hour after its last registration: the row stops matching 60 to 65
// minutes after it, and one listener names it at most seven times. Where the bucket keeps the 5
// minute maximum age an earlier build created it with, the session's record lapses 5 minutes
// after its last registration, it then reads not live, and the row stops matching 15 to 20
// minutes after its last heartbeat: one listener names it at most twice. In either case a busy
// topic costs at most six lines an hour for one session and topic, where a line per message
// would flood the log, and every such row is named at least once.
const fanoutLeftOutLogWindow = 10 * time.Minute

const registrationLeftOutLogWindow = time.Hour

const leftOutLogPruneAt = 1024

type leftOutLogLimiter struct {
	window time.Duration
	mu     sync.Mutex
	last   map[[2]string]time.Time
	now    func() time.Time
}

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

var (
	fanoutLeftOutLogs       = leftOutLogLimiter{window: fanoutLeftOutLogWindow}
	registrationLeftOutLogs = leftOutLogLimiter{window: registrationLeftOutLogWindow}
)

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
	holders, err := registry.ReadLaneHoldersFor(ctx, sessionID, topics)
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
