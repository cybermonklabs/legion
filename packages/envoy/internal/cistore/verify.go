package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

// Verify-before-announce (ENVOY_CI_VERIFY=on, WithVerify).
//
// A head's record cannot tell "no more checks" from "their webhooks never reached me": the listener
// answers GitHub 503 for a webhook it could not write, it misses every delivery made while it was
// down, and GitHub does not redeliver on its own. So with verify on, the summary loop does not
// publish a settlement the moment it holds the claim. It gives the claim's episode one verify
// request (verifyKey), written for the claim or found for its ID and generation (ask), and
// keeps that request's revision (verifyWait.requested). Dispatch's CI reconcile lists the requests
// (Writer.VerifyRequests), and for each one, after reading the request's revision, reads the head
// from GitHub whole, writes what it read into the record by the record's own rules, and then writes
// that revision as the record's VerifiedRev (Writer.MarkVerified). The loop publishes once the
// record shows a VerifiedRev at or past the episode's request, the record is still ready to settle
// on the merged runs, and its claim is still exactly the one it holds (ClaimStillHeld, the
// authorization point). A run GitHub held before the episode's request is then in the record,
// whichever listener or webhook lost it: Dispatch read the request's revision before it read
// GitHub, so an answer at or past it read GitHub after a request written after the episode's claim
// was taken, and anything that read brought that changed the record, but a run of the merge
// window's own, took the claim away.
//
// The merge window's own run (Check.MergeWindow, applyCheckRun) is the one change that leaves a
// waiting claim in place: the window posts it about the head's CI, never as part of it, and posts
// a new one each time its verdict on the head changes, faster than Dispatch may answer, so a run
// that took the claim away would hold such a head unsettled. The snapshot leaves it out, so it
// moves no Generation and the claim's request stands, and the settlement the answer publishes is
// built from the record as it then stands, which names the window's newest run. On a head already
// settled, a new run of the window settles the head again with no request (resettles): the CI runs
// the earlier answer verified have not changed, and that is the one settlement published with no
// answer of its own.
//
// An episode has that one request, however long Dispatch takes to answer it: the loop never writes
// it again, so no answer is left below a newer request of the same episode. The listener adds no
// GitHub reads by rewriting a waiting request; Dispatch keeps its own retries after failures and
// while check suites run. Within a surviving claim ID, Generation, never the snapshot, says the
// episode still stands: rearm moves it at the first change of the record but a merge window run
// while a claim of that generation is held. A record whose runs or statuses change and come back,
// even within one millisecond, carries the claim no more, though its snapshot and LastEventAt are
// what they were. A recreated record can repeat those fields and Generation, but gets a new claim ID.
//
// A claim that runs out keeps its request. A claim is taken on a record, by ClaimSettlement or by
// a takeover (TakeOverClaim), and waits on the bucket's request only where that request names the
// surviving claim's nonempty ID and generation (verifyRequest.ClaimID, verifyRequest.Generation).
// Refresh and takeover preserve that ID. A listener with verify on takes over a claim waiting for
// a GitHub read once the claim has run out its window (claimWindow), on a record still at the
// claim's generation and snapshot: a compare-and-swap that keeps its ID and Generation and writes a
// ClaimedAt of its own. That timestamp fences out the earlier holder (ClaimStillHeld), so only one
// listener publishes the episode. That covers a restarted listener, which holds no wait of its
// own, and another listener that finds the claim of one whose loop stalled. A wait whose claim ran
// out with no takeover takes the claim again itself and keeps its request (checkVerify).
// A new incarnation, a claim whose ID an older writer dropped, and a claim whose ID an older build
// minted without claimIDPrefix cannot adopt the old request. TakeOverClaim refuses a claim with no
// ID or an older build's (ownBasis); the summary loop reclaims such a claim once it is stale
// (settle, ReclaimSettlement), which clears the claim and moves Generation, and a later verify
// claim of the record (ClaimSettlement) gets a new ID and asks again. Strict ID equality
// also refuses an old wait if an answer drops the claim's ID. While an older writer keeps dropping
// IDs, waits may refuse answers and ask again until that writer upgrades.
//
// Revisions order everything, never clocks: within one stream of the bucket a KV revision only
// grows, an expired or deleted key never gets an old one back, and a revision read before the
// request is below it. A revision compares only with revisions of its own stream: a bucket deleted
// and created again numbers from 1 again, so an answer carries the identity of the stream it read
// its request in (VerifiedStream), and an answer of another stream answers nothing. An answer for
// an episode that has ended authorizes nothing: the record's next episode writes a new request,
// whose revision no earlier answer reaches. Two listeners asking for one head share a read: an
// answer at a newer request's revision is past every older one.
//
// A wait ends in one of the ways below, and until one comes the loop holds its claim: at each
// verifyTimeout it refreshes the claim and logs a WARN, and at each verifyTimeoutsPerError of them,
// ten minutes, an ERROR naming the head and how long it has waited. An answer that authorizes
// publishes; a publication the bus did not take keeps the claim, and the wait publishes again
// under it after authorizationRetry (authorize). An observation that changes the record, but a
// run of the merge window's own, takes the claim away, and the record's next claim, of a new
// episode, asks again. A record that overflowed under the claim never settles, since the overflow
// moves no snapshot: the wait is dropped and the claim let go (ReleaseClaim). A wait whose record
// is gone from the cache, expired or deleted, is dropped and publishes nothing. A wait whose claim
// has run out its life, or is within claimMargin of it (claimLive), as after a stall of the loop
// or a failed refresh, takes the claim again (refreshClaim) where the record still carries it as
// the wait last wrote it, and waits on with its request; it is dropped where another listener has
// taken the claim over, and the request stays for that listener (dropWait). A request the bucket
// no longer holds, which no answer reached, is one Dispatch deleted when it gave its read up: the
// loop gives the episode up (giveUp), logs one ERROR naming the head, lets the claim go and marks
// the record (VerifyStopped, VerifyStops, VerifyRetryAt). No listener claims the head again until
// the give-up's backoff runs out (verifyBackoffAfter: 5 minutes, doubled at each give-up of the
// same snapshot up to 30), a new observation moves its snapshot, or Dispatch clears the stop
// (Writer.ClearVerifyStop), and then a new episode asks again (verifyStopped). And a head
// whose last observation is the bucket's TTL old is given up for good, so its record expires.
// Dispatch backs off its own reads of a head it fails to read, doubling, and gives an episode up
// only for a failure no later read mends (cireconcile's verifyRetryAfter and
// permanentVerifyFailure).
//
// Dispatch also gives up an episode it will not answer, of a head that is no longer its pull
// request's head, without a delete that would reach the give-up's ERROR: it writes the give-up's
// own transition on the record (Writer.RetireVerify, stopEpisode), guarded on the request's
// episode and the claim ID it names, and deletes the request only once the stop has committed or
// the episode is found ended (Retirement).
// The waiting listener then finds its claim gone and drops its wait with no log, and the head is
// stopped as after its own give-up. A listener whose cache still holds the claim when it finds the
// request deleted gives the episode up, finds the record no longer carries its claim, and writes
// and logs nothing (giveUp). A stopped record carries its head no more (Writer.CarriesHead), so
// Dispatch reads the head again, and where the head is its pull request's head again, Dispatch
// clears the stop it read (Writer.ClearVerifyStop) and the head is claimed again at once.
const (
	// verifyKeyPrefix begins every verify request's key: verifyKeyPrefix, then the head's record
	// key. A record key always has four tokens (Key), so a request key has five, and no record of
	// an owner named "verify" is ever taken for one (isRequestKey, verifyRequestKeys).
	verifyKeyPrefix = "verify"
	// verifyRequestKeys is the watch filter of every verify request and of nothing else.
	verifyRequestKeys = verifyKeyPrefix + ".*.*.*.*"

	// verifyTimeout is how long the summary loop waits for an answer before it looks at its
	// request again: it refreshes its claim, logs a WARN, and reads whether the bucket still holds
	// the request (requestHeld). It never writes the request again: Dispatch answers a request at
	// the revision it listed, however long its read takes, and that answer counts. Two minutes is
	// many times what an answer takes while Dispatch serves (the reconcile lists the requests every
	// cireconcile.VerifyInterval, five seconds, and reads a head in a few requests), so a request
	// unanswered by then is worth a WARN.
	verifyTimeout = 2 * time.Minute
	// verifyTimeoutsPerError is how many verifyTimeouts a wait goes unanswered between two of its
	// ERROR lines: five, ten minutes, which is Dispatch's reconcile down or far behind. The loop
	// keeps the claim through each, so the head settles once Dispatch answers.
	verifyTimeoutsPerError = 5
	// verifyBackoff is how long no listener claims a head after the first give-up of its snapshot:
	// an episode is given up when Dispatch deleted its request unanswered, having given its read
	// up for a failure it judged no later read mends, so the head is asked again 5 minutes on, in
	// case that failure was mended after all. Each give-up costs the head one episode: a claim,
	// one request, Dispatch's read of it, a claim refresh and a WARN at each verifyTimeout it
	// waited, one ERROR and the stop.
	verifyBackoff = 5 * time.Minute
	// verifyBackoffMax is the longest backoff, reached at the fourth give-up in a row (5, 10, 20,
	// then 30 minutes): it bounds how long a head waits to be asked again once what made Dispatch
	// give its read up is mended, and holds a head Dispatch gives up at every read to about one
	// episode each half hour, until its last observation is the bucket's TTL old (stopVerify).
	verifyBackoffMax = 30 * time.Minute
	// verifyClaimWindow is how long a claim marked Verify lives before another replica may reclaim
	// it or take it over (claimWindow): two verifyTimeouts, so a holder that refreshes its claim at
	// each verifyTimeout keeps it while it lives, and one that died gives it up within four minutes.
	verifyClaimWindow = 2 * verifyTimeout
	// claimMargin is how much of its life a verify claim must have left for its answer to
	// authorize anything (claimLive): a publication that passed the authorization point
	// (ClaimStillHeld) is made well before any replica may reclaim the claim or take it over.
	// Thirty seconds is far longer than the read and the publish take, and far shorter than the
	// two minutes a live holder's claim always has left, since it refreshes the claim at every
	// verifyTimeout of its four-minute window.
	claimMargin = 30 * time.Second
	// authorizationRetry is how soon the summary loop looks again at a wait whose authorization
	// read or publication failed, with its claim still held: a NATS that did not answer one read
	// answers the next; a claim that runs out meanwhile is taken again or the wait ends
	// (checkVerify).
	authorizationRetry = time.Second
)

