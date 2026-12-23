// The fence that keeps the filter of an older interest row off a session's consumer, and the one
// step every write of a stored row's filter takes under it. Four writers take that step - the
// repair of a session's consumer, an unsubscribe, a registration this listener did not answer and
// the relay's restart - and each builds its write from a bucket read the row can move under.

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

// filterWriteOutcome is what one pass of a fenced filter write answers the fence driving it
// (fenceFilterWrite): what that pass left on the session's consumer, which is what decides
// whether the fence reads the bucket again and whether the filter the loop ends on is a window
// worth a line. Beside it a pass answers the KV revision of the interest row it built its write
// from, which a filterWriteLanded carries and the other four have no use for. The zero value is
// filterWriteLanded, the answer that keeps the fence judging rather than ending it.
type filterWriteOutcome int

const (
	// filterWriteLanded is a write of the pass's own row that stands on the consumer, or may: the
	// server answered the call, or its answer did not come back and the server may have applied
	// it all the same (consumerCallAnswered). The fence reads the bucket again, since a row
	// stored under that write makes the filter standing an older row's.
	filterWriteLanded filterWriteOutcome = iota
	// filterWriteSettled is a pass that left the fence nothing to judge: it sent nothing
	// because the consumer already filters on what its row asks, because the stream holds no
	// consumer to filter at all (bus.ErrSessionConsumerNotFound), which the session's next
	// registration creates, or because the record asks for no consumer of this session, a
	// record an earlier build left, which nothing delivers to and which leaves no delivery a
	// filter is a window in (registeredNoConsumerDelivery). The fence ends on it with no line
	// of its own, whichever pass it is: nothing standing on a consumer this session reads is
	// an older row's filter.
	filterWriteSettled
	// filterWriteSessionGone is a pass that found the session gone: the bucket holds no record
	// of it, so nothing of this listener's sets a filter this loop leaves, and the session
	// registers no more. Only the repair of a session's consumer answers it (repairRegistered),
	// and that repair runs inside the budget of the act it follows (sessionConsumerCallTimeout
	// after a delete, the route's sendRequestBudget after a registration): a reaper pass
	// deletes the record before the consumer delete that the repair after a delete follows
	// (deleteConsumer), and the record a registration wrote is gone to the repair after that
	// registration only where such a delete ran after that write (confirmRegistered). Each read
	// of the connection's state the repair makes once that budget has ended can add up to 100 ms
	// (bus.ConnLockWait), and a send or subscribe that meets a handshake begun just after its read
	// waits for that attempt. The fence ends on it by logging what stands rather than on the line
	// that leaves the filter to the next heartbeat, since this loop has none to wait on
	// (fenceFilterWrite).
	filterWriteSessionGone
	// filterWriteNotMade is a pass that planned no write, or whose write the server refused with
	// an answer of its own: nothing of this pass reached the consumer. The fence ends on it, and
	// what stands is what the pass before it left - nothing at all on the first pass, and on a
	// later one a filter the bucket has already answered a newer row than, which is the window
	// fenceFilterWrite names.
	filterWriteNotMade
	// filterWriteHeld is a pass that found the session's interest row missing while the session is
	// not gone and held (holdForMissingRow, which logged and counted the hold and marked the
	// session for a full registration): it sent nothing, and what the pass before it left stands.
	// The fence ends on it with no line of its own, since the hold's line names the session.
	filterWriteHeld
)

// filterFenceAttempts bounds the writes one fenced filter write makes: the first, and four more
// over rows that landed under it (fenceFilterWrite).
//
// The passes are what makes the filter converge, since nothing outside the loop repairs what it
// leaves. The registration that stores each of those rows sets the filter of the row it stores
// before it stores it (consumerFor) and judges that filter against the bucket once its entry is
// written (confirmRegistered); both of those are behind it by the time this listener's write
// lands over them, so that registration is answered and gone, and the topic it added stays
// filtered out of the consumer until the session's next heartbeat, 90 s away
// (contracts.SessionHeartbeat). What that window costs is the messages stored on that topic,
// which fenceFilterWrite's doc states.
//
// Against that a pass is cheap: one bucket read and one consumer call, under that session's own
// lock and no other session's. The count is what the caller's budget can really spend, since the
// whole loop runs inside the caller's five-second call timeout (sessionConsumerCallTimeout), a
// relay restart's own calls included: five passes are ten round trips to the server, and that
// budget covers them at a quarter of a second each with the restart's beside them. A loop a
// route's client waits for - the repair after a registration, and an unsubscribe's refollow -
// runs inside that route's shorter budget (sendRequestBudget), which the repair shares with the
// registration's store work and its other consumer calls. One writer racing a repair settles in
// two passes, and five leaves room for the two listeners of a rolling deploy with an unsubscribe
// or a role claim of the same session between them; a row still moving under five writes in a
// row is written to continuously rather than raced once, which is what the line a loop out of
// passes ends on names.
const filterFenceAttempts = 5

