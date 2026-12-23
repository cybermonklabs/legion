package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	verifyKeyPrefix   = "verify"
	verifyRequestKeys = verifyKeyPrefix + ".*.*.*.*"

	verifyTimeout          = 2 * time.Minute
	verifyTimeoutsPerError = 5
	verifyBackoff          = 5 * time.Minute
	verifyBackoffMax       = 30 * time.Minute
	verifyClaimWindow      = 2 * verifyTimeout
	claimMargin            = 30 * time.Second
	authorizationRetry     = time.Second
)

func verifyKey(owner, repo, number, sha string) string {
	return verifyKeyPrefix + "." + Key(owner, repo, number, sha)
}

func claimWindow(claim *SettlementClaim, debounce time.Duration) time.Duration {
	window := 2 * debounce
	if claim.Verify {
		window = max(window, verifyClaimWindow)
	}
	return window
}

func claimLive(claim *SettlementClaim, now int64, debounce time.Duration) bool {
	return claim != nil && claim.ClaimedAt+(claimWindow(claim, debounce)-claimMargin).Milliseconds() > now
}

func verifyStopped(r cachedRecord, now int64) bool {
	return r.stopped && (r.VerifyRetryAt == 0 || now < r.VerifyRetryAt)
}

func verifyBackoffAfter(stops int) time.Duration {
	backoff := verifyBackoff
	for i := 1; i < stops && backoff < verifyBackoffMax; i++ {
		backoff *= 2
	}
	return min(backoff, verifyBackoffMax)
}

type verifyRequest struct {
	Kind       string `json:"kind"`
	Owner      string `json:"owner"`
	Repo       string `json:"repo"`
	Number     string `json:"number"`
	SHA        string `json:"sha"`
	Generation uint64 `json:"generation"`
	ClaimID    string `json:"claim_id"`
}

func (s *Store) requestVerify(ctx context.Context, head contracts.CIHead, generation uint64, claimID string) (uint64, error) {
	buf, err := json.Marshal(verifyRequest{Kind: verifyKeyPrefix, Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA, Generation: generation, ClaimID: claimID})
	if err != nil {
		return 0, err
	}
	kv := s.kv()
	key := verifyKey(head.Owner, head.Repo, head.Number, head.SHA)
	return kvCall(ctx, s.logger, s.nextRewatch(), func() (uint64, error) { return kv.PutWithin(ctx, key, buf) })
}

func (s *Store) dropRequest(ctx context.Context, key string, revision uint64) {
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	kv := s.kv()
	_, err := kvCall(ctx, s.logger, s.nextRewatch(), func() (struct{}, error) {
		return struct{}{}, kv.DeleteWithin(ctx, verifyKeyPrefix+"."+key, jetstream.LastRevision(revision))
	})
	if err != nil && !bus.IsCASConflict(err) && !errors.Is(err, nats.ErrKeyNotFound) {
		s.logger.Warn("checks verify request not deleted", slog.String("key", key), slog.Uint64("request", revision), slog.String("error", err.Error()))
	}
}

func (s *Store) leaderRequest(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	kv := s.kv()
	return kvCall(ctx, s.logger, s.nextRewatch(), func() (nats.KeyValueEntry, error) {
		return kv.GetFromLeader(ctx, verifyKeyPrefix+"."+key)
	})
}