// verifyKey is the key of the verify request of one head.
func verifyKey(owner, repo, number, sha string) string {
	return verifyKeyPrefix + "." + Key(owner, repo, number, sha)
}

// claimWindow is how long claim lives before another replica may reclaim it or take it over: twice
// the debounce, as every claim always had, and verifyClaimWindow for a claim that waits for a
// GitHub read.
func claimWindow(claim *SettlementClaim, debounce time.Duration) time.Duration {
	window := 2 * debounce
	if claim.Verify {
		window = max(window, verifyClaimWindow)
	}
	return window
}

// claimLive reports whether claim, a claim waiting for a GitHub read, has more than claimMargin of
// its life (claimWindow) left at now.
func claimLive(claim *SettlementClaim, now int64, debounce time.Duration) bool {
	return claim != nil && claim.ClaimedAt+(claimWindow(claim, debounce)-claimMargin).Milliseconds() > now
}

// verifyStopped reports whether r's head is given up at now (giveUp, Writer.RetireVerify): the
// record still holds the snapshot given up (VerifyStopped, which the row keeps as stopped), no
// observation having changed it since, and the give-up's backoff has not run out (VerifyRetryAt),
// or the give-up is for good (VerifyRetryAt zero).
func verifyStopped(r cachedRecord, now int64) bool {
	return r.stopped && (r.VerifyRetryAt == 0 || now < r.VerifyRetryAt)
}

