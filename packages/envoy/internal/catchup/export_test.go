package catchup

import (
	"context"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Hooks are the points a test of this package watches or holds a replica's work at (hooks), each
// nil for none.
type Hooks struct {
	// Started is called once a run has passed its queue-age check and taken its reader.
	Started func(ctx context.Context, request listenerwire.CatchupQueuedRequest)
	// Captured is called once a read has captured identity, tail and time, with the tail.
	Captured func(ctx context.Context, request listenerwire.CatchupQueuedRequest, tail uint64)
	// Framed is called after each frame is published, with its mailbox sequence.
	Framed func(ctx context.Context, request listenerwire.CatchupQueuedRequest, seq uint64)
	// Answering is called before a run's answer is published, under the answer's minute.
	Answering func(ctx context.Context, request listenerwire.CatchupQueuedRequest)
	// Answered is called after a run's answer is published and before its acknowledgement.
	Answered func(ctx context.Context, request listenerwire.CatchupQueuedRequest)
	// ReadAdmitted is told of each stored read admitted, with its kind, the slots it covered at
	// its token, and the slot clock's time and the replica's order of that token, before the read
	// touches a store.
	ReadAdmitted func(kind listenerwire.CatchupStoredReadKind, slots []int, at time.Duration, order uint64)
	// ReadWaits is called when a stored or daemon read that found nothing begins its wait, with the
	// subject it reads.
	ReadWaits func(ctx context.Context, subject string)
	// PagePassed is told of each pass a read makes of one page, with the subject, the first
	// sequence the page reads, the pass's number from 1, and whether a pass after the first fell
	// short of the last sequence the first pass passed.
	PagePassed func(ctx context.Context, subject string, firstSeq uint64, pass int, short bool)
	// RecordWriting is called before each conditional write of a context record or a dead-letter
	// record, after its reads, with the record's subject.
	RecordWriting func(ctx context.Context, subject string)
	// BucketWriting is called just before each append of a head key or of a topic text, index key,
	// authority part or staged part key, after the reads the append is conditional on, with the
	// key's subject; a batch's keys each before the batch.
	BucketWriting func(ctx context.Context, subject string)
	BucketSending func(ctx context.Context, subject string, batch bool) error
	ChangeStarted func(ctx context.Context, sid, cid string)
	ChangeEnded   func(ctx context.Context, sid, cid string)
	// BucketWritten is called once a fenced append of a topic text, index key, authority part or
	// staged part key is acknowledged, with the key's subject; a store acknowledged after its change
	// has answered calls none.
	BucketWritten func(ctx context.Context, subject string)
	// GuardWriting is called before the guard reads the subject of each expect-empty write, with
	// the write's kind and that subject.
	GuardWriting func(ctx context.Context, kind string, subject string)
	// GuardReads stands in for the JetStream API each guard read goes through, given the one the
	// replica made on the write's connection.
	GuardReads func(api bus.JetStreamAPI) bus.JetStreamAPI
	// NoticePublishing is called once a dead-letter record that names a notice is durable, before
	// its notice is published, with the dead-letter subject.
	NoticePublishing func(ctx context.Context, subject string)
	// LandingReading is called in a landing wait before each read of the head subject's newest
	// record, and in the tail check's landing before each read of the last sourced revision, with
	// the subject and the revision the wait is for.
	LandingReading func(ctx context.Context, subject string, revision uint64)
	EvidenceStatus func(context.Context, string, bus.StreamStatus) (bus.StreamStatus, error)
	// HeadsListing answers each listing of a session's head keys that the enumeration of its
	// contexts or the collector's delete of its own keys takes, with the session, in the place of
	// the leader's STREAM.INFO filtered on those keys, which list takes.
	HeadsListing func(ctx context.Context, sid string, list func() (bus.StreamStatus, error)) (bus.StreamStatus, error)
	// HeadsListed is called once the enumeration of a session's contexts has taken its listing of
	// the session's head keys, before it reads the first of them, with the session.
	HeadsListed func(ctx context.Context, sid string)
	// EvidenceFirstRecord replaces the stored time of the record that an evidence read's message get
	// of ENVOY_NOTIFICATIONS's first sequence seq found, nil for none.
	EvidenceFirstRecord func(ctx context.Context, seq uint64, at *time.Time) (*time.Time, error)
	// EvidenceSourceFirst replaces the source revision of the first current-epoch record of the
	// bucket's source that an evidence read found, 0 for none.
	EvidenceSourceFirst func(ctx context.Context, revision uint64) (uint64, error)
	// EvidenceRecordReads is told of each read of a head subject's records that an evidence read
	// makes, with the subject and the sequence it reads from.
	EvidenceRecordReads func(ctx context.Context, subject string, from uint64)
	// Classified is told of each class a reader decides from a head it read, with the head's
	// revision.
	Classified func(ctx context.Context, sid, cid string, revision uint64, class Class)
	// ClaimReading answers each reading a claim's check takes after its scan, in the place of the
	// leader's STREAM.INFO of stream filtered on subject, which read takes.
	ClaimReading func(ctx context.Context, stream, subject string, read func() (bus.StreamStatus, error)) (bus.StreamStatus, error)
	// PassTimer makes each timer of the collection's run, the hour mark of a pass and the wait
	// before the next one: it answers the channel the timer fires on, and ctx ends once run no
	// longer waits for it.
	PassTimer func(ctx context.Context, d time.Duration) <-chan time.Time
	// ServedTimer makes each timer of the served key's reads while the replica serves: it answers
	// the channel the timer fires on, and ctx ends once the replica no longer waits for it.
	ServedTimer func(ctx context.Context, d time.Duration) <-chan time.Time
	// RegistrationTimer makes each wait before a failed registration of the endpoints is tried
	// again: it answers the channel the timer fires on, and ctx ends once the replica no longer
	// waits for it.
	RegistrationTimer func(ctx context.Context, d time.Duration) <-chan time.Time
	// FollowsPublishing is called once a followers read has its answer, before the answer is
	// encoded and published, while the read still holds its topic.
	FollowsPublishing func(ctx context.Context)
	// TextsPublishing is called once a texts read has its answer, before the answer is encoded and
	// published, while the read still holds its context's admission.
	TextsPublishing func(ctx context.Context)
	// PassEntered is called on each collection pass's goroutine as the pass starts, before its
	// scan, and PassExited as it ends.
	PassEntered func(ctx context.Context)
	PassExited  func(ctx context.Context)
	// CollectorWait is called as a landing wait of a collection pass begins, on the wait's own
	// context, with the step of R7 whose code waits (waitingStep) and the time left to that
	// context's deadline, and the function it answers as the wait returns, told whether
	// landing_wait passed first.
	CollectorWait func(ctx context.Context, step int, armed time.Duration) (ended func(timedOut bool))
	// RetentionTTL is the session copy TTL the retention rule reads, zero for 72 hours.
	RetentionTTL time.Duration
	// PinnedURLs are the URLs the pinned connection dials and AnswerURLs those the answering
	// connection dials, each nil for Settings.NATSURLs.
	PinnedURLs  []string
	AnswerURLs  []string
	SendingURLs []string
	// ClockSkew is S, the bound the retention rule and the fallback sync's skip window take for the
	// skew between the replica's clock and the servers', nil for contracts.ClockSkewBound.
	ClockSkew *time.Duration
	// RequestTimeout bounds each request of the replica's connections, zero for the program's own
	// bounds, and RequestEnded is told of each such request's end: how long it took and whether
	// RequestTimeout ended it.
	RequestTimeout time.Duration
	RequestEnded   func(ctx context.Context, took time.Duration, timedOut bool)
	// PinnedRenewBefore is the lead before its token's expiry at which the replica ends its pinned
	// connection, zero for pinnedRenewLead, 8 minutes.
	PinnedRenewBefore time.Duration
	// SendingLife is L and ConfirmMargin M of R9's sending lease, zero for the program's own.
	SendingLife   time.Duration
	ConfirmMargin time.Duration
	// ServerExpiryOnly isolates server-enforced expiry by disabling the target's local expiry
	// timer, expiry admission read and renewal after its first installed sender. Physical
	// connection loss and shutdown still close that sender; identity, hub, witness and form
	// checks still apply. Production has no way to enable this test-only control.
	ServerExpiryOnly bool
	// PassReadFails fails each read of ENVOY_CONTROL's pass subject with the error it answers, nil
	// for none, before the read is sent.
	PassReadFails func(ctx context.Context) error
	// TransferKeyReadFails fails each read of session sid's transfer key with the error it answers,
	// nil for none, before the read is sent.
	TransferKeyReadFails func(ctx context.Context, sid string) error
	// HoldPassAnswer holds the answer that carries the copy at seq.
	HoldPassAnswer func(ctx context.Context, seq uint64)
	// PassReadAnswered is told of each copy a read of the pass subject carried, with ENVOY_CONTROL's
	// identity just before and just after the read, and when the answer reached the replica.
	PassReadAnswered func(before string, seq uint64, after string, at time.Time)
	// WriterTurn is called at the top of each turn of the confirmation's writer.
	WriterTurn func(ctx context.Context)
	// HoldRecordPublish holds the writer's publish of record.
	HoldRecordPublish func(ctx context.Context, record listenerwire.CatchupVisibilityConfirmation)
	// ConfirmTry is told, with the try's start, when each try of the writer begins, and again, done,
	// when it returns.
	ConfirmTry func(started time.Time, done bool)
	// RecordStored is told of each publish of a confirmation record: when its try started, when the
	// publish went and was answered, its acknowledged sequence, the record and the publish's error.
	RecordStored func(started, published, acked time.Time, seq uint64, record listenerwire.CatchupVisibilityConfirmation, err error)
	// PinnedEnded is told the cause of each end of the pinned connection, of each refused connect
	// of its dial and of a storage connection's event between a planned end and the replacement's
	// install: planned, connection, unreadable_token, authorization_refused or
	// storage_connection_changed.
	PinnedEnded func(cause string)
	// SocketDialed is told when the replica dials each sending connection.
	SocketDialed func(connection string, at time.Time)
	// SendingInstalled permits a bounded observation before the installed sender's diagnostic.
	// Its lifecycle context ends on shutdown; a callback that waits must return then.
	SendingInstalled func(ctx context.Context, connection string)
	// SocketClosed is told when the replica closes each sending connection's socket, SendHeld holds
	// a send between its check and its hand-over, and FlushHeld holds a sending connection's
	// flush.
	SocketClosed func(connection string, at time.Time)
	SendHeld     func(ctx context.Context, msg bus.SubjectWrite)
	// HandoverHeld holds the decided wire message just before the last lease/form checks and Send.
	HandoverHeld func(ctx context.Context, msg bus.SubjectWrite)
	FlushHeld    func(ctx context.Context, connection string)
	// PassApplied is told of each leading copy of a pass record the replica applies, with the
	// identity of ENVOY_CONTROL it was read under and its sequence, once the replica's decisions
	// read it.
	PassApplied func(identity string, seq uint64)
	// PassReading is called by the replica's follower of the copies before each of its reads.
	PassReading func(ctx context.Context)
	WaitClock   interface{ Now() time.Duration }
	// ClientDialed is handed each client the replica dials, before the replica uses it.
	ClientDialed func(client *bus.Client)
	// PassChecked is called by a read of the copies once the identity of ENVOY_CONTROL it read after
	// the read matches the one before, with that identity, before it applies.
	PassChecked func(ctx context.Context, identity string)
	// EndpointsFlush answers the flush of the endpoints' subscriptions, once every endpoint is
	// added, in the place of the answering connection's flush, which flush makes.
	EndpointsFlush          func(ctx context.Context, flush func(context.Context) error) error
	StreamStatus            func(ctx context.Context, stream string, status bus.StreamStatus) (bus.StreamStatus, error)
	ContextSetAside         func(context.Context, string, string)
	BudgetClock             func() time.Time
	BudgetSpeedUp           int64
	CollectionRecordWriting func(context.Context, string) error
	ConditionalWrite        func(context.Context, string, string, uint64) error
	// WorkDropping is called when a stop of serving starts its stop of the queue's and the owner
	// retirements' consumptions (dropWork), before it waits for any start or stop of them that runs.
	WorkDropping func(ctx context.Context)
	// WorkSettled is told, at the end of each start (takeWork) and each stop (dropWork) of those
	// consumptions, whether both run.
	WorkSettled func(ctx context.Context, running bool)
}

// SetHooks gives cfg the hooks h, which the service New makes of cfg calls, and a count of its
// oldest-owed observations that run (OwedObservationsRunning).
func SetHooks(cfg *Config, h Hooks) {
	var guardWriting func(context.Context, writeKind, string)
	if h.GuardWriting != nil {
		guardWriting = func(ctx context.Context, kind writeKind, subject string) { h.GuardWriting(ctx, string(kind), subject) }
	}
	var conditionalWrite func(context.Context, writeKind, string, uint64) error
	if h.ConditionalWrite != nil {
		conditionalWrite = func(ctx context.Context, kind writeKind, subject string, expected uint64) error {
			return h.ConditionalWrite(ctx, string(kind), subject, expected)
		}
	}
	var collectorWait func(context.Context) func(bool)
	if h.CollectorWait != nil {
		collectorWait = func(wait context.Context) func(bool) {
			return h.CollectorWait(wait, waitingStep(), armedFor(wait))
		}
	}
	cfg.hooks = hooks{
		started:                 h.Started,
		captured:                h.Captured,
		framed:                  h.Framed,
		answering:               h.Answering,
		answered:                h.Answered,
		readAdmitted:            h.ReadAdmitted,
		readWaits:               h.ReadWaits,
		pagePassed:              h.PagePassed,
		recordWriting:           h.RecordWriting,
		bucketWriting:           h.BucketWriting,
		bucketSending:           h.BucketSending,
		changeStarted:           h.ChangeStarted,
		changeEnded:             h.ChangeEnded,
		bucketWritten:           h.BucketWritten,
		guardWriting:            guardWriting,
		guardReads:              h.GuardReads,
		noticePublishing:        h.NoticePublishing,
		landingReading:          h.LandingReading,
		headsListing:            h.HeadsListing,
		headsListed:             h.HeadsListed,
		evidenceStatus:          h.EvidenceStatus,
		evidenceFirstRecord:     h.EvidenceFirstRecord,
		evidenceSourceFirst:     h.EvidenceSourceFirst,
		evidenceRecordReads:     h.EvidenceRecordReads,
		classified:              h.Classified,
		claimReading:            h.ClaimReading,
		passTimer:               h.PassTimer,
		servedTimer:             h.ServedTimer,
		registrationTimer:       h.RegistrationTimer,
		followsPublishing:       h.FollowsPublishing,
		textsPublishing:         h.TextsPublishing,
		passEntered:             h.PassEntered,
		passExited:              h.PassExited,
		collectorWait:           collectorWait,
		retentionTTL:            h.RetentionTTL,
		clockSkew:               h.ClockSkew,
		requestTimeout:          h.RequestTimeout,
		requestEnded:            h.RequestEnded,
		pinnedRenewBefore:       h.PinnedRenewBefore,
		sendingLife:             h.SendingLife,
		serverExpiryOnly:        h.ServerExpiryOnly,
		confirmMargin:           h.ConfirmMargin,
		passReadFails:           h.PassReadFails,
		transferKeyReadFails:    h.TransferKeyReadFails,
		holdPassAnswer:          h.HoldPassAnswer,
		passReadAnswered:        h.PassReadAnswered,
		writerTurn:              h.WriterTurn,
		holdRecordPublish:       h.HoldRecordPublish,
		confirmTry:              h.ConfirmTry,
		recordStored:            h.RecordStored,
		pinnedEnded:             h.PinnedEnded,
		socketDialed:            h.SocketDialed,
		sendingInstalled:        h.SendingInstalled,
		socketClosed:            h.SocketClosed,
		sendHeld:                h.SendHeld,
		handoverHeld:            h.HandoverHeld,
		flushHeld:               h.FlushHeld,
		passApplied:             h.PassApplied,
		passReading:             h.PassReading,
		waitClock:               h.WaitClock,
		clientDialed:            h.ClientDialed,
		passChecked:             h.PassChecked,
		endpointsFlush:          h.EndpointsFlush,
		streamStatus:            h.StreamStatus,
		contextSetAside:         h.ContextSetAside,
		budgetClock:             h.BudgetClock,
		budgetSpeedUp:           h.BudgetSpeedUp,
		collectionRecordWriting: h.CollectionRecordWriting,
		conditionalWrite:        conditionalWrite,
		workDropping:            h.WorkDropping,
		workSettled:             h.WorkSettled,
		pinnedURLs:              slices.Clone(h.PinnedURLs),
		answerURLs:              slices.Clone(h.AnswerURLs),
		sendingURLs:             slices.Clone(h.SendingURLs),
		owedObserving:           new(atomic.Int64),
	}
}

// SetClock runs cfg's service on now, and moves ts, the server time that the retirement decision ages
// its records by, as far from the servers' clock as now is, so a clock that runs ahead ages those
// records with every other. SetHooks sets every point anew, so call it after SetHooks.
func SetClock(cfg *Config, now func() time.Time) {
	cfg.Now = now
	cfg.hooks.serverTime = func(ts time.Time) time.Time { return ts.Add(time.Until(now())) }
}

// SetReplyPrefixForTest has s's reply-prefix cause hold or not (setServing), as the hub's refusal
// of the answering connection's reply prefix and a later ping it takes turn it, so a test closes
// s's serving gate and opens it again.
func SetReplyPrefixForTest(s *Service, holds bool) {
	s.setServing(servingReplyPrefix, holds, "a test turns the reply-prefix cause")
}

// HandlersRunning is how many of s's endpoint handlers run now.
func HandlersRunning(s *Service) int64 { return s.inFlight.Load() }

// SlotCoverForTest reports whether s covers its rate slot slot now, by its own slot clock
// (rateSlots.coversSlot).
func SlotCoverForTest(s *Service, slot int) bool {
	return s.slots.coversSlot(slot, s.slots.clock.Now())
}

// OwedObservationsRunning is how many of s's tail checks' oldest-owed observations run now, each
// counted from before its check's answer, and false for a service whose Config SetHooks did not
// give the count.
func OwedObservationsRunning(s *Service) (int64, bool) {
	if s.hooks.owedObserving == nil {
		return 0, false
	}
	return s.hooks.owedObserving.Load(), true
}

// SetResponseThresholdForTest gives s the response threshold R of a test whose cluster export
// shortens R below what New allows. Call it before Start: nothing reads the settings until then.
func SetResponseThresholdForTest(s *Service, threshold time.Duration) {
	s.settings.ResponseThreshold = threshold
}

// FlushForTest flushes s's answering and storage connections: each flush returns once the server has
// read every operation the connection sent before it, so a proxy between them has passed them all.
func FlushForTest(ctx context.Context, s *Service) error {
	s.mu.Lock()
	clients := []*bus.Client{s.answer, s.store}
	if s.pinnedClient != nil {
		clients = append(clients, s.pinnedClient)
	}
	s.mu.Unlock()
	for _, client := range clients {
		if err := client.Flush(ctx); err != nil {
			return err
		}
	}
	return nil
}

// AnswerStoreReadsForTest makes answer answer each stream message get s makes on its storage
// connection (bus.Client.AnswerStreamReadsForTest), until the function it returns puts back the
// answer it found.
func AnswerStoreReadsForTest(s *Service, answer bus.StreamReadAnswer) (restore func()) {
	s.mu.Lock()
	store := s.store
	s.mu.Unlock()
	return store.AnswerStreamReadsForTest(answer)
}

// AnswerReaderReadsForTest makes answer answer each pull of a reader s opens on its storage
// connection (bus.Client.AnswerReaderReadsForTest), until the function it returns puts back the
// answer it found.
func AnswerReaderReadsForTest(s *Service, answer bus.ReaderReadAnswer) (restore func()) {
	s.mu.Lock()
	store := s.store
	s.mu.Unlock()
	return store.AnswerReaderReadsForTest(answer)
}

// ClaimResult is what a record's claim settles (claimResult): Holds, or a race write whose walk goes
// on from RaceFrom.
type ClaimResult = claimResult

// ErrClaimUnavailable is wrapped by a claim that three readings in a row left short of a complete
// scan (errClaimUnavailable).
var ErrClaimUnavailable = errClaimUnavailable

// SettleClaimForTest settles, on s's storage connection, the claim of the record at x on subject of
// stream that names q (settleClaim), read under the stream's identity now.
func SettleClaimForTest(ctx context.Context, s *Service, stream, subject string, x, q uint64) (ClaimResult, error) {
	status, err := storeOf(s).StreamStatus(ctx, stream, "")
	if err != nil {
		return ClaimResult{}, err
	}
	return s.settleClaim(ctx, storeOf(s), stream, status.ID, subject, x, q)
}

// SettleClaimUnderForTest is SettleClaimForTest for a record that the caller read under the
// stream's identity identity.
func SettleClaimUnderForTest(ctx context.Context, s *Service, stream, identity, subject string, x, q uint64) (ClaimResult, error) {
	return s.settleClaim(ctx, storeOf(s), stream, identity, subject, x, q)
}

// ClaimWaitersForTest counts the reads of s that waited for another read's scan of a claim that
// still runs (settledClaims).
func ClaimWaitersForTest(s *Service) int {
	s.claims.mu.Lock()
	defer s.claims.mu.Unlock()
	n := 0
	for _, scan := range s.claims.scanning {
		n += scan.waiters
	}
	return n
}

// KeptClaims are a replica's settled claims (settledClaims), for a test that settles them alone.
type KeptClaims struct{ claims settledClaims }

// Settle settles the claim of the record at x of stream under identity as a read does: with the
// answer kept for it, scanned false, or else with answer as its own scan's, which it ends with
// first as the stream's first sequence (settledClaims.begin, settledClaims.end).
func (k *KeptClaims) Settle(stream, identity string, x, first uint64, answer ClaimResult) (got ClaimResult, scanned bool) {
	key := claimKey{stream: stream, identity: identity, x: x}
	kept, ok, scan, _ := k.claims.begin(key)
	if ok {
		return kept, false
	}
	k.claims.end(key, scan, answer, nil, first)
	return answer, true
}

// Begin begins the scan of the claim of the record at x of stream under identity as a read that
// finds no answer kept for it does, and returns the end of that scan, which ends it with answer and
// first as the stream's first sequence (settledClaims.begin, settledClaims.end).
func (k *KeptClaims) Begin(stream, identity string, x uint64) (end func(first uint64, answer ClaimResult)) {
	key := claimKey{stream: stream, identity: identity, x: x}
	_, _, scan, _ := k.claims.begin(key)
	return func(first uint64, answer ClaimResult) { k.claims.end(key, scan, answer, nil, first) }
}

// KeepClaimForTest keeps answer as s's settled claim of the record at x of stream under identity,
// as a read that settled it before does.
func KeepClaimForTest(s *Service, stream, identity string, x uint64, answer ClaimResult) {
	key := claimKey{stream: stream, identity: identity, x: x}
	_, _, scan, _ := s.claims.begin(key)
	s.claims.end(key, scan, answer, nil, 0)
}

// NewestPassForTest is s's read of the newest copy on ENVOY_CONTROL's pass subject for a request of
// its own, on its storage connection (newestPass): the sequence of the message it read and of the
// copy that message resolves to, 0 for none.
func NewestPassForTest(ctx context.Context, s *Service) (newest, seq uint64, err error) {
	pass, err := s.newestPass(ctx, storeOf(s), &visibilities{})
	return pass.Newest, pass.Seq, err
}

// OriginVisibilityForTest is project's visibility as s reads it for a request of its own, on its
// storage connection (originVisibility).
func OriginVisibilityForTest(ctx context.Context, s *Service, project string) (native.ProjectVisibility, error) {
	visibility, _, _, err := s.originVisibility(ctx, storeOf(s), &visibilities{}, project)
	return visibility, err
}

// LastReadForTest is project's last successful authority read as s reads it for a request of its
// own, on its storage connection, once that request's read of the newest copy has applied it
// (lastRead): the covered stored time of the copy or pass record that names it, and false for none.
func LastReadForTest(ctx context.Context, s *Service, project string) (time.Time, bool, error) {
	v := &visibilities{}
	if _, err := s.newestPass(ctx, storeOf(s), v); err != nil {
		return time.Time{}, false, err
	}
	read, err := s.lastRead(ctx, storeOf(s), v, s.applied(), project)
	if err != nil || read == nil {
		return time.Time{}, false, err
	}
	return read.at, true, nil
}

// VisibleRepositoriesForTest is each repository of the key of the GitHub subject that a context of
// scope listing projects sees, as s reads it for a request of its own, on its storage connection
// (visibleRepositories).
func VisibleRepositoriesForTest(ctx context.Context, s *Service, scope string, projects []string, subject string) ([]string, error) {
	return s.visibleRepositories(ctx, storeOf(s), contextScope{scope: scope, projects: projects}, &visibilities{}, subject)
}

// ErrHeadMoved is a write refused by the change of what it was conditional on, or not proved its own
// (errHeadMoved): the caller reads again and decides again.
var ErrHeadMoved = errHeadMoved

// ValidateSlotForTest stores session sid's slot record body again at revision on s's pinned
// connection, as Dispatch's removal validates the slot record it read (validateSlot).
func ValidateSlotForTest(ctx context.Context, s *Service, sid string, revision uint64, body []byte) error {
	conn, err := s.pinned()
	if err != nil {
		return err
	}
	return s.validateSlot(ctx, conn, sid, revision, body)
}

// storeOf is s's storage connection.
func storeOf(s *Service) *bus.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store
}