// fenceFilterWrite makes a write of a session consumer's filter and lets no write built from an
// interest row another writer has replaced stand.
//
// Every such write is built from a bucket read and lands at the server after it: the repair of a
// session's consumer (repairRegistered), the unsubscribe's refollow and the registration this
// listener did not answer, which both write through storedFilterWrite, and the relay restart
// (sessionRelays.settleFilter). A row stored between the two makes what lands an older row's
// filter, over the filter a newer registration set, and the session is then answered 200 for a
// topic its consumer does not filter on. What that costs is the messages stored on that topic
// while the older filter stands: the consumer's next pull request moves its position past them,
// whether or not it is answered any message, as does a message stored on a topic the filter
// keeps while a request waits, those two being when the server has the consumer look for its
// next message (bus.SessionConsumers.Ensure). A relay that is pulling sends a request at least
// every 30 s (bus's sessionPullExpires), so a session a relay pulls for loses those messages
// within one pull rather than at its next heartbeat, 90 s away (contracts.SessionHeartbeat); a
// session no relay pulls for is offered them still once the filter is set again, since neither
// a filter update nor the registration that heartbeat makes moves the position by itself
// (bus.SessionConsumers.UpdateFilter, bus.SessionConsumers.Ensure). The server holds no
// conditional consumer update to write that filter under, so the fence is the interest row's KV
// revision read again after the write (storedTopics): a write that landed answers the revision
// of the row it was built from, and while the bucket answers a higher one (rowMovedUnder) the
// loop plans and writes again, ending when the row the write was built from is still the newest.
//
// A loop that ends on an older row's filter converges no further here: it logs that at WARN,
// naming the session, the revision it wrote from and the one the bucket answered, and leaves the
// filter to the session's next heartbeat, which the end sends to the full path (filterUnconfirmed)
// to write both the row and the filter of it. Passing again inside this loop is the whole of the retry: handing the session
// back to the repair path instead would buy nothing, since every pass already plans from the
// bucket's newest record and row and a hand-back would only take the session's lock again to do
// the same thing. What the passes cost is a longer hold of that one session's lock; what stopping
// costs is the messages stored on the topics the two rows differ by, at the price stated above,
// and filterFenceAttempts is where the two are weighed.
//
// A loop whose read of the bucket after a write that landed failed ends on a filter it cannot
// judge, and logs a line of its own at WARN, naming the session, the revision that write was
// built from and the read's failure. The filter standing is that row's, and whether the bucket
// holds a newer row than it is exactly what the fence could not read, so the line reports a
// filter that may be an older row's rather than one that is; what repairs it is the session's
// next heartbeat, sent to the full path as a loop that ended out of passes sends it
// (filterUnconfirmed), which writes both the row and the filter of it.
//
// What the fence leaves open, each window carrying the cost stated above: a row stored after the
// loop's last read stands unfenced, since nothing reads the bucket again to find it; a corrective
// pass that plans nothing, or whose write the server refused, leaves the filter of the pass
// before it standing, which the bucket has already answered a newer row than; a loop out of
// passes leaves the filter of its last pass, under which the row moved once more; and a read
// that failed after a write that landed ends the loop unjudged, since a fence that cannot read
// the bucket cannot say whether the write it made is an older row's. The second and third end
// the loop on the line stated above that leaves the filter to the session's next heartbeat; the
// first is not known here, and the fourth on the line that names the revision that write was
// built from and the read's failure. A pass that finds the consumer already filtering on what
// its row asks, the stream holding no consumer at all, or the record asking for no consumer of
// this session opens none of these windows and ends the loop with no line, whichever pass it
// is: nothing of such a pass stands in that session's delivery (filterWriteSettled).
// A corrective pass that holds over a missing row (filterWriteHeld) leaves the filter of the pass
// before it standing too, and ends the loop with no line of the fence's own: the hold's line names
// the session.
//
// A pass that finds the session gone ends the loop on a third line, which this fence writes
// and no caller of it can: that line reports whether a pass of this loop landed a write and
// the revision it was built from, which is what landed and stands below hold and what nothing
// outside this loop reads, so a caller keeping a copy of the pair would drift from the rule
// that sets it. The filter such a write left stands on a consumer no session reads, and that
// consumer is the delete's to take - or, where the pass that landed created it after that
// delete, the stream's inactive threshold's (deleteConsumer, confirmRegistered) - so the line
// names where that filter stands instead of promising a heartbeat that never comes. A loop
// that landed nothing logs nothing: every reap repairs the session its own delete took the
// record of, and that repair's first pass finds the record gone with no
// write of this loop's behind it (filterWriteSessionGone).
//
// Both reads are direct gets, so with ENVOY_NATS_REPLICAS above 1 a copy one write behind the
// leader can answer an older row, and an older revision, at either end of the loop
// (bus.KeyValue.Get states that limit and why this build leaves it standing); rowMovedUnder is
// what keeps such an answer from starting a pass planned from the lagging row it carries.
//
// write plans its write from a bucket read, makes it, and answers what that left on the consumer
// (filterWriteOutcome) with the revision of the interest row it was built from. The loop goes on
// from filterWriteLanded alone, reading the bucket again to judge the filter that write may have
// left; filterWriteSettled ends it where nothing of any row stands in the session's delivery,
// filterWriteSessionGone where the session a filter of this loop's would stand for is gone, and
// filterWriteNotMade where nothing of this pass reached the consumer, which leaves what the pass
// before it left standing, as filterWriteHeld does for a pass held over a missing row. Every
// failure is logged by write itself, which names what it was doing. A caller whose first write is
// already made answers that write from its first pass and writes nothing in it
// (sessionRelays.settleFilter), so that write is one of the passes below.
// after names what the write the fence drives follows, for the session-gone line, the one line
// of the fence's own that carries it: only the repair of a session's consumer answers that
// outcome, so the label that line names is a repair's (repairRegistered,
// repairAfterRegistration, repairAfterDelete). A caller whose passes go through
// storedFilterStep passes the label those passes log their own failures under, and the fence's
// other two lines leave it unnamed (storedFilterWrite, sessionRelays.settleFilter): both of
// those end on a filter the session's next heartbeat sets, which is the same act whatever the
// write followed.
//
// judge, set by the relay restart's settle and by a strict write (strictFilterWrite), judges a read
// after a write that answers a row missing - none at all, one this build cannot decode, or a value
// its direct get refused whose read again from the leader did not answer
// (store.ErrInterestRefusedUnread) - as a rebuild judges one (leaderRow, strictJudge). The restart
// is the one writer a pull follows, and a delete or purge is answered at revision 0, as a row
// never stored is (store.Registry.RefreshAt), so a newer row the bucket took under the restart's
// write and then lost leaves no higher revision behind, though it may have named a topic the
// restart's filter does not, whose messages the pull would move the consumer past. A strict
// write's caller answers its client by whether the filter stands on the newest row, and a missed
// read that answered nil there would let a copy behind the leader write the row the leader lost.
// A row the judgement finds goes on to the move below at its revision; a hold ends the loop on
// errFilterHeld, a gone session ends it settled, and a judgement that did not answer ends it on
// errFilterMissingUnjudged. Every other writer passes no judge: a missing answer is a revision
// like any other to it, and one of 0 ends its loop (rowMovedUnder).
func fenceFilterWrite(ctx context.Context, logger *logging.Logger, registry *store.Registry, sessionID, after string, judge rebuildReader, write func() (uint64, filterWriteOutcome)) error {
	// stands is the revision of the row whose filter is on the consumer, and landed says a pass
	// put one there, which stands alone cannot: a write built for a session the bucket holds no
	// row for is fenced on revision 0. newest is what the bucket answered after that write.
	var stands, newest uint64
	landed := false
	for range filterFenceAttempts {
		wrote, outcome := write()
		if outcome == filterWriteSettled {
			// The consumer is as its row asks, there is none, or the record names none: no
			// filter of any row is a window in what this session is delivered through.
			return nil
		}
		if outcome == filterWriteSessionGone {
			// The session is gone, so the line leaving the filter to its next heartbeat is
			// wrong here. A write of this loop's standing on the consumer it left behind is
			// what this line reports instead.
			if landed {
				logger.Warn("listener left the filter of an older interest row on the consumer of a session the bucket holds no record for; the session is gone, so no heartbeat sets that filter and the consumer goes with the delete that took the record, or with the stream's inactive threshold",
					slog.String("session_id", sessionID), slog.String("after", after), slog.Uint64("wrote_revision", stands))
			}
			return errFilterSessionGone
		}
		if outcome == filterWriteNotMade || outcome == filterWriteHeld {
			if !landed {
				// Nothing of this loop's landed, so no older row's filter stands, and the
				// filter the consumer had before the loop is still on it.
				return errFilterNotWritten
			}
			if outcome == filterWriteHeld {
				return errFilterHeld
			}
			// A corrective pass that wrote nothing leaves the pass before it standing, and the
			// bucket answered a newer row than that one: that is the line below's case too.
			break
		}
		stands, landed = wrote, true
		var err error
		_, newest, err = storedTopics(ctx, registry, sessionID)
		judged := judge != nil && (errors.Is(err, errInterestRowMissing) || errors.Is(err, store.ErrInterestRefusedUnread))
		if judged {
			var read rebuildRead
			_, newest, read, err = judge(ctx)
			switch {
			case err != nil:
			case read == rebuildSessionGone:
				return nil
			case read == rebuildHeld:
				return errFilterHeld
			}
		}
		if err != nil && (judged || !errors.Is(err, errInterestRowMissing)) {
			logger.Warn("session consumer filter written and left unjudged: the interest row could not be read again; the session's next heartbeat sets it",
				slog.String("session_id", sessionID), slog.Uint64("wrote_revision", stands), slog.String("error", err.Error()))
			if judged {
				return fmt.Errorf("%w: %w", errFilterMissingUnjudged, err)
			}
			return fmt.Errorf("%w: %w", errFilterUnjudged, err)
		}
		if !rowMovedUnder(newest, stands) {
			return nil
		}
	}
	logger.Warn("session consumer filter left on an older interest row than the bucket holds; the session's next heartbeat sets it",
		slog.String("session_id", sessionID), slog.Uint64("wrote_revision", stands), slog.Uint64("newest_revision", newest))
	return errFilterOlderRow
}

