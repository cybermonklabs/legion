package catchup

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"

	"github.com/sjawhar/envoy/listenerwire"
)

// hooks are the points at which a test of this package watches a replica's work or holds it, so a
// test makes a reader busy, a read slow or an answer late on purpose rather than by timing luck. The
// package's own tests set them on a Config (export_test.go); production leaves them unset.
// Each function is called on the run's own goroutine, with the run's context, which a stop ends,
// or with the narrower bound its point runs under; a hook that holds the run returns once that
// context ends. evidenceStatus is called too on the goroutines of a change's reads of its keys,
// several at once (readContextKeys), so a hook there takes calls at once.
type hooks struct {
	// started is called once a run has passed its queue-age check and taken its reader, before
	// its first read.
	started func(ctx context.Context, request listenerwire.CatchupQueuedRequest)
	// captured is called once a read has captured the mailbox stream's identity, its tail and the
	// service's time together, with that tail, before its reader is made. A read that starts again
	// after an identity change is called again. ctx carries the read bound D.
	captured func(ctx context.Context, request listenerwire.CatchupQueuedRequest, tail uint64)
	// framed is called after each frame is published, with the frame's mailbox sequence. ctx
	// carries the frames' bound, D less recaptureReserve.
	framed func(ctx context.Context, request listenerwire.CatchupQueuedRequest, seq uint64)
	// answering is called before a run's answer is published. ctx carries the minute after the
	// reads end in which the answer is published or given up.
	answering func(ctx context.Context, request listenerwire.CatchupQueuedRequest)
	// answered is called after a run's answer is published and before the request is
	// acknowledged.
	answered func(ctx context.Context, request listenerwire.CatchupQueuedRequest)
	// readAdmitted is told of each stored read admitted, with its kind, the slots it covered at its
	// token, and the slot clock's time and the replica's order of that token (rateSlots.order); it
	// runs before the read touches a store, so a test holds an admitted read there.
	readAdmitted func(kind listenerwire.CatchupStoredReadKind, slots []int, at time.Duration, order uint64)
	// readWaits is called when a stored read or a daemon read that found nothing to answer is
	// about to subscribe the subject it reads for its wait, with that subject. A publish there
	// before the subscription takes is heard by no notification, so a test publishes here to see
	// the read find it all the same.
	readWaits func(ctx context.Context, subject string)
	// readRechecking is called when such a read holds its subscription and has read the store
	// just after the server took the subscription, or just after a notification it heard, still
	// finding nothing, with the subject it reads, before it waits readSettle to read the store once
	// more. A message stored here that no notification announces, as one published through a
	// server that has not yet learnt of the subscription, or one stored after its notification
	// came, is found by that read.
	readRechecking func(ctx context.Context, subject string)
	// readSettled is called the first time such a read has read the store once more after
	// readSettle and still found nothing, with the subject it reads: from here only a notification
	// wakes it before its wait ends.
	readSettled func(ctx context.Context, subject string)
	// readHears is called when such a read takes a notification of a publish on the subject it
	// reads, with that subject, and the read drops the notification when it answers false, as one
	// a server that had not yet learnt of the subscription never sent; nil hears every
	// notification.
	readHears func(ctx context.Context, subject string) bool
	// pagePassed is told of each pass a read makes of one page (readOnce), with the subject, the
	// first sequence the page reads, the pass's number from 1, and whether a pass after the first
	// fell short of the first pass's last item, so a test counts the leader passes of each page.
	pagePassed func(ctx context.Context, subject string, firstSeq uint64, pass int, short bool)
	// recordWriting is called before each conditional write of a context record or a dead-letter
	// record, after the reads the write is conditional on, with the record's subject: a write
	// stored here lands after those reads, so the service's write is refused and decides again on
	// it.
	recordWriting           func(ctx context.Context, subject string)
	collectionRecordWriting func(context.Context, string) error
	conditionalWrite        func(context.Context, writeKind, string, uint64) error
	// bucketWriting is called by writeHead, storeFenced, storeAgain and the collector's store again
	// of a key (storeKeyAgain) just before their append to envoy_context_records, and by storeTopic
	// for each key of its batch just before the batch, after every read the append is conditional
	// on, with the key's subject: a test holds the attempt there across a writer hold and restore
	// of the bucket, or writes the key there.
	bucketWriting func(ctx context.Context, subject string)
	bucketSending func(ctx context.Context, subject string, batch bool) error
	changeStarted func(ctx context.Context, sid, cid string)
	changeEnded   func(ctx context.Context, sid, cid string)
	// bucketWritten is called by storeFenced, storeAgain and storeKeyAgain once their append of a
	// topic text, authority part or staged part key is acknowledged, and by storeTopic for each key
	// of its batch once the batch is, with the key's subject: a test holds a change there after its
	// step 1 stored the key and before its step 2 reads the head again. A store acknowledged after
	// its change has answered (sendChargedStore) calls none.
	bucketWritten func(ctx context.Context, subject string)
	// guardWriting is called by createIfAbsent before the guard reads the subject of an
	// expect-empty write, with the write's kind and that subject, so a test sees each kind guarded.
	guardWriting func(ctx context.Context, kind writeKind, subject string)
	// guardReads stands in for the JetStream API every guard read goes through (guardAPI), given
	// the one the replica made on the write's connection: a test answers the leader's reads of one
	// subject from a script of its own.
	guardReads func(api bus.JetStreamAPI) bus.JetStreamAPI
	// noticePublishing is called once a dead-letter record that names a notice is durable, before
	// the service publishes the notice under catch-up's notice id of the nonce that record holds
	// (native.NoticeCatchupMessageID), with the dead-letter subject: a message stored here under
	// that id is one the notice's publish is answered as a duplicate of.
	noticePublishing func(ctx context.Context, subject string)
	// landingReading is called in a landing wait (awaitLanding) before each read of the head
	// subject's newest record, and in the tail check's landing (landedByReads) before each read of
	// the last sourced revision, with the subject and the revision the wait is for, so a test makes
	// the wait read once a record has landed.
	landingReading func(ctx context.Context, subject string, revision uint64)
	// headsListing answers each listing of a session's head keys that the enumeration of its
	// contexts takes (sessionContexts), with the session, in the place of the leader's STREAM.INFO
	// filtered on those keys, which list takes, so a test answers it as an older state of the
	// stream does.
	headsListing func(ctx context.Context, sid string, list func() (bus.StreamStatus, error)) (bus.StreamStatus, error)
	// headsListed is called by the enumeration of a session's contexts once it has taken its listing
	// of the session's head keys, before it reads the first of them, with the session: a head stored
	// here is stored after the listing and before the reads.
	headsListed func(ctx context.Context, sid string)
	// evidenceStatus replaces each filtered stream-status answer that closes an evidence scan,
	// proves that a mailbox read's filter holds nothing to read, or decides whether a key read's
	// "no message" is unlisted (readKey), so a test supplies a stale or incomplete subject index
	// independently of the message-get answers; and, with the record's mailbox subject, the answer
	// whose ts the session rule of a missing predecessor reads after its re-read (explainMissing),
	// so a test supplies a server's clock that only days of waiting reach.
	evidenceStatus func(context.Context, string, bus.StreamStatus) (bus.StreamStatus, error)
	followsListing func(context.Context, string, func() (bus.StreamStatus, error)) (bus.StreamStatus, error)
	// evidenceFirstRecord replaces the server-stored time of the record that an evidence read's
	// message get of ENVOY_NOTIFICATIONS's first sequence seq found, nil for none, so a test supplies
	// a record older or younger than 72 hours less S, which only days of waiting make.
	evidenceFirstRecord func(ctx context.Context, seq uint64, at *time.Time) (*time.Time, error)
	// evidenceSourceFirst replaces the source revision of the first current-epoch record of the
	// bucket's source that an evidence read found, 0 for none, so a test reads what each read found
	// or answers another.
	evidenceSourceFirst func(ctx context.Context, revision uint64) (uint64, error)
	// evidenceRecordReads is told of each read of a head subject's records that an evidence read
	// makes (headRecords.next), with the subject and the sequence it reads from, so a test counts
	// what a classification reads.
	evidenceRecordReads func(ctx context.Context, subject string, from uint64)
	// classified is told of each class a reader decides from a head it read (classifyHead), with
	// the head's revision, so a test reads the row a reader acted on.
	classified func(ctx context.Context, sid, cid string, revision uint64, class Class)
	// claimReading answers each reading a claim's check takes after its scan (settleClaim) in the
	// place of the leader's STREAM.INFO of stream filtered on subject, which read takes, so a test
	// lands a message around the reading or answers it as a server that holds an older part of
	// the stream does.
	claimReading func(ctx context.Context, stream, subject string, read func() (bus.StreamStatus, error)) (bus.StreamStatus, error)
	// passTimer makes each timer of the collection's run, the hour mark of a pass and the wait
	// before the next one, in place of time.NewTimer: it answers the channel the timer fires on,
	// and ctx ends once run no longer waits for it. A test fires each timer when it chooses, so
	// only the test moves a pass's hour.
	passTimer       func(ctx context.Context, d time.Duration) <-chan time.Time
	contextSetAside func(context.Context, string, string)
	budgetClock     func() time.Time
	budgetSpeedUp   int64
	// servedTimer makes each timer of the served key's reads while the replica serves
	// (keepServed), as passTimer makes the collection's, so only the test moves the minute.
	servedTimer func(ctx context.Context, d time.Duration) <-chan time.Time
	// registrationTimer makes each wait before a failed registration of the endpoints is tried
	// again (retryRegistration), as passTimer makes the collection's, so only the test moves it.
	registrationTimer func(ctx context.Context, d time.Duration) <-chan time.Time
	// followsPublishing is called once a followers read admitted on this replica has its answer,
	// before the answer is encoded and published, while the read still holds its topic, so a test
	// holds the answer there.
	followsPublishing func(ctx context.Context)
	// passEntered is called on a collection pass's goroutine as the pass starts, before its scan,
	// and passExited as it ends, so a test sees each pass's start and end apart from its timers and
	// holds a pass at its start.
	passEntered func(ctx context.Context)
	passExited  func(ctx context.Context)
	// collectorWait is called as a collection pass begins its landing wait at R7's step, the
	// fallback sync's at the third and the one before the head deletes at the fifth, armed for
	// landing_wait, and the function it answers as that wait returns, told whether landing_wait
	// passed first, so a test judges each wait's return against its deadline.
	collectorWait func(ctx context.Context, step int, armed time.Duration) (ended func(timedOut bool))
	// retentionTTL takes the place of a session copy's TTL in the retention rule, so a test
	// shortens the 72 hours to what the copies it writes carry; zero keeps native.FanoutCopyTTL.
	retentionTTL time.Duration
	// pinnedURLs and answerURLs are the URLs the pinned and the answering connections dial in
	// place of Settings.NATSURLs, so a test puts each kind of connection behind a proxy of its own.
	pinnedURLs  []string
	answerURLs  []string
	sendingURLs []string
	// owedObserving counts the tail checks' oldest-owed observations that run now, each from
	// before its check's answer to its end, recorded or not, so a test reads the gauge once each
	// has ended; nil counts none.
	owedObserving *atomic.Int64
	// clockSkew takes the place of S, contracts.ClockSkewBound, in the retention rule and the
	// fallback sync's skip window, so a test sets the bound its clocks keep, 0 among them; nil keeps
	// the constant.
	clockSkew *time.Duration
	// requestTimeout bounds each request of the replica's connections, a read and a write alike,
	// beside the bounds the program sets itself (recordAttemptWait, the caller's deadline), and
	// requestEnded is told of each such request's end (bus.WithRequestTimeout), so a test knows how
	// long a collection pass takes at its worst and fails on a request that reached the timeout;
	// zero keeps the program's bounds alone.
	requestTimeout time.Duration
	requestEnded   func(ctx context.Context, took time.Duration, timedOut bool)
	// pinnedRenewBefore takes the place of natscred.ServiceRenewBefore as the lead before its
	// token's expiry at which the replica ends its pinned connection, so a test with a token of
	// minutes sees the end; zero keeps ServiceRenewBefore.
	pinnedRenewBefore time.Duration
	// sendingLife takes the place of L, the most a sending connection's user lives, so a test
	// runs a lease of seconds; zero keeps L.
	sendingLife time.Duration
	// confirmMargin takes the place of M, the margin past L a confirmation's writer waits; zero
	// keeps M.
	confirmMargin time.Duration
	// passReadFails is asked before each read of ENVOY_CONTROL's pass subject (learnPass), after its
	// first identity read, and fails the read with the error it answers, nil for none.
	passReadFails func(ctx context.Context) error
	// holdPassAnswer holds the answer that carries the copy at seq before the replica takes its
	// arrival time.
	holdPassAnswer func(ctx context.Context, seq uint64)
	// passReadAnswered is told of each copy a read of the pass subject carried, with the identity
	// of ENVOY_CONTROL the leader answered just before and just after the read, and the copy's
	// arrival time.
	passReadAnswered func(before string, seq uint64, after string, at time.Time)
	// writerTurn is called at the top of each turn of the confirmation's writer.
	writerTurn func(ctx context.Context)
	// holdRecordPublish holds the writer's publish of record, after its read of the newest record.
	holdRecordPublish func(ctx context.Context, record listenerwire.CatchupVisibilityConfirmation)
	// confirmTry is told, with the try's start, when each try of the writer begins, and again, done,
	// when it returns, whatever it stored.
	confirmTry func(started time.Time, done bool)
	// recordStored is told of each publish of a confirmation record: when its try's read of the
	// newest record started, when its publish was sent and answered, the acknowledged stream
	// sequence, the record, and the publish's error, nil for an acknowledged store.
	recordStored func(started, published, acked time.Time, seq uint64, record listenerwire.CatchupVisibilityConfirmation, err error)
	// pinnedEnded is told the cause of each end of the pinned connection and of each refused
	// connect of its dial (confirmationPinnedEnded).
	pinnedEnded func(cause string)
	// socketDialed is told, with the test host's clock, when the replica dials each sending
	// connection, named connection.
	socketDialed func(connection string, at time.Time)
	// socketClosed is told, with the test host's clock, when the replica itself closes the socket
	// of each sending connection, named connection.
	socketClosed func(connection string, at time.Time)
	// sendHeld holds a send between its check and its hand-over to its sending connection.
	sendHeld func(ctx context.Context, msg bus.SubjectWrite)
	// handoverHeld isolates a checked send from the later socket handover without moving
	// sendHeld, whose release must precede the final applied-copy decision.
	handoverHeld func(ctx context.Context, msg bus.SubjectWrite)
	// flushHeld holds a sending connection's flush, named connection.
	flushHeld func(ctx context.Context, connection string)
	// passApplied is told of each copy of a pass record the replica applies, with the identity of
	// ENVOY_CONTROL it was read under and its sequence, once the replica's decisions read it.
	passApplied func(identity string, seq uint64)
	// passReading is called by the replica's follower of the copies before each of its reads, so a
	// test whose check reads every request a connection sends holds the follower off it.
	passReading func(ctx context.Context)
	// clientDialed is handed each client the replica dials, the pinned client's replacements
	// among them, before the replica uses it, so a test sets the bus's recorder of conditional
	// writes (bus.Client.RecordConditionalSendsForTest) on every connection the replica writes on.
	clientDialed func(client *bus.Client)
	// slotClock is the monotonic clock the replica's rate slots run on, nil for the process's own
	// (processClock): a test steps it by hand at a rate of its own (catchuptest.RateClock).
	slotClock monotonic
	waitClock interface{ Now() time.Duration }
	// rateSlotCreate is asked before each create of a never-written rate slot, with the slot: true
	// sends that create as one PutKey with no expectation, as the server's fail-open check on a
	// store error would let a create land over a value (nats-io/nats-server#9072).
	rateSlotCreate func(slot int) (dropExpectation bool)
	// rateSlotWriting is asked before each write of a rate slot, with the slot and the write's
	// kind, and answers what becomes of it: sent, sent with its answer lost, or lost unsent.
	rateSlotWriting func(slot int, kind slotWriteKind) slotFault
	// rateSlotWritten is told what each write of a rate slot came to.
	rateSlotWritten func(slot int, kind slotWriteKind, outcome slotOutcome)
	// rateSlotReading answers each leader read of a rate slot in a take round in place of what the
	// leader answered, as a deposed leader answers a revision already replaced.
	rateSlotReading func(slot int, read slotRead) slotRead
	// pingAnswers takes the place of the instance ids a ping of the slots' shares collected, so a
	// test drops the replies between replicas.
	pingAnswers func(ids []string) []string
	// slotTarget takes the place of the share of the replica of rank among n, for each replica a
	// take round hands slots to, where it answers true, so a test sets the holdings a settle run
	// starts from.
	slotTarget func(n, rank int) (int, bool)
	// storedReadSubscribing is asked before each queue subscription to a stored-read subject that
	// a replica adds (readSubscriptions.follow), with the subject and how many it holds to it, and
	// an error it answers refuses that addition as the client's refusal would.
	storedReadSubscribing func(subject string, held int) error
	// retryDraw draws the random number a stored-read refusal's retry interval is taken from
	// (storedReadRefusal) in place of math/rand/v2's Uint64, so a test fixes the interval.
	retryDraw func() uint64
	// passChecked is called by a read of the copies (learnPass) once the identity of ENVOY_CONTROL
	// it read after the read matches the one it read before, with that identity, before it applies
	// what it read, so a test holds the read there while another read applies.
	passChecked func(ctx context.Context, identity string)
	// endpointsFlush answers the flush of the endpoints' subscriptions once every endpoint is added
	// (serveEndpoints) in the place of the answering connection's flush, which flush makes, so a
	// test fails a registration that has subscribed every endpoint.
	endpointsFlush func(ctx context.Context, flush func(context.Context) error) error
	streamStatus   func(ctx context.Context, stream string, status bus.StreamStatus) (bus.StreamStatus, error)
}

