package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// repairRig is a notification stream on the server at uri whose first sequence holds a
// bystander's message, its owner, and the session whose consumer the rows repair, with the
// subjects its consumer filters on and the logger its holders write to.
type repairRig struct {
	uri      string
	owner    *Client
	session  string
	subjects []string
	logs     *capturedLogs
}

// newRepairRig is a repairRig on uri, with three bystander messages stored, so the stream's first
// sequence is 1 and its last 3 before any row stores more.
func newRepairRig(t *testing.T, uri, session string) *repairRig {
	t.Helper()
	owner := notificationStreamOn(t, uri)
	for i := range 3 {
		publishStored(t, owner, contracts.LegacyAgentSubject(session+"_bystander"), fmt.Sprintf("bystander %d", i))
	}
	return &repairRig{uri: uri, owner: owner, session: session, subjects: []string{contracts.LegacyAgentSubject(session)}, logs: captureLogs()}
}

// repairHolder is one listener's side of a repair: session consumers on a client of its own whose
// clock is a fake standing at start until the row moves it, and the repairs beside them.
type repairHolder struct {
	consumers *SessionConsumers
	repairs   *consumerRepairs
	clock     *clocktest.Fake
}

// holder is a repairHolder on the rig's server, named name. options name its credential where the
// server asks for one. Its client answers no loss at once, so a call the row makes waits for the
// connection within the row's context rather than failing on a loaded runner's reading of it.
func (rig *repairRig) holder(t *testing.T, name string, start time.Time, options ...ConnectOption) *repairHolder {
	t.Helper()
	fake := movedAtTheGiveUp(t, clocktest.New(start))
	client, err := Connect([]string{rig.uri}, answered(t, append([]ConnectOption{WithName(t.Name() + "-" + name), WithClock(fake)}, options...)...)...)
	if err != nil {
		t.Fatalf("connect %s: %v", name, err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	consumers := sessionConsumersOn(client, 0, rig.logs.logger)
	consumers.ackWait = pastTheDeadline(t)
	return &repairHolder{consumers: consumers, repairs: newConsumerRepairs(client, consumers.logger), clock: fake}
}

// pastEnd creates the session's consumer past the stream's end through h, as an earlier build
// created one (createAsAnEarlierBuild), and returns its info as a restart reads it.
func (rig *repairRig) pastEnd(t *testing.T, h *repairHolder) *jetstream.ConsumerInfo {
	t.Helper()
	createAsAnEarlierBuild(t, h.consumers, rig.session, rig.subjects, pastTheEnd)
	return consumerInfo(t, h.consumers, rig.session)
}

// restartCalls are the consumer calls a fixed-mode restart hands the repair of the rig's session
// on h: the consumer's info with the past-end check the restart's read under the lock makes
// (atFloor), its delete by name, and its create at the stream's first sequence. The read decides
// past-the-end from its one stream read, with none of pastStreamEnd's rereads: the rig's stream
// has one copy and that read begins after the info read, so it cannot trail the consumer, and
// pastStreamEnd's pauses would run on h's fake clock, which the test holds through the repair, and
// never end.
func (rig *repairRig) restartCalls(t *testing.T, h *repairHolder) consumerRepairCalls {
	t.Helper()
	s := h.consumers
	name, filters, err := sessionConsumerTarget(rig.session, rig.subjects)
	if err != nil {
		t.Fatalf("name the consumer of %s: %v", rig.session, err)
	}
	return consumerRepairCalls{
		read: func(ctx context.Context) (*jetstream.ConsumerInfo, bool, error) {
			info, err := s.info(ctx, name)
			if err != nil {
				return nil, false, err
			}
			state, err := s.streamState(ctx)
			if err != nil {
				return nil, false, err
			}
			return info, ackFloor(info)+1 > state.lastSeq+1, nil
		},
		delete: func(ctx context.Context) error {
			_, err := s.delete(ctx, name)
			return err
		},
		create: func(ctx context.Context) (SessionConsumerStart, error) {
			state, err := s.streamState(ctx)
			if err != nil {
				return SessionConsumerStart{}, err
			}
			return s.create(ctx, rig.session, name, filters, consumerStart{seq: state.firstStart()})
		},
	}
}

// consumerNow is the session's consumer as the server holds it now, nil when it holds none.
func (rig *repairRig) consumerNow(t *testing.T) *jetstream.ConsumerInfo {
	t.Helper()
	name, ok := SessionConsumerName(rig.session)
	if !ok {
		t.Fatalf("%q names no session consumer", rig.session)
	}
	info, err := rig.owner.consumerInfo(testwait.Context(t), name)
	var refused *jetstream.APIError
	if errors.As(err, &refused) && refused.ErrorCode == jetstream.JSErrCodeConsumerNotFound {
		return nil
	}
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", rig.session, err)
	}
	return info
}

// claim is the claim key names, as the bucket's leader holds it.
func (rig *repairRig) claim(t *testing.T, key string) repairEntry {
	t.Helper()
	entry, err := repairStore{client: rig.owner}.read(testwait.Context(t), key)
	if err != nil {
		t.Fatalf("read repair claim %s: %v", key, err)
	}
	return entry
}

// requireStands requires the session's consumer to be the one created at created, and fails the
// row with why where it is gone or another.
func (rig *repairRig) requireStands(t *testing.T, created time.Time, why string) {
	t.Helper()
	switch now := rig.consumerNow(t); {
	case now == nil:
		t.Errorf("the session holds no consumer, want the one created at %s: %s", created, why)
	case !now.Created.Equal(created):
		t.Errorf("the session's consumer was created at %s, want the one created at %s: %s", now.Created, created, why)
	}
}

// requireMissing requires the session to hold no consumer, and fails the row with why where it
// holds one.
func (rig *repairRig) requireMissing(t *testing.T, why string) {
	t.Helper()
	if now := rig.consumerNow(t); now != nil {
		t.Errorf("the session holds a consumer created at %s starting at %d, want none: %s", now.Created, now.Config.OptStartSeq, why)
	}
}

// requireReplaced requires the session's consumer to be one other than the one created at
// pastEnd, starting at the stream's first sequence, 1, and returns its info.
func (rig *repairRig) requireReplaced(t *testing.T, pastEnd time.Time, why string) *jetstream.ConsumerInfo {
	t.Helper()
	now := rig.consumerNow(t)
	if now == nil || now.Created.Equal(pastEnd) || now.Config.OptStartSeq != 1 {
		t.Fatalf("the session's consumer = %+v, want a replacement of the one created at %s, starting at the stream's first sequence 1: %s", now, pastEnd, why)
	}
	return now
}

// requireCause requires err to be a ConsumerRepairError of cause for the rig's session.
func requireCause(t *testing.T, err, cause error, what string) {
	t.Helper()
	var failed *ConsumerRepairError
	if !errors.Is(err, cause) || !errors.As(err, &failed) {
		t.Errorf("%s = %v, want a ConsumerRepairError of %v", what, err, cause)
	}
}

// A consumer past the stream's end is deleted and created again at the stream's first sequence
// only under a claim, which the restart that finds the bucket missing first makes it in; once the
// replacement exists the claim is marked done, which clears its reservation.
func TestAPastEndConsumerIsReplacedAtTheStreamsFirstSequenceUnderAClaimMarkedDone(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t, testnats.URL(t), "ses_repair_claimed")
	h := rig.holder(t, "holder", time.Now())
	pastEnd := rig.pastEnd(t, h)

	start, repaired, err := h.repairs.repairPastEnd(testwait.Context(t), rig.session, pastEnd, rig.restartCalls(t, h))
	if err != nil || !repaired || start.StartSeq != 1 || !start.Created {
		t.Fatalf("the repair of a consumer past the end = %+v, %t, %v; want it created again at the stream's first sequence 1", start, repaired, err)
	}
	rig.requireReplaced(t, pastEnd.Created, "the repair replaces a consumer past the end")
	key := repairKey(rig.session, pastEnd.Created)
	if claim := rig.claim(t, key); !claim.live || claim.claim != (repairClaim{Holder: h.repairs.holder, Done: true}) {
		t.Fatalf("the claim %s after the repair = %+v, want the holder's, done, with no reservation", key, claim)
	}
}