// The ends of a fenced filter write that leave the consumer on a filter the bucket's newest row
// does not ask for, or one nobody judged, each as fenceFilterWrite answers it beside the line it
// or the pass logs: a caller that must say what that costs it (the takeover's narrowing of the
// former holder, roleSetHandler) names it, and the rest have nothing to add. errFilterHeld and
// errFilterMissingUnjudged follow a row the bucket no longer answers, which the relay restart
// pulls under neither of: a pass held over it and marked the session (holdForMissingRow), or its
// judgement did not answer (fenceFilterWrite's judge).
var (
	errFilterSessionGone     = errors.New("the bucket holds no record of the session, so the filter a write of this loop left stands on a consumer no session reads")
	errFilterNotWritten      = errors.New("no write of the newest interest row's filter landed, so the consumer keeps the filter it had")
	errFilterUnjudged        = errors.New("the filter was written and the interest row could not be read again to judge it")
	errFilterOlderRow        = errors.New("the filter left on the consumer is an older interest row's than the bucket holds")
	errFilterHeld            = errors.New("the session's interest row was found missing while the session is not gone, and the write held, so the consumer keeps the filter the pass before it left")
	errFilterMissingUnjudged = fmt.Errorf("%w, after the read answered the row missing and its leader read did not answer", errFilterUnjudged)
)