func (s *Store) requestHeld(key string) (bool, error) {
	read, cancel := s.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	_, err := s.leaderRequest(read, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) episodeRequest(ctx context.Context, key string, generation uint64, claimID string) (uint64, error) {
	entry, err := s.leaderRequest(ctx, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var request verifyRequest
	if json.Unmarshal(entry.Value(), &request) != nil || request.Kind != verifyKeyPrefix ||
		request.Generation != generation || claimID == "" || request.ClaimID != claimID {
		return 0, nil
	}
	return entry.Revision(), nil
}

func (s *Store) refreshClaim(key string, generation uint64, hash, claimID string, claimedAt int64) (int64, bool, error) {
	state, refreshed, err := s.casState(key, func(state *State) (bool, error) {
		if !state.Claim.sameHolder(claimID, generation, claimedAt) || state.Claim.Hash != hash || state.Generation != generation {
			return false, nil
		}
		state.Claim.ClaimedAt = s.clock.Now().UnixMilli()
		return true, nil
	})
	if err != nil || !refreshed {
		return 0, false, err
	}
	return state.Claim.ClaimedAt, true, nil
}

func (s *Store) stopVerify(key string, generation uint64, hash, claimID string, claimedAt, now int64) (State, bool, error) {
	return s.casState(key, func(state *State) (bool, error) {
		if !state.Claim.sameHolder(claimID, generation, claimedAt) || state.Claim.Hash != hash || state.Generation != generation {
			return false, nil
		}
		stopEpisode(state, s.ttl, now)
		return true, nil
	})
}

func stopEpisode(state *State, ttl time.Duration, now int64) {
	hash := state.Claim.Hash
	state.Claim = nil
	bumpGeneration(state)
	if state.VerifyStopped == hash {
		state.VerifyStops++
	} else {
		state.VerifyStopped, state.VerifyStops = hash, 1
	}
	state.VerifyRetryAt = 0
	if ttl <= 0 || now-state.LastEventAt < ttl.Milliseconds() {
		state.VerifyRetryAt = now + verifyBackoffAfter(state.VerifyStops).Milliseconds()
	}
}

func streamIdentity(ctx context.Context, kv bus.KeyValue) (int64, error) {
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		return 0, err
	}
	return state.Created.UnixNano(), nil
}

// VerifyRequests lists every verify request the bucket holds, oldest first, each with the revision
// it holds it at, the episode it asks for, and the identity of the stream it was read in: what an
// answer to it carries (MarkVerified). It lists them from the process's one watch of them
// (VerifyWatch), which the first listing makes and every later one reads, within ctx and
// RecordWait on the writer's clock. A listing waits, within both, for any read of the bucket whole
// under way to follow it: the watch's first read, or one a repair or a re-read began. If the listing
// cannot read a copy that follows the stream within those bounds, it returns an error, not a
// partial list. The watch follows the bucket a moment behind its writes, so a request written as a
// listing runs may be listed only by the next one. A request listed may be written again or
// deleted before the caller answers it, which VerifyRequest then says.
func (w *Writer) VerifyRequests(ctx context.Context) ([]contracts.CIVerifyRequest, error) {
	ctx, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	return w.requests.list(ctx, w.store.kv())
}

// VerifyRequest answers head's verify request as the process's watch of the requests holds it now
// (VerifyWatch), with no wait and no NATS call: the newest request of the head the watch has had
// delivered, at the revision the bucket holds it at, with the episode it asks for and the identity
// of the stream it was read in, as VerifyRequests lists it. A caller looks the head up just before
// its GitHub read of it and answers what this answers, so its answer reaches every request the
// listener wrote before that read began, one written since the listing among them.
//
// held is false where the watch holds no request of the head: one deleted since the listing,
// answered by another process or withdrawn by the listener, or one the bucket stored longer ago
// than its stream's MaxAge. err is not nil, and the answer says nothing, where the watch does not
// follow its bucket now: no listing has made it, End has ended it, or a read of the bucket whole is
// under way; the caller then holds no better answer than the request it listed.
func (w *Writer) VerifyRequest(head contracts.CIHead) (request contracts.CIVerifyRequest, held bool, err error) {
	return w.requests.held(verifyKey(head.Owner, head.Repo, head.Number, head.SHA))
}

var errStreamChanged = errors.New("cistore: the CI bucket was created again since the verify request or stop was read")

// IsStreamChanged reports whether a write was refused because the CI bucket's stream changed.
func IsStreamChanged(err error) bool {
	return errors.Is(err, errStreamChanged)
}

func (w *Writer) checkStream(ctx context.Context, kv bus.KeyValue, stream int64) (bus.StreamState, error) {
	read, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	state, err := kv.ReadStreamState(read)
	if err != nil {
		return bus.StreamState{}, err
	}
	if state.Created.UnixNano() != stream {
		return bus.StreamState{}, errStreamChanged
	}
	return state, nil
}

// MarkVerified writes revision, read in the stream stream (VerifyRequests, VerifyRequest), as the
// VerifiedRev and VerifiedStream of head's record: the answer to the verify request the caller held
// at that revision, once it has read the head from GitHub whole and written what it read. revision
// is the caller's, read before its GitHub read began, and stays the same through every
// compare-and-swap the write retries, whatever the request's key holds by then: a request written
// after the caller read it is past revision, and this answer does not reach it.
//
// It refuses (errStreamChanged) when the bucket is held in another stream than stream: the bucket
// was deleted and created again since the request was read, and revision is of the old numbering.
// Within one stream the record's VerifiedRev only grows; an answer of another stream than the one
// the record's VerifiedStream names replaces it whatever its revision, since the two do not
// compare, and the listener takes only an answer of the stream it reads (ClaimStillHeld). A record
// the bucket no longer holds is not made again for it. It answers whether the write changed the
// record.
func (w *Writer) MarkVerified(ctx context.Context, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	if _, err := w.checkStream(ctx, w.store.kv(), stream); err != nil {
		return false, err
	}
	return w.store.update(ctx, head.Owner, head.Repo, head.Number, head.SHA, "", func(st *State) bool {
		if len(st.Checks) == 0 && len(st.Suites) == 0 && len(st.Statuses) == 0 {
			return false
		}
		if st.VerifiedStream == stream && revision <= st.VerifiedRev {
			return false
		}
		st.VerifiedRev, st.VerifiedStream = revision, stream
		return true
	})
}

func (w *Writer) casHead(ctx context.Context, kv bus.KeyValue, head contracts.CIHead, apply func(st *State) (bool, error)) (State, uint64, bool, error) {
	update := func(key string, value []byte, last uint64) (uint64, error) {
		write, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
		defer cancel()
		return kv.UpdateWithin(write, key, value, last)
	}
	return w.store.casRecord(ctx, kv, Key(head.Owner, head.Repo, head.Number, head.SHA), update, apply)
}

// DoneVerifying deletes head's verify request if the bucket still holds it at revision, the one
// the caller answered or gave up. A request written since is a newer one, which the delete leaves
// for the next read, and a request already gone is no error. A request it deleted, or found gone,
// leaves the process's watch of the requests at once (VerifyWatch.drop): one gone with no delete
// marker brings the watch nothing that would take it out. The delete is sent under ctx
// (bus.KeyValue.DeleteWithin), within RecordWait on the writer's clock, as casHead's writes are and
// for the same reason: Dispatch's verify loop deletes holding its ci-verify lease.
func (w *Writer) DoneVerifying(ctx context.Context, head contracts.CIHead, revision uint64) error {
	ctx, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	kv := w.store.kv()
	key := verifyKey(head.Owner, head.Repo, head.Number, head.SHA)
	_, err := kvCall(ctx, w.store.logger, w.store.nextRewatch(), func() (struct{}, error) {
		return struct{}{}, kv.DeleteWithin(ctx, key, jetstream.LastRevision(revision))
	})
	if err != nil && !bus.IsCASConflict(err) && !errors.Is(err, nats.ErrKeyNotFound) {
		return err
	}
	w.requests.drop(key, revision)
	return nil
}

// Retirement is what RetireVerify did with the settlement episode of one verify request, and so
// what its caller does with the request next: it deletes the request (DoneVerifying) after
// RetirementStopped or RetirementEnded, and keeps holding it, deleting nothing, after
// RetirementAnswered or RetirementRefused. The zero Retirement is RetirementRefused, so an outcome
// nothing set deletes nothing.
type Retirement int

const (
	// RetirementRefused is an episode the request may not stop: the request names no claim ID, the
	// record's claim carries another, or is no verify claim, or is of another generation than the
	// request's episode, or the record is settled. RetireVerify wrote nothing.
	RetirementRefused Retirement = iota
	// RetirementStopped is a stop that committed: the episode is given up as the listener's own
	// give-up gives it up (stopEpisode), and RetireVerify answers the revision the stop got.
	RetirementStopped
	// RetirementEnded is an episode that had ended already: the bucket holds no record of the head,
	// or the record carries no claim, or its Generation has moved past the episode's. No claim
	// waits on the request any more. RetireVerify wrote nothing.
	RetirementEnded
	// RetirementAnswered is a record that holds an answer of the request already (VerifiedRev at or
	// past its revision, in its stream): the listener waiting on it publishes on that answer.
	// RetireVerify wrote nothing.
	RetirementAnswered
)

// RetireVerify stops the settlement episode of request without answering it or deleting it.
// Dispatch uses this when the request's head is no longer its pull request's head. An ordinary
// answer could authorize publication; deleting an unanswered request without a stop would reach
// the listener's give-up ERROR instead. The stop removes the claim, so the listener drops its wait.
//
// It first refuses a stream mismatch (errStreamChanged), as MarkVerified does, and reads the
// bucket's TTL in that same stream read. A request with no ClaimID keeps its hold, so listeners
// that mint no claim ID retain their existing behavior.
//
// Each compare-and-swap attempt requires an unsettled record with a verify claim, both at
// request.Episode, with no answer at or past request.Revision in request.Stream. The claim's ID
// must equal request.ClaimID: deleting and recreating a record may repeat its generation, but not
// its claim ID. Refresh and takeover preserve the ID, so neither prevents retirement.
//
// The effect is stopVerify's transition (stopEpisode), using the stored Claim.Hash, never a
// rehash of the record. It answers a Retirement and the committed stop's KV revision, zero for
// every other outcome. The caller may delete request only after RetirementStopped or
// RetirementEnded. An answered or refused request, or an error, keeps its hold.
func (w *Writer) RetireVerify(ctx context.Context, request contracts.CIVerifyRequest) (Retirement, uint64, error) {
	kv := w.store.kv()
	stream, err := w.checkStream(ctx, kv, request.Stream)
	if err != nil {
		return RetirementRefused, 0, err
	}
	if request.ClaimID == "" {
		return RetirementRefused, 0, nil
	}
	now := w.store.clock.Now().UnixMilli()
	outcome := RetirementRefused
	_, revision, stopped, err := w.casHead(ctx, kv, request.Head, func(state *State) (bool, error) {
		outcome = retirementOf(*state, request)
		if outcome != RetirementStopped {
			return false, nil
		}
		stopEpisode(state, stream.MaxAge, now)
		return true, nil
	})
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return RetirementEnded, 0, nil
	case err != nil:
		return RetirementRefused, 0, err
	case !stopped:
		return outcome, 0, nil
	}
	return RetirementStopped, revision, nil
}