// ScopePermits is the scope decision the service makes of a copy or a stored subject of
// originProject on originSubject, whose project's visibility is originVisibility, for a context
// whose scope is scope, readOnly, approveOnly and projects: the one call the merged view, the stored
// read and the oldest-owed age each make (contextScope.permits).
func ScopePermits(scope string, readOnly, approveOnly bool, projects []string, originProject, originSubject string, originVisibility native.ProjectVisibility) bool {
	return contextScope{scope: scope, readOnly: readOnly, approveOnly: approveOnly, projects: projects}.permits(originProject, originSubject, originVisibility)
}

// SetSinglePageReadForTest makes s read each stored-read page in one pass where on is true, the
// double read off, and in its passes again where false (readOnce). It is a switch for a test's run
// alone, and no setting.
func SetSinglePageReadForTest(s *Service, on bool) { s.singlePageRead.Store(on) }

// SweepWatermarkForTest is roleSubject's sweep watermark as s reads it (sweepWatermark).
func SweepWatermarkForTest(s *Service, ctx context.Context, roleSubject string) (uint64, error) {
	return s.sweepWatermark(ctx, roleSubject)
}

// ErrNoSweepWatermarkReader is what a read of a sweep watermark answers where no reader is bound
// (errNoSweepWatermarkReader).
var ErrNoSweepWatermarkReader = errNoSweepWatermarkReader