func (h hooks) runStarted(ctx context.Context, request listenerwire.CatchupQueuedRequest) {
	if h.started != nil {
		h.started(ctx, request)
	}
}

func (h hooks) tailCaptured(ctx context.Context, request listenerwire.CatchupQueuedRequest, tail uint64) {
	if h.captured != nil {
		h.captured(ctx, request, tail)
	}
}

func (h hooks) framePublished(ctx context.Context, request listenerwire.CatchupQueuedRequest, seq uint64) {
	if h.framed != nil {
		h.framed(ctx, request, seq)
	}
}

func (h hooks) answerDue(ctx context.Context, request listenerwire.CatchupQueuedRequest) {
	if h.answering != nil {
		h.answering(ctx, request)
	}
}

func (h hooks) answerPublished(ctx context.Context, request listenerwire.CatchupQueuedRequest) {
	if h.answered != nil {
		h.answered(ctx, request)
	}
}

func (h hooks) readWaiting(ctx context.Context, subject string) {
	if h.readWaits != nil {
		h.readWaits(ctx, subject)
	}
}

func (h hooks) readRecheckDue(ctx context.Context, subject string) {
	if h.readRechecking != nil {
		h.readRechecking(ctx, subject)
	}
}

func (h hooks) readNotifiedOnly(ctx context.Context, subject string) {
	if h.readSettled != nil {
		h.readSettled(ctx, subject)
	}
}

