package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// RevisionPublishWait bounds how long the revision loop waits for the stream's acknowledgement of
// one revision. It is longer than a source change's whole wait for a revision slot (RecordWait), so
// a stream that holds its acknowledgements keeps the slot taken past the change's deadline: the
// change fails with ErrRevisionSlotsFull and its input stays pending, rather than a slot freeing
// under it. A send that waits it out failed with an unknown outcome (failTimeout): the revision stays
// owed and its send again carries the same sequence, text and message id.
const RevisionPublishWait = 3 * RecordWait

// The revision loop's sending bounds (D7): at most revisionsPerSecond publishes a second and
// revisionHeadsInFlight heads with a send in flight, one each; while no stream or grant takes a
// revision, one probe send a revisionProbeEvery; and a failed send of one revision waits
// revisionRetry.Wait(n) after its n+1-th failure, a second doubling to five minutes.
const (
	revisionsPerSecond    = 1000
	revisionHeadsInFlight = 32
	revisionProbeEvery    = time.Minute
)

var revisionRetry = kvwatch.Backoff{First: time.Second, Max: 5 * time.Minute}

// The control keys of the evidence bucket (D15), beside the heads' state: the one-sender lease
// revisionLeaseKey and the publishing state publishingKey. Each is written by compare-and-swap on
// its own key, never under a head fence, and counts no source change.
const (
	revisionLeaseKey  = "ci.loop"
	revisionLeaseKind = "ci-loop"
	publishingKey     = "ci.publishing"
	publishingKind    = "ci-publishing"
)

// The lease's renewal and life (D15): the holder renews it every revisionLeaseRenew, and another
// process may take it over once revisionLeaseLife has passed since the holder's last renewal.
const (
	revisionLeaseRenew = 10 * time.Second
	revisionLeaseLife  = 30 * time.Second
)

// publishingRefresh is how old the publishing state may grow before its holder writes it again,
// unchanged, so the bucket's physical MaxAge never removes it while a holder runs; and
// publishingCheck how often the holder reads its age.
const (
	publishingRefresh = 24 * time.Hour
	publishingCheck   = time.Hour
)

// revisionIndexReread is how long after each complete read of the heads' state the loop's index
// reads it whole again (kvwatch.WithScheduledRead), which finds an owed revision its copy lost.
const revisionIndexReread = 10 * time.Minute

// The JetStream error codes the loop reads a refused publish by that nats.go names no constant
// for: 10060, the expected stream is not the one that holds the subject (nats-server's
// JSStreamNotMatchErr); 10077, the stream failed to store the message, which a stream at its limits
// with discard new answers "maximum ... exceeded" (JSStreamStoreFailedF); and 10047, the server has
// no resources left for it (JSInsufficientResourcesErr).
const (
	errCodeStreamNotMatch        jetstream.ErrorCode = 10060
	errCodeStreamStoreFailed     jetstream.ErrorCode = 10077
	errCodeInsufficientResources jetstream.ErrorCode = 10047
)

// RevisionLoopConfig configures a revision loop (StartRevisionLoop).
type RevisionLoopConfig struct {
	// Revisions is the handle the loop publishes each revision through, on the stream the
	// deployment declares (cievidence.RevisionsStream). The loop makes no stream: while none takes
	// its revisions, they stay owed.
	Revisions jetstream.JetStream
	// Send is the setting ENVOY_CI_REVISIONS (CIRevisionsSetting), which the loop records in the
	// publishing state at its start and in a bucket made again under it (recordSetting): turning
	// it on starts a new publishing epoch, and a start with it unchanged keeps the epoch. On, the
	// loop takes the lease and sends each owed revision. Off, it keeps its index of the revisions
	// owed, takes no lease, starts no send and probes no stream, and keeps the publishing state
	// from the bucket's age.
	Send bool
	// Clock times the loop's own waits (a failed send's, the probe's, the rate's, the lease's and
	// the stream's acknowledgement) and stamps its moments; the store's clock when nil.
	Clock clock.Clock
	// sendDoneHook, nil outside tests, runs after sendNext returns and before sendHead clears its
	// in-flight marker. A test holds the sender there while the watch applies a new change.
	sendDoneHook func(context.Context, cievidence.Head, int, time.Duration)
}

