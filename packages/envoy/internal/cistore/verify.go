package cistore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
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
	rewatched, kv := s.currentHandle()
	key := verifyKey(head.Owner, head.Repo, head.Number, head.SHA)
	return kvCall(ctx, s.logger, rewatched, func() (uint64, error) { return kv.PutWithin(ctx, key, buf) })
}

func (s *Store) dropRequest(ctx context.Context, key string, revision uint64) {
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	rewatched, kv := s.currentHandle()
	_, err := kvCall(ctx, s.logger, rewatched, func() (struct{}, error) {
		return struct{}{}, kv.DeleteWithin(ctx, verifyKeyPrefix+"."+key, jetstream.LastRevision(revision))
	})
	if err != nil && !bus.IsCASConflict(err) && !errors.Is(err, nats.ErrKeyNotFound) {
		s.logger.Warn("checks verify request not deleted", slog.String("key", key), slog.Uint64("request", revision), slog.String("error", err.Error()))
	}
}

func (s *Store) leaderRequest(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	rewatched, kv := s.currentHandle()
	return kvCall(ctx, s.logger, rewatched, func() (nats.KeyValueEntry, error) {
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

const settlementPublicationPrefix = "publication."

type settlementPublication struct {
	Requested       uint64             `json:"requested"`
	MergeWindowHash string             `json:"merge_window_hash,omitempty"`
	ReportHash      string             `json:"report_hash,omitempty"`
	Envelope        contracts.Envelope `json:"envelope"`
	revision        uint64
	decodeErr       error
}

func (s *Store) preparedPublication(ctx context.Context, claimID string) (settlementPublication, error) {
	entry, err := s.kv().GetListedFromLeader(ctx, settlementPublicationPrefix+claimID)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return settlementPublication{}, nil
	}
	if err != nil {
		return settlementPublication{}, err
	}
	var publication settlementPublication
	publication.decodeErr = json.Unmarshal(entry.Value(), &publication)
	publication.revision = entry.Revision()
	return publication, nil
}

func (p settlementPublication) validateClaim(claimID string) error {
	if p.decodeErr != nil {
		return fmt.Errorf("cistore: decode prepared settlement: %w", p.decodeErr)
	}
	if p.Requested == 0 || p.Envelope.EventID != claimID {
		return errors.New("cistore: prepared settlement does not match the claim")
	}
	return nil
}

func (s *Store) reportHash(st State) string {
	merges := s.mergeRunIDs(st)
	st.Checks, st.ChecksByApp, st.Runs = maps.Clone(st.Checks), maps.Clone(st.ChecksByApp), maps.Clone(st.Runs)
	maps.DeleteFunc(st.Checks, func(_ string, run Check) bool { return merges[run.CheckRunID] })
	for name, runs := range st.ChecksByApp {
		st.ChecksByApp[name] = maps.Clone(runs)
		maps.DeleteFunc(st.ChecksByApp[name], func(app string, run AppRun) bool {
			return merges[run.CheckRunID] || s.mergeRun(Check{Name: name, AppID: app})
		})
	}
	for name, runs := range st.Runs {
		st.Runs[name] = slices.DeleteFunc(slices.Clone(runs), func(run Check) bool { return merges[run.CheckRunID] })
	}
	st.RepositoryID, st.RepositoryNodeID = "", ""
	data, _ := json.Marshal(settledSummary(st))
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func (s *Store) preparePublication(ctx context.Context, state State, requested uint64, env contracts.Envelope) (settlementPublication, error) {
	publication := settlementPublication{
		Requested: requested, MergeWindowHash: s.mergeWindowHash(state), ReportHash: s.reportHash(state), Envelope: env,
	}
	data, err := json.Marshal(publication)
	if err != nil {
		return settlementPublication{}, err
	}
	publication.revision, err = s.kv().CreateWithin(ctx, settlementPublicationPrefix+state.Claim.ID, data)
	return publication, err
}

func (s *Store) clearPublication(ctx context.Context, claimID string, publication settlementPublication) error {
	if publication.revision == 0 {
		return nil
	}
	err := s.kv().DeleteWithin(ctx, settlementPublicationPrefix+claimID, jetstream.LastRevision(publication.revision))
	if errors.Is(err, nats.ErrKeyNotFound) || bus.IsCASConflict(err) {
		return nil
	}
	return err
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
		stopEpisode(state)
		if s.ttl <= 0 || now-state.LastEventAt < s.ttl.Milliseconds() {
			state.VerifyRetryAt = now + verifyBackoffAfter(state.VerifyStops).Milliseconds()
		}
		return true, nil
	})
}

func stopEpisode(state *State) {
	hash := state.Claim.Hash
	state.Claim = nil
	bumpGeneration(state)
	if state.VerifyStopped == hash {
		state.VerifyStops++
	} else {
		state.VerifyStopped, state.VerifyStops = hash, 1
	}
	state.VerifyRetryAt = 0
}

func streamIdentity(ctx context.Context, kv bus.KeyValue) (int64, error) {
	state, err := kv.ReadStreamState(ctx)
	eventline.APIError("streamIdentity", "STREAM.INFO", err)
	if err != nil {
		return 0, err
	}
	return state.Created.UnixNano(), nil
}

func (w *Writer) VerifyRequests(ctx context.Context) ([]contracts.CIVerifyRequest, error) {
	ctx, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	return w.requests.list(ctx, w.store.kv())
}

func (w *Writer) VerifyRequest(head contracts.CIHead) (request contracts.CIVerifyRequest, written time.Time, held bool, err error) {
	return w.requests.held(verifyKey(head.Owner, head.Repo, head.Number, head.SHA))
}

var errStreamChanged = errors.New("cistore: the CI bucket was created again since the verify request or stop was read")

func IsStreamChanged(err error) bool {
	return errors.Is(err, errStreamChanged)
}

func (w *Writer) checkStream(ctx context.Context, kv bus.KeyValue, stream int64) (bus.StreamState, error) {
	read, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	state, err := underLock(read, kv, func() (bus.StreamState, error) { return kv.ReadStreamState(read) })
	eventline.APIError("Writer.checkStream", "STREAM.INFO", err)
	if err != nil {
		return bus.StreamState{}, err
	}
	if state.Created.UnixNano() != stream {
		return bus.StreamState{}, errStreamChanged
	}
	return state, nil
}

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

func (w *Writer) DoneVerifying(ctx context.Context, request contracts.CIVerifyRequest) error {
	ctx, cancel := w.store.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	kv := w.store.kv()
	if _, err := w.checkStream(ctx, kv, request.Stream); err != nil {
		return err
	}
	head := request.Head
	key := verifyKey(head.Owner, head.Repo, head.Number, head.SHA)
	entry, err := kvCall(ctx, w.store.logger, w.store.nextRewatch(), func() (nats.KeyValueEntry, error) {
		return kv.GetFromLeader(ctx, key)
	})
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return err
	}
	if _, err := w.checkStream(ctx, kv, request.Stream); err != nil {
		return err
	}
	if err == nil {
		var held verifyRequest
		want := verifyRequest{
			Kind: verifyKeyPrefix, Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA,
			Generation: request.Episode, ClaimID: request.ClaimID,
		}
		if entry.Key() != key || entry.Revision() != request.Revision || json.Unmarshal(entry.Value(), &held) != nil || held != want {
			w.requests.drop(request)
			return nil
		}
		_, err = kvCall(ctx, w.store.logger, w.store.nextRewatch(), func() (struct{}, error) {
			return struct{}{}, kv.DeleteWithin(ctx, key, jetstream.LastRevision(request.Revision))
		})
		if err != nil && !bus.IsCASConflict(err) && !errors.Is(err, nats.ErrKeyNotFound) {
			return err
		}
	}
	w.requests.drop(request)
	return nil
}

