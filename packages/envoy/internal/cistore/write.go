package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

const (
	maxRecordBytes     = 384 << 10
	maxSettlementBytes = 1<<20 - 64<<10
)

// recordBytes is the byte bound of each head's record that the store writes: maxRecordBytes, which
// a test build can replace with WithRecordBound.
func (s *Store) recordBytes() int { return s.recordLimit(maxRecordBytes) }

func (s *Store) write(ctx context.Context, identity State, b *batch) error {
	ctx = bus.ShareLeaderAsks(ctx)
	key := Key(identity.Owner, identity.Repo, identity.Number, identity.SHA)
	deadline := s.clock.Now().Add(recordBudget)
	var retryErr error
	checks := 0
	spent := func(attempts int, err error) error {
		s.logger.Error("ci record exceeded its retry budget",
			slog.String("owner", identity.Owner),
			slog.String("repo", identity.Repo),
			slog.String("number", identity.Number),
			slog.String("sha", identity.SHA),
			slog.Int("checks", checks),
			slog.Int("attempts", attempts),
			slog.Int("observations", len(b.pending)),
			slog.String("error", err.Error()))
		return err
	}
	fromLeader, refused, createUnanswered := false, false, false
	for attempt := 0; ; attempt++ {
		if retryErr != nil {
			if s.clock.Now().After(deadline) {
				return spent(attempt, retryErr)
			}
			if !s.reconnected(ctx, deadline, retryErr) {
				_ = s.clock.Sleep(context.Background(), casBackoff(attempt-1))
			}
		}
		rewatched, kv := s.currentHandle()
		read := kv.Get
		if fromLeader {
			read = func(key string) (nats.KeyValueEntry, error) { return kv.GetListedFromLeader(ctx, key) }
		}
		entry, err := kvCall(ctx, s.logger, rewatched, func() (nats.KeyValueEntry, error) { return read(key) })
		if !fromLeader {
			eventline.APIError("Store.write", "DIRECT.GET", err)
		}
		var rev uint64
		switch {
		case err == nil:
			rev = entry.Revision()
		case errors.Is(err, nats.ErrKeyNotFound) && !fromLeader:
			fromLeader = true
			continue
		case errors.Is(err, nats.ErrKeyNotFound):
		case errors.Is(err, bus.ErrUnreadableSubject):
			return err
		case errors.Is(err, bus.ErrNoLeaderAnswered) && !refused && !b.heldOnly():
		case errors.Is(err, bus.ErrNoLeaderAnswered):
			fromLeader, retryErr = false, err
			continue
		case errors.Is(err, errKVUnanswered):
			return spent(attempt+1, err)
		case errors.Is(err, bus.ErrTooLarge):
			return storageRefusal{op: "read", err: err}
		case kvErrorLasts(err):
			return err
		default:
			retryErr = err
			continue
		}
		stored := func() (State, error) {
			st := identity
			if rev != 0 {
				if err := json.Unmarshal(entry.Value(), &st); err != nil {
					return State{}, err
				}
			}
			return st, nil
		}
		st, err := s.storedState(key, entry, rev, stored)
		if err != nil {
			return err
		}
		beforeHash := st.Hash()
		generation := st.Generation
		overflowed := st.Overflowed
		if !b.apply(&st, true, rev != 0) {
			// The stream can hold a create whose answer did not come, and then this try finds that create's record.
			b.created = createUnanswered
			return nil
		}
		if overflowed {
			b.wasOverflowed = true
			return fmt.Errorf("%w: %w: head %s's record already overflowed", contracts.ErrCIRecordBound, bus.ErrTooLarge, key)
		}
		checks = len(st.Checks)
		applied := appliedRecord{state: st, hash: beforeHash, generation: generation}
		buf, err := sealRecord(key, &st, rev != 0, beforeHash, generation, s.recordBytes())
		written := &st
		var bounded boundWrite
		if errors.Is(err, bus.ErrTooLarge) {
			if b.fitHeadEvidence {
				now := s.clock.Now()
				end, _ := ctx.Deadline()
				cutoff := now.Add(end.Sub(now) / 2)
				bounded, err = s.atHeadEvidenceBounds(ctx, cutoff, key, stored, rev != 0, b)
			} else {
				bounded, err = s.atBounds(key, stored, rev != 0, b, true, &applied)
			}
			if err != nil {
				return err
			}
			if bounded.buf == nil {
				bounded.warn(s.logger, identity)
				return bounded.refused
			}
			buf, written = bounded.buf, bounded.state
		} else if err != nil {
			return err
		}
		if rev == 0 {
			_, err := kvCall(ctx, s.logger, rewatched, func() (nats.KeyValueEntry, error) {
				return kv.GetListedFromLeader(ctx, pendingJobsKey(identity.Owner, identity.Repo, identity.SHA))
			})
			if errors.Is(err, bus.ErrUnreadableSubject) {
				return err
			}
		}
		s.beforeSwap(key)
		var revision uint64
		revision, err = kvCall(ctx, s.logger, rewatched, func() (uint64, error) {
			if rev == 0 {
				return kv.CreateWithin(ctx, key, buf)
			}
			return kv.UpdateWithin(ctx, key, buf, rev)
		})
		switch {
		case err == nil:
			if written != nil {
				s.written.wrote(key, revision, buf, *written, s.verdictApp)
			} else {
				s.written.forget(key)
			}
			b.created = rev == 0 || createUnanswered
			b.written = true
			bounded.warn(s.logger, identity)
			return bounded.refused
		case errors.Is(err, errKVUnanswered):
			return spent(attempt+1, err)
		case errors.Is(err, bus.ErrTooLarge):
			return storageRefusal{op: "write", err: err}
		case kvErrorLasts(err):
			return err
		case bus.IsCASConflict(err):
			fromLeader, refused = true, true
			retryErr = errors.New("cistore: record exceeded CAS budget")
		default:
			createUnanswered = createUnanswered || rev == 0
			retryErr = err
		}
	}
}