// RevisionLoop publishes each revision the heads of a store's evidence bucket owe, on the head's
// subject of the revisions stream, in the order of their sequence, one in flight per head
// (StartRevisionLoop), expires each head's source series at its deadline, and accounts for both.
//
// Its index of the owed revisions is the bucket itself: a watch of the bucket (kvwatch,
// revisionIndex) keeps a numeric row of each head with a live source series, its two owed ranges and
// its counts from the newest ledger, its deadline and the revisions of its keys, and no evidence or
// revision text. A restart, a rollout or a row the copy dropped finds each owed revision again from
// the bucket, with no new delivery. Each send reads its head from the stream's leader through the
// head fence, never from the row.
//
// One process sends at a time: the holder of the lease revisionLeaseKey, among the loops whose
// setting is on. A send commits the revision's first send under the head fence (startSend), publishes
// its text with a message id of its head and sequence, and marks it acknowledged under the fence
// (ackSend) once the stream answers, or records its failure (failSend). A send again keeps the
// sequence, text and message id of the first. Sending runs apart from settlement: no failure of it
// holds a settlement or another head.
//
// Every loop, whatever its setting, sweeps the index for source series due and writes each one's
// expiry receipt (sweepDue, Store.expireHead), and accounts for the bucket from its watch alone
// (accounts): each hour, at each checkpoint a joining process writes, and at its clean stop, it logs
// one line for each repository, "ci revisions hour", and one line for each receipt its watch applies,
// "ci revision expired" (D11, D15).
type RevisionLoop struct {
	store        *Store
	revisions    jetstream.JetStream
	send         bool
	clock        clock.Clock
	holder       string
	log          *slog.Logger
	watcher      *kvwatch.Watcher
	wake         chan struct{}
	done         chan struct{}
	sends        sync.WaitGroup
	sendDoneHook func(context.Context, cievidence.Head, int, time.Duration)
	// cutWake has the accounting write the process's checkpoint once its baseline is taken, and
	// accountsDone is closed once the accounting's loop has returned (keepAccounts).
	cutWake      chan struct{}
	accountsDone chan struct{}

	mu sync.Mutex
	// rows is the index: a row for each head with a live source series, and the tombstone of each
	// series whose receipt the current segment applied, by its key (evidencePrefix without "head."),
	// as the watch last delivered its state. read numbers the index's reads, which each row carries
	// the number of the last that found it.
	rows map[string]*revisionRow
	read uint64
	// acct is the accounting the watch feeds.
	acct accounts
	// queue holds the heads waiting for a send, those owing two first (queue[0]); queued, sending
	// and retries are the heads in it, with a send in flight, and waiting out a failed send.
	queue   [2][]revisionHead
	queued  map[string]bool
	sending map[string]bool
	retries map[string]clock.Timer
	// requeue keeps enqueues received during a send until sendHead clears its in-flight marker.
	// The row alone cannot do that: its watch may still owe a revision ackSend already marked.
	requeue map[string]int
	// leased says the loop holds the lease, at leaseRevision.
	leased        bool
	leaseRevision uint64
	// refusing says the stream refuses every revision (no stream, no grant): one probe send goes
	// out at probeAt, and none other until a send is acknowledged.
	refusing bool
	probeAt  time.Time
	// tokens is what the publish rate allows now, as of tokensAt: one for each publish, refilled at
	// revisionsPerSecond, at most a second's worth.
	tokens   float64
	tokensAt time.Time
	gate     clock.Timer
	// accepting says the publishing state already holds an eligibility boundary and no refusal:
	// an acknowledgement then moves nothing (markPublishing). publishingRead is when the holder last
	// read the state's age.
	accepting      bool
	publishingRead time.Time
}

// revisionRow is the index's row of one head with a live source series (D6): its identity, the
// revisions of its source and sending keys the watch delivered, the owed ranges of the newest
// ledger and their count, the index read that last found it; and for the accounting, the series, the
// stream sequence at which the watch first applied it, the number and the counts of its last accepted
// transition, the mode, the source series' deadline and backstop in Unix nanoseconds, the segment
// its last transition was applied in, and whether its series' receipt was applied (a tombstone until
// the segment ends). It keeps no check run, suite, status or revision text.
type revisionRow struct {
	head                  cievidence.Head
	sourceRev             uint64
	sentRev               uint64
	owed                  [2]owedRange
	count                 uint8
	read                  uint64
	series                string
	seriesRev             uint64
	transition            uint64
	counts                ledgerCounts
	sending               bool
	deadline              int64
	backstop              int64
	segment               uint64
	expired               bool
	legacyGuardAt         int64
	legacyGuardUnreadable bool
}

// revisionHead is a head waiting in the loop's queue.
type revisionHead struct {
	key  string
	head cievidence.Head
}

// StartRevisionLoop starts the revision loop of store's evidence bucket, which must be open
// (WithEvidenceBucket), and returns it; it runs until ctx ends, and then lets the lease go and ends
// its watch (Done). It makes no stream and no bucket: it takes both handles from its caller. Before
// it returns, it records its setting (config.Send) in the publishing state, so every head write after
// its start decides under it, and it refuses to start where it cannot.
func StartRevisionLoop(ctx context.Context, store *Store, config RevisionLoopConfig) (*RevisionLoop, error) {
	if !store.evidence.Opened() {
		return nil, errors.New("cistore: the revision loop needs the evidence bucket")
	}
	if config.Send && config.Revisions == nil {
		return nil, errors.New("cistore: a revision loop that sends needs the revisions stream's handle")
	}
	recording, cancel := store.clock.WithTimeout(ctx, RecordWait)
	_, err := store.recordSetting(recording, config.Send)
	cancel()
	if err != nil {
		return nil, err
	}
	c := config.Clock
	if c == nil {
		c = store.clock
	}
	l := &RevisionLoop{
		store:        store,
		revisions:    config.Revisions,
		send:         config.Send,
		clock:        c,
		holder:       id.New(),
		log:          store.logger.Slog(),
		wake:         make(chan struct{}, 1),
		done:         make(chan struct{}),
		cutWake:      make(chan struct{}, 1),
		accountsDone: make(chan struct{}),
		sendDoneHook: config.sendDoneHook,
		rows:         make(map[string]*revisionRow),
		acct:         accounts{repos: make(map[string]*repoAccount)},
		queued:       make(map[string]bool),
		sending:      make(map[string]bool),
		requeue:      make(map[string]int),
		retries:      make(map[string]clock.Timer),
		tokens:       revisionsPerSecond,
		tokensAt:     c.Now(),
	}
	// The watch reads every key of the bucket: the heads' state, and the publishing state and the
	// checkpoint the accounting reads; the lease it passes over.
	l.watcher = kvwatch.New("ci revisions", store.evidence, revisionIndex{l}, kvwatch.WithLogger(l.log), kvwatch.WithScheduledRead(revisionIndexReread))
	l.watcher.Start()
	go l.keepAccounts(ctx)
	go l.run(ctx)
	return l, nil
}