// PassState is a replica's applied position in the leading copies of the pass records on
// ENVOY_CONTROL's pass subject (passState); the zero value has applied none.
type PassState struct{ state passState }

// PassApplyResult is what a replica's apply of a copy did (applyResult).
type PassApplyResult = applyResult

// The results of an apply.
const (
	PassInOrder   = applyInOrder
	PassHeld      = applyHeld
	PassRestarted = applyRestart
	PassBehind    = applyBehind
)

// PassVerdict is what a replica's applied copy decides of a project (passVerdict).
type PassVerdict = passVerdict

// The verdicts of an applied copy.
const (
	PassDecided = passDecided
	PassUnknown = passUnknown
	PassStale   = passStale
)

// Apply is p's apply of the copy rec at seq, read under identity with floor the restored_through
// of ENVOY_CONTROL's newest recovery record (passState.apply).
func (p PassState) Apply(identity string, seq uint64, rec listenerwire.CatchupPassRecord, floor uint64) (PassState, PassApplyResult) {
	next, result := p.state.apply(identity, seq, rec, floor)
	return PassState{next}, result
}

// Position is the identity and the sequence of the copy p applied last.
func (p PassState) Position() (string, uint64) { return p.state.identity, p.state.seq }

// Visibility is what p decides of project (passView.visibility).
func (p PassState) Visibility(project string) (native.ProjectVisibility, PassVerdict) {
	visibility, verdict, _ := p.state.view().visibility(project)
	return visibility, verdict
}