// A holder that stopped after its claim and before its reservation is taken over by another
// restart S after that restart first read the claim, and not before: the restart then deletes the
// consumer past the end and creates its replacement under its own claim. The stopped holder's
// state is its claim, written as its repair writes it first.
//
// Its control waits T for a claim that holds no reservation, and the consumer past the end then
// still stands at S.
func TestAClaimWithNoReservationIsTakenOverSAfterItsFirstReadAndNotBefore(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t, testnats.URL(t), "ses_repair_stopped")
	stopped := rig.holder(t, "stopped", time.Now())
	observer := rig.holder(t, "observer", time.Now())
	pastEnd := rig.pastEnd(t, stopped)
	ctx := testwait.Context(t)
	key := repairKey(rig.session, pastEnd.Created)
	if err := stopped.repairs.store.createBucket(ctx); err != nil {
		t.Fatalf("create the repair bucket: %v", err)
	}
	if _, err := stopped.repairs.store.write(ctx, key, repairClaim{Holder: stopped.repairs.holder}, 0); err != nil {
		t.Fatalf("write the stopped holder's claim: %v", err)
	}
	calls := rig.restartCalls(t, observer)

	first := observer.clock.Now()
	_, _, err := observer.repairs.repairPastEnd(ctx, rig.session, pastEnd, calls)
	requireCause(t, err, ErrRepairClaimHeld, "the observer's first read of the stopped holder's claim")
	observer.clock.Set(first.Add(repairSendWindow - time.Nanosecond))
	_, _, err = observer.repairs.repairPastEnd(ctx, rig.session, pastEnd, calls)
	requireCause(t, err, ErrRepairClaimHeld, "the observer's read just before S")
	rig.requireStands(t, pastEnd.Created, "before S the claim is the stopped holder's, and nothing deletes under it")

	observer.clock.Set(first.Add(repairSendWindow))
	start, repaired, err := observer.repairs.repairPastEnd(ctx, rig.session, pastEnd, calls)
	if err != nil || !repaired || start.StartSeq != 1 {
		t.Fatalf("the observer's repair S after its first read of a claim with no reservation = %+v, %t, %v; want the claim taken over and the consumer created again at 1", start, repaired, err)
	}
	rig.requireReplaced(t, pastEnd.Created, "S after its first read the observer takes the claim over and repairs under it")
	if claim := rig.claim(t, key); claim.claim != (repairClaim{Holder: observer.repairs.holder, Done: true}) {
		t.Fatalf("the claim after the takeover = %+v, want the observer's, done", claim)
	}
}