func (h hooks) notificationHeard(ctx context.Context, subject string) bool {
	return h.readHears == nil || h.readHears(ctx, subject)
}

func (h hooks) pagePass(ctx context.Context, subject string, firstSeq uint64, pass int, short bool) {
	if h.pagePassed != nil {
		h.pagePassed(ctx, subject, firstSeq, pass, short)
	}
}

func (h hooks) recordWrites(ctx context.Context, subject string) {
	if h.recordWriting != nil {
		h.recordWriting(ctx, subject)
	}
}

func (h hooks) bucketWrites(ctx context.Context, subject string) {
	if h.bucketWriting != nil {
		h.bucketWriting(ctx, subject)
	}
}

func (h hooks) bucketStored(ctx context.Context, subject string) {
	if h.bucketWritten != nil {
		h.bucketWritten(ctx, subject)
	}
}

func (h hooks) guardWrite(ctx context.Context, kind writeKind, subject string) {
	if h.guardWriting != nil {
		h.guardWriting(ctx, kind, subject)
	}
}

func (h hooks) noticeDue(ctx context.Context, subject string) {
	if h.noticePublishing != nil {
		h.noticePublishing(ctx, subject)
	}
}

func (h hooks) landingReads(ctx context.Context, subject string, revision uint64) {
	if h.landingReading != nil {
		h.landingReading(ctx, subject, revision)
	}
}