// WaitCause is why a copy decides nothing (waitCause).
type WaitCause = waitCause

// The causes of a wait, in R9's order.
const (
	CauseControlEmpty = causeControlEmpty
	CauseIdentity     = causeIdentity
	CauseStale        = causeStale
	CauseNoLine       = causeNoLine
)

// Decides is whether the copy p applied last decides for a read whose own leader read gives
// ENVOY_NOTIFICATIONS's identity notificationsIdentity, at the time at, within freshness
// (passView.decides), once a read of the copies found that copy as the newest (PassState.view).
func (p PassState) Decides(notificationsIdentity string, at time.Time, freshness time.Duration) (bool, WaitCause) {
	return p.view().decides(notificationsIdentity, at, freshness)
}

// Decide is what the copy p applied last decides of project for a read whose own leader read gives
// ENVOY_NOTIFICATIONS's identity notificationsIdentity and its newest message's stored time newest
// (passView.decide), once a read of the copies found that copy as the newest (PassState.view).
func (p PassState) Decide(project, notificationsIdentity string, newest time.Time, freshness time.Duration) (native.ProjectVisibility, PassVerdict, WaitCause) {
	return p.view().decide(project, notificationsIdentity, newest, freshness)
}

func (p PassState) view() passView {
	view := p.state.view()
	view.read = controlRead{identity: p.state.identity, tip: p.state.seq}
	return view
}