// An observer whose wall clock runs more than C ahead of the server's finds the consumer missing
// under a claim whose holder's delete landed with its answer lost. While its count since it first
// read the claim's revision is below T it neither takes the claim over nor creates the consumer;
// at T it takes the claim over and creates the replacement at the stream's first sequence.
//
// Its control judges the claim's lapse by the entry's stored time against the listener's wall
// clock, and takes the claim over at once.
func TestAnObserverWhoseClockRunsAheadCreatesNothingBeforeTSinceItsFirstRead(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t, testnats.URL(t), "ses_repair_skewed")
	holder := rig.holder(t, "holder", time.Now())
	observer := rig.holder(t, "observer", time.Now().Add(repairDeleteLands+time.Minute))
	pastEnd := rig.pastEnd(t, holder)
	ctx := testwait.Context(t)
	holderCalls := rig.restartCalls(t, holder)
	deleteNow := holderCalls.delete
	holderCalls.delete = func(ctx context.Context) error {
		if err := deleteNow(ctx); err != nil {
			return err
		}
		return fmt.Errorf("%w: the answer was lost", errDeleteUnanswered)
	}
	_, _, err := holder.repairs.repairPastEnd(ctx, rig.session, pastEnd, holderCalls)
	requireCause(t, err, ErrRepairWaitNotRun, "the holder's repair whose delete's answer was lost")
	rig.requireMissing(t, "the holder's delete landed")
	calls := rig.restartCalls(t, observer)

	first := observer.clock.Now()
	_, created, err := observer.repairs.beforeCreate(ctx, rig.session, calls)
	requireCause(t, err, ErrRepairWaitNotRun, "the observer's first read of the reserved claim")
	observer.clock.Set(first.Add(repairTakeover - time.Nanosecond))
	_, again, err := observer.repairs.beforeCreate(ctx, rig.session, calls)
	requireCause(t, err, ErrRepairWaitNotRun, "the observer's read just before T")
	if created || again {
		t.Errorf("the observer created the consumer before T: %t, %t", created, again)
	}
	rig.requireMissing(t, "before T since its first read the observer creates nothing")

	observer.clock.Set(first.Add(repairTakeover))
	start, created, err := observer.repairs.beforeCreate(ctx, rig.session, calls)
	if err != nil || !created || start.StartSeq != 1 {
		t.Fatalf("the observer's read T after its first = %+v, %t, %v; want the claim taken over and the consumer created at 1", start, created, err)
	}
	rig.requireReplaced(t, pastEnd.Created, "T after its first read the observer takes the claim over and creates the replacement")
	if claim := rig.claim(t, repairKey(rig.session, pastEnd.Created)); claim.claim != (repairClaim{Holder: observer.repairs.holder, Done: true}) {
		t.Fatalf("the claim after the takeover = %+v, want the observer's, done", claim)
	}
}