func retirementOf(state State, request contracts.CIVerifyRequest) Retirement {
	claim := state.Claim
	switch {
	case state.SettledEmitted:
		return RetirementRefused
	case state.VerifiedStream == request.Stream && state.VerifiedRev >= request.Revision:
		return RetirementAnswered
	case state.Generation > request.Episode, claim == nil:
		return RetirementEnded
	case !claim.Verify, claim.Generation != request.Episode, state.Generation != request.Episode,
		claim.ID != request.ClaimID:
		return RetirementRefused
	}
	return RetirementStopped
}

// VerifyStop is a record's stop from CarriesHead's leader read: its KV Revision, Generation,
// VerifyStopped, VerifyStops and VerifyRetryAt. ClearVerifyStop requires that exact revision and
// all four stop fields, so any intervening write, including a delete and recreation that repeats
// the stop fields, refuses the clear. Every stop moves Generation (stopEpisode); a clear does not.
type VerifyStop struct {
	Revision      uint64
	Generation    uint64
	VerifyStopped string
	VerifyStops   int
	VerifyRetryAt int64
}

func stopOf(st State, revision uint64) VerifyStop {
	return VerifyStop{Revision: revision, Generation: st.Generation, VerifyStopped: st.VerifyStopped, VerifyStops: st.VerifyStops, VerifyRetryAt: st.VerifyRetryAt}
}