// DecidesAfterRead is Decides once the replica's newest read of the copies found ENVOY_CONTROL
// under identity, with its pass subject's newest message resolving to the copy at tip, 0 for none.
func (p PassState) DecidesAfterRead(identity string, tip uint64, notificationsIdentity string, at time.Time, freshness time.Duration) (bool, WaitCause) {
	view := p.state.view()
	view.read = controlRead{identity: identity, tip: tip}
	return view.decides(notificationsIdentity, at, freshness)
}

// FirstCause is the first of causes in R9's order (firstCause).
func FirstCause(causes ...WaitCause) WaitCause { return firstCause(causes...) }

// AppliedCopy is a replica's applied copy as its decisions read it (Service.applied): the identity
// of ENVOY_CONTROL it was read under, its sequence, 0 for none, and the copy.
type AppliedCopy struct {
	Identity string
	Seq      uint64
	Record   listenerwire.CatchupPassRecord
	view     passView
}

// AppliedForTest is s's applied copy now.
func AppliedForTest(s *Service) AppliedCopy {
	view := s.applied()
	return AppliedCopy{Identity: view.Identity, Seq: view.Seq, Record: view.Record, view: view}
}

// Visibility is what a decides of project (passView.visibility).
func (a AppliedCopy) Visibility(project string) (native.ProjectVisibility, PassVerdict) {
	visibility, verdict, _ := a.view.visibility(project)
	return visibility, verdict
}