// A hook holds the holder between its confirmed reservation and its send, after its read of the
// consumer, while its clock moves past S; another holder takes the claim over T after its first
// read and creates the replacement. Let go, the first holder sends no delete and reserves again,
// which the takeover refuses, and the replacement survives.
//
// Its control drops the check of S, and the held delete removes the replacement.
func TestAHolderHeldPastSBeforeItsSendSendsNoDeleteAndTheReplacementSurvives(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t, testnats.URL(t), "ses_repair_paused")
	paused := rig.holder(t, "paused", time.Now())
	other := rig.holder(t, "other", time.Now())
	pastEnd := rig.pastEnd(t, paused)
	ctx := testwait.Context(t)
	pausedCalls := rig.restartCalls(t, paused)
	read := pausedCalls.read
	held, release := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	pausedCalls.read = func(ctx context.Context) (*jetstream.ConsumerInfo, bool, error) {
		info, past, err := read(ctx)
		if reads.Add(1) == 1 {
			close(held)
			<-release
		}
		return info, past, err
	}
	type result struct {
		start    SessionConsumerStart
		repaired bool
		err      error
	}
	ended := make(chan result, 1)
	go func() {
		start, repaired, err := paused.repairs.repairPastEnd(ctx, rig.session, pastEnd, pausedCalls)
		ended <- result{start, repaired, err}
	}()
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	testwait.Receive(t, "the paused holder's read of the consumer after its reservation", held)
	paused.clock.Advance(repairSendWindow)

	calls := rig.restartCalls(t, other)
	first := other.clock.Now()
	_, _, err := other.repairs.repairPastEnd(ctx, rig.session, pastEnd, calls)
	requireCause(t, err, ErrRepairClaimHeld, "the other holder's first read of the reserved claim")
	other.clock.Set(first.Add(repairTakeover))
	start, repaired, err := other.repairs.repairPastEnd(ctx, rig.session, pastEnd, calls)
	if err != nil || !repaired || start.StartSeq != 1 {
		t.Fatalf("the other holder's repair T after its first read = %+v, %t, %v; want the claim taken over and the consumer created again at 1", start, repaired, err)
	}
	replacement := rig.requireReplaced(t, pastEnd.Created, "the other holder took the claim over and repaired under it")

	letGo()
	got := testwait.Receive(t, "the paused holder's repair to end", ended)
	requireCause(t, got.err, ErrRepairClaimHeld, "the paused holder's repair, let go past S")
	rig.requireStands(t, replacement.Created, "a holder past S sends no delete, so the replacement survives")
}