// fenceFilterWrite is the fence (the package's fenceFilterWrite) with this listener's own acts at
// an end that leaves the filter unconfirmed (filterUnconfirmed). A late mark also invalidates a
// full registration whose lock has already been released.
func (m *sessionDelivery) fenceFilterWrite(ctx context.Context, registry *store.Registry, sessionID, after string, judge rebuildReader, write func() (uint64, filterWriteOutcome)) error {
	err := fenceFilterWrite(ctx, m.logger, registry, sessionID, after, judge, write)
	if filterLeftUnconfirmed(err) {
		m.filterUnconfirmed(sessionID)
	}
	return err
}

// filterLeftUnconfirmed reports whether err, a fence's end, leaves the consumer on a filter the
// bucket's newest row does not ask for, or one nobody judged.
func filterLeftUnconfirmed(err error) bool {
	return errors.Is(err, errFilterUnjudged) || errors.Is(err, errFilterOlderRow)
}

// filterUnconfirmed is what this listener does where a write of sessionID's consumer filter ends
// unconfirmed, or a rebuild of it holds over a missing interest row (holdForMissingRow): it marks
// the session, so the heartbeat this listener answers after it runs the full path, and asks for
// the rewrite of the session's entry (sessionRewrites), which sends the listener that answers the
// session, wherever it runs, to the full path through the revision it compares.
func (m *sessionDelivery) filterUnconfirmed(sessionID string) {
	m.registrations.mark(sessionID)
	m.rewrites.ask(sessionID)
}