// NewestRead is the identity of ENVOY_CONTROL and the copy, 0 for none, that the replica's newest
// read of the copies found (passView.read), below which a's copy decides nothing.
func (a AppliedCopy) NewestRead() (identity string, tip uint64) {
	return a.view.read.identity, a.view.read.tip
}

// InheritedRunForTest runs the queued inherited read queued on s beside any other run of it, as the
// queue's durable has a request run again whose in-progress acknowledgement it missed, and publishes
// no answer.
func InheritedRunForTest(ctx context.Context, s *Service, queued listenerwire.CatchupQueuedRequest) error {
	_, err := s.inherited(ctx, time.Now().Add(s.settings.ReadBound), queued)
	return err
}

// DeadLetterOperationWait is how long a permanent-refusal request waits for its dead letter and
// its notice before it answers unavailable (deadLetterOperationWait).
const DeadLetterOperationWait = deadLetterOperationWait

// StoreDeadLetterForTest stores record on subject as a permanent refusal's dead letter is stored
// (storeDeadLetter), and answers the sequence it is stored at.
func StoreDeadLetterForTest(ctx context.Context, s *Service, subject string, record listenerwire.CatchupDeadLetterRecord) (uint64, error) {
	conn, err := s.pinned()
	if err != nil {
		return 0, err
	}
	stored, err := s.storeDeadLetter(ctx, conn, subject, record, "")
	return stored.seq, err
}

