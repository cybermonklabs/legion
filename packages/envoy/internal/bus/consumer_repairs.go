package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/id"
)

// The times of a past-end repair's claim (consumerRepairs). Each is a duration on the reading
// process's own monotonic clock, counted from an instant that process saw, so no server's clock
// and no skew between two machines enters a takeover or a wait; only the rate at which two
// machines' clocks drift apart does, which the margin covers.
//
// repairDeleteLands, C, is the longest a session consumer's delete can still land after its call:
// the consumer-call bound D, repairConsumerCallBound (cmd/listener's sessionConsumerCallTimeout,
// which bounds every call of a relay restart), plus a margin of 8 minutes. A delete its caller gave
// up on has been written to the connection, and can still reach the server while the server keeps
// that connection. At nats-server's defaults (ping_interval 2 minutes, ping_max 2) the server
// closes a client connection that went silent at the fourth tick of its ping timer after the last
// data it read: the first tick delays its ping for that data, the next two send pings nobody
// answers, and the fourth finds both unanswered. So within 8 minutes of the send nothing sent on
// that connection applies any more. The drift of two machines' clocks, under 100 parts per
// million, adds at most 50 ms over T. A delete held in flight longer than that, such as one queued
// on a route between servers that stalls, is outside the claim.
//
// repairSendWindow, S, is how long after its reservation write was sent a holder may still send
// its delete: 15 s, longer than the reservation write's bound and the consumer read's bound
// together, two consumer-call bounds, so a holder whose two calls each took their whole bound
// still sends, and far below C. A claim that holds no reservation is taken over S after another
// restart first read it, since no delete is in flight under it; S, not zero, keeps two live
// repairers from taking the claim back and forth.
//
// repairTakeover, T, is C plus S: how long after its first read of a claim's revision that holds a
// reservation another restart takes it over, or creates the consumer the claim's delete may still
// remove. The holder sent that delete within S of the reservation write, which the bucket stored
// before any other restart read the revision, and the delete lands within C of its send.
const (
	repairConsumerCallBound = 5 * time.Second
	repairDeleteLands       = repairConsumerCallBound + 8*time.Minute
	repairSendWindow        = 15 * time.Second
	repairTakeover          = repairDeleteLands + repairSendWindow
)

// The causes a past-end repair fails with (ConsumerRepairError), each of which ends the restart:
// the relay's restart backoff reads again.
var (
	// ErrRepairClaimHeld is another holder's claim on the repair standing: not yet taken over, or
	// taken over since this holder last wrote it.
	ErrRepairClaimHeld = errors.New("bus: another listener's repair claim stands for the session's consumer")
	// ErrRepairWaitNotRun is a wait the claim makes not yet run: this holder's wait after a delete
	// that brought no answer, or another holder's reservation, which a restart that finds the
	// consumer missing waits out before it creates it.
	ErrRepairWaitNotRun = errors.New("bus: the session consumer's repair waits for a delete that may still land")
	// ErrRepairBucketUnwritable is a repair bucket the repair cannot write: its create or a write of
	// a claim the server refused, or a bucket that holds a shorter age or more history than a claim
	// needs (repairStore.createBucket).
	ErrRepairBucketUnwritable = errors.New("bus: the repair bucket cannot be written")
	// ErrRepairStoreFailed is a read, listing or write of the repair bucket that failed otherwise:
	// unanswered, or answered with an error.
	ErrRepairStoreFailed = errors.New("bus: a call of the repair bucket failed")
	// ErrRepairConsumerCallFailed is a consumer call of the repair that failed: its read, delete or
	// create.
	ErrRepairConsumerCallFailed = errors.New("bus: a consumer call of the session consumer's repair failed")
)

// ConsumerRepairError is the failure of a past-end repair of a session's consumer: the session,
// the claim's key ("" before any claim was read), the cause, one of the ErrRepair errors above,
// and the error under it. Each matches errors.Is, so a loss of the connection under a write is
// still the loss bus.Reconnected reads.
type ConsumerRepairError struct {
	SessionID string
	Claim     string
	Cause     error
	Err       error
}

func (e *ConsumerRepairError) Error() string {
	return fmt.Sprintf("%v (session %s, claim %q): %v", e.Cause, e.SessionID, e.Claim, e.Err)
}