// verifyBackoffAfter is how long no listener claims a head after the stops-th give-up in a row of
// one snapshot: verifyBackoff, doubled at each give-up after the first, up to verifyBackoffMax.
func verifyBackoffAfter(stops int) time.Duration {
	backoff := verifyBackoff
	for i := 1; i < stops && backoff < verifyBackoffMax; i++ {
		backoff *= 2
	}
	return min(backoff, verifyBackoffMax)
}

// verifyRequest is the value of a verify request: the head to read, under the owner and name
// GitHub gives the repository, which is what the record is keyed by, and the settlement episode it
// asks for, the generation and ID of the claim it was written for. Only the surviving claim with
// that same nonempty ID and generation waits on it rather than writing another (ask). Kind names
// it, so a value read alone says what it is; an earlier listener decodes it as a record stored
// under another key than its own, and keeps none of it (decodeState).
type verifyRequest struct {
	Kind       string `json:"kind"`
	Owner      string `json:"owner"`
	Repo       string `json:"repo"`
	Number     string `json:"number"`
	SHA        string `json:"sha"`
	Generation uint64 `json:"generation"`
	ClaimID    string `json:"claim_id"`
}

// requestVerify writes the verify request of head for generation and claimID and answers the
// revision the write got. It is a put, never a compare-and-swap: every write gets a revision past
// every earlier one, which is all a request needs, and a request another listener wrote for the
// head is served by the same read. The put is sent under ctx (bus.KeyValue.PutWithin).
func (s *Store) requestVerify(ctx context.Context, head contracts.CIHead, generation uint64, claimID string) (uint64, error) {
	buf, err := json.Marshal(verifyRequest{Kind: verifyKeyPrefix, Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA, Generation: generation, ClaimID: claimID})
	if err != nil {
		return 0, err
	}
	kv := s.kv()
	key := verifyKey(head.Owner, head.Repo, head.Number, head.SHA)
	return kvCall(ctx, s.logger, s.nextRewatch(), func() (uint64, error) { return kv.PutWithin(ctx, key, buf) })
}

// dropRequest deletes the verify request of the record under key where the bucket still holds it
// at revision, the summary loop's own: a request written since is another listener's, or a later
// one, and stays, whoever stored it (bus.KeyValue.DeleteExact, the one strict delete at revision).
func (s *Store) dropRequest(key string, revision uint64) {
	ctx, cancel := s.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	kv := s.kv()
	_, err := kvCall(ctx, s.logger, s.nextRewatch(), func() (struct{}, error) {
		return struct{}{}, kv.DeleteExactWithin(ctx, verifyKeyPrefix+"."+key, revision)
	})
	if err != nil && !bus.IsCASConflict(err) && !errors.Is(err, nats.ErrKeyNotFound) {
		s.logger.Warn("checks verify request not deleted", slog.String("key", key), slog.Uint64("request", revision), slog.String("error", err.Error()))
	}
}

// leaderRequest reads the verify request of the record under key within ctx, as the stream's
// leader holds it (bus.KeyValue.GetFromLeader): a copy of the bucket behind the request's write
// could answer it gone. It answers nats.ErrKeyNotFound where the bucket holds no request: one
// Dispatch deleted, or one the bucket's MaxAge expired, is not held.
func (s *Store) leaderRequest(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	kv := s.kv()
	return kvCall(ctx, s.logger, s.nextRewatch(), func() (nats.KeyValueEntry, error) {
		return kv.GetFromLeader(ctx, verifyKeyPrefix+"."+key)
	})
}