// PublishNoticeForTest sends record's notice as its sender does (publishNotice), with the refused
// copy's event id eventID.
func PublishNoticeForTest(ctx context.Context, s *Service, record listenerwire.CatchupDeadLetterRecord, eventID string) (bool, error) {
	return s.publishNotice(ctx, storedDeadLetter{record: record}, eventID)
}

// NoticeWaitersForTest counts the callers that wait for the outcome of a notice sender of s
// (noticeSenders), over every nonce.
func NoticeWaitersForTest(s *Service) int {
	s.notices.mu.Lock()
	defer s.notices.mu.Unlock()
	n := 0
	for _, waiting := range s.notices.waiting {
		n += len(waiting)
	}
	return n
}

// NoticeEnvelope is record's notice to its sender at now, with the refused copy's event id eventID
// (noticeEnvelope).
func NoticeEnvelope(record listenerwire.CatchupDeadLetterRecord, eventID string, now time.Time) (listenerwire.Envelope, error) {
	return noticeEnvelope(storedDeadLetter{record: record}, eventID, now)
}

// ReplyFamily is the reply family of the caller kind that subject names, and whether the service
// serves that kind (replyFamily).
func ReplyFamily(subject string) (string, bool) { return replyFamily(subject) }

// LastBySubject and NextBySubject are the leader reads the service makes of a stream
// (bus.Client.LastBySubject, NextBySubject), made on the connection of js, for a test that reads a
// stream as the service reads it.
func LastBySubject(ctx context.Context, js jetstream.JetStream, stream, subject string) (*jetstream.RawStreamMsg, error) {
	return rawStreamMsg((&bus.Client{Conn: js.Conn()}).LastBySubject(ctx, stream, subject))
}

func NextBySubject(ctx context.Context, js jetstream.JetStream, stream, filter string, seq uint64) (*jetstream.RawStreamMsg, error) {
	return rawStreamMsg((&bus.Client{Conn: js.Conn()}).NextBySubject(ctx, stream, filter, seq))
}

// rawStreamMsg is msg, a read's answer, in the form the tests read a stored message in, or err.
func rawStreamMsg(msg bus.SubjectMessage, err error) (*jetstream.RawStreamMsg, error) {
	if err != nil {
		return nil, err
	}
	return &jetstream.RawStreamMsg{Subject: msg.Subject, Sequence: msg.Sequence, Header: msg.Header, Data: msg.Data, Time: msg.Time}, nil
}

func ObserveWitnessForTest(ctx context.Context, s *Service, conn *bus.Client, seq uint64, sent, acknowledged time.Time) error {
	return s.observeWitness(ctx, conn, seq, sent, acknowledged)
}