func (e *ConsumerRepairError) Unwrap() []error { return []error{e.Cause, e.Err} }

// consumerRepairs is one SessionConsumers' side of the claims in the repair bucket
// (ConsumerRepairsBucket) under which a fixed-mode consumer past the stream's end is deleted and
// created again (repairPastEnd), and before which a restart that finds a consumer missing waits
// for a delete that may still land (beforeCreate). JetStream deletes a consumer by name with no
// condition, so without a claim a late delete of one listener's repair could remove another
// listener's replacement, which is neither past the end nor undelivered.
//
// Every wait is a duration on clock, the client's own, from an instant this instance read, and
// this instance never waits: a call whose wait has not run ends failed, holding nothing, and the
// restart after it reads again.
type consumerRepairs struct {
	store  repairStore
	clock  clock.Clock
	logger *slog.Logger
	holder string

	mu sync.Mutex
	// seen holds, by key, the revision of another holder's claim this instance last read and the
	// instant it first read that revision, from which its takeover wait counts (waitLeft).
	seen map[string]seenClaim
	// unanswered holds, by key of a claim of this holder's, the instant just before it sent a
	// delete under the claim that brought no answer.
	unanswered map[string]time.Time
	// created holds, by session consumer name, the creation time the server last answered for it
	// (noteCreated), which a pull of that consumer carries into its consumer-deleted error
	// (SessionConsumerDeletedError, WarnDeletedUnderClaim).
	created map[string]time.Time
}

// seenClaim is a revision of another holder's claim and the instant this instance first read it.
type seenClaim struct {
	revision uint64
	first    time.Time
}

// newConsumerRepairs is the repairs of a SessionConsumers on client, logging to logger, as a
// holder no other instance is: a process started again holds none of its predecessor's claims,
// and takes them over as another holder's.
func newConsumerRepairs(client *Client, logger *slog.Logger) *consumerRepairs {
	host, _ := os.Hostname()
	return &consumerRepairs{
		store:      repairStore{client: client},
		clock:      client.ownClock(),
		logger:     logger,
		holder:     fmt.Sprintf("%s/%s/%d/%s", client.name, host, os.Getpid(), id.New()),
		seen:       map[string]seenClaim{},
		unanswered: map[string]time.Time{},
		created:    map[string]time.Time{},
	}
}

// consumerRepairCalls are the consumer calls of one session's repair, which its restart supplies.
type consumerRepairCalls struct {
	// read reads the session's consumer: its info, and whether its next sequence is past the
	// stream's end; ErrSessionConsumerNotFound for a consumer the stream does not hold.
	read func(ctx context.Context) (*jetstream.ConsumerInfo, bool, error)
	// delete deletes the session's consumer by its name; an error wrapping errDeleteUnanswered is
	// a delete that brought no answer, which may have landed or may land yet.
	delete func(ctx context.Context) error
	// create creates the session's consumer at the stream's first sequence.
	create func(ctx context.Context) (SessionConsumerStart, error)
}