// rowMovedUnder reports whether the interest row the bucket answered at revision newest was
// stored after the row a filter write was built from, at revision wrote, so that a pass planned
// from the newest row is a correction and not a step back: a bucket's revisions only rise, so a
// strictly higher one is a write of that key the bucket took after the one wrote names.
//
// Equal is the answer the loop is looking for and ends it. Lower ends it too, and that is what
// makes this a comparison rather than newest != wrote: both of the loop's reads are direct gets,
// so with ENVOY_NATS_REPLICAS above 1 the one after the write can be answered by a copy up to one
// write behind the leader (bus.KeyValue.Get), and a pass started from such an answer plans from a
// row older than the one just written and writes that older row's filter, which is the loss this
// fence exists to prevent, with the next pass's lagging read free to do it again.
//
// A newest of 0 ends it as well, where the bucket holds no row for the session: a row the bucket
// lost under the write, since a removal that empties a row stores it with no topics
// (holdForMissingRow), or that same lagging copy answering for a key it has not got yet. A writer
// that starts no pull leaves the filter its write set, naming what the session followed when the
// write read its row, and the delete of a session's record takes its consumer with it anyway
// (deleteConsumer). The relay restart's settle judges an answer of no row instead
// (fenceFilterWrite's judge).
//
// Of the two answers below wrote, only the 0 is one a test of this build can produce, and
// TestAFenceWhoseBucketAnswersNoRowLeavesTheFilterItWroteOnALiveConsumer produces it by deleting
// the row's key under a write, with the session's record and consumer left standing. A copy
// answering a revision between 1 and wrote takes a bucket of more than one replica and a read the
// queue group hands to a copy that is behind, which nothing here chooses (bus.KeyValue.Get, which
// records that no test of this build reads a lagging copy); a reader who wants to watch that
// half fail needs a cluster (internal/testnats.StartCluster) with ENVOY_NATS_REPLICAS above 1
// and a way to pin the read to a lagging member, or a bucket handle that answers the row at a
// lower revision than the write it follows.
func rowMovedUnder(newest, wrote uint64) bool { return newest > wrote }

// storedTopics is the topics of sessionID's interest row as the bucket holds it now, with the KV
// revision it was read at. A row it can read no topics from is errInterestRowMissing: a session
// the bucket holds no row for (nats.ErrKeyNotFound) answers errInterestRowAbsent at revision 0, and
// a row this build cannot decode (store.ErrMalformedInterest) answers errInterestRowUndecodable at
// its own revision. A rebuild of the session consumer's filter judges that answer
// (readRebuildRow), and the fence's read after a write takes the revision it carries
// (fenceFilterWrite). Every other failure is the caller's to answer for, and carries no revision.
//
// The row is read from the bucket and never from the cache (store.Registry.RefreshAt): a caller
// writing the session consumer's filter from what it reads must hold a registration this
// listener's watch need not have delivered yet, and the revision is what that write is fenced
// on, which the fence reads this way too to see whether the row has moved (fenceFilterWrite).
func storedTopics(ctx context.Context, registry *store.Registry, sessionID string) ([]string, uint64, error) {
	row, revision, err := registry.RefreshAt(ctx, sessionID)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return nil, revision, errInterestRowAbsent
	case errors.Is(err, store.ErrMalformedInterest):
		return nil, revision, errInterestRowUndecodable
	case err != nil:
		return nil, 0, err
	}
	return row.Topics, revision, nil
}

// filterAfterUnsubscribe, filterAfterUnansweredRegistration, filterAfterRestart and
// filterAfterTakeover name what a write of a session consumer's filter built from the bucket's
// newest row follows, which its log line carries (storedFilterStep): the unsubscribe that removed
// topics from the row (refollow), the registration this listener could not answer
// (registerSession), the relay restart whose own filter write the fence is correcting
// (sessionRelays.settleFilter), or a claim that took a controller role from the session
// (narrowFormerHolder).
const (
	filterAfterUnsubscribe            = "unsubscribe"
	filterAfterUnansweredRegistration = "unanswered registration"
	filterAfterRestart                = "relay restart"
	filterAfterTakeover               = "role takeover"
)