func stoppedAt(st State, now int64) bool {
	return st.VerifyStopped != "" && st.Claim == nil && !st.SettledEmitted &&
		(st.VerifyRetryAt == 0 || now < st.VerifyRetryAt)
}

// ClearVerifyStop clears the stop read by CarriesHead after the caller has established that head
// is its pull request's head again. It first refuses a stream mismatch (errStreamChanged), then a
// zero stop.Revision or empty VerifyStopped. It reads the record from the leader with RecordWait
// and requires stop.Revision, no claim, no settlement, and Generation and all three Verify fields
// equal to stop.
//
// A clear empties only the three Verify fields, not Generation, LastEventAt, Schema or the
// snapshot. It writes one bus.KeyValue.UpdateWithin at stop.Revision, under the same RecordWait
// as its read and with no retry onto a newer revision: any intervening write, including a record
// deleted and created again with the same stop fields, refuses the clear. The listener must claim
// again, ask and pass ClaimStillHeld before publishing; the clear authorizes nothing.
//
// It answers whether it cleared the stop. A stream mismatch returns an error IsStreamChanged
// recognizes. A missing record, record guard refusal or CAS conflict writes nothing and returns
// false with no error.
func (w *Writer) ClearVerifyStop(ctx context.Context, head contracts.CIHead, stop VerifyStop, stream int64) (bool, error) {
	kv := w.store.kv()
	if _, err := w.checkStream(ctx, kv, stream); err != nil {
		return false, err
	}
	if stop.Revision == 0 || stop.VerifyStopped == "" {
		return false, nil
	}
	key := Key(head.Owner, head.Repo, head.Number, head.SHA)
	read, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	entry, err := kv.GetFromLeader(read, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if entry.Revision() != stop.Revision {
		return false, nil
	}
	var state State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		return false, err
	}
	if state.Claim != nil || state.SettledEmitted || stopOf(state, entry.Revision()) != stop {
		return false, nil
	}
	state.VerifyStopped, state.VerifyStops, state.VerifyRetryAt = "", 0, 0
	buf, err := json.Marshal(&state)
	if err != nil {
		return false, err
	}
	_, err = kv.UpdateWithin(read, key, buf, stop.Revision)
	if errors.Is(err, nats.ErrKeyNotFound) || bus.IsCASConflict(err) {
		return false, nil
	}
	return err == nil, err
}