// Done is closed once the loop has stopped: its sends returned, its lease let go and its watch
// ended.
func (l *RevisionLoop) Done() <-chan struct{} { return l.done }

// LegacyGuardStats counts heads waiting for a read to clear a legacy guard, separately from
// unreadable heads that stay guarded until their source series expires.
type LegacyGuardStats struct {
	Heads            int64
	OldestAgeSeconds int64
	UnreadableHeads  int64
}

// LegacyGuardStats reads the compact index, refusing a copy its watcher cannot serve. The age is
// whole seconds on the loop's clock since the oldest actionable guard, or zero when none remain.
func (l *RevisionLoop) LegacyGuardStats() (LegacyGuardStats, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.watcher.Servable() != nil {
		return LegacyGuardStats{}, false
	}
	var stats LegacyGuardStats
	var oldest int64
	now := l.clock.Now().UnixNano()
	for _, row := range l.rows {
		if row.expired || row.deadline > 0 && now >= row.deadline || row.backstop > 0 && now >= row.backstop {
			continue
		}
		if row.legacyGuardUnreadable {
			stats.UnreadableHeads++
		} else if row.legacyGuardAt > 0 {
			stats.Heads++
			if oldest == 0 || row.legacyGuardAt < oldest {
				oldest = row.legacyGuardAt
			}
		}
	}
	if oldest > 0 {
		stats.OldestAgeSeconds = max(0, (now-oldest)/int64(time.Second))
	}
	return stats, true
}

// signal wakes the loop's dispatch, without blocking.
func (l *RevisionLoop) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// run is the loop: without sending, it keeps its index and the publishing state until ctx ends;
// with it, it keeps the lease, renewed every revisionLeaseRenew, and dispatches the queued heads at
// each wake.
func (l *RevisionLoop) run(ctx context.Context) {
	defer close(l.done)
	defer l.stop()
	if !l.send {
		l.keepPublishing(ctx)
		return
	}
	l.keepLease(ctx)
	renew := l.clock.NewTimer(revisionLeaseRenew)
	defer renew.Stop()
	for {
		l.mu.Lock()
		l.dispatchLocked(ctx)
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-l.wake:
		case <-renew.C():
			l.keepLease(ctx)
			renew.Reset(revisionLeaseRenew)
		}
	}
}

// stop ends the loop: it waits for its sends, whose context has ended, lets the lease go cleanly,
// waits for its accounting's loop, logs the accounting's final partial lines once the copy caught up
// (endSegment), and ends its watch, each within RecordWait.
func (l *RevisionLoop) stop() {
	l.mu.Lock()
	for key, timer := range l.retries {
		timer.Stop()
		delete(l.retries, key)
	}
	if l.gate != nil {
		l.gate.Stop()
	}
	l.mu.Unlock()
	l.sends.Wait()
	ctx, cancel := l.store.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	l.releaseLease(ctx)
	<-l.accountsDone
	l.endSegment(ctx)
	l.watcher.End(ctx)
}

// dispatchLocked starts a send for each head waiting in the queue while the bounds allow it (D7):
// the lease held, fewer than revisionHeadsInFlight heads in flight, the rate's token, and while the
// stream refuses every revision, one probe a minute.
func (l *RevisionLoop) dispatchLocked(ctx context.Context) {
	if !l.leased || ctx.Err() != nil {
		return
	}
	for len(l.sending) < revisionHeadsInFlight {
		next, ok := l.peekLocked()
		if !ok {
			return
		}
		now := l.clock.Now()
		if l.refusing && now.Before(l.probeAt) {
			l.armGateLocked(l.probeAt.Sub(now))
			return
		}
		if wait := l.takeTokenLocked(now); wait > 0 {
			l.armGateLocked(wait)
			return
		}
		l.popLocked()
		l.sending[next.key] = true
		delete(l.requeue, next.key)
		if l.refusing {
			l.probeAt = now.Add(revisionProbeEvery)
		}
		l.sends.Add(1)
		go l.sendHead(ctx, next)
	}
}

// takeTokenLocked takes one publish of the rate, and answers 0, or answers how long until one is
// there.
func (l *RevisionLoop) takeTokenLocked(now time.Time) time.Duration {
	if elapsed := now.Sub(l.tokensAt); elapsed > 0 {
		l.tokens = min(revisionsPerSecond, l.tokens+elapsed.Seconds()*revisionsPerSecond)
	}
	l.tokensAt = now
	if l.tokens >= 1 {
		l.tokens--
		return 0
	}
	return time.Duration((1 - l.tokens) / revisionsPerSecond * float64(time.Second))
}

// armGateLocked wakes the dispatch after wait.
func (l *RevisionLoop) armGateLocked(wait time.Duration) {
	if l.gate != nil {
		l.gate.Stop()
	}
	l.gate = l.clock.AfterFunc(wait, l.signal)
}