// A hook holds a holder's delete in flight past its answer timeout and lets it land just before C
// has passed since its send. No replacement is created before it lands, by the holder's retry
// while the consumer stands or by its restart that finds the consumer missing, and the replacement
// created once C has passed survives.
//
// Its control creates the replacement at once after an unanswered delete, and the delete that
// lands removes it.
func TestAHolderWhoseDeleteWentUnansweredCreatesNothingUntilCHasPassedSinceItsSend(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t, testnats.URL(t), "ses_repair_unanswered")
	h := rig.holder(t, "holder", time.Now())
	pastEnd := rig.pastEnd(t, h)
	ctx := testwait.Context(t)
	calls := rig.restartCalls(t, h)
	deleteNow := calls.delete
	release, landed := make(chan struct{}), make(chan error, 1)
	var deletes atomic.Int32
	calls.delete = func(ctx context.Context) error {
		if deletes.Add(1) > 1 {
			return deleteNow(ctx)
		}
		go func() {
			<-release
			landed <- deleteNow(ctx)
		}()
		return fmt.Errorf("%w: no answer within its timeout", errDeleteUnanswered)
	}
	var releaseOnce sync.Once
	letLand := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(letLand)

	sent := h.clock.Now()
	_, _, err := h.repairs.repairPastEnd(ctx, rig.session, pastEnd, calls)
	requireCause(t, err, ErrRepairWaitNotRun, "the repair whose delete went unanswered")
	h.clock.Set(sent.Add(repairDeleteLands - time.Millisecond))
	_, _, err = h.repairs.repairPastEnd(ctx, rig.session, pastEnd, calls)
	requireCause(t, err, ErrRepairWaitNotRun, "the holder's retry just before C, the consumer standing")

	letLand()
	if err := testwait.Receive(t, "the held delete to land", landed); err != nil {
		t.Fatalf("the held delete: %v", err)
	}
	_, created, err := h.repairs.beforeCreate(ctx, rig.session, calls)
	requireCause(t, err, ErrRepairWaitNotRun, "the restart that finds the consumer missing just before C")
	if created {
		t.Errorf("the restart that found the consumer missing just before C created it")
	}

	h.clock.Set(sent.Add(repairDeleteLands))
	start, created, err := h.repairs.beforeCreate(ctx, rig.session, calls)
	if err != nil || !created || start.StartSeq != 1 {
		t.Errorf("the restart that finds the consumer missing once C has passed = %+v, %t, %v; want it created at the stream's first sequence 1", start, created, err)
	}
	if now := rig.consumerNow(t); now == nil || now.Created.Equal(pastEnd.Created) {
		t.Fatalf("the session's consumer once every delete has landed = %+v, want the replacement: the delete that landed removed it", now)
	}
	if claim := rig.claim(t, repairKey(rig.session, pastEnd.Created)); claim.claim != (repairClaim{Holder: h.repairs.holder, Done: true}) {
		t.Fatalf("the claim after the replacement = %+v, want the holder's, done", claim)
	}
}