type verifyWait struct {
	generation uint64
	hash       string
	claimID    string
	claimedAt  int64
	requested  uint64
	stream     int64
	askedAt    int64
	since      int64
	timeouts   int
	heldAt     int64
	retryAt    int64
}

func waitFor(state State, now int64) verifyWait {
	return verifyWait{generation: state.Generation, hash: state.Claim.Hash, claimID: state.Claim.ID, claimedAt: state.Claim.ClaimedAt, since: now, heldAt: state.VerifyHeldAt}
}

func (w verifyWait) due(now int64) bool {
	return w.requested == 0 || now >= w.dueAt()
}

func (w verifyWait) dueAt() int64 {
	if w.requested == 0 {
		return w.askedAt + 1
	}
	at := w.askedAt + verifyTimeout.Milliseconds()
	if w.retryAt != 0 && w.retryAt < at {
		at = w.retryAt
	}
	return at
}

func claimHeldFor(r cachedRecord, wait verifyWait) bool {
	return !r.SettledEmitted &&
		r.Generation == wait.generation &&
		r.Claim.sameHolder(wait.claimID, wait.generation, wait.claimedAt) &&
		r.Claim.Hash == wait.hash &&
		r.Hash() == wait.hash
}

func (z *summarizer) ask(ctx context.Context, logger *logging.Logger, key string, head contracts.CIHead, now int64, wait verifyWait) {
	stream := z.waitStream(ctx, logger, head)
	ctx, cancel := z.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	revision, err := z.store.episodeRequest(ctx, key, wait.generation, wait.claimID)
	if err != nil {
		logger.Warn("checks verify request not read",
			slog.String("sha", head.SHA), slog.String("number", head.Number), slog.String("error", err.Error()))
	} else if revision == 0 {
		revision, err = z.store.requestVerify(ctx, head, wait.generation, wait.claimID)
		if err != nil {
			logger.Warn("checks verify request not written",
				slog.String("sha", head.SHA), slog.String("number", head.Number), slog.String("error", err.Error()))
			revision = 0
		}
	}
	if revision == 0 {
		stream = 0
	}
	wait.requested, wait.stream, wait.askedAt, wait.retryAt = revision, stream, now, 0
	z.keepWait(key, wait)
}