func (l *RevisionLoop) peekLocked() (revisionHead, bool) {
	for i := range l.queue {
		if len(l.queue[i]) > 0 {
			return l.queue[i][0], true
		}
	}
	return revisionHead{}, false
}

func (l *RevisionLoop) popLocked() {
	for i := range l.queue {
		if len(l.queue[i]) > 0 {
			delete(l.queued, l.queue[i][0].key)
			l.queue[i][0] = revisionHead{}
			l.queue[i] = l.queue[i][1:]
			return
		}
	}
}

// enqueueLocked puts head in the queue, ahead of every head owing one where it owes two, unless it
// waits there already or waits out a failed send. An enqueue during a send is kept until it returns.
func (l *RevisionLoop) enqueueLocked(key string, head cievidence.Head, owes int) {
	if owes == 0 {
		return
	}
	if l.sending[key] {
		l.requeue[key] = max(l.requeue[key], owes)
		return
	}
	if l.queued[key] || l.retries[key] != nil {
		return
	}
	priority := 1
	if owes >= 2 {
		priority = 0
	}
	l.queue[priority] = append(l.queue[priority], revisionHead{key, head})
	l.queued[key] = true
}

// sendHead sends the next revision head owes, then puts the head back in the queue where it owes
// another, or arms its wait after a failed send.
func (l *RevisionLoop) sendHead(ctx context.Context, next revisionHead) {
	defer l.sends.Done()
	owes, wait := l.sendNext(ctx, next.head)
	if l.sendDoneHook != nil {
		l.sendDoneHook(ctx, next.head, owes, wait)
	}
	l.mu.Lock()
	delete(l.sending, next.key)
	pending := l.requeue[next.key]
	delete(l.requeue, next.key)
	switch {
	case ctx.Err() != nil:
	case wait > 0:
		head := next.head
		l.retries[next.key] = l.clock.AfterFunc(wait, func() { l.retry(next.key, head) })
	default:
		l.enqueueLocked(next.key, next.head, max(owes, pending))
	}
	l.mu.Unlock()
	l.signal()
}

// retry puts head back in the queue once its failed send's wait is over. It names the head by its
// identity, not by its row: a row the index dropped meanwhile does not drop the owed revision, which
// the send reads from the stream's leader.
func (l *RevisionLoop) retry(key string, head cievidence.Head) {
	l.mu.Lock()
	delete(l.retries, key)
	owes := 1
	if row := l.rows[key]; row != nil {
		owes = max(owes, int(row.count))
	}
	l.enqueueLocked(key, head, owes)
	l.mu.Unlock()
	l.signal()
}

// sendNext sends the next revision head owes (D3, D7): it commits the revision's first send under the
// head fence, publishes its text on the head's subject with its message id, and marks it acknowledged
// under the fence, or records its failure. It answers how many revisions the head owes after it, and
// how long the head waits before its next send, 0 for none.
func (l *RevisionLoop) sendNext(ctx context.Context, head cievidence.Head) (owes int, wait time.Duration) {
	start, cancel := l.store.clock.WithTimeout(ctx, RecordWait)
	rev, ok, err := l.store.startSend(start, head)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			l.log.Warn("ci revision send not started", "repo", head.Owner+"/"+head.Repo, "sha", head.SHA, "error", err.Error())
		}
		return 1, revisionRetry.Wait(0)
	}
	if !ok {
		return 0, 0
	}
	revision, err := cievidence.DecodeRevision(cievidence.HeadSubject(head), rev.text)
	if err != nil {
		l.log.Error("ci revision does not decode", "repo", head.Owner+"/"+head.Repo, "sha", head.SHA, "seq", rev.Seq, "error", err.Error())
		return 1, revisionRetry.Max
	}
	ack, err := l.publish(ctx, head, rev)
	if err != nil {
		if ctx.Err() != nil {
			return 1, 0
		}
		return 1, l.failed(ctx, head, rev, err)
	}
	at := l.clock.Now()
	switch holder, err := l.leaseHolder(ctx); {
	case err != nil:
		if ctx.Err() == nil {
			l.log.Warn("ci revision acknowledgement not marked", "repo", head.Owner+"/"+head.Repo, "sha", head.SHA, "seq", rev.Seq, "error", err.Error())
		}
		return 1, revisionRetry.Wait(0)
	case holder != l.holder:
		l.log.Warn("ci revision acknowledged after the lease moved", "repo", head.Owner+"/"+head.Repo, "sha", head.SHA, "seq", rev.Seq, "holder", holder)
		return 0, 0
	}
	l.markPublishing(ctx, true, at)
	mark, cancel := l.store.clock.WithTimeout(ctx, RecordWait)
	committed, err := l.store.ackSend(mark, head, rev, revision.Settled, revision.Complete)
	cancel()
	if err != nil {
		l.log.Warn("ci revision acknowledgement not marked", "repo", head.Owner+"/"+head.Repo, "sha", head.SHA, "seq", rev.Seq, "error", err.Error())
		return 1, revisionRetry.Wait(0)
	}
	if committed {
		l.log.Info("ci revision acknowledged",
			slog.String("repo", head.Owner+"/"+head.Repo), slog.String("sha", head.SHA),
			slog.Uint64("seq", rev.Seq), slog.Uint64("lowest_seq", rev.LowestSeq), slog.Uint64("stream_seq", ack.Sequence),
			slog.String("at", at.UTC().Format(time.RFC3339Nano)), slog.Bool("settled", revision.Settled), slog.Bool("complete", revision.Complete),
			slog.Int("checks", len(revision.Record.CheckRuns)), slog.Bool("answers_read", revision.AnswersRead))
	}
	return 1, 0
}