// storedState is the record the write read, entry at revision rev, as stored decodes it. Where the
// store's own last write of key put entry (writtenRecords), it is the state that write encoded.
func (s *Store) storedState(key string, entry nats.KeyValueEntry, rev uint64, stored func() (State, error)) (State, error) {
	if rev == 0 {
		return stored()
	}
	st, held := s.written.take(key, rev, entry.Value())
	if !held {
		return stored()
	}
	if checkWritten != nil {
		checkWritten(key, st, func() (any, error) { return stored() })
	}
	return st, nil
}

func (s *Store) reconnected(ctx context.Context, deadline time.Time, lost error) bool {
	waitCtx, cancel := s.clock.WithDeadline(ctx, deadline)
	defer cancel()
	return bus.Reconnected(waitCtx, lost)
}

func sealRecord(key string, st *State, existing bool, hash string, generation uint64, limit int) ([]byte, error) {
	if existing && st.Hash() != hash {
		st.SettledHash = ""
		if st.Generation == generation {
			bumpGeneration(st)
		}
	}
	buf, err := encodeRecord(st)
	if err != nil {
		return nil, err
	}
	settlement, err := settlementSize(*st)
	if err != nil {
		return nil, err
	}
	if err := boundsRefusal(key, len(buf), settlement, limit); err != nil {
		return nil, err
	}
	return buf, nil
}

type evidenceRefusal struct {
	message string
	item    slog.Attr
	err     error
}

type boundWrite struct {
	buf              []byte
	state            *State // the state buf encodes, where the path that sealed buf reports it
	refused          error
	evidenceRefusals []evidenceRefusal
	refusedStatuses  []string
	refusedNotes     []string
	refusedFor       error
	dropped          int
	droppedFor       error
	trimmedSuites    int
	trimmedRuns      int
}

func (w boundWrite) warn(logger *logging.Logger, head State) {
	if len(w.evidenceRefusals) == 0 && len(w.refusedStatuses) == 0 && len(w.refusedNotes) == 0 && w.dropped == 0 && w.trimmedSuites == 0 {
		return
	}
	attrs := []slog.Attr{
		slog.String("owner", head.Owner),
		slog.String("repo", head.Repo),
		slog.String("number", head.Number),
		slog.String("sha", head.SHA),
	}
	if w.trimmedSuites > 0 {
		logger.Info("ci record trimmed the runs of superseded check suites to stay within its bound",
			append(attrs, slog.Int("suites", w.trimmedSuites), slog.Int("runs", w.trimmedRuns))...)
	}
	for _, refusal := range w.evidenceRefusals {
		logger.Warn(refusal.message, append(attrs, refusal.item, slog.String("error", refusal.err.Error()))...)
	}
	for _, name := range w.refusedStatuses {
		logger.Warn("ci record refused a commit status past its bound",
			append(attrs, slog.String("context", name), slog.String("error", w.refusedFor.Error()))...)
	}
	for _, name := range w.refusedNotes {
		logger.Warn("ci record refused a note past its bound",
			append(attrs, slog.String("note", name), slog.String("error", w.refusedFor.Error()))...)
	}
	if w.dropped > 0 {
		logger.Warn("ci record dropped its commit statuses to keep a check within its bound",
			append(attrs, slog.Int("statuses", w.dropped), slog.String("error", w.droppedFor.Error()))...)
	}
}