// requestHeld reports whether the bucket still holds a verify request of the record under key, as
// the stream's leader answers (leaderRequest): the summary loop gives an episode up on a request
// gone. A request another listener wrote since is held too, and an answer to it reaches the older
// one; a request Dispatch deleted, or one the bucket's MaxAge expired, is not.
func (s *Store) requestHeld(key string) (bool, error) {
	read, cancel := s.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	_, err := s.leaderRequest(read, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	return err == nil, err
}

// episodeRequest is the revision of the verify request the bucket holds for the record under key,
// as the stream's leader answers (leaderRequest), where that request asks for the episode of
// generation and claimID, and zero where the bucket holds no matching readable request.
// Only a newly acquired claim may replace that value with its first request (ask).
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

// refreshClaim moves to now the claim of generation, hash and claimID that its holder last wrote at
// claimedAt (SettlementClaim.ClaimedAt), so no replica reclaims or takes over a claim whose holder
// is alive and still waiting for its answer (claimWindow), and so a holder takes its claim again
// once it has run out (checkVerify). It answers the ClaimedAt it wrote, and false when the record
// no longer carries that claim as the holder wrote it: none, another generation's, or one another
// listener took over (TakeOverClaim), whose ClaimedAt is that listener's own.
func (s *Store) refreshClaim(key string, generation uint64, hash, claimID string, claimedAt int64) (int64, bool, error) {
	state, refreshed, err := s.casState(key, func(state *State) (bool, error) {
		if !state.Claim.sameHolder(claimID, generation, claimedAt) || state.Claim.Hash != hash || state.Generation != generation {
			return false, nil
		}
		state.Claim.ClaimedAt = max(s.clock.Now().UnixMilli(), state.Claim.ClaimedAt+1)
		return true, nil
	})
	if err != nil || !refreshed {
		return 0, false, err
	}
	return state.Claim.ClaimedAt, true, nil
}

// stopVerify gives up, at now, the settlement episode of the claim of generation, hash and claimID
// that its holder last wrote at claimedAt: it lets the claim go and marks the record with the snapshot given
// up (VerifyStopped), how many episodes of that snapshot have been given up in a row
// (VerifyStops), and when its backoff runs out (VerifyRetryAt, verifyBackoffAfter), so no replica
// claims the head again before then unless an observation changes it (verifyStopped). Where the
// head's last observation is the store's TTL old at now, the give-up is for good (VerifyRetryAt
// zero): restarts would keep writing a record no one observes, which the bucket would otherwise
// have expired. The transition is stopEpisode's, which Dispatch's retirement of an episode
// (Writer.RetireVerify) writes too. It answers the record as written, and false when the record no
// longer carries that claim as the holder wrote it, as after another listener took it over
// (TakeOverClaim).
func (s *Store) stopVerify(key string, generation uint64, hash, claimID string, claimedAt, now int64) (State, bool, error) {
	return s.casState(key, func(state *State) (bool, error) {
		if !state.Claim.sameHolder(claimID, generation, claimedAt) || state.Claim.Hash != hash || state.Generation != generation {
			return false, nil
		}
		stopEpisode(state, s.ttl, now)
		return true, nil
	})
}

// stopEpisode is the give-up's transition of state at now, the one transition every stop of an
// episode writes (stopVerify, Writer.RetireVerify): it clears publishing, lets the claim go, moves
// Generation past the claim's episode (bumpGeneration), so no answer to its request authorizes
// anything and no holder of the claim refreshes it, and marks the record stopped.
// VerifyStopped is the snapshot the claim carries, as the listener that claimed it computed it,
// and never a hash of the record taken here: a listener holds a head stopped only while the
// record hashes to VerifyStopped (verifyStopped). Another release may compute a different
// snapshot. VerifyStops counts consecutive stops of that snapshot, and VerifyRetryAt is when
// its backoff runs out (verifyBackoffAfter), or zero where the head's last observation is ttl old
// at now, ttl being the bucket's (zero for none). Nothing else of the record changes. state
// carries a claim.
func stopEpisode(state *State, ttl time.Duration, now int64) {
	hash := state.Claim.Hash
	if !state.Claim.ownBasis() || !state.publishingMarked() {
		clearPublishing(state)
		bumpGeneration(state)
	}
	state.Claim = nil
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

// streamIdentity is the identity of the stream kv's bucket is held in: its creation time in Unix
// nanoseconds, which a bucket deleted and created again does not keep (kvwatch compares streams
// the same way).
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
// listing runs may be listed only by the next one.
func (w *Writer) VerifyRequests(ctx context.Context) ([]contracts.CIVerifyRequest, error) {
	ctx, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	return w.requests.list(ctx, w.store.kv())
}

// errStreamChanged is the refusal of a write whose verify request or stop was read in a stream the
// bucket is no longer held in (MarkVerified, RetireVerify, ClearVerifyStop).
var errStreamChanged = errors.New("cistore: the CI bucket was created again since the verify request or stop was read")

// IsStreamChanged reports whether a write was refused because the CI bucket's stream changed.
func IsStreamChanged(err error) bool {
	return errors.Is(err, errStreamChanged)
}

// checkStream reads the stream kv's bucket is held in, within ctx and RecordWait, and refuses it
// (errStreamChanged) where its identity (streamIdentity) is not stream, the one the caller read a
// verify request or a stop in (MarkVerified, RetireVerify, ClearVerifyStop). It answers the
// stream as it read it.
func (s *Store) checkStream(ctx context.Context, kv bus.KeyValue, stream int64) (bus.StreamState, error) {
	read, cancel := s.clock.WithTimeout(ctx, RecordWait)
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

// MarkVerified writes revision, read in the stream stream (VerifyRequests), as the VerifiedRev and
// VerifiedStream of head's record: the answer to the verify request the caller read at that
// revision, once it has read the head from GitHub whole and written what it read. revision is the
// caller's, read before its GitHub read, and stays the same through every compare-and-swap the
// write retries, whatever the request's key holds by then: a request written after the caller read
// it is past revision, and this answer does not reach it.
//
// It refuses (errStreamChanged) when the bucket is held in another stream than stream: the bucket
// was deleted and created again since the request was read, and revision is of the old numbering.
// Within one stream the record's VerifiedRev only grows; an answer of another stream than the one
// the record's VerifiedStream names replaces it whatever its revision, since the two do not
// compare, and the listener takes only an answer of the stream it reads (ClaimStillHeld). A record
// the bucket no longer holds is not made again for it. It answers whether the write changed the
// record.
func (w *Writer) MarkVerified(ctx context.Context, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	if _, err := w.store.checkStream(ctx, w.store.kv(), stream); err != nil {
		return false, err
	}
	return w.store.update(ctx, head.Owner, head.Repo, head.Number, head.SHA, "", func(st *State) bool {
		if len(st.Checks) == 0 && len(st.Suites) == 0 && len(st.Statuses) == 0 {
			// The bucket holds no record of the head (write hands a missing one over as its
			// identity alone), so no claim waits on this answer.
			return false
		}
		if st.VerifiedStream == stream && revision <= st.VerifiedRev {
			return false
		}
		st.VerifiedRev, st.VerifiedStream = revision, stream
		return true
	})
}

// VerifyComparison is the durable result of an Actions quiet comparison. Refusal does not
// authorize deletion or a successful exception log; an unchanged, already-recorded answer does.
type VerifyComparison int

const (
	VerifyComparisonRefused VerifyComparison = iota
	VerifyComparisonRecorded
	VerifyComparisonAnswered
)

// MarkVerifyComparison records only the request captured before a quiet comparison. Unlike
// MarkVerified's ordinary-read semantics, every CAS attempt requires the same nonempty claim ID
// and generation. A newer request revision is never substituted for request.Revision.
// An absent record stays absent. Only Recorded or Answered permits deleting that exact request.
func (w *Writer) MarkVerifyComparison(ctx context.Context, request contracts.CIVerifyRequest) (VerifyComparison, error) {
	ctx, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	kv := w.store.kv()
	if _, err := w.store.checkStream(ctx, kv, request.Stream); err != nil {
		return VerifyComparisonRefused, err
	}
	if request.ClaimID == "" || request.Revision == 0 {
		return VerifyComparisonRefused, nil
	}
	outcome := VerifyComparisonRefused
	head := request.Head
	_, _, changed, err := w.store.casRecord(ctx, kv, Key(head.Owner, head.Repo, head.Number, head.SHA), func(state *State, _ uint64) (bool, error) {
		outcome = VerifyComparisonRefused
		claim := state.Claim
		if claim == nil || !claim.Verify || state.SettledEmitted ||
			claim.ID != request.ClaimID ||
			claim.Generation != request.Episode || state.Generation != request.Episode {
			return false, nil
		}
		if state.VerifiedStream == request.Stream && state.VerifiedRev >= request.Revision {
			outcome = VerifyComparisonAnswered
			return false, nil
		}
		state.VerifiedRev, state.VerifiedStream = request.Revision, request.Stream
		return true, nil
	})
	if errors.Is(err, nats.ErrKeyNotFound) {
		return VerifyComparisonRefused, nil
	}
	if err != nil {
		return VerifyComparisonRefused, err
	}
	if changed {
		return VerifyComparisonRecorded, nil
	}
	return outcome, nil
}

// DoneVerifying deletes head's verify request if the bucket still holds it at revision, the one
// the caller answered or gave up. A request written since is a newer one, which the delete leaves
// for the next read, whoever stored it (bus.KeyValue.DeleteExact, the one strict delete at
// revision), and a request already gone is no error. A request it deleted, or found gone,
// leaves the process's watch of the requests at once (VerifyWatch.drop): one gone with no delete
// marker brings the watch nothing that would take it out. The delete is sent under ctx
// (bus.KeyValue.DeleteWithin).
func (w *Writer) DoneVerifying(ctx context.Context, head contracts.CIHead, revision uint64) error {
	kv := w.store.kv()
	key := verifyKey(head.Owner, head.Repo, head.Number, head.SHA)
	_, err := kvCall(ctx, w.store.logger, w.store.nextRewatch(), func() (struct{}, error) {
		return struct{}{}, kv.DeleteExactWithin(ctx, key, revision)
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
	// The stream's MaxAge is the bucket's TTL, read in the same read as its identity.
	stream, err := w.store.checkStream(ctx, kv, request.Stream)
	if err != nil {
		return RetirementRefused, 0, err
	}
	if request.ClaimID == "" {
		return RetirementRefused, 0, nil
	}
	now := w.store.clock.Now().UnixMilli()
	head := request.Head
	outcome := RetirementRefused
	_, revision, stopped, err := w.store.casRecord(ctx, kv, Key(head.Owner, head.Repo, head.Number, head.SHA), func(state *State, _ uint64) (bool, error) {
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

// retirementOf is what RetireVerify's guard finds of request's episode in state, the record one
// compare-and-swap attempt read: RetirementStopped where the stop may be written, and otherwise
// why not (Retirement). A settled record keeps its request whatever else it holds, as does an
// answered request. Otherwise a record whose Generation moved past the episode's, or that carries
// no claim, has ended the episode, so no claim waits on the request.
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

// stoppedAt reports whether st has an active stop, without hashing the record: another listener
// release may compute its snapshot differently. A claim, settlement or elapsed backoff ends the
// stopped report, even while the record keeps the stop's fields.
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
// snapshot. It writes one kv.Update at stop.Revision, with no retry onto a newer revision: any
// intervening write, including a record deleted and created again with the same stop fields,
// refuses the clear. The listener must claim again, ask and pass ClaimStillHeld before publishing;
// the clear authorizes nothing.
//
// It answers whether it cleared the stop. A stream mismatch returns an error IsStreamChanged
// recognizes. A missing record, record guard refusal or CAS conflict writes nothing and returns
// false with no error.
func (w *Writer) ClearVerifyStop(ctx context.Context, head contracts.CIHead, stop VerifyStop, stream int64) (bool, error) {
	kv := w.store.kv()
	if _, err := w.store.checkStream(ctx, kv, stream); err != nil {
		return false, err
	}
	if stop.Revision == 0 || stop.VerifyStopped == "" {
		return false, nil
	}
	key := Key(head.Owner, head.Repo, head.Number, head.SHA)
	read, cancel := context.WithTimeout(ctx, RecordWait)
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
	_, err = kv.Update(key, buf, stop.Revision)
	if errors.Is(err, nats.ErrKeyNotFound) || bus.IsCASConflict(err) {
		return false, nil
	}
	return err == nil, err
}

// verifyWait is a settlement the summary loop has claimed and asked Dispatch to verify: the claim's
// ID, generation and snapshot, which must still be the record's claim at the authorization point; the
// claim's ClaimedAt as this loop last wrote it, at its claim, its takeover (TakeOverClaim) or its
// last refresh (refreshClaim), which names this loop as the claim's holder, so a claim another
// listener took over is no longer this wait's; the revision of the episode's one request, written
// under the claim or found in the bucket for its episode (ask), which an answer must reach, zero
// until one is written or found; when its request was asked for or last tried, or its last
// unanswered timeout check ran, which the next timeout goes by; when the claim was taken, which
// says how long the head has waited; how many verifyTimeouts the request has gone unanswered
// (verifyTimeoutsPerError); and, after an authorization read, a publication or a claim taken
// again that failed, when it looks again (authorizationRetry), zero otherwise.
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
	fresh      bool // only ClaimSettlement, never takeover, may write a first request
	newClaim   bool // this loop acquired the new identity before any publication was possible
	bound      bool // this holder has observed a durable first-Payload receipt
	retryAt    int64
}

// waitFor is the wait for the claim state carries, which this loop took or took over at now
// (ClaimSettlement, TakeOverClaim): the claim's ID, generation, snapshot and ClaimedAt, with no
// request yet (ask).
func waitFor(state State, now int64) verifyWait {
	return verifyWait{generation: state.Generation, hash: state.Claim.Hash, claimID: state.Claim.ID, claimedAt: state.Claim.ClaimedAt, since: now}
}

// firstWaitFor is the initial wait after ClaimSettlement granted a new claim.
// A surviving mark belongs to an earlier publication and permits no first request.
func firstWaitFor(state State, now int64) verifyWait {
	wait := waitFor(state, now)
	wait.fresh = state.Ext == nil || state.Ext.Publishing == nil
	wait.newClaim = wait.fresh
	return wait
}

// due reports whether the summary loop has to look at the wait at now with nothing changed: its
// request is not written yet, a failed authorization is to be tried again, or the request has gone
// unanswered for verifyTimeout since the wait last looked at it.
func (w verifyWait) due(now int64) bool {
	return w.requested == 0 || now >= w.dueAt()
}

// dueAt is the millisecond the wait is next due with nothing changed.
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

// claimHeldFor reports whether r carries exactly the claim wait was asked for, unsettled, as the
// wait last wrote it (verifyWait.claimedAt).
func claimHeldFor(r cachedRecord, wait verifyWait) bool {
	return !r.SettledEmitted &&
		r.Generation == wait.generation &&
		r.Claim.sameHolder(wait.claimID, wait.generation, wait.claimedAt) &&
		r.Claim.Verify &&
		r.Claim.Hash == wait.hash &&
		r.Hash() == wait.hash
}

// ask adopts the original receipt's request, or a surviving request of this claim.
// Only a newly acquired claim may write its ordinary first request. An existing claim
// with neither request nor receipt has unknown publication history and stops its episode.
// A receipt's request and stream are authoritative even after DoneVerifying deletes the key.
func (z *summarizer) ask(logger *logging.Logger, key string, head contracts.CIHead, now int64, wait verifyWait) {
	ctx, cancel := z.store.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	state, held, err := z.store.claimStillHeld(ctx, key, wait.generation, wait.hash, wait.claimID, wait.claimedAt, 0, now, z.debounce)
	if err == nil && !held {
		z.dropWait(key, wait)
		return
	}
	var revision uint64
	var stream int64
	if err == nil {
		stream, err = streamIdentity(ctx, z.store.kv())
	}
	if err == nil && wait.stream != 0 && wait.stream != stream {
		z.giveUp(logger, key, cachedOf(state, 0), wait, now, "the original verify request's stream changed")
		return
	}
	if err == nil && state.Ext != nil && state.Ext.Publishing != nil && state.Ext.Publishing.Receipt != nil {
		receipt := state.Ext.Publishing.Receipt
		// The receipt names the original stream, not the stream of a replacement key.
		if err == nil {
			if !state.markCounts(wait.hash) || !receipt.complete() || receipt.Stream != stream ||
				state.VerifiedStream != stream || state.VerifiedRev < receipt.Request {
				z.giveUp(logger, key, cachedOf(state, 0), wait, now, errPublicationHistory.Error())
				return
			}
			revision, wait.stream, wait.bound = receipt.Request, receipt.Stream, true
		}
	} else if err == nil {
		wait.stream = stream
		revision, err = z.store.episodeRequest(ctx, key, wait.generation, wait.claimID)
		// An adopted, already-answered request cannot prove the first Payload: an older
		// writer may have dropped its extension. The original claimant still knows this
		// was its first request even when its Put reply was lost.
		if err == nil && revision != 0 && !wait.newClaim && state.VerifiedRev >= revision {
			z.giveUp(logger, key, cachedOf(state, 0), wait, now, errPublicationHistory.Error())
			return
		}
		if err == nil && revision == 0 {
			if !wait.fresh {
				z.giveUp(logger, key, cachedOf(state, 0), wait, now, "the existing claim has no original verify request or publication receipt")
				return
			}
			// A lost reply may leave a request that Dispatch already deleted. Read it again
			// on failure, but never turn that ambiguous first write into a second request.
			wait.fresh = false
			revision, err = z.store.requestVerify(ctx, head, wait.generation, wait.claimID)
			if err != nil {
				logger.Warn("checks verify request not written",
					slog.String("sha", head.SHA), slog.String("number", head.Number), slog.String("error", err.Error()))
			}
		}
		if err == nil {
			current, streamErr := streamIdentity(ctx, z.store.kv())
			err = streamErr
			if err == nil && current != wait.stream {
				z.giveUp(logger, key, cachedOf(state, 0), wait, now, "the verify request's stream changed while it was read or written")
				return
			}
		}
	}
	if err != nil {
		logger.Warn("checks verify request not read",
			slog.String("sha", head.SHA), slog.String("number", head.Number), slog.String("error", err.Error()))
		revision = 0
	}
	if revision != 0 {
		wait.fresh = false
	}
	wait.requested, wait.askedAt, wait.retryAt = revision, now, 0
	z.keepWait(key, wait)
}

// checkVerify looks at one wait at now. A wait whose claim the record no longer carries as the
// wait last wrote it is dropped: the answer to it authorizes nothing. Where the change that took
// the claim moved the record on, it files the record afresh, whose next claim, of a new episode,
// asks again; where another listener took the claim over (TakeOverClaim), that listener waits on
// the episode's request, which the drop leaves in the bucket (dropWait). A wait whose claim has run
// out its life, or is within claimMargin of it (claimLive), as across a stall of the loop or after
// a refresh that failed, takes its claim again (refreshClaim) while the record still carries it as
// the wait last wrote it: nothing has changed the record since the claim's request, so the wait
// keeps its request and its answer still counts. A take that fails is tried again after
// authorizationRetry, and one the record refuses, as after another listener's takeover, drops the
// wait. A wait whose request is not written yet asks for it (ask). A wait the cached row answers
// -- VerifiedRev at or past the episode's request, however long after it Dispatch answered, the
// record still ready on what the answer merged -- publishes (authorize); one the authorization
// point's fresh read refuses waits on as for no answer.
//
// A wait unanswered for verifyTimeout never writes its request again. It gives the episode up
// (giveUp) when the head's last observation is the bucket's TTL old, which is for good
// (stopVerify), and when the bucket no longer holds its request (requestHeld): Dispatch writes its
// answer before it deletes the request it answered, so a request gone is first taken as answered,
// on the authorization point's fresh read of the record (authorize), and the episode is given up
// only when that read finds no answer that authorizes, which is a request Dispatch deleted when it
// gave its read up, or once it had stopped the episode itself (Writer.RetireVerify), a stop the
// give-up then finds written. Otherwise the wait holds its claim: it refreshes the claim, unless
// it took the claim again in this look, logs a WARN, and at each verifyTimeoutsPerError timeouts
// an ERROR, and looks again a verifyTimeout on. A read of the request that fails is taken as the
// request held, and the next timeout reads it again.
func (z *summarizer) checkVerify(pub Publisher, logger *logging.Logger, key string, wait verifyWait, now int64) {
	st, cached := z.store.cached(key)
	if !cached || !claimHeldFor(st, wait) {
		z.dropWait(key, wait)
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
			z.dropWait(key, wait)
			return
		}
		wait.claimedAt, retaken = claimedAt, true
		z.keepWait(key, wait)
	}
	if wait.requested == 0 {
		z.ask(logger, key, st.CIHead, now, wait)
		return
	}
	if !st.ready {
		// The record overflowed under the claim, which moves no snapshot: it never settles, so
		// the claim is let go rather than asked about for ever.
		z.dropWait(key, wait)
		if _, err := z.store.ReleaseClaim(key, wait.generation, wait.claimID, wait.claimedAt); err != nil {
			logger.Warn("checks release failed", slog.String("error", err.Error()), slog.String("sha", st.SHA))
		}
		return
	}
	// A changed-key notification may be this wait's own publishing mark. It must not
	// shorten the retry floor; holder loss and overflow above still end the wait.
	if wait.retryAt != 0 && now < wait.retryAt {
		z.keepWait(key, wait)
		return
	}
	wait.retryAt = 0
	if st.VerifiedRev >= wait.requested {
		if z.authorize(pub, logger, key, st.SHA, wait, now) {
			return
		}
		// The mark may have committed before the final ownership fence refused.
		if current, held := z.waitOf(key); held && current.claimID == wait.claimID && current.generation == wait.generation {
			wait.bound = current.bound
		}
	}
	// No answer yet, or one the bucket refuses whatever the cache said (an answer of another stream
	// of the bucket, or a claim gone since the row): the wait goes on, and a change of the record
	// files it afresh.
	if now < wait.dueAt() {
		z.keepWait(key, wait)
		return
	}
	if ttl := z.store.ttl; ttl > 0 && now-st.LastEventAt >= ttl.Milliseconds() {
		z.giveUp(logger, key, st, wait, now, "the head's last observation is the bucket's TTL old")
		return
	}
	held := true
	var err error
	if wait.stream != 0 {
		read, cancel := z.store.clock.WithTimeout(context.Background(), RecordWait)
		stream, readErr := streamIdentity(read, z.store.kv())
		cancel()
		err = readErr
		if err == nil && stream != wait.stream {
			z.giveUp(logger, key, st, wait, now, "the original verify request's stream changed")
			return
		}
	}
	if err == nil {
		held, err = z.store.requestHeld(key)
	}
	if err != nil {
		logger.Warn("checks verify request not read",
			slog.String("sha", st.SHA), slog.Uint64("request", wait.requested), slog.String("error", err.Error()))
	} else if !held {
		if !z.authorize(pub, logger, key, st.SHA, wait, now) {
			z.giveUp(logger, key, st, wait, now, "Dispatch deleted the verify request unanswered")
		}
		return
	}
	wait.timeouts++
	fields := []slog.Attr{
		slog.String("owner", st.Owner),
		slog.String("repo", st.Repo),
		slog.String("number", st.Number),
		slog.String("sha", st.SHA),
		slog.Uint64("request", wait.requested),
		slog.Uint64("verified", st.VerifiedRev),
		slog.String("waited", (time.Duration(now-wait.since) * time.Millisecond).String()),
	}
	logger.Warn("checks verify request unanswered; the head is not announced until Dispatch answers", fields...)
	if wait.timeouts%verifyTimeoutsPerError == 0 {
		logger.Error("checks verify still unanswered; the listener keeps the head's claim until Dispatch answers", fields...)
	}
	if !retaken {
		claimedAt, refreshed, err := z.store.refreshClaim(key, wait.generation, wait.hash, wait.claimID, wait.claimedAt)
		if err != nil {
			logger.Warn("checks verify claim not refreshed", slog.String("sha", st.SHA), slog.String("error", err.Error()))
		} else if !refreshed {
			z.dropWait(key, wait)
			return
		} else {
			wait.claimedAt = claimedAt
		}
	}
	wait.askedAt = now
	z.keepWait(key, wait)
}

// authorize publishes wait's CAS-bound Payload after the fresh leader ownership fences
// and completed authorization (publish, markPublishing, ClaimStillHeld). It answers whether
// that ended this look at the wait. A stopped episode keeps giveUp's own retry or removal;
// a publication made, or one ended for good or overflowed, drops the wait (dropWait). A
// read of the record that failed, and a publication the bus did not take, keep the wait, due again
// after authorizationRetry with its claim held as this loop wrote it: the claim keeps its ID, so
// the holder publishes again under the same claim and the same EventID (settlementEventID). It
// answers false when the authorization point refused the settlement, and leaves the wait to its
// caller.
func (z *summarizer) authorize(pub Publisher, logger *logging.Logger, key, sha string, wait verifyWait, now int64) bool {
	switch z.publish(pub, logger, key, sha, wait.generation, wait.hash, wait.claimID, wait.claimedAt, wait.requested, now) {
	case publishEnded:
		z.dropWait(key, wait)
	case publishStopped:
		// giveUp already stored the retry or removed the wait.
	case publishUnread, publishFailed:
		if current, held := z.waitOf(key); held && current.claimID == wait.claimID && current.generation == wait.generation {
			wait.bound = current.bound
		}
		wait.retryAt = now + authorizationRetry.Milliseconds()
		z.keepWait(key, wait)
	default:
		return false
	}
	return true
}

// giveUp ends the settlement episode of wait for reason: Dispatch deleted its request unanswered,
// or the head's last observation is the bucket's TTL old. It lets the claim go and marks the record
// (stopVerify), where the record still carries the claim as this loop last wrote it, deletes the
// wait's request where the bucket still holds it and no claim can wait on it (dropWait), and logs
// one ERROR naming the head, why, how long it waited, how many episodes of the snapshot are given
// up in a row and when the next one asks. The head is claimed again once the backoff runs out, or
// at once when a new observation of it changes the record; a give-up at the TTL waits for that
// observation. A mark that did not land is tried again after authorizationRetry, with the claim
// held.
func (z *summarizer) giveUp(logger *logging.Logger, key string, st cachedRecord, wait verifyWait, now int64, reason string) {
	stopped, marked, err := z.store.stopVerify(key, wait.generation, wait.hash, wait.claimID, wait.claimedAt, now)
	if err != nil {
		logger.Warn("checks verify give-up not written", slog.String("sha", st.SHA), slog.String("error", err.Error()))
		wait.retryAt = now + authorizationRetry.Milliseconds()
		z.keepWait(key, wait)
		return
	}
	z.dropWait(key, wait)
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

// waitOf is key's wait, and whether the loop holds one.
func (z *summarizer) waitOf(key string) (verifyWait, bool) {
	z.mu.Lock()
	defer z.mu.Unlock()
	wait, ok := z.verifying[key]
	return wait, ok
}

// keepWait stores wait as key's wait.
func (z *summarizer) keepWait(key string, wait verifyWait) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.verifying[key] = wait
}

// dropWait forgets key's wait, unless a wait of another claim has taken its place, and deletes the
// wait's own request where the bucket still holds it at that revision (dropRequest), unless a claim
// can still wait on it: a request left behind would be read for nothing until its TTL. A claim can
// wait on it while the cached record carries a claim with the wait's ID and generation, unsettled
// and ready to settle: another listener took that claim over and can adopt its request (ask).
// A record gone, of another claim ID or generation, settled or never to settle drops the request:
// no claim can adopt it again, and the next claim's request replaces it in any case, since a head
// has one verify key.
func (z *summarizer) dropWait(key string, wait verifyWait) {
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
	if wait.stream != 0 {
		ctx, cancel := z.store.clock.WithTimeout(context.Background(), RecordWait)
		stream, err := streamIdentity(ctx, z.store.kv())
		cancel()
		if err != nil || stream != wait.stream {
			return
		}
	}
	z.store.dropRequest(key, wait.requested)
}