// publish publishes rev's text on head's subject of the revisions stream, with the message id of its
// head and sequence, so the stream keeps one copy of a send again inside its duplicate window, and
// waits RevisionPublishWait at most for the stream's acknowledgement and the two reads around it.
//
// The stream keeps a message only for a consumer that has interest in it when it stores it
// (interest retention): one that no consumer reads acknowledges the revision and drops it. So the
// stream is read before the publish, and must have a consumer, and again after the
// acknowledgement, and must be the same stream, made at the same moment, with a consumer still:
// a consumer made only after the publish, or a stream made again between the reads, is no proof
// that one took the revision, and the send fails (errNoReader). The reads cannot see one consumer
// deleted and another made between them. A send that fails once the stream acknowledged it is
// unkept: the stream keeps the message id of a message it drops, and answers a send again of that
// id inside its duplicate window as a duplicate and stores nothing, so the send again waits the
// window out.
func (l *RevisionLoop) publish(ctx context.Context, head cievidence.Head, rev pendingRevision) (*jetstream.PubAck, error) {
	ctx, cancel := l.clock.WithTimeout(ctx, RevisionPublishWait)
	defer cancel()
	made, window, err := l.readable(ctx)
	if err != nil {
		return nil, err
	}
	ack, err := l.revisions.PublishMsg(ctx, &nats.Msg{Subject: cievidence.HeadSubject(head), Data: rev.text},
		jetstream.WithMsgID(revisionMsgID(head, rev.Seq)), jetstream.WithExpectStream(cievidence.RevisionsStream))
	if err != nil {
		return nil, err
	}
	if ack.Stream != cievidence.RevisionsStream {
		return nil, fmt.Errorf("cistore: the revision %d of %s was stored in %s, not %s", rev.Seq, head, ack.Stream, cievidence.RevisionsStream)
	}
	again, current, err := l.readable(ctx)
	window = max(window, current)
	switch {
	case err != nil:
		return nil, &unkept{window: window, err: err}
	case !again.Equal(made):
		return nil, &unkept{window: window, err: fmt.Errorf("%w: %s was made again while the revision %d of %s was sent", errNoReader, cievidence.RevisionsStream, rev.Seq, head)}
	}
	return ack, nil
}

// errNoReader is a send whose revision no consumer of the revisions stream was sure to keep
// (RevisionLoop.publish): a send that failed for no stream (sendFailure), whose revision stays owed.
var errNoReader = errors.New("cistore: no consumer of the revisions stream keeps the revision")

// unkept is a send that failed after the revisions stream acknowledged it (RevisionLoop.publish):
// err is why, and window the stream's duplicate window, which the send again waits out.
type unkept struct {
	window time.Duration
	err    error
}

func (u *unkept) Error() string { return u.err.Error() }
func (u *unkept) Unwrap() error { return u.err }

// revisionsInfo is the request of the revisions stream's info, which RevisionLoop.readable sends.
const revisionsInfo = "$JS.API.STREAM.INFO." + cievidence.RevisionsStream

// readable reads the revisions stream's info and answers when the stream was made, which tells it
// from a stream made again in its place, and its duplicate window, or errNoReader, beside that
// window, where it has no consumer.
func (l *RevisionLoop) readable(ctx context.Context) (time.Time, time.Duration, error) {
	stream, err := l.revisions.Stream(ctx, cievidence.RevisionsStream)
	if err != nil {
		return time.Time{}, 0, err
	}
	info := stream.CachedInfo()
	if info.State.Consumers == 0 {
		return time.Time{}, info.Config.Duplicates, fmt.Errorf("%w: %s has no consumer", errNoReader, cievidence.RevisionsStream)
	}
	return info.Created, info.Config.Duplicates, nil
}

// revisionMsgID is the message id of head's revision of sequence seq, the same on every send of it.
func revisionMsgID(head cievidence.Head, seq uint64) string {
	return cievidence.HeadSubject(head) + ":" + strconv.FormatUint(seq, 10)
}

// failed records rev's failed send under the head fence, its reason read from err (sendFailure),
// and answers how long the head waits before its next send: revisionRetry's wait for the failures so
// far, and at least the stream's duplicate window after an unkept send. A refusal of every revision
// (no stream, no grant) puts the loop in its probing mode and records the refusal in the publishing
// state.
func (l *RevisionLoop) failed(ctx context.Context, head cievidence.Head, rev pendingRevision, err error) time.Duration {
	reason := l.sendFailure(err)
	mark, cancel := l.store.clock.WithTimeout(ctx, RecordWait)
	failures, ferr := l.store.failSend(mark, head, rev, reason)
	cancel()
	wait := revisionRetry.Wait(max(int(failures), 1) - 1)
	if u, ok := errors.AsType[*unkept](err); ok {
		wait = max(wait, u.window)
	}
	l.log.Warn("ci revision send failed", "repo", head.Owner+"/"+head.Repo, "sha", head.SHA, "seq", rev.Seq, "lowest_seq", rev.LowestSeq,
		"reason", reason, "error", err.Error(), "failures", failures, "retry_in", wait.String())
	if ferr != nil {
		l.log.Warn("ci revision failure not recorded", "repo", head.Owner+"/"+head.Repo, "sha", head.SHA, "seq", rev.Seq, "error", ferr.Error())
	}
	if reason == failNoStream || reason == failNoGrant {
		l.mu.Lock()
		if !l.refusing {
			l.refusing = true
			l.probeAt = l.clock.Now().Add(revisionProbeEvery)
		}
		l.mu.Unlock()
		l.markPublishing(ctx, false, l.clock.Now())
	}
	return wait
}