// AdmitReadForTest takes one token through s's real stored-read admission.
func AdmitReadForTest(s *Service, kind, context string) (func(), *listenerwire.CatchupRefusal) {
	return s.admission.admit(listenerwire.CatchupStoredReadKind(kind), context)
}

// EmptyReadBucketsForTest spends both read buckets at the slot clock's current time.
func EmptyReadBucketsForTest(s *Service) {
	s.slots.mu.Lock()
	defer s.slots.mu.Unlock()
	s.slots.accountLocked(s.slots.clock.Now())
	s.admission.session, s.admission.daemon = 0, 0
}

// StoppingForTest reports whether Stop has begun.
func StoppingForTest(s *Service) bool { return s.stopped() }

// StoredReadHandlerForTest is the handler of s's stored-read subscriptions, including its reply
// check, serving gate and work tracking, for a test that delivers a request after Stop began.
func StoredReadHandlerForTest(s *Service) func(context.Context, *bus.ServiceRequest) {
	return s.serve(endpoint{name: "read", handle: s.storedReads()})
}

func SettleHeadAtForTest(ctx context.Context, s *Service, sid, cid string, pair native.ContextRetirementPair, confirm bool) (listenerwire.CatchupContextHead, error) {
	conn, err := s.pinned()
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	h, err := s.readHead(ctx, conn, sid, cid)
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	settled, err := s.settleHead(ctx, conn, h, pair, confirm)
	if err != nil {
		return listenerwire.CatchupContextHead{}, err
	}
	return *settled.value, nil
}

func HeadWriteDeadlineForTest(ctx context.Context) time.Time {
	deadline, _ := ctx.Value(headWriteDeadlineKey{}).(time.Time)
	return deadline
}

// DefaultRequestTime is request_time's default.
const DefaultRequestTime = defaultRequestTime

// The program's own values of the durations a test runs at values of its own: landing_wait's and
// the drain limit's defaults, what the drain limit keeps past request_time, the service's bound on
// a stored read's wait and on its reads after the wait, the context hold's TTL and renewal period,
// T_a of a held attempt and of a collection record's attempt, the second read of a set-aside
// context and the bound of one context's held attempts, M, the confirmation writer's read interval
// and retry, the minute after a run's reads in which its answer is published or given up, Q's, D's
// and R's defaults, the collection's pass interval, refresh age and delete age, the period of the
// peer activity read, and the window in which a replica collects the answers to its slot ping.
const (
	DefaultLandingWait       = defaultLandingWait
	DefaultDrainLimit        = defaultDrainLimit
	DrainPastRequestTime     = drainPastRequestTime
	StoredReadWaitBound      = waitBound
	StoredReadReadsBound     = readsBound
	ContextHoldTTL           = contextHoldTTL
	ContextHoldRenewEvery    = contextHoldRenewEvery
	ContextHoldAttemptLimit  = contextHoldAttemptLimit
	CollectionAttemptWait    = collectionAttemptWait
	ContextHoldReadAgain     = contextHoldReadAgain
	ContextHoldContextLimit  = contextHoldContextLimit
	ConfirmationMargin       = confirmMargin
	ConfirmReadEvery         = confirmReadEvery
	ConfirmRetry             = confirmRetry
	AnswerMinute             = answerMinute
	DefaultMaxQueueAge       = defaultMaxQueueAge
	DefaultReadBound         = defaultReadBound
	DefaultResponseThreshold = defaultResponseThreshold
	CollectionEvery          = collectionEvery
	CollectionRefreshAge     = collectionRefreshAge
	CollectionDeleteAge      = collectionDeleteAge
	PeerSampleEvery          = peerSampleEvery
	SlotPingWait             = slotPingWait
)

func StopContextEndpointsForTest(s *Service) {
	s.stopEndpoints()
}

// ConfirmationTryForTest runs the writer's one try with the L and M the replica holds.
func ConfirmationTryForTest(ctx context.Context, s *Service) error {
	life, margin := s.confirmationBounds()
	return s.confirmationTry(ctx, time.Now(), life, margin)
}

// AgeConfirmationReadsForTest moves each kept read's monotonic arrival back by age, so a test of
// the store's choice of e moves only that age, not the program's or the stream's wall clocks.
func AgeConfirmationReadsForTest(s *Service, age time.Duration) {
	w := s.confirmation
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range w.state.reads {
		w.state.reads[i].arrived = w.state.reads[i].arrived.Add(-age)
	}
	if w.state.eligible.seq != 0 {
		w.state.eligible.arrived = w.state.eligible.arrived.Add(-age)
	}
}

// ExpectEmptyKinds is the name of each kind of catch-up's expect-empty writes (R1's first list).
func ExpectEmptyKinds() []string { return kindNames(expectEmptyKinds) }

// ConditionalKinds is the name of each kind of catch-up's writes conditional on a sequence above 0
// (R1's second list).
func ConditionalKinds() []string { return kindNames(conditionalKinds) }

func kindNames(kinds []writeKind) []string {
	names := make([]string, len(kinds))
	for n, kind := range kinds {
		names[n] = string(kind)
	}
	return names
}