// repairPastEnd deletes session sessionID's consumer, info as the restart read it past the
// stream's end, and creates it again at the stream's first sequence, under the claim keyed to it
// (repairKey). It first reads the repair bucket, creating it where the server reports it missing,
// and sends nothing more where it cannot write it (repairStore.createBucket).
//
// A claim that is missing or done it writes by a create, which fails where another restart wrote
// first; a claim of its own it renews, keeping its reservation, and while a delete it sent under
// the claim brought no answer it waits repairDeleteLands from that send, then clears the
// reservation; another holder's claim it takes over once its wait has run (waitLeft), which clears
// the reservation. Each write is conditioned on the revision read or written before it, so a claim
// another restart took over fails the next write. It then repairs under the claim (repair).
//
// It answers the replacement's start and true once it created it, false with no error where it
// had nothing to do (the consumer gone and replaced by another, or no longer past the end), and a
// ConsumerRepairError where it ended failed, having sent no delete it had not reserved under a
// claim it held.
func (r *consumerRepairs) repairPastEnd(ctx context.Context, sessionID string, info *jetstream.ConsumerInfo, calls consumerRepairCalls) (SessionConsumerStart, bool, error) {
	run := &repairRun{r: r, sessionID: sessionID, key: repairKey(sessionID, info.Created), name: info.Name, created: info.Created.UnixNano(), calls: calls}
	if err := r.store.createBucket(ctx); errors.Is(err, ErrRepairBucketUnwritable) {
		return run.failed(ErrRepairBucketUnwritable, err)
	} else if err != nil {
		return run.failed(ErrRepairStoreFailed, err)
	}
	entry, err := r.store.read(ctx, run.key)
	if err != nil {
		return run.failed(ErrRepairStoreFailed, err)
	}
	run.revision = entry.revision
	switch {
	case !entry.live || entry.claim.Done:
		if err := run.write(ctx, repairClaim{Holder: r.holder}); err != nil {
			return run.failedWrite(err)
		}
		return run.repair(ctx, true)
	case entry.claim.Holder == r.holder:
		if err := run.write(ctx, entry.claim); err != nil {
			return run.failedWrite(err)
		}
		if !r.deleteUnanswered(run.key) {
			return run.repair(ctx, true)
		}
		if left := r.waitLeft(entry); left > 0 {
			return run.failed(ErrRepairWaitNotRun, fmt.Errorf("a delete sent under the claim brought no answer and may land for %s more", left))
		}
	default:
		if left := r.waitLeft(entry); left > 0 {
			return run.failed(ErrRepairClaimHeld, fmt.Errorf("held by %s at revision %d for %s more", entry.claim.Holder, entry.revision, left))
		}
	}
	if err := run.clear(ctx); err != nil {
		return run.failedWrite(err)
	}
	return run.repair(ctx, false)
}

// beforeCreate is the read of session sessionID's claims that a restart which finds the session's
// consumer missing makes before it creates it. A delete reserved under a claim that is not done
// may still land, and remove whatever consumer then stands by the session's one name, so while
// such a claim's wait has not run (waitLeft) it creates nothing and ends with
// ErrRepairWaitNotRun. Once each has run it takes each over, or clears its own, and reads the
// consumer: gone, it creates it at the stream's first sequence and marks those claims done;
// standing as the consumer one of them is keyed to, past the end, it repairs it under that claim
// (repair).
//
// It answers the start and true once it created the consumer, and false with no error where the
// restart does as main does: with no such claim, with the bucket missing, which only the server's
// "stream not found" reads as, and where the read found another consumer standing. A listing that
// fails ends it with ErrRepairStoreFailed.
func (r *consumerRepairs) beforeCreate(ctx context.Context, sessionID string, calls consumerRepairCalls) (SessionConsumerStart, bool, error) {
	entries, err := r.store.list(ctx, sessionID)
	if errors.Is(err, errRepairBucketMissing) {
		return SessionConsumerStart{}, false, nil
	}
	if err != nil {
		return (&repairRun{sessionID: sessionID}).failed(ErrRepairStoreFailed, err)
	}
	var runs []*repairRun
	var waiting *repairRun
	var longest time.Duration
	for _, entry := range entries {
		if entry.claim.Done || entry.claim.Reserved == "" {
			continue
		}
		created, _ := repairKeyCreated(entry.key)
		run := &repairRun{r: r, sessionID: sessionID, key: entry.key, name: entry.claim.Reserved, created: created, revision: entry.revision, calls: calls}
		// Every claim's wait is read, so each count starts at this first read of it.
		if left := r.waitLeft(entry); left > longest {
			waiting, longest = run, left
		}
		runs = append(runs, run)
	}
	if waiting != nil {
		return waiting.failed(ErrRepairWaitNotRun, fmt.Errorf("the claim reserves a delete of %s that may land for %s more", waiting.name, longest))
	}
	if len(runs) == 0 {
		return SessionConsumerStart{}, false, nil
	}
	for _, run := range runs {
		if err := run.clear(ctx); err != nil {
			return run.failedWrite(err)
		}
	}
	info, past, err := calls.read(ctx)
	switch {
	case errors.Is(err, ErrSessionConsumerNotFound):
		start, err := calls.create(ctx)
		if err != nil {
			return runs[0].failed(ErrRepairConsumerCallFailed, err)
		}
		for _, run := range runs {
			run.markDone(ctx)
		}
		return start, true, nil
	case err != nil:
		return runs[0].failed(ErrRepairConsumerCallFailed, err)
	}
	var keyed *repairRun
	for _, run := range runs {
		if past && run.created == info.Created.UnixNano() {
			keyed = run
			continue
		}
		run.markDone(ctx)
	}
	if keyed == nil {
		return SessionConsumerStart{}, false, nil
	}
	return keyed.repair(ctx, true)
}