// sendFailure is the reason of a failed send, err its publish's error or its stream read's: no
// stream takes the head's subject, another stream than the declared one does, or no consumer of
// the stream keeps the revision (errNoReader); the grant refuses the publish or the stream read,
// which the server answers on the connection, not the request; the stream is full and discards new
// messages; no acknowledgement came in time, an unknown outcome; or any other error.
func (l *RevisionLoop) sendFailure(err error) string {
	var api *jetstream.APIError
	switch {
	case errors.Is(err, errNoReader), errors.Is(err, jetstream.ErrStreamNotFound),
		errors.Is(err, jetstream.ErrNoStreamResponse), errors.Is(err, nats.ErrNoResponders):
		return failNoStream
	case errors.As(err, &api):
		switch {
		case api.ErrorCode == jetstream.JSErrCodeStreamNotFound, api.ErrorCode == errCodeStreamNotMatch:
			return failNoStream
		case api.ErrorCode == errCodeStreamStoreFailed && strings.Contains(api.Description, "maximum"), api.ErrorCode == errCodeInsufficientResources:
			return failFullStream
		}
		return failError
	case errors.Is(err, nats.ErrPermissionViolation):
		return failNoGrant
	case unknownOutcome(err):
		if last := l.revisions.Conn().LastError(); errors.Is(last, nats.ErrPermissionViolation) &&
			(strings.Contains(last.Error(), cievidence.RevisionsSubjectPrefix) || strings.Contains(last.Error(), revisionsInfo)) {
			return failNoGrant
		}
		return failTimeout
	}
	return failError
}

// revisionLease is the lease's value: the process that holds it and until when, "" and zero once
// its holder let it go.
type revisionLease struct {
	Kind   string    `json:"kind"`
	Holder string    `json:"holder"`
	Until  time.Time `json:"until,omitzero"`
}

// keepLease takes or renews the lease (D15) by compare-and-swap: a lease no one holds, or whose life
// has run out, is taken, and this loop's own is renewed for revisionLeaseLife. A loop that takes it
// puts every head its index holds in the queue; one that loses it starts no send. Each write is sent
// under ctx, bounded by RecordWait (bus.KeyValue.CreateWithin and UpdateWithin).
func (l *RevisionLoop) keepLease(ctx context.Context) {
	ctx, cancel := l.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	kv := l.store.evidence
	now := l.clock.Now()
	data, err := json.Marshal(revisionLease{Kind: revisionLeaseKind, Holder: l.holder, Until: now.Add(revisionLeaseLife)})
	if err != nil {
		return
	}
	var revision uint64
	entry, err := kv.GetFromLeader(ctx, revisionLeaseKey)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, jetstream.ErrKeyNotFound):
		revision, err = kv.CreateWithin(ctx, revisionLeaseKey, data)
	case err != nil:
	default:
		var held revisionLease
		if json.Unmarshal(entry.Value(), &held) == nil && held.Holder != "" && held.Holder != l.holder && now.Before(held.Until) {
			l.setLease(false, 0)
			return
		}
		revision, err = kv.UpdateWithin(ctx, revisionLeaseKey, data, entry.Revision())
	}
	if err != nil {
		if ctx.Err() == nil && !bus.IsCASConflict(err) {
			l.log.Warn("ci revision lease not kept", "error", err.Error())
		}
		l.setLease(false, 0)
		return
	}
	l.setLease(true, revision)
	l.refreshPublishing(ctx)
}

// setLease records whether the loop holds the lease. A loop that takes it queues every head its
// index holds.
func (l *RevisionLoop) setLease(held bool, revision uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	gained := held && !l.leased
	if l.leased && !held {
		l.log.Info("ci revision loop let the lease go", "holder", l.holder)
	}
	l.leased, l.leaseRevision = held, revision
	if !held {
		clear(l.requeue)
	}
	if gained {
		l.log.Info("ci revision loop holds the lease", "holder", l.holder)
		for key, row := range l.rows {
			l.enqueueLocked(key, row.head, int(row.count))
		}
	}
}

// leaseHolder reads the process the lease names from the stream's leader: each result of a send
// reads it again before it marks the revision, so a holder whose lease moved marks nothing. A read
// that fails, and a lease no process holds, are errors: neither says the lease moved, and the loop
// takes back a lease no process holds at its next renewal.
func (l *RevisionLoop) leaseHolder(ctx context.Context) (string, error) {
	ctx, cancel := l.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	entry, err := l.store.evidence.GetFromLeader(ctx, revisionLeaseKey)
	if err != nil {
		return "", fmt.Errorf("cistore: read the revision lease: %w", err)
	}
	var held revisionLease
	if err := json.Unmarshal(entry.Value(), &held); err != nil {
		return "", fmt.Errorf("cistore: the revision lease does not decode: %w", err)
	}
	if held.Holder == "" {
		return "", errors.New("cistore: the revision lease names no holder")
	}
	return held.Holder, nil
}