func (z *summarizer) checkVerify(ctx context.Context, pub Publisher, logger *logging.Logger, key string, wait verifyWait, now int64) {
	st, cached := z.store.cached(key)
	if !cached || !claimHeldFor(st, wait) {
		z.dropWait(ctx, key, wait)
		return
	}
	retaken := false
	if !claimLive(st.Claim, now, z.debounce) {
		claimedAt, refreshed, err := z.store.refreshClaim(key, wait.generation, wait.hash, wait.claimID, wait.claimedAt)
		if err != nil {
			logger.Warn("checks verify claim not refreshed", slog.String("sha", st.SHA), slog.String("error", err.Error()))
			wait.retryAt = now + authorizationRetry.Milliseconds()
			z.keepWait(key, wait)
			return
		}
		if !refreshed {
			z.dropWait(ctx, key, wait)
			return
		}
		wait.claimedAt, retaken = claimedAt, true
	}
	if wait.requested == 0 {
		z.ask(ctx, logger, key, st.CIHead, now, wait)
		return
	}
	if !st.ready {
		z.dropWait(ctx, key, wait)
		if _, err := z.store.ReleaseClaim(key, wait.generation, wait.claimID, wait.claimedAt); err != nil {
			logger.Warn("checks release failed", slog.String("error", err.Error()), slog.String("sha", st.SHA))
		}
		return
	}
	wait.retryAt = 0
	if st.VerifiedRev >= wait.requested && z.authorize(ctx, pub, logger, key, st.SHA, wait, now) {
		return
	}
	if now < wait.dueAt() {
		z.keepWait(key, wait)
		return
	}
	if ttl := z.store.ttl; ttl > 0 && now-st.LastEventAt >= ttl.Milliseconds() {
		z.giveUp(ctx, logger, key, st, wait, now, "the head's last observation is the bucket's TTL old")
		return
	}
	held, err := z.store.requestHeld(key)
	if err != nil {
		logger.Warn("checks verify request not read",
			slog.String("sha", st.SHA), slog.Uint64("request", wait.requested), slog.String("error", err.Error()))
	} else if !held {
		if !z.authorize(ctx, pub, logger, key, st.SHA, wait, now) {
			z.giveUp(ctx, logger, key, st, wait, now, "Dispatch deleted the verify request unanswered")
		}
		return
	}
	fields := []slog.Attr{
		slog.String("owner", st.Owner),
		slog.String("repo", st.Repo),
		slog.String("number", st.Number),
		slog.String("sha", st.SHA),
		slog.Uint64("request", wait.requested),
		slog.Uint64("verified", st.VerifiedRev),
		slog.String("waited", (time.Duration(now-wait.since) * time.Millisecond).String()),
	}
	if wait.stream == 0 {
		wait.stream = z.waitStream(ctx, logger, st.CIHead)
	}
	if st.VerifyHeldStream == wait.stream && st.VerifyHeldRev >= wait.requested && st.VerifyHeldAt != wait.heldAt {
		wait.heldAt, wait.timeouts = st.VerifyHeldAt, 0
		logger.Info("checks verify request held; Dispatch read that GitHub still runs a check suite of the head",
			append(fields, slog.String("held_at", time.UnixMilli(st.VerifyHeldAt).UTC().Format(time.RFC3339Nano)))...)
	} else {
		wait.timeouts++
		logger.Warn("checks verify request unanswered; the head is not announced until Dispatch answers", fields...)
		if wait.timeouts%verifyTimeoutsPerError == 0 {
			logger.Error("checks verify still unanswered; the listener keeps the head's claim until Dispatch answers", fields...)
		}
	}
	if !retaken {
		claimedAt, refreshed, err := z.store.refreshClaim(key, wait.generation, wait.hash, wait.claimID, wait.claimedAt)
		if err != nil {
			logger.Warn("checks verify claim not refreshed", slog.String("sha", st.SHA), slog.String("error", err.Error()))
		} else if !refreshed {
			z.dropWait(ctx, key, wait)
			return
		} else {
			wait.claimedAt = claimedAt
		}
	}
	wait.askedAt = now
	z.keepWait(key, wait)
}