// waitLeft is how long this instance still waits before it acts over entry, a claim that is not
// done. For a claim of its own it is what is left of repairDeleteLands since a delete under it
// that brought no answer, and none where no such delete is in flight. For another holder's it is
// what is left of repairSendWindow, or of repairTakeover for a claim that holds a reservation,
// since this instance first read entry's revision; a read of another revision starts that count
// again.
func (r *consumerRepairs) waitLeft(entry repairEntry) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock.Now()
	if entry.claim.Holder == r.holder {
		sent, ok := r.unanswered[entry.key]
		if !ok {
			return 0
		}
		return repairDeleteLands - now.Sub(sent)
	}
	delete(r.unanswered, entry.key)
	seen, ok := r.seen[entry.key]
	if !ok || seen.revision != entry.revision {
		seen = seenClaim{revision: entry.revision, first: now}
		r.seen[entry.key] = seen
	}
	wait := repairSendWindow
	if entry.claim.Reserved != "" {
		wait = repairTakeover
	}
	return wait - now.Sub(seen.first)
}

// deleteUnanswered reports whether a delete this holder sent under the claim key brought no
// answer and has not been waited out.
func (r *consumerRepairs) deleteUnanswered(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.unanswered[key]
	return ok
}

// repairRun is one call's repair under one claim: the claim's key, the consumer it is keyed to by
// name and creation time, and the claim's revision this run last read or wrote.
type repairRun struct {
	r         *consumerRepairs
	sessionID string
	key       string
	name      string
	created   int64
	revision  uint64
	calls     consumerRepairCalls
}

// repair repairs the consumer under the claim, which this run holds at its revision. With reserve
// set it first reserves the delete; without, as after a takeover or a wait, it first reads the
// consumer and reserves only once that read finds it still to repair.
//
// After the reservation is confirmed it reads the consumer: gone, it creates the replacement, no
// delete of the claim being in flight; another consumer, or the claimed one no longer past the
// end, it marks the claim done and sends nothing. Still the claimed one past the end, it sends the
// delete only while less than repairSendWindow has passed since just before the reservation write
// was sent, the last step before the send, and past it sends nothing and reserves again. A delete
// the server answered, applied or refused, clears the reservation, and an applied one is followed
// at once by a read of the consumer; one that brought no answer keeps the reservation and ends the
// call, its wait counted from just before its send (waitLeft).
func (run *repairRun) repair(ctx context.Context, reserve bool) (SessionConsumerStart, bool, error) {
	clk := run.r.clock
	for {
		var reserved time.Time
		if reserve {
			reserved = clk.Now()
			if err := run.write(ctx, repairClaim{Holder: run.r.holder, Reserved: run.name}); err != nil {
				return run.failedWrite(err)
			}
		}
		info, past, err := run.calls.read(ctx)
		switch {
		case errors.Is(err, ErrSessionConsumerNotFound):
			return run.createReplacement(ctx)
		case err != nil:
			return run.failed(ErrRepairConsumerCallFailed, err)
		case info.Created.UnixNano() != run.created || !past:
			run.markDone(ctx)
			return SessionConsumerStart{}, false, nil
		case !reserve:
			reserve = true
			continue
		}
		if clk.Now().Sub(reserved) >= repairSendWindow {
			continue
		}
		sent := clk.Now()
		err = run.calls.delete(ctx)
		if errors.Is(err, errDeleteUnanswered) {
			run.r.mu.Lock()
			run.r.unanswered[run.key] = sent
			run.r.mu.Unlock()
			return run.failed(ErrRepairWaitNotRun, err)
		}
		if cleared := run.clear(ctx); cleared != nil {
			return run.failedWrite(cleared)
		}
		if err != nil {
			return run.failed(ErrRepairConsumerCallFailed, err)
		}
		reserve = false
	}
}

// createReplacement creates the session's consumer at the stream's first sequence and, once the
// server confirmed it, marks the claim done.
func (run *repairRun) createReplacement(ctx context.Context) (SessionConsumerStart, bool, error) {
	start, err := run.calls.create(ctx)
	if err != nil {
		return run.failed(ErrRepairConsumerCallFailed, err)
	}
	run.markDone(ctx)
	return start, true, nil
}