// releaseLease lets the lease go cleanly at the loop's stop, so the next process takes it at once.
// The write is sent under ctx, the stop's bound of RecordWait (bus.KeyValue.UpdateWithin).
func (l *RevisionLoop) releaseLease(ctx context.Context) {
	l.mu.Lock()
	held, revision := l.leased, l.leaseRevision
	l.leased = false
	l.mu.Unlock()
	if !held {
		return
	}
	data, err := json.Marshal(revisionLease{Kind: revisionLeaseKind})
	if err == nil {
		_, err = l.store.evidence.UpdateWithin(ctx, revisionLeaseKey, data, revision)
	}
	if err != nil {
		l.log.Warn("ci revision lease not let go", "error", err.Error())
	}
}

// publishingState is the value of publishingKey (D3, D11, D15). Setting is the setting of the
// process that started last (recordSetting). Epoch is the publishing epoch: each turn of the setting
// on starts a new one, and a start with the setting unchanged keeps it, so each head's activation in
// it survives a restart. EligibleFrom is when the stream first took a revision after the setting
// turned on or after the stream last refused every revision, and RefusingSince is when it began
// refusing every revision, zero while it takes them. A restart reads the state back, so it starts no
// new accepting period, and neither one head's failed send nor one head's activation moves it. Each
// writer of a head reads it from the stream's leader inside its head snapshot (readHead), and
// decides and stamps its transition under its setting and epoch.
type publishingState struct {
	Kind          string    `json:"kind"`
	Setting       string    `json:"setting,omitempty"`
	Epoch         uint64    `json:"epoch,omitempty"`
	EligibleFrom  time.Time `json:"eligible_from,omitzero"`
	RefusingSince time.Time `json:"refusing_since,omitzero"`
}

// on reports whether the state's setting is on. A state with no setting, which no process recorded,
// is off.
func (p publishingState) on() bool { return p.Setting == settingOn }

// setting is the state's setting as a head transition records it.
func (p publishingState) setting() string { return settingWord(p.on()) }

// markPublishing records in the publishing state, by compare-and-swap, an acknowledgement at at
// (accepted) or a refusal of every revision. The first acknowledgement after a refusal, or since the
// setting turned on (recordSetting clears the boundary), sets EligibleFrom; a refusal sets
// RefusingSince where none is set. Any other leaves the state as it is, which the loop knows without
// a read once it has read it so. It keeps the state's setting and epoch as it read them. Each write
// is sent under ctx, bounded by RecordWait (bus.KeyValue.CreateWithin and UpdateWithin).
func (l *RevisionLoop) markPublishing(ctx context.Context, accepted bool, at time.Time) {
	l.mu.Lock()
	known := l.accepting == accepted && accepted
	l.mu.Unlock()
	if known {
		return
	}
	ctx, cancel := l.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	kv := l.store.evidence
	for attempt := 0; attempt < 3 && ctx.Err() == nil; attempt++ {
		var state publishingState
		var revision uint64
		entry, err := kv.GetFromLeader(ctx, publishingKey)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, jetstream.ErrKeyNotFound):
		case err != nil:
			l.log.Warn("ci publishing state not read", "error", err.Error())
			return
		default:
			if err := json.Unmarshal(entry.Value(), &state); err != nil {
				l.log.Warn("ci publishing state does not decode", "error", err.Error())
				return
			}
			revision = entry.Revision()
		}
		next := state
		next.Kind = publishingKind
		if accepted {
			if !state.EligibleFrom.IsZero() && state.RefusingSince.IsZero() {
				l.setAccepting(true)
				return
			}
			next.EligibleFrom, next.RefusingSince = at.UTC(), time.Time{}
		} else {
			if !state.RefusingSince.IsZero() {
				l.setAccepting(false)
				return
			}
			next.RefusingSince = at.UTC()
		}
		data, err := json.Marshal(next)
		if err != nil {
			return
		}
		if revision == 0 {
			_, err = kv.CreateWithin(ctx, publishingKey, data)
		} else {
			_, err = kv.UpdateWithin(ctx, publishingKey, data, revision)
		}
		if err == nil {
			l.setAccepting(accepted)
			if accepted {
				l.log.Info("ci revisions eligible", "eligible_from", next.EligibleFrom.Format(time.RFC3339Nano))
			} else {
				l.log.Warn("ci revisions refused", "refusing_since", next.RefusingSince.Format(time.RFC3339Nano))
			}
			return
		}
		if !bus.IsCASConflict(err) && !errors.Is(err, nats.ErrKeyExists) {
			l.log.Warn("ci publishing state not written", "error", err.Error())
			return
		}
	}
}

// setAccepting records whether the stream takes revisions: once it does, the loop leaves its
// probing mode.
func (l *RevisionLoop) setAccepting(accepting bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.accepting = accepting
	if accepting {
		l.refusing = false
	}
}