func (z *summarizer) authorize(ctx context.Context, pub Publisher, logger *logging.Logger, key, sha string, wait verifyWait, now int64) bool {
	switch z.publish(pub, logger, key, sha, wait.generation, wait.hash, wait.claimedAt, wait.requested, now) {
	case publishEnded:
		z.dropWait(ctx, key, wait)
	case publishUnread:
		wait.retryAt = now + authorizationRetry.Milliseconds()
		z.keepWait(key, wait)
	default:
		return false
	}
	return true
}

func (z *summarizer) giveUp(ctx context.Context, logger *logging.Logger, key string, st cachedRecord, wait verifyWait, now int64, reason string) {
	stopped, marked, err := z.store.stopVerify(key, wait.generation, wait.hash, wait.claimID, wait.claimedAt, now)
	if err != nil {
		logger.Warn("checks verify give-up not written", slog.String("sha", st.SHA), slog.String("error", err.Error()))
		wait.retryAt = now + authorizationRetry.Milliseconds()
		z.keepWait(key, wait)
		return
	}
	z.dropWait(ctx, key, wait)
	if !marked {
		return
	}
	next := "at its next observation"
	if stopped.VerifyRetryAt != 0 {
		next = "in " + (time.Duration(stopped.VerifyRetryAt-now) * time.Millisecond).String() + " or at its next observation"
	}
	logger.Error("checks verify gave up; the head is not announced until Dispatch answers a later episode",
		slog.String("owner", st.Owner),
		slog.String("repo", st.Repo),
		slog.String("number", st.Number),
		slog.String("sha", st.SHA),
		slog.String("reason", reason),
		slog.Uint64("request", wait.requested),
		slog.Uint64("verified", st.VerifiedRev),
		slog.String("waited", (time.Duration(now-wait.since)*time.Millisecond).String()),
		slog.Int("given_up", stopped.VerifyStops),
		slog.String("next_episode", next))
}

func (z *summarizer) waitOf(key string) (verifyWait, bool) {
	z.mu.Lock()
	defer z.mu.Unlock()
	wait, ok := z.verifying[key]
	return wait, ok
}

func (z *summarizer) keepWait(key string, wait verifyWait) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.verifying[key] = wait
}

func (z *summarizer) dropWait(ctx context.Context, key string, wait verifyWait) {
	z.mu.Lock()
	if current, held := z.verifying[key]; held && current.claimID == wait.claimID && current.generation == wait.generation && current.hash == wait.hash {
		delete(z.verifying, key)
	}
	z.mu.Unlock()
	if wait.requested == 0 {
		return
	}
	if st, cached := z.store.cached(key); cached && st.Claim != nil && st.Claim.ID == wait.claimID && st.Generation == wait.generation && !st.SettledEmitted && st.ready {
		return
	}
	z.store.dropRequest(ctx, key, wait.requested)
}