// markDone marks the claim done, which clears its reservation. The repair is over whatever the
// write answers, so a write that fails is logged and leaves a claim that a takeover or the
// bucket's age ends.
func (run *repairRun) markDone(ctx context.Context) {
	if err := run.write(ctx, repairClaim{Holder: run.r.holder, Done: true}); err != nil {
		run.r.logger.Warn("session consumer repair claim not marked done",
			slog.String("session_id", run.sessionID), slog.String("claim", run.key), slog.String("error", err.Error()))
		return
	}
	run.r.mu.Lock()
	defer run.r.mu.Unlock()
	delete(run.r.seen, run.key)
	delete(run.r.unanswered, run.key)
}

// clear writes the claim as this holder's with no reservation: the takeover of another holder's
// claim, or the clear of its own once no delete under it is in flight.
func (run *repairRun) clear(ctx context.Context) error {
	if err := run.write(ctx, repairClaim{Holder: run.r.holder}); err != nil {
		return err
	}
	run.r.mu.Lock()
	defer run.r.mu.Unlock()
	delete(run.r.seen, run.key)
	delete(run.r.unanswered, run.key)
	return nil
}

// write writes claim at the run's revision and takes the revision it answers.
func (run *repairRun) write(ctx context.Context, claim repairClaim) error {
	revision, err := run.r.store.write(ctx, run.key, claim, run.revision)
	if err != nil {
		return err
	}
	run.revision = revision
	return nil
}

// failedWrite is failed for a write of the claim: one another write landed before is
// ErrRepairClaimHeld, and one the grant refuses ErrRepairBucketUnwritable.
func (run *repairRun) failedWrite(err error) (SessionConsumerStart, bool, error) {
	switch {
	case errors.Is(err, errRepairConflict):
		return run.failed(ErrRepairClaimHeld, err)
	case errors.Is(err, ErrPublishDenied):
		return run.failed(ErrRepairBucketUnwritable, err)
	}
	return run.failed(ErrRepairStoreFailed, err)
}

// failed is the run's failure of cause, err under it.
func (run *repairRun) failed(cause, err error) (SessionConsumerStart, bool, error) {
	return SessionConsumerStart{}, false, &ConsumerRepairError{SessionID: run.sessionID, Claim: run.key, Cause: cause, Err: err}
}

// noteCreated records the creation time info answers as its consumer's, for a session consumer's
// name alone, so the counter consumers passedOverBy creates and deletes leave nothing.
func (r *consumerRepairs) noteCreated(info *jetstream.ConsumerInfo) {
	if !strings.HasPrefix(info.Name, sessionConsumerPrefix) && !strings.HasPrefix(info.Name, SessionConsumerNamePrefix) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.created[info.Name] = info.Created
}

// createdOf is the creation time last noted for consumer name, zero where none was.
func (r *consumerRepairs) createdOf(name string) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.created[name]
}

// forgetCreated drops the creation time noted for consumer name, once a delete of it landed.
func (r *consumerRepairs) forgetCreated(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.created, name)
}

// repairCalls are the consumer calls of the fixed mode's repair of consumer name of sessionID under
// its claim (consumerRepairs): the info read, with the past-end judgement atFloor makes against a
// stream read joined before it (pastStreamEnd); the delete by name, which leaves startSeq pending
// until a create at it is confirmed, reports the loss passedOver counted once the delete landed,
// and reads back one whose answer did not come (reportUnansweredDelete); and the create at
// startSeq, which create clamps to the stream's first sequence for a start past the end, or at the
// stream's first sequence where startSeq is 0, a restart that found the consumer missing with no
// start pending. Each goes through the consumer calls every restart makes, so their fault seams
// (SetInfoFault, SetDeleteSendFault, SetDeleteAnswerFault, SetCreateFault) fire on them.
func (s *SessionConsumers) repairCalls(sessionID, name string, filters []string, startSeq uint64, passedOver map[string]uint64) consumerRepairCalls {
	return consumerRepairCalls{
		read: func(ctx context.Context) (*jetstream.ConsumerInfo, bool, error) {
			stream := s.joinStreamRead()
			info, err := s.info(ctx, name)
			if err != nil {
				return nil, false, err
			}
			state, err := stream.wait(ctx)
			if err != nil {
				return nil, false, err
			}
			_, past, err := s.pastStreamEnd(ctx, state, ackFloor(info)+1)
			return info, past, err
		},
		delete: func(ctx context.Context) error {
			s.setPendingStart(name, startSeq)
			if err := s.delete(ctx, name); err != nil {
				if errors.Is(err, errDeleteUnanswered) {
					s.reportUnansweredDelete(ctx, sessionID, name, passedOver)
				}
				return err
			}
			s.reportNarrowed(sessionID, passedOver)
			return nil
		},
		create: func(ctx context.Context) (SessionConsumerStart, error) {
			seq := startSeq
			if seq == 0 {
				state, err := s.streamState(ctx)
				if err != nil {
					return SessionConsumerStart{}, err
				}
				seq = state.firstStart()
			}
			start, err := s.create(ctx, sessionID, name, filters, consumerStart{seq: seq})
			if err == nil {
				s.setPendingStart(name, 0)
			}
			return start, err
		},
	}
}