// A restart that finds the consumer missing does as main does, creating nothing itself, while no
// claim of the session that is not done holds a reservation: with the bucket missing, with a claim
// that holds none, and with a done claim.
func TestARestartThatFindsTheConsumerMissingCreatesNothingItselfWhileNoClaimHoldsAReservation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		claim *repairClaim
	}{
		{name: "no bucket"},
		{name: "no reservation", claim: &repairClaim{Holder: "another"}},
		{name: "done", claim: &repairClaim{Holder: "another", Done: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRepairRig(t, testnats.URL(t), "ses_repair_missing")
			h := rig.holder(t, "holder", time.Now())
			ctx := testwait.Context(t)
			if row.claim != nil {
				if err := h.repairs.store.createBucket(ctx); err != nil {
					t.Fatalf("create the repair bucket: %v", err)
				}
				if _, err := h.repairs.store.write(ctx, repairKey(rig.session, time.Unix(0, 1)), *row.claim, 0); err != nil {
					t.Fatalf("write the claim: %v", err)
				}
			}
			if start, created, err := h.repairs.beforeCreate(ctx, rig.session, rig.restartCalls(t, h)); err != nil || created {
				t.Fatalf("the read of the session's claims = %+v, %t, %v; want nothing created and no error, so the restart does as main does", start, created, err)
			}
			rig.requireMissing(t, "the read of the claims creates nothing itself")
		})
	}
}

// A past-end restart that cannot write the repair bucket deletes nothing: one whose create of the
// bucket the server refuses, one that finds the bucket with a shorter age, and one whose claim
// write the server refuses.
func TestAPastEndRestartThatCannotWriteTheRepairBucketDeletesNothing(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	for _, row := range []struct {
		name string
		// denied is what the holder's grant refuses, on a server of the row's own whose stream an
		// admin makes; none takes the shared server, with no credential.
		denied  []string
		prepare func(t *testing.T, owner *Client)
	}{
		{name: "create refused", denied: []string{jsAPI("STREAM.CREATE", "KV_"+ConsumerRepairsBucket)}},
		{name: "shorter age", prepare: func(t *testing.T, owner *Client) {
			if _, err := owner.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: ConsumerRepairsBucket, History: 1, TTL: 30 * time.Minute}); err != nil {
				t.Fatalf("create the repair bucket: %v", err)
			}
		}},
		{name: "claim refused", denied: []string{"$KV." + ConsumerRepairsBucket + ".>"}, prepare: func(t *testing.T, owner *Client) {
			if err := (repairStore{client: owner}).createBucket(testwait.Context(t)); err != nil {
				t.Fatalf("create the repair bucket: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var uri string
			var credential []ConnectOption
			if len(row.denied) > 0 {
				uri = testnats.StartNkeyDenied(t, user, row.denied...)
				credential = []ConnectOption{WithEnvironment(lookupOf(map[string]string{"NATS_NKEY_SEED": seed}))}
			} else {
				uri = testnats.URL(t)
			}
			rig := newRepairRig(t, uri, "ses_repair_unwritable")
			if row.prepare != nil {
				row.prepare(t, rig.owner)
			}
			h := rig.holder(t, "holder", time.Now(), credential...)
			pastEnd := rig.pastEnd(t, h)
			calls := rig.restartCalls(t, h)
			var deletes atomic.Int32
			deleteNow := calls.delete
			calls.delete = func(ctx context.Context) error {
				deletes.Add(1)
				return deleteNow(ctx)
			}
			_, repaired, err := h.repairs.repairPastEnd(testwait.Context(t), rig.session, pastEnd, calls)
			requireCause(t, err, ErrRepairBucketUnwritable, "the repair with a bucket it cannot write")
			if repaired || deletes.Load() != 0 {
				t.Errorf("the repair with a bucket it cannot write repaired %t after %d deletes, want no delete", repaired, deletes.Load())
			}
			rig.requireStands(t, pastEnd.Created, "no delete without a written claim")
		})
	}
}

