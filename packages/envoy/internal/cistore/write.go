package cistore

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	maxRecordBytes     = 384 << 10
	maxEvidenceBytes   = maxRecordBytes - 1<<10
	maxSettlementBytes = 1<<20 - 64<<10
)

func (s *Store) write(ctx context.Context, identity State, b *batch) error {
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
	fromLeader := false
	for attempt := 0; ; attempt++ {
		if retryErr != nil {
			if s.clock.Now().After(deadline) {
				return spent(attempt, retryErr)
			}
			if !s.reconnected(ctx, deadline, retryErr) {
				_ = s.clock.Sleep(context.Background(), casBackoff(attempt-1))
			}
		}
		kv := s.kv()
		read := kv.Get
		if fromLeader {
			read = func(key string) (nats.KeyValueEntry, error) { return kv.GetFromLeader(ctx, key) }
		}
		entry, err := kvCall(ctx, s.logger, s.nextRewatch(), func() (nats.KeyValueEntry, error) { return read(key) })
		var rev uint64
		switch {
		case err == nil:
			rev = entry.Revision()
		case errors.Is(err, nats.ErrKeyNotFound) && !fromLeader && b.hasHeldOnlyMutation():
			fromLeader = true
			continue
		case errors.Is(err, nats.ErrKeyNotFound):
		case errors.Is(err, errKVUnanswered):
			return spent(attempt+1, err)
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
		st, err := stored()
		if err != nil {
			return err
		}
		before := s.evidenceOf(st)
		generation := st.Generation
		if !b.apply(&st, true, rev != 0) {
			return nil
		}
		s.rearmChangedReport(&st, before)
		checks = len(st.Checks)
		buf, err := sealRecord(key, &st, rev != 0, before.hash, generation)
		var bounded boundWrite
		if errors.Is(err, bus.ErrTooLarge) {
			if bounded, err = s.atBounds(key, stored, rev != 0, b, err); err != nil {
				return err
			}
			if bounded.buf == nil {
				bounded.warn(s.logger, identity)
				return bounded.refused
			}
			buf = bounded.buf
		} else if err != nil {
			return err
		}
		if s.casHook != nil {
			s.casHook(key)
		}
		_, err = kvCall(ctx, s.logger, s.nextRewatch(), func() (uint64, error) {
			if rev == 0 {
				return kv.CreateWithin(ctx, key, buf)
			}
			return kv.UpdateWithin(ctx, key, buf, rev)
		})
		switch {
		case err == nil:
			b.created = rev == 0
			bounded.warn(s.logger, identity)
			return bounded.refused
		case errors.Is(err, errKVUnanswered):
			return spent(attempt+1, err)
		case kvErrorLasts(err):
			return err
		case bus.IsCASConflict(err):
			retryErr = errors.New("cistore: record exceeded CAS budget")
		default:
			retryErr = err
		}
	}
}

func (s *Store) reconnected(ctx context.Context, deadline time.Time, lost error) bool {
	waitCtx, cancel := s.clock.WithDeadline(ctx, deadline)
	defer cancel()
	return bus.Reconnected(waitCtx, lost)
}

func sealRecord(key string, st *State, existing bool, hash string, generation uint64) ([]byte, error) {
	if existing && st.Hash() != hash {
		st.unverify()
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
	if err := evidenceRefusal(key, *st, len(buf)); err != nil {
		return nil, err
	}
	if err := settlementRefusal(key, settlement); err != nil {
		return nil, err
	}
	return buf, nil
}

type recordEvidence struct {
	hash     string
	proven   bool
	held     map[checkRunID]bool
	replaced []checkRunID
	observed string
}

func (s *Store) evidenceOf(st State) recordEvidence {
	view := projectRuns(st)
	snapshot := st.snapshotOf(view.runs)
	evidence := recordEvidence{hash: hex.EncodeToString(snapshot[:]), proven: len(membershipGaps(st, s.verdictApp)) == 0, held: map[checkRunID]bool{}}
	for run := range st.eachRun() {
		evidence.held[run.CheckRunID] = true
	}
	if st.RunsWhole {
		evidence.replaced = unmerged(st, view.superseded)
	} else {
		evidence.observed = digestOf(st, observed(st, view))
	}
	return evidence
}

func (s *Store) rearmChangedReport(st *State, before recordEvidence) {
	after := s.evidenceOf(*st)
	changed := after.hash != before.hash
	if !changed && after.proven == before.proven && after.observed == before.observed &&
		!slices.ContainsFunc(after.replaced, func(id checkRunID) bool { return !before.held[id] }) {
		return
	}
	rearm(st)
	if changed {
		st.unverify()
	}
	st.LastEventAt = s.clock.Now().UnixMilli()
}

type boundWrite struct {
	buf             []byte
	refused         error
	refusedStatuses []string
	refusedNotes    []string
	refusedFor      error
	dropped         int
	droppedFor      error
}

func (w boundWrite) warn(logger *logging.Logger, head State) {
	if len(w.refusedStatuses) == 0 && len(w.refusedNotes) == 0 && w.dropped == 0 {
		return
	}
	attrs := []slog.Attr{
		slog.String("owner", head.Owner),
		slog.String("repo", head.Repo),
		slog.String("number", head.Number),
		slog.String("sha", head.SHA),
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

func (s *Store) atBounds(key string, stored func() (State, error), existing bool, b *batch, refused error) (boundWrite, error) {
	bounded := boundWrite{refusedStatuses: b.statuses(), refusedNotes: b.notes(), refusedFor: refused}
	fit := func(drop bool) ([]byte, error) {
		st, err := stored()
		if err != nil {
			return nil, err
		}
		before, generation := s.evidenceOf(st), st.Generation
		if drop {
			st.Statuses = nil
		}
		if !b.apply(&st, false, existing) {
			return nil, nil
		}
		s.rearmChangedReport(&st, before)
		return sealRecord(key, &st, existing, before.hash, generation)
	}
	if len(bounded.refusedStatuses) > 0 || len(bounded.refusedNotes) > 0 {
		buf, err := fit(false)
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
	record, err := encodeRecord(&st)
	if err != nil {
		return boundWrite{}, err
	}
	if held := len(st.Statuses); held > 0 && evidenceRefusal(key, st, len(record)) == nil {
		buf, err := fit(true)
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
	bounded.refused = refused
	if st.Overflowed {
		return bounded, nil
	}
	st.Overflowed = true
	stopped, err := encodeRecord(&st)
	if err != nil {
		return boundWrite{}, err
	}
	if len(stopped) <= maxRecordBytes {
		bounded.buf = stopped
	}
	return bounded, nil
}

func evidenceRefusal(key string, st State, record int) error {
	if record <= maxEvidenceBytes {
		return nil
	}
	st.Claim, st.SettledEmitted, st.Overflowed = nil, true, false
	st.VerifiedRev, st.VerifiedStream = 0, 0
	st.VerifyHeldRev, st.VerifyHeldStream, st.VerifyHeldAt = 0, 0, 0
	st.VerifyStopped, st.VerifyStops, st.VerifyRetryAt = "", 0, 0
	evidence, err := encodeRecord(&st)
	if err != nil {
		return err
	}
	return recordRefusal(key, len(evidence), maxEvidenceBytes)
}

func recordRefusal(key string, record, bound int) error {
	if record <= bound {
		return nil
	}
	return fmt.Errorf("%w: head %s's record would be %d bytes, past its %d-byte bound", bus.ErrTooLarge, key, record, bound)
}

func settlementRefusal(key string, settlement int) error {
	if settlement <= maxSettlementBytes {
		return nil
	}
	return fmt.Errorf("%w: head %s's settlement would be %d bytes, past its %d-byte bound",
		bus.ErrTooLarge, key, settlement, maxSettlementBytes)
}

func (s *Store) editOrStop(key string, current func(*State) bool, edit func(*State)) (st State, edited bool, err error) {
	var refused error
	st, edited, err = s.casState(key, func(st *State) (bool, error) {
		refused = nil
		if !current(st) {
			return false, nil
		}
		kept := *st
		edit(st)
		record, err := encodeRecord(st)
		if err != nil {
			return false, err
		}
		err = evidenceRefusal(key, *st, len(record))
		if errors.Is(err, bus.ErrTooLarge) {
			*st, refused, err = kept, err, nil
			st.Overflowed = true
		}
		return true, err
	})
	if err != nil || refused == nil {
		return st, edited, err
	}
	s.logger.Error("checks head stopped: its record is full", slog.String("sha", st.SHA), slog.String("error", refused.Error()))
	return st, false, nil
}

func settlementSize(st State) (int, error) {
	env, err := settlementEnvelope(st, time.Now().UnixMilli())
	if err != nil {
		return 0, err
	}
	return envelopeSize(env)
}

func envelopeSize(env contracts.Envelope) (int, error) {
	data, err := json.Marshal(env)
	return len(data), err
}

func publicationBound(key string, env contracts.Envelope, read, published State) error {
	size, err := envelopeSize(env)
	if err != nil {
		return err
	}
	settled := read
	settled.settle(read, published)
	record, err := encodeRecord(&settled)
	if err != nil {
		return err
	}
	if err := evidenceRefusal(key, settled, len(record)); err != nil {
		return err
	}
	return settlementRefusal(key, size)
}

var errKVRewatched = errors.New("cistore: store rewatched before the KV call was answered")

var errKVUnanswered = errors.New("cistore: the KV call did not answer")

func kvCall[T any](ctx context.Context, logger *logging.Logger, rewatched <-chan struct{}, call func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, fmt.Errorf("%w: %w", errKVUnanswered, err)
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

var lastingKVErrors = []error{
	nats.ErrConnectionClosed, nats.ErrConnectionDraining, nats.ErrInvalidConnection,
	nats.ErrAuthorization, nats.ErrAuthExpired, nats.ErrPermissionViolation,
	nats.ErrBucketNotFound,
	nats.ErrJetStreamNotEnabled, nats.ErrJetStreamNotEnabledForAccount,
	nats.ErrMaxPayload, bus.ErrRefused,
}