// headsLists is list's answer, or headsListing's in its place where it is set.
func (h hooks) headsLists(ctx context.Context, sid string, list func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
	if h.headsListing != nil {
		return h.headsListing(ctx, sid, list)
	}
	return list()
}

func (h hooks) headsListTaken(ctx context.Context, sid string) {
	if h.headsListed != nil {
		h.headsListed(ctx, sid)
	}
}

func (h hooks) classifiedAs(ctx context.Context, c classification) {
	if h.classified != nil {
		h.classified(ctx, c.head.sid, c.head.cid, c.head.revision, c.class)
	}
}

func (h hooks) passAppliedTo(identity string, seq uint64) {
	if h.passApplied != nil {
		h.passApplied(identity, seq)
	}
}

func (h hooks) passReads(ctx context.Context) {
	if h.passReading != nil {
		h.passReading(ctx)
	}
}

func (h hooks) dialed(client *bus.Client) {
	if h.clientDialed != nil {
		h.clientDialed(client)
	}
}

func (h hooks) passReadChecked(ctx context.Context, identity string) {
	if h.passChecked != nil {
		h.passChecked(ctx, identity)
	}
}

func (h hooks) writerTurns(ctx context.Context) {
	if h.writerTurn != nil {
		h.writerTurn(ctx)
	}
}