// A registration's Ensure that created a missing consumer logs one WARN line for each claim of the
// session that is not done and holds a reservation, naming the session, the claim and the case
// ensure_under_reservation; a done claim and one with no reservation log nothing, and so does a
// missing bucket.
func TestAnEnsureUnderAReservationLogsItsCase(t *testing.T) {
	t.Parallel()
	const line = "session consumer created while a repair claim of the session reserves a delete"
	rig := newRepairRig(t, testnats.URL(t), "ses_repair_ensure")
	h := rig.holder(t, "holder", time.Now())
	ctx := testwait.Context(t)
	h.consumers.warnEnsureUnderReservation(ctx, rig.session)
	if lines := sessionLines(t, rig.logs, line, rig.session); len(lines) != 0 {
		t.Fatalf("the read with no bucket logged %v, want nothing", lines)
	}
	if err := h.repairs.store.createBucket(ctx); err != nil {
		t.Fatalf("create the repair bucket: %v", err)
	}
	reserved := repairKey(rig.session, time.Unix(0, 1))
	for key, claim := range map[string]repairClaim{
		reserved:                                {Holder: "another", Reserved: "s-" + rig.session},
		repairKey(rig.session, time.Unix(0, 2)): {Holder: "another", Done: true},
		repairKey(rig.session, time.Unix(0, 3)): {Holder: "another"},
	} {
		if _, err := h.repairs.store.write(ctx, key, claim, 0); err != nil {
			t.Fatalf("write claim %s: %v", key, err)
		}
	}
	h.consumers.warnEnsureUnderReservation(ctx, rig.session)
	requireOneLine(t, rig.logs, "WARN", line, rig.session, map[string]any{"claim": reserved, "case": "ensure_under_reservation"})
}

// A relay whose live pull ended with the consumer-deleted answer logs one WARN line for each claim
// of the session, done ones included, keyed to another creation time than its consumer's, naming
// the session, the claim, its consumer's creation time and the case deleted_under_claim; the claim
// of its own consumer logs nothing, and nor does a missing bucket.
func TestAConsumerDeletedUnderAnotherConsumersClaimLogsItsCase(t *testing.T) {
	t.Parallel()
	const line = "session consumer deleted while a repair claim of another consumer of the session stands"
	rig := newRepairRig(t, testnats.URL(t), "ses_repair_deleted")
	h := rig.holder(t, "holder", time.Now())
	ctx := testwait.Context(t)
	created := time.Unix(0, 100)
	h.consumers.WarnDeletedUnderClaim(ctx, rig.session, created)
	if lines := sessionLines(t, rig.logs, line, rig.session); len(lines) != 0 {
		t.Fatalf("the read with no bucket logged %v, want nothing", lines)
	}
	if err := h.repairs.store.createBucket(ctx); err != nil {
		t.Fatalf("create the repair bucket: %v", err)
	}
	done, standing := repairKey(rig.session, time.Unix(0, 50)), repairKey(rig.session, time.Unix(0, 60))
	for key, claim := range map[string]repairClaim{
		done:                                    {Holder: "another", Done: true},
		standing:                                {Holder: "another", Reserved: "s-" + rig.session},
		repairKey(rig.session, created):         {Holder: "another", Done: true},
		repairKey("ses_other", time.Unix(0, 1)): {Holder: "another"},
	} {
		if _, err := h.repairs.store.write(ctx, key, claim, 0); err != nil {
			t.Fatalf("write claim %s: %v", key, err)
		}
	}
	h.consumers.WarnDeletedUnderClaim(ctx, rig.session, created)
	lines := sessionLines(t, rig.logs, line, rig.session)
	if len(lines) != 2 {
		t.Fatalf("the read logged %d lines %q, want one for each of %s and %s: %v", len(lines), line, done, standing, lines)
	}
	for i, key := range []string{done, standing} {
		if lines[i]["level"] != "WARN" || lines[i]["claim"] != key || lines[i]["case"] != "deleted_under_claim" || fmt.Sprint(lines[i]["consumer_created_ns"]) != "100" {
			t.Errorf("line %d = %v, want WARN naming claim %s, consumer_created_ns 100 and case deleted_under_claim", i, lines[i], key)
		}
	}
}