type Retirement int

const (
	RetirementRefused Retirement = iota
	RetirementStopped
	RetirementEnded
	RetirementAnswered
)

func (w *Writer) RetireVerify(ctx context.Context, request contracts.CIVerifyRequest) (Retirement, uint64, error) {
	kv := w.store.kv()
	if _, err := w.checkStream(ctx, kv, request.Stream); err != nil {
		return RetirementRefused, 0, err
	}
	if request.ClaimID == "" {
		return RetirementRefused, 0, nil
	}
	outcome := RetirementRefused
	_, revision, stopped, err := w.casHead(ctx, kv, request.Head, func(state *State) (bool, error) {
		outcome = retirementOf(*state, request)
		if outcome != RetirementStopped {
			return false, nil
		}
		stopEpisode(state)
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
	entry, err := kv.GetListedFromLeader(read, key)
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
	recovering bool
	prepared   bool
	givingUp   string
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
	if w.prepared && w.retryAt != 0 {
		return w.retryAt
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
	wait.askedAt = now
	if wait.recovering {
		read, cancel := z.store.clock.WithTimeout(ctx, RecordWait)
		publication, err := z.store.preparedPublication(read, wait.claimID)
		cancel()
		if err != nil {
			logger.Warn("checks prepared publication not read", slog.String("error", err.Error()), slog.String("sha", head.SHA))
			if errors.Is(err, bus.ErrUnreadableSubject) {
				z.dropWait(ctx, key, wait)
				z.release(logger, key, head.SHA, wait.generation, wait.claimID, wait.claimedAt)
				return
			}
			z.keepWait(key, wait)
			return
		}
		wait.recovering = false
		if publication.revision != 0 {
			if err := publication.validateClaim(wait.claimID); err != nil {
				logger.Error("checks invalid envelope", slog.String("error", err.Error()), slog.String("sha", head.SHA))
				z.dropWait(ctx, key, wait)
				z.release(logger, key, head.SHA, wait.generation, wait.claimID, wait.claimedAt)
				return
			}
			wait.requested, wait.retryAt, wait.prepared = publication.Requested, now, true
			z.keepWait(key, wait)
			return
		}
	}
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
		if cached && wait.givingUp != "" && stopLanded(st, wait) {
			logGaveUp(logger, st.CIHead, st.VerifiedRev, st.VerifyStops, st.VerifyRetryAt, wait, now, wait.givingUp)
		}
		return
	}
	ttl := z.store.ttl
	expired := ttl > 0 && now-st.LastEventAt >= ttl.Milliseconds()
	const expiryReason = "the head's last observation is the bucket's TTL old"
	if expired && (wait.prepared || wait.recovering) {
		z.giveUp(ctx, logger, key, st, wait, now, expiryReason)
		return
	}
	if !st.ready && (wait.requested != 0 || wait.recovering) {
		if (wait.prepared || wait.recovering) && !st.Overflowed {
			wait.askedAt, wait.retryAt = now, 0
			z.keepWait(key, wait)
			return
		}
		if !z.release(logger, key, st.SHA, wait.generation, wait.claimID, wait.claimedAt) {
			wait.retryAt = now + authorizationRetry.Milliseconds()
			z.keepWait(key, wait)
			return
		}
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
	wait.retryAt = 0
	if (wait.prepared || st.VerifiedRev >= wait.requested) && z.authorize(ctx, pub, logger, key, st.SHA, wait, now) {
		return
	}
	if now < wait.dueAt() {
		z.keepWait(key, wait)
		return
	}
	if expired {
		z.giveUp(ctx, logger, key, st, wait, now, expiryReason)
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
	case publishRetry:
		wait.prepared = true
		fallthrough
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
		wait.retryAt, wait.givingUp = now+authorizationRetry.Milliseconds(), reason
		z.keepWait(key, wait)
		return
	}
	z.dropWait(ctx, key, wait)
	if !marked {
		return
	}
	logGaveUp(logger, stopped.head(), stopped.VerifiedRev, stopped.VerifyStops, stopped.VerifyRetryAt, wait, now, reason)
}

func stopLanded(st cachedRecord, wait verifyWait) bool {
	return st.Claim == nil && st.Generation == wait.generation+1 && st.stopped && st.Hash() == wait.hash
}

func logGaveUp(logger *logging.Logger, head contracts.CIHead, verified uint64, stops int, retryAt int64, wait verifyWait, now int64, reason string) {
	next := "at its next observation"
	if retryAt != 0 {
		next = "in " + (time.Duration(retryAt-now) * time.Millisecond).String() + " or at its next observation"
	}
	logger.Error("checks verify gave up; the head is not announced until Dispatch answers a later episode",
		slog.String("owner", head.Owner),
		slog.String("repo", head.Repo),
		slog.String("number", head.Number),
		slog.String("sha", head.SHA),
		slog.String("reason", reason),
		slog.Uint64("request", wait.requested),
		slog.Uint64("verified", verified),
		slog.String("waited", (time.Duration(now-wait.since)*time.Millisecond).String()),
		slog.Int("given_up", stops),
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
