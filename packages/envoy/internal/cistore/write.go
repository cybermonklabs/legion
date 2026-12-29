package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	maxRecordBytes     = 384 << 10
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
		if !fromLeader {
			eventline.APIError("Store.write", "DIRECT.GET", err)
		}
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
		beforeHash := st.Hash()
		generation := st.Generation
		if !b.apply(&st, true, rev != 0) {
			return nil
		}
		checks = len(st.Checks)
		buf, err := sealRecord(key, &st, rev != 0, beforeHash, generation)
		var bounded boundWrite
		if errors.Is(err, bus.ErrTooLarge) {
			if b.strictBounds {
				return err
			}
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
				return s.create(ctx, kv, key, buf, recordWriter)
			}
			return kv.UpdateWithin(ctx, key, buf, rev)
		})
		switch {
		case err == nil:
			b.created = rev == 0
			bounded.warn(s.logger, identity)
			return bounded.refused
		case b.strictBounds && errors.Is(err, bus.ErrTooLarge):
			return err
		case errors.Is(err, errKVUnanswered):
			return spent(attempt+1, err)
		case kvErrorLasts(err):
			return err
		case bus.IsCASConflict(err), errors.Is(err, bus.ErrSubjectExists):
			retryErr = errors.New("cistore: record exceeded CAS budget")
		default:
			retryErr = err
		}
	}
}

const (
	ciStream          = "KV_" + bus.CIStateBucket
	recordWriter      = "ci_record"
	readRequestWriter = "ci_read_request"
	pendingJobsWriter = "ci_pending_jobs"
)

// StoreUnreadableSeries names the envoy_unreadable_subject_total series of a Store's guarded
// writes and reads (WithUnreadableSubjects), which Open also exports at 0.
func StoreUnreadableSeries() []bus.UnreadableSeries {
	return []bus.UnreadableSeries{{Stream: ciStream, Writer: recordWriter}, {Stream: ciStream, Writer: readRequestWriter}, {Stream: ciStream, Writer: pendingJobsWriter}}
}

// WriterUnreadableSeries names the envoy_unreadable_subject_total series of a Writer's guarded
// writes and reads (WithWriterUnreadableSubjects), which OpenWriter also exports at 0.
func WriterUnreadableSeries() []bus.UnreadableSeries {
	return []bus.UnreadableSeries{{Stream: ciStream, Writer: recordWriter}, {Stream: ciStream, Writer: pendingJobsWriter}}
}

type guardRequests interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

func (s *Store) subjectGuard(kv bus.KeyValue) bus.JetStreamAPI {
	if s.guardRequests != nil {
		return bus.JetStreamAPI{Requests: s.guardRequests, Unreadable: s.unreadable}
	}
	return bus.JetStreamAPI{Requests: bus.ConnRequester{Conn: kv.Conn()}, Unreadable: s.unreadable}
}

func (s *Store) create(ctx context.Context, kv bus.KeyValue, key string, value []byte, writer string) (uint64, error) {
	return bus.CreateIfAbsent(ctx, s.subjectGuard(kv), "KV_"+kv.Bucket(), "$KV."+kv.Bucket()+"."+key, writer, func(ctx context.Context, expected uint64) (uint64, error) {
		return kv.UpdateWithin(ctx, key, value, expected)
	})
}

func (s *Store) reconnected(ctx context.Context, deadline time.Time, lost error) bool {
	waitCtx, cancel := s.clock.WithDeadline(ctx, deadline)
	defer cancel()
	return bus.Reconnected(waitCtx, lost)
}

func sealRecord(key string, st *State, existing bool, hash string, generation uint64) ([]byte, error) {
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
	if err := boundsRefusal(key, len(buf), settlement); err != nil {
		return nil, err
	}
	return buf, nil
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
		hash, generation := st.Hash(), st.Generation
		if drop {
			st.Statuses = nil
		}
		if !b.apply(&st, false, existing) {
			return nil, nil
		}
		return sealRecord(key, &st, existing, hash, generation)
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
	if held := len(st.Statuses); held > 0 {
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
	if bounded.buf, err = encodeRecord(&st); err != nil {
		return boundWrite{}, err
	}
	return bounded, nil
}

func boundsRefusal(key string, record, settlement int) error {
	switch {
	case record > maxRecordBytes:
		return fmt.Errorf("%w: head %s's record would be %d bytes, past its %d-byte bound",
			bus.ErrTooLarge, key, record, maxRecordBytes)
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
	nats.ErrMaxPayload, bus.ErrRefused, bus.ErrUnreadableSubject,
}