// refreshPublishing writes the publishing state again, unchanged, once it is publishingRefresh old,
// reading its age once a publishingCheck: a same-value compare-and-swap, so the bucket's physical
// MaxAge never removes the setting, the epoch or the eligibility boundary while a loop runs. The
// write is sent under ctx, which each caller bounds by RecordWait (bus.KeyValue.UpdateWithin).
func (l *RevisionLoop) refreshPublishing(ctx context.Context) {
	now := l.clock.Now()
	l.mu.Lock()
	due := now.Sub(l.publishingRead) >= publishingCheck
	if due {
		l.publishingRead = now
	}
	l.mu.Unlock()
	if !due {
		return
	}
	entry, err := l.store.evidence.GetFromLeader(ctx, publishingKey)
	if err != nil || now.Sub(entry.Created()) < publishingRefresh {
		return
	}
	if _, err := l.store.evidence.UpdateWithin(ctx, publishingKey, entry.Value(), entry.Revision()); err != nil && !bus.IsCASConflict(err) {
		l.log.Warn("ci publishing state not refreshed", "error", err.Error())
	}
}

// keepPublishing is the loop of a process whose setting is off: until ctx ends, once a
// publishingCheck, it writes the publishing state again where it is publishingRefresh old
// (refreshPublishing). While every process's setting is off no loop holds the lease, and with no
// write the bucket's physical MaxAge would remove the state whose epoch each head writer reads.
func (l *RevisionLoop) keepPublishing(ctx context.Context) {
	check := l.clock.NewTimer(publishingCheck)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-check.C():
			refresh, cancel := l.store.clock.WithTimeout(ctx, RecordWait)
			l.refreshPublishing(refresh)
			cancel()
			check.Reset(publishingCheck)
		}
	}
}

// revisionIndex is the loop as the cache its watch feeds (kvwatch.Cache).
type revisionIndex struct{ l *RevisionLoop }

// BeginRead starts a read of the bucket. A recreated bucket's revisions number from 1 again, so
// every row forgets its revisions and its series, and the accounting takes its baseline again
// (beginReadLocked). A recreated bucket holds no publishing state either, and a head writer that
// reads none decides as if the setting were off, so the loop records its setting in it again, as
// its start does (recordSetting), and forgets that the old bucket held an eligibility boundary,
// which its next acknowledgement sets in the new one (markPublishing).
func (x revisionIndex) BeginRead(read kvwatch.Read) {
	l := x.l
	if read.Recreated {
		ctx, cancel := l.store.clock.WithTimeout(context.Background(), RecordWait)
		if _, err := l.store.recordSetting(ctx, l.send); err != nil {
			l.log.Warn("ci publishing state not written", "error", err.Error())
		}
		cancel()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.read++
	if read.Recreated {
		for _, row := range l.rows {
			row.sourceRev, row.sentRev, row.series, row.transition = 0, 0, "", 0
		}
		l.accepting = false
	}
	l.beginReadLocked(read)
}

// Apply takes one value of the bucket the watch delivered: a value of a head's state into the
// index and the accounting (applyHeadLocked), where a head that owes a revision goes in the queue;
// the publishing state as the accounting's view of it; a checkpoint as the end of the accounting's
// segment (applyCutLocked). The lease it passes over.
func (x revisionIndex) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	l := x.l
	l.mu.Lock()
	l.acct.applied = max(l.acct.applied, entry.Revision)
	switch entry.Key {
	case publishingKey:
		var state publishingState
		if entry.Op == kvwatch.OpPut && json.Unmarshal(entry.Value, &state) == nil && state.Kind == publishingKind {
			l.acct.publishing = state
		}
	case cutKey:
		if entry.Op == kvwatch.OpPut {
			l.applyCutLocked(entry.Revision)
		}
	default:
		if key, source, head, ok := parseHeadKey(entry.Key); ok {
			l.applyHeadLocked(entry, key, source, head)
		}
	}
	l.mu.Unlock()
	l.signal()
}

// CompleteRead ends a read that delivered every value of the bucket (completeReadLocked).
func (x revisionIndex) CompleteRead(read kvwatch.Read) {
	l := x.l
	l.mu.Lock()
	l.completeReadLocked(read)
	l.mu.Unlock()
	l.signal()
}

// settleLocked queues a head whose row owes. The row of a head that owes nothing stays while its
// series lives, for its deadline and its accounting.
func (l *RevisionLoop) settleLocked(key string, row *revisionRow) {
	if l.leased && row.count > 0 {
		l.enqueueLocked(key, row.head, int(row.count))
	}
}

// parseHeadKey reads a key of a head's state: the head's key in the index (its owner, repository and
// SHA segments), whether it is a source key, and the head. Each segment is cievidence.Segment's, which
// writes a GitHub name's '.' as '=' and nothing else a GitHub name holds.
func parseHeadKey(key string) (string, bool, cievidence.Head, bool) {
	parts := strings.SplitN(key, ".", 6)
	if len(parts) < 5 || parts[0] != "head" {
		return "", false, cievidence.Head{}, false
	}
	source := parts[4] == strings.TrimSuffix(sourceKeyPrefix, ".") && len(parts) == 6
	if !source && (parts[4] != sentKey || len(parts) != 5) {
		return "", false, cievidence.Head{}, false
	}
	unsegment := func(s string) string { return strings.ReplaceAll(s, "=", ".") }
	head := cievidence.Head{Owner: unsegment(parts[1]), Repo: unsegment(parts[2]), SHA: unsegment(parts[3])}
	return strings.Join(parts[1:4], "."), source, head, true
}