// storedFilterWrite holds the filter of sessionID's consumer to the topics the bucket's newest
// row holds, every pass of it fenced on the revision that row was read at (fenceFilterWrite,
// storedFilterStep). after names what the write follows, for the log. sessions is the session
// registry a pass that finds the row missing reads the session's record from (holdForMissingRow).
//
// It owns the three things its callers would otherwise each repeat (refollow, registerSession,
// narrowFormerHolder): the listener that holds no session-consumer connection, which only a test
// builds and which writes nothing; the consumer-call budget (sessionConsumerCallTimeout) inside
// any earlier deadline ctx carries, armed on the session delivery's clock (sessionDelivery.clk),
// which here covers the whole loop and the wait for the session's lock before it, as it covers a
// relay restart's calls and the corrections after them; and the session's lock, which orders
// these writes against the registrations', the relay's restart and the delete a reaper or a stop
// makes of the same session. A registration holds that
// lock across its consumer call and its writes, so a write that found the lock taken for the whole
// budget gives up rather than wait on: the budget would be spent by then, and its own calls would
// fail. A route whose client waits for the write passes its request's ctx, bounded by
// sendRequestBudget (refollow); a registration this listener did not answer passes one bounded
// by the same budget, with the client's cancel dropped (registerSession); and a claim that took a
// controller role from the session passes one detached from its request and bounded by the claim
// route's deadline (narrowFormerHolder).
//
// It answers nil when the consumer filters on what the bucket's newest row asks, or there is no
// consumer to filter, and otherwise why it may not: a listener with no session-consumer
// connection, a budget that had ended before the write began, a lock that was not free within the
// budget, or the end the fence answered (fenceFilterWrite). A fence a read or a consumer call of
// which lost its connection (bus.ErrRequestLostWithConnection) is made again once the connection is
// back, inside the budget, with the session's lock released while it waits (relockAfterReconnect):
// every pass plans from the bucket's newest row, so the fence made again writes what the lost one
// would have. When its last pass's consumer call brought no answer because NATS is reconnecting, or
// its request was lost with its connection and the connection was not back within the budget
// (unanswered), the answer is that pass's failure, followed by the fence's end where the fence
// answered one: the fence judges the revision a pass was built from, not whether the pass's call
// reached the server, so it can answer nil for an unanswered call. The pass or the fence has
// logged what it met (storedFilterStep, fenceFilterWrite). A caller whose client waits returns that
// unanswered failure (refollow), and a caller that must say what the filter left standing costs it
// logs that itself (narrowFormerHolder).
// Its budget uses the delivery's clock and covers both the lock wait and the fence's passes.
func (m *sessionDelivery) storedFilterWrite(ctx context.Context, registry *store.Registry, sessions *session.SessionRegistry, sessionID, after string) error {
	return m.storedFilterWriteMode(ctx, registry, sessions, sessionID, after, false)
}

// strictFilterWrite is storedFilterWrite for a caller that answers its client by whether the
// consumer now filters on the bucket's newest row (refollowStrict): it answers every failure the
// write met, not only an unanswered call - a lock that was not free, a row it could not read or
// judge, and an update the server refused among them - so the caller can answer a retry rather than
// an answer that holds only if the filter changed. A consumer the stream does not hold is no
// failure: no consumer holds an older filter. A pass held over a missing row (strictRow), and a
// read after a landed pass that misses the row and is then held by the leaders' judgement
// (strictJudge), are answered with errFilterHeld, a first pass's hold included, so the caller can
// tell the hold from a write that failed. A confirmed hold ends this write even if an earlier pass
// lost its connection: a retry could read the stale row the leader lost and overrule the hold.
func (m *sessionDelivery) strictFilterWrite(ctx context.Context, registry *store.Registry, sessions *session.SessionRegistry, sessionID, after string) error {
	return m.storedFilterWriteMode(ctx, registry, sessions, sessionID, after, true)
}