// appliedRecord is the stored record with the batch already applied to it, as the write built it
// before it sealed it and found it past its bound, beside the hash and the generation the stored
// record carried before the batch. atBounds trims that state rather than decoding the stored record
// and applying the batch to it a second time: the two give the same state, so the second decode of
// a record at its 384 KiB bound, and the apply after it, are work the write has already done. It is
// taken before the write's own sealRecord, which clears SettledHash, moves Generation and sets
// Schema in place, so atBounds seals it exactly as it sealed a fresh decode.
type appliedRecord struct {
	state      State
	hash       string
	generation uint64
}

func (s *Store) atBounds(key string, stored func() (State, error), existing bool, b *batch, markOverflow bool, applied *appliedRecord) (boundWrite, error) {
	var bounded boundWrite
	fit := func(statuses, drop bool) ([]byte, error) {
		bounded.trimmedSuites, bounded.trimmedRuns = 0, 0
		var st State
		var hash string
		var generation uint64
		if applied != nil && statuses && !drop {
			st, hash, generation = applied.state, applied.hash, applied.generation
			applied = nil
		} else {
			var err error
			st, err = stored()
			if err != nil {
				return nil, err
			}
			hash, generation = st.Hash(), st.Generation
			if drop {
				st.Statuses = nil
			}
			if !b.apply(&st, statuses, existing) {
				return nil, nil
			}
		}
		bounded.trimmedSuites, bounded.trimmedRuns = trimSuperseded(&st, s.verdictApp)
		buf, err := sealRecord(key, &st, existing, hash, generation, s.recordBytes())
		if err == nil {
			bounded.state = &st
		}
		return buf, err
	}
	buf, err := fit(true, false)
	if err == nil {
		bounded.buf = buf
		return bounded, nil
	}
	if !errors.Is(err, bus.ErrTooLarge) {
		return boundWrite{}, err
	}
	refused := err
	bounded.refusedStatuses, bounded.refusedNotes, bounded.refusedFor = b.statuses(), b.notes(), refused
	if len(bounded.refusedStatuses) > 0 || len(bounded.refusedNotes) > 0 {
		buf, err := fit(false, false)
		if err == nil {
			bounded.buf = buf
			return bounded, nil
		}
		if !errors.Is(err, bus.ErrTooLarge) {
			return boundWrite{}, err
		}
		refused = err
	}
	st, err := stored()
	if err != nil {
		return boundWrite{}, err
	}
	if held := len(st.Statuses); held > 0 {
		buf, err := fit(false, true)
		if err == nil {
			if buf != nil {
				bounded.dropped, bounded.droppedFor = held, refused
			}
			bounded.buf = buf
			return bounded, nil
		}
		if !errors.Is(err, bus.ErrTooLarge) {
			return boundWrite{}, err
		}
		refused = err
	}
	bounded.refused = fmt.Errorf("%w: %w", contracts.ErrCIRecordBound, refused)
	bounded.trimmedSuites, bounded.trimmedRuns = 0, 0
	if markOverflow {
		// The overflowed record encodes a copy of st that this path does not report, so the write
		// keeps no state of it (boundWrite.state stays nil) and the next write decodes the record.
		bounded.state = nil
		bounded.buf, err = encodeOverflowedRecord(st, s.recordBytes())
	}
	return bounded, err
}

func encodeOverflowedRecord(st State, limit int) ([]byte, error) {
	st.Overflowed = true
	st.RunsWhole = false
	buf, err := encodeRecord(&st)
	if err != nil || len(buf) <= limit {
		return buf, err
	}
	st.Runs, st.JobAttempts, st.DroppedRuns = nil, nil, nil
	return encodeRecord(&st)
}

func boundsRefusal(key string, record, settlement, limit int) error {
	switch {
	case record > limit:
		return fmt.Errorf("%w: head %s's record would be %d bytes, past its %d-byte bound",
			bus.ErrTooLarge, key, record, limit)
	case settlement > maxSettlementBytes:
		return fmt.Errorf("%w: head %s's settlement would be %d bytes, past its %d-byte bound",
			bus.ErrTooLarge, key, settlement, maxSettlementBytes)
	}
	return nil
}

func settlementSize(st State) (int, error) {
	env, err := settlementEnvelope(st, time.Now().UnixMilli())
	if err != nil {
		return 0, err
	}
	data, err := json.Marshal(env)
	if err != nil {
		return 0, err
	}
	return len(data), nil
}

var errKVRewatched = errors.New("cistore: store rewatched before the KV call was answered")

var errKVUnanswered = errors.New("cistore: the KV call did not answer")