// owedObservation counts one oldest-owed observation as running, where owedObserving is set, and
// answers the function that counts it ended.
func (h hooks) owedObservation() (ended func()) {
	if h.owedObserving == nil {
		return func() {}
	}
	h.owedObserving.Add(1)
	return func() { h.owedObserving.Add(-1) }
}

// timer is a timer of d for the collection's run, from passTimer when it is set, and the function
// that stops it.
func (h hooks) timer(ctx context.Context, d time.Duration) (<-chan time.Time, func()) {
	if h.passTimer != nil {
		ctx, cancel := context.WithCancel(ctx)
		return h.passTimer(ctx, d), cancel
	}
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// servedTick is a timer of d for the served key's next read (keepServed), from servedTimer when it
// is set, and the function that stops it.
func (h hooks) servedTick(ctx context.Context, d time.Duration) (<-chan time.Time, func()) {
	if h.servedTimer != nil {
		ctx, cancel := context.WithCancel(ctx)
		return h.servedTimer(ctx, d), cancel
	}
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// monotonic is the clock a replica's rate slots run on: a span that only moves forward, at the rate
// of the process's monotonic clock, and a wake once it has passed d from now. The slots' wait,
// renewal and cutoff rest on its rate alone, never on a wall clock, a server's timer or a clock
// offset (R3).
type monotonic interface {
	Now() time.Duration
	After(d time.Duration) <-chan struct{}
}

// processClock is the process's monotonic clock, from start.
type processClock struct{ start time.Time }

func (c processClock) Now() time.Duration { return time.Since(c.start) }

func (c processClock) After(d time.Duration) <-chan struct{} {
	ch := make(chan struct{})
	time.AfterFunc(d, func() { close(ch) })
	return ch
}

func (h hooks) passEnters(ctx context.Context) {
	if h.passEntered != nil {
		h.passEntered(ctx)
	}
}

func (h hooks) passExits(ctx context.Context) {
	if h.passExited != nil {
		h.passExited(ctx)
	}
}

// collectorWaits tells collectorWait, where it is set, that a pass begins its landing wait at step,
// armed for armed, and answers the function that tells it the wait returned.
func (h hooks) collectorWaits(ctx context.Context, step int, armed time.Duration) (ended func(timedOut bool)) {
	if h.collectorWait == nil {
		return func(bool) {}
	}
	return h.collectorWait(ctx, step, armed)
}

// flushEndpoints is flush of the endpoints' subscriptions, or endpointsFlush's answer in its place
// where it is set.
func (h hooks) flushEndpoints(ctx context.Context, flush func(context.Context) error) error {
	if h.endpointsFlush != nil {
		return h.endpointsFlush(ctx, flush)
	}
	return flush(ctx)
}

func (h hooks) conditional(ctx context.Context, kind writeKind, subject string, expected uint64) error {
	if h.conditionalWrite != nil {
		return h.conditionalWrite(ctx, kind, subject, expected)
	}
	return nil
}