// storedFilterWriteMode is storedFilterWrite, and strictFilterWrite where strict is set.
func (m *sessionDelivery) storedFilterWriteMode(ctx context.Context, registry *store.Registry, sessions *session.SessionRegistry, sessionID, after string, strict bool) error {
	if m == nil || m.consumers == nil {
		return errNoSessionConsumers
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, sendRequestBound(sessionConsumerCallTimeout))
	defer cancel()
	// A ctx that had ended before the write began says nothing of this write's wait for the lock:
	// the write has no budget left to wait or call in, so it takes no lock and says the budget had
	// ended. The settle of a registration this listener did not answer runs on that registration's
	// own budget (registerSession), which the registration's own work has often spent. It leaves
	// the filter unconfirmed as a lock that was not free does (filterUnconfirmed), so the
	// session's registration after it takes the full path, which sets the filter.
	if err := ctx.Err(); err != nil {
		m.filterUnconfirmed(sessionID)
		m.logger.Warn("session consumer filter left unchanged: the filter write's budget had ended before the write began; the session's next heartbeat sets it",
			slog.String("session_id", sessionID), slog.String("after", after), slog.String("error", err.Error()))
		return fmt.Errorf("the filter write's budget had ended before the write began: %w", err)
	}
	unlock, err := m.locks.lockWithin(ctx, sessionID)
	if err != nil {
		m.filterUnconfirmed(sessionID)
		m.logger.Warn("session consumer filter left unchanged: the session's lock was not free within the filter write's budget; the session's next heartbeat sets it",
			slog.String("session_id", sessionID), slog.String("after", after), slog.String("error", err.Error()))
		return fmt.Errorf("the session's lock was not free within the filter write's budget: %w", err)
	}
	defer func() { unlock() }()
	// Every call made under the lock is made under a context marked so (bus.WithLockHeld): a read
	// made while the main connection is down answers the loss at once, unsent, rather than waiting
	// for the connection with the lock held, and the wait for it is made with the lock released
	// (relockAfterReconnect), under the unmarked ctx.
	locked := bus.WithLockHeld(ctx)
	row := m.bucketRow(registry, sessions, sessionID, after)
	var judge rebuildReader
	if strict {
		row = m.strictRow(registry, sessions, sessionID, after)
		judge = m.strictJudge(registry, sessions, sessionID, after)
	}
	for {
		var last, lost error
		held := false
		end := m.fenceFilterWrite(locked, registry, sessionID, after, judge, func() (uint64, filterWriteOutcome) {
			var revision uint64
			var outcome filterWriteOutcome
			revision, outcome, last = m.storedFilterStep(locked, registry, sessionID, after, row)
			lost = cmp.Or(lost, lostConnection(last))
			held = outcome == filterWriteHeld
			return revision, outcome
		})
		if strict && (held || errors.Is(end, errFilterHeld)) {
			if errors.Is(end, errFilterHeld) {
				return end
			}
			return fmt.Errorf("%w: %w", end, errFilterHeld)
		}
		if lost := cmp.Or(lost, lostConnection(end)); m.relockAfterReconnect(ctx, sessionID, &unlock, lost) {
			continue
		} else if lost != nil {
			last = lostWaitEnded(ctx, lost)
		}
		switch {
		case strict && last != nil && end != nil:
			return fmt.Errorf("%w: %w", last, end)
		case strict && last != nil:
			return last
		case !unanswered(last):
			return end
		case end == nil:
			// The last pass's call did not answer, so the consumer may still hold the filter an
			// earlier write left, though the fence found the row that pass read the newest: the
			// pass marked the session, and the entry's rewrite tells the listener that answers it.
			m.rewrites.ask(sessionID)
			return last
		default:
			return fmt.Errorf("%w: %w", last, end)
		}
	}
}

// errNoSessionConsumers is storedFilterWrite's answer on a listener that holds no
// session-consumer connection, which only a test builds: it writes no filter.
var errNoSessionConsumers = errors.New("this listener holds no session-consumer connection, so it writes no consumer filter")

// storedFilterStep is one pass of a fenced write of the filter the bucket's newest interest row
// asks for: it reads that row from registry, sets the consumer's filter to the subjects its
// topics build, and answers the fence driving it with what its call left on the consumer and the
// revision the row was read at (filterWriteOutcome, fenceFilterWrite). It creates no consumer:
// one the stream does not hold is left to the session's next registration, so the server's
// answer for a consumer that is gone (bus.ErrSessionConsumerNotFound) is logged by nothing here
// and ends the fence, there being no consumer for a filter of any row to stand on
// (filterWriteSettled). after names what the write follows, for the log, and row reads the row
// (bucketRow, or leaderRow for the relay restart's settle, which gives the fence the same reader to
// judge with).
//
// A row it found missing holds the pass (holdForMissingRow, which logs it) where the session is not
// gone: it sends nothing and ends the fence (filterWriteHeld), so the filter the consumer has
// stands. Where the session is gone it sends nothing either and ends the fence with nothing left to
// judge (filterWriteSettled). A row it could not read, or whose topics it could
// not judge (storedRowFilter), is a pass that planned nothing, and a call the server refused one
// that sent nothing: each leaves what the pass before it left and ends the fence
// (filterWriteNotMade). A call whose answer did not come back may have set this row's filter, so
// it is the fence's to judge like one that answered (filterWriteLanded, consumerCallAnswered). The
// read's, the judgement's or the call's failure, which it logs, is its third answer, nil for a pass
// that met none (storedFilterWrite). A request that sent nothing because its connection was down
// (bus.RequestUnsent) is no failure it logs: the pass made nothing, and its caller makes the fence
// again once the connection is back (storedFilterWrite's relockAfterReconnect, and the relay's
// restart after settleFilter).
//
// It takes no lock and bounds nothing: the caller holds the session's lock over every pass of
// the fence and bounds ctx (storedFilterWrite, and sessionRelays.settleFilter under a restart).
func (m *sessionDelivery) storedFilterStep(ctx context.Context, registry *store.Registry, sessionID, after string, row rebuildReader) (uint64, filterWriteOutcome, error) {
	topics, revision, read, err := row(ctx)
	switch {
	case bus.RequestUnsent(err):
		return 0, filterWriteNotMade, err
	case err != nil:
		m.logger.Warn("session consumer filter left unchanged: the session's interests could not be read",
			slog.String("session_id", sessionID), slog.String("after", after), slog.String("error", err.Error()))
		return 0, filterWriteNotMade, err
	case read == rebuildSessionGone:
		return 0, filterWriteSettled, nil
	case read == rebuildHeld:
		return 0, filterWriteHeld, nil
	}
	if m.afterStoredRowRead != nil {
		m.afterStoredRowRead()
	}
	filter, err := m.storedRowFilter(ctx, registry, sessionID, topics)
	if err != nil {
		m.logger.Warn("session consumer filter left unchanged: the session's interests could not be judged",
			slog.String("session_id", sessionID), slog.String("after", after), slog.String("error", err.Error()))
		return 0, filterWriteNotMade, err
	}
	err = m.consumers.UpdateFilter(ctx, sessionID, filter)
	if m.afterFilterUpdate != nil {
		m.afterFilterUpdate()
	}
	if err != nil {
		switch {
		case errors.Is(err, bus.ErrSessionConsumerNotFound):
			// The fence turns a settled pass into nil, so the rewrite is asked for here, where
			// the missing consumer is met: the listener that answers the session creates it.
			m.registrations.mark(sessionID)
			m.rewrites.ask(sessionID)
			return 0, filterWriteSettled, nil
		case bus.RequestUnsent(err):
			return 0, filterWriteNotMade, err
		}
		m.logger.Warn("session consumer filter update failed",
			slog.String("session_id", sessionID), slog.String("after", after), slog.String("error", err.Error()))
		if consumerCallAnswered(err) {
			return 0, filterWriteNotMade, err
		}
		m.registrations.mark(sessionID)
		return revision, filterWriteLanded, err
	}
	return revision, filterWriteLanded, nil
}