func kvCall[T any](ctx context.Context, logger *logging.Logger, rewatched <-chan struct{}, call func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, fmt.Errorf("%w: %w", errKVUnanswered, err)
	}
	// In a bucket made anew, another writer's record can stand at the revision that this handle read.
	select {
	case <-rewatched:
		return zero, errKVRewatched
	default:
	}
	type answer struct {
		value    T
		err      error
		panicked any
	}
	answered := make(chan answer, 1)
	go func() {
		var a answer
		defer func() {
			if p := recover(); p != nil {
				a = answer{panicked: p}
			}
			answered <- a
		}()
		a.value, a.err = call()
	}()
	giveUp := func(at string) {
		go func() {
			if a := <-answered; a.panicked != nil {
				logger.Error("cistore: a KV call given up on at "+at+" panicked", slog.String("panic", fmt.Sprint(a.panicked)))
			}
		}()
	}
	select {
	case a := <-answered:
		if a.panicked != nil {
			panic(a.panicked)
		}
		return a.value, a.err
	case <-rewatched:
		giveUp("a rewatch")
		return zero, errKVRewatched
	case <-ctx.Done():
		giveUp("its context's end")
		return zero, fmt.Errorf("%w: %w", errKVUnanswered, ctx.Err())
	}
}

func (s *Store) nextRewatch() <-chan struct{} {
	s.rewatchMu.Lock()
	defer s.rewatchMu.Unlock()
	return s.rewatched
}

func (s *Store) currentHandle() (<-chan struct{}, bus.KeyValue) {
	// In the other order, a rewatch between the two leaves the old handle beside a channel that stays open.
	rewatched := s.nextRewatch()
	return rewatched, s.kv()
}

type bucketReads struct {
	store     *Store
	rewatched <-chan struct{}
	kv        bus.KeyValue
	made      time.Time
}

func (s *Store) newBucketReads() *bucketReads {
	rewatched, kv := s.currentHandle()
	return &bucketReads{store: s, rewatched: rewatched, kv: kv}
}

func readAcrossRewatches[T any](ctx context.Context, reads *bucketReads, read func(kv bus.KeyValue) (T, error)) (T, error) {
	for {
		kv := reads.kv
		answer, err := kvCall(ctx, reads.store.logger, reads.rewatched, func() (T, error) { return read(kv) })
		if !errors.Is(err, errKVRewatched) {
			return answer, err
		}
		if err := reads.takeNewHandle(ctx); err != nil {
			return answer, err
		}
	}
}

func (r *bucketReads) takeNewHandle(ctx context.Context) error {
	r.rewatched, r.kv = r.store.currentHandle()
	if r.made.IsZero() {
		return nil
	}
	kv := r.kv
	state, err := kvCall(ctx, r.store.logger, r.rewatched, func() (bus.StreamState, error) { return kv.ReadLeadersState(ctx) })
	// What the caller listed or wrote before is not in a bucket that was made anew, so going on would lose it unseen.
	if err != nil || !state.Created.Equal(r.made) {
		return errKVRewatched
	}
	return nil
}

func kvErrorLasts(err error) bool {
	if bus.IsCASConflict(err) {
		return false
	}
	for _, lasting := range lastingKVErrors {
		if errors.Is(err, lasting) {
			return true
		}
	}
	var jsErr nats.JetStreamError
	if errors.As(err, &jsErr) {
		if api := jsErr.APIError(); api != nil && api.Code >= 400 && api.Code < 500 {
			return true
		}
	}
	return false
}

type storageRefusal struct {
	op  string
	err error
}

func (e storageRefusal) Error() string {
	return fmt.Sprintf("cistore: key-value %s refused: %v", e.op, e.err)
}

func (e storageRefusal) Unwrap() []error {
	return withoutRefusal(e.err)
}

func withoutRefusal(err error) []error {
	if !errors.Is(err, bus.ErrRefused) {
		return []error{err}
	}
	var causes []error
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		causes = wrapped.Unwrap()
	case interface{ Unwrap() error }:
		causes = []error{wrapped.Unwrap()}
	}
	var kept []error
	for _, cause := range causes {
		if cause != nil {
			kept = append(kept, withoutRefusal(cause)...)
		}
	}
	return kept
}

var lastingKVErrors = []error{
	nats.ErrConnectionClosed, nats.ErrConnectionDraining, nats.ErrInvalidConnection,
	nats.ErrAuthorization, nats.ErrAuthExpired, nats.ErrPermissionViolation,
	nats.ErrBucketNotFound,
	nats.ErrJetStreamNotEnabled, nats.ErrJetStreamNotEnabledForAccount,
	nats.ErrMaxPayload, bus.ErrRefused, bus.ErrUnreadableSubject,
}