// logRepairFailed writes the line of a repair that ended failed (ConsumerRepairError), naming the
// session, the claim and the cause; the restart then ends on the error, and the relay's restart
// backoff reads again.
func (s *SessionConsumers) logRepairFailed(sessionID string, err error) {
	var failed *ConsumerRepairError
	if !errors.As(err, &failed) {
		return
	}
	s.logger.Warn("session consumer past the stream's end not repaired; the restart ends and reads again",
		slog.String("session_id", sessionID), slog.String("claim", failed.Claim),
		slog.String("cause", failed.Cause.Error()), slog.String("error", failed.Err.Error()))
}

// ensureCreated makes the read of a consumer Ensure created (warnEnsureUnderReservation) on a
// goroutine of its own, within repairConsumerCallBound on the client's own clock and apart from
// the registration's context, so the read changes nothing the registration does, its time and its
// budget included.
func (s *SessionConsumers) ensureCreated(ctx context.Context, sessionID string) {
	go func() {
		readCtx, cancel := clock.WithShownTimeout(s.client.ownClock(), context.WithoutCancel(ctx), repairConsumerCallBound)
		defer cancel()
		s.warnEnsureUnderReservation(readCtx, sessionID)
	}()
}

// warnEnsureUnderReservation is the read a registration's Ensure that created session sessionID's
// missing consumer makes of the session's claims: a claim that is not done and holds a reservation
// may have a delete in flight, which can remove the consumer just created. It logs one WARN line
// for each, naming the session, the claim and the case ensure_under_reservation. It is best
// effort: a missing bucket, a refusal or a timeout logs nothing and changes nothing.
func (s *SessionConsumers) warnEnsureUnderReservation(ctx context.Context, sessionID string) {
	entries, err := repairStore{client: s.client}.list(ctx, sessionID)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.claim.Done && entry.claim.Reserved != "" {
			s.logger.Warn("session consumer created while a repair claim of the session reserves a delete",
				slog.String("session_id", sessionID), slog.String("claim", entry.key), slog.String("case", "ensure_under_reservation"))
		}
	}
}

// WarnDeletedUnderClaim is the read a relay whose live pull of session sessionID's consumer,
// created at created, ended with the server's consumer-deleted answer makes of the session's
// claims, done ones included: the answer names no remover, so a claim keyed to another creation
// time is a delete that may have been meant for a predecessor. It logs one WARN line for each,
// naming the session, the claim, the consumer's creation time in Unix nanoseconds and the case
// deleted_under_claim. It is best effort: a missing bucket, a refusal or a timeout logs nothing
// and changes nothing.
func (s *SessionConsumers) WarnDeletedUnderClaim(ctx context.Context, sessionID string, created time.Time) {
	entries, err := repairStore{client: s.client}.list(ctx, sessionID)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if keyed, ok := repairKeyCreated(entry.key); ok && keyed == created.UnixNano() {
			continue
		}
		s.logger.Warn("session consumer deleted while a repair claim of another consumer of the session stands",
			slog.String("session_id", sessionID), slog.String("claim", entry.key),
			slog.Int64("consumer_created_ns", created.UnixNano()), slog.String("case", "deleted_under_claim"))
	}
}