// lostConnection is err when it is a request whose connection was lost
// (bus.ErrRequestLostWithConnection), and nil for any other.
func lostConnection(err error) error {
	if errors.Is(err, bus.ErrRequestLostWithConnection) {
		return err
	}
	return nil
}

// lostWaitEnded names err, a request whose connection was lost (bus.ErrRequestLostWithConnection)
// and whose wait for that connection ended with ctx (bus.Reconnected, relockAfterReconnect), with
// bus.ErrReconnecting and ctx's error too, as a wait inside the bus's ensureConnWithContext answers
// it (`bus: NATS is reconnecting: context deadline exceeded`). Every other err is returned as it
// is.
func lostWaitEnded(ctx context.Context, err error) error {
	if errors.Is(err, bus.ErrRequestLostWithConnection) && ctx.Err() != nil {
		return fmt.Errorf("%w: %w: %w", err, bus.ErrReconnecting, ctx.Err())
	}
	return err
}

// consumerCallAnswered reports whether err is the server's own answer to a consumer call, which
// says that call changed nothing: a JetStream API error (a create or an update the server
// refused, bus.ErrConsumerLimitReached among them), a call the connection's grant may not make
// (bus.ErrConsumerNotGranted, which wraps bus.ErrPublishDenied), a consumer the stream does not
// hold (bus.ErrSessionConsumerNotFound), and a session id no consumer can be named after
// (bus.ErrNoSessionConsumerName), which is refused before anything is sent.
//
// Every other failure leaves the call ambiguous: a request that timed out, a context that ended
// under it, a connection that went (bus.ErrRequestLostWithConnection among them) are answers that
// did not come back, and the server may have applied the call all the same. So is a create or
// update answered 503 err_code 10008 (bus.ErrConsumerWriteUnconfirmed): a member that knows no
// meta leader answers it while the meta leader may apply the same request. A fenced filter write
// treats one as a write that may stand (fenceFilterWrite), because an older row's filter left on
// a consumer with nothing to read it again is exactly what that fence is there to catch. The cost
// of being wrong, for a call that did not land, is one bucket read when the row has not moved
// since the pass read it. When the row has moved, it is one more pass: a bucket read, the
// consumer's read and an update that writes the newer row's filter, which the fence would
// otherwise have left unwritten.
func consumerCallAnswered(err error) bool {
	if errors.Is(err, bus.ErrConsumerWriteUnconfirmed) {
		return false
	}
	var api *jetstream.APIError
	return errors.As(err, &api) ||
		errors.Is(err, bus.ErrConsumerNotGranted) ||
		errors.Is(err, bus.ErrSessionConsumerNotFound) ||
		errors.Is(err, bus.ErrNoSessionConsumerName)
}

// unanswered reports whether a call brought no answer because its connection was reconnecting
// or lost the request. A timeout or ended context is not enough: its error chain must contain
// bus.ErrReconnecting or bus.ErrRequestLostWithConnection.
func unanswered(err error) bool {
	return errors.Is(err, bus.ErrReconnecting) || errors.Is(err, bus.ErrRequestLostWithConnection)
}
