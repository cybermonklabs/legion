package cistore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	maxRecordBytes     = 384 << 10
	maxSettlementBytes = 1<<20 - 64<<10
	maxOverflowedBytes = maxRecordBytes + len(`,"overflowed":true`)
)

func (s *Store) write(ctx context.Context, identity State, b *batch) error {
	ctx = bus.ShareLeaderAsks(ctx)
	key := Key(identity.Owner, identity.Repo, identity.Number, identity.SHA)
	deadline := s.clock.Now().Add(recordBudget)
	var retryErr error
	checks := 0
	spent := func(attempts int, err error) error {
		b.gaveUp = true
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
	fromLeader, refused := false, false
	for attempt := 0; ; attempt++ {
		if retryErr != nil {
			if s.clock.Now().After(deadline) {
				return spent(attempt, retryErr)
			}
			if !s.reconnected(ctx, deadline, retryErr) {
				_ = s.clock.Sleep(context.Background(), casBackoff(attempt-1))
			}
		}
		began := s.clock.Now()
		rewatched, kv := s.currentHandle()
		read := kv.Get
		if fromLeader {
			read = func(key string) (nats.KeyValueEntry, error) { return kv.GetListedFromLeader(ctx, key) }
		}
		entry, err := kvCall(ctx, s.logger, rewatched, func() (nats.KeyValueEntry, error) { return read(key) })
		if !fromLeader {
			eventline.APIError("Store.write", "DIRECT.GET", err)
		}
		s.countUnreadable(kv, err, recordWriter)
		var rev uint64
		unled := false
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
			unled = true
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
		st, before, err := s.storedState(key, entry, rev, stored)
		if err != nil {
			return err
		}
		overflowed := st.Overflowed
		if !b.apply(&st, true, rev != 0) {
			return nil
		}
		if overflowed {
			b.wasOverflowed = true
			return fmt.Errorf("%w: %w: head %s's record already overflowed", contracts.ErrCIRecordBound, bus.ErrTooLarge, key)
		}
		checks = len(st.Checks)
		buf, written, err := s.sealChanged(key, &st, rev != 0, before)
		var bounded boundWrite
		if errors.Is(err, bus.ErrTooLarge) {
			if b.fitHeadEvidence {
				now := s.clock.Now()
				end, _ := ctx.Deadline()
				cutoff := now.Add(end.Sub(now) / 2)
				bounded, err = s.atHeadEvidenceBounds(ctx, cutoff, key, stored, rev != 0, b)
			} else {
				bounded, err = s.atBounds(key, stored, rev != 0, b, err, true)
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
			s.countUnreadable(kv, err, pendingJobsWriter)
			if errors.Is(err, bus.ErrUnreadableSubject) {
				return err
			}
		}
		kept := s.written.keep(key, rev, buf, written, s.verdictApp)
		s.beforeSwap(key)
		sent := ctx.Err() == nil
		var revision uint64
		revision, err = kvCall(ctx, s.logger, rewatched, func() (uint64, error) {
			if unled {
				// The guard's reads need the leader too. The leader still judges this create.
				return kv.CreateWithin(ctx, key, buf)
			}
			if rev == 0 {
				return s.create(ctx, kv, key, buf, recordWriter)
			}
			return kv.UpdateWithin(ctx, key, buf, rev)
		})
		refusedForGood := errors.Is(err, bus.ErrTooLarge) || kvErrorLasts(err)
		b.mayHaveCreated = b.mayHaveCreated || rev == 0 && sent && !refusedForGood
		switch {
		case err == nil:
			s.openGap(key, s.clock.Now().Sub(began))
			s.written.landed(key, kept, revision)
			b.written = true
			bounded.warn(s.logger, identity)
			return bounded.refused
		case errors.Is(err, errKVUnanswered):
			return spent(attempt+1, err)
		case errors.Is(err, bus.ErrTooLarge):
			return storageRefusal{op: "write", err: err}
		case kvErrorLasts(err):
			return err
		case bus.IsCASConflict(err), errors.Is(err, bus.ErrSubjectExists):
			fromLeader, refused = true, true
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

func (s *Store) countUnreadable(kv bus.KeyValue, err error, writer string) {
	if errors.Is(err, bus.ErrUnreadableSubject) {
		s.subjectGuard(kv).CountUnreadable(ciStream, writer)
	}
}

func (s *Store) create(ctx context.Context, kv bus.KeyValue, key string, value []byte, writer string) (uint64, error) {
	return bus.CreateIfAbsent(ctx, s.subjectGuard(kv), "KV_"+kv.Bucket(), "$KV."+kv.Bucket()+"."+key, writer, func(ctx context.Context, expected uint64) (uint64, error) {
		return kv.UpdateWithin(ctx, key, value, expected)
	})
}

// storedState is the record the write read, entry at revision rev, as stored decodes it. Where the
// store's own last write of key put entry (writtenRecords), it is the state that write encoded. The
// evidence is that state's.
func (s *Store) storedState(key string, entry nats.KeyValueEntry, rev uint64, stored func() (State, error)) (State, recordEvidence, error) {
	if rev != 0 {
		if st, evidence, held := s.written.take(key, rev, entry.Value()); held {
			if checkWritten != nil {
				checkWritten(key, st, func() (any, error) { return stored() })
				checkWritten(key, evidence, func() (any, error) {
					decoded, err := stored()
					return s.evidenceOf(decoded), err
				})
			}
			return st, evidence, nil
		}
	}
	st, err := stored()
	if err != nil {
		return State{}, recordEvidence{}, err
	}
	return st, s.evidenceOf(st), nil
}

func (s *Store) reconnected(ctx context.Context, deadline time.Time, lost error) bool {
	waitCtx, cancel := s.clock.WithDeadline(ctx, deadline)
	defer cancel()
	return bus.Reconnected(waitCtx, lost)
}

// sealRecord also answers st where the store may keep it as the record's decoded state, and nil where it may not (State.encode).
func sealRecord(key string, st *State, moved bool, generation uint64) ([]byte, *State, error) {
	if moved {
		st.unverify()
		if st.Generation == generation {
			bumpGeneration(st)
		}
	}
	buf, exact, err := st.encode()
	if err != nil {
		return nil, nil, err
	}
	if err := recordRefusal(key, len(buf)); err != nil {
		return nil, nil, err
	}
	if !exact {
		return buf, nil, nil
	}
	return buf, st, nil
}

type recordEvidence struct {
	generation uint64
	hash       string
	proven     bool
	replaced   []checkRunID
	observed   string
	window     windowResult
}

func (s *Store) evidenceOf(st State) recordEvidence {
	return s.evidenceFrom(st, readRuns(st, s.verdictApp))
}

func (s *Store) evidenceFrom(st State, read runsRead) recordEvidence {
	view := read.view
	evidence := recordEvidence{
		generation: st.Generation, hash: hex.EncodeToString(read.snapshot[:]),
		proven: len(read.gaps) == 0, window: s.mergeWindowResult(view.runs),
	}
	if st.holdsEveryRun() {
		evidence.replaced = s.unmerged(st, view.superseded)
	} else {
		evidence.observed = s.digestOf(observed(st, view).runs)
	}
	return evidence
}

func (s *Store) digestOf(runs []projectedRun) string {
	h := sha256.New()
	for _, run := range runs {
		if !s.mergeRun(*run.Check) {
			fmt.Fprintf(h, "run %q %d %q %q\n", run.Name, run.CheckRunID, run.Status, run.Conclusion)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Store) mergeRunIDs(st State) map[checkRunID]bool {
	merges := map[checkRunID]bool{}
	for run := range st.eachRun() {
		if run.CheckRunID > 0 && s.mergeRun(run) {
			merges[run.CheckRunID] = true
		}
	}
	return merges
}

func (s *Store) unmerged(st State, ids []checkRunID) []checkRunID {
	if len(ids) == 0 {
		return nil
	}
	merges := s.mergeRunIDs(st)
	return slices.DeleteFunc(slices.Clone(ids), func(id checkRunID) bool { return merges[id] })
}

func (s *Store) replacementsMoved(st State, before, after []checkRunID) bool {
	missing := func(ids, from []checkRunID) []checkRunID {
		return slices.DeleteFunc(slices.Clone(ids), func(id checkRunID) bool {
			_, held := slices.BinarySearch(from, id)
			return held
		})
	}
	return len(missing(after, before)) > 0 || len(s.unmerged(st, missing(before, after))) > 0
}

func (s *Store) sealChanged(key string, st *State, existing bool, before recordEvidence) ([]byte, *sealedState, error) {
	moved, read, after := s.rearmChangedReport(st, before)
	buf, sealed, err := sealRecord(key, st, existing && moved, before.generation)
	if err != nil || sealed == nil {
		return buf, nil, err
	}
	after.generation = sealed.Generation
	return buf, &sealedState{State: *sealed, evidence: after, read: read}, nil
}

// rearmChangedReport also answers what it read of st and the evidence. Both still hold for the state it
// leaves, except for the evidence's generation: it changes only fields that neither reads.
func (s *Store) rearmChangedReport(st *State, before recordEvidence) (moved bool, read runsRead, after recordEvidence) {
	read = readRuns(*st, s.verdictApp)
	after = s.evidenceFrom(*st, read)
	moved = after.hash != before.hash
	if after.window != before.window {
		st.RefusedHash = ""
		st.LastEventAt = s.clock.Now().UnixMilli()
		if st.SettledEmitted {
			rearm(st)
		}
	}
	if !moved && after.proven == before.proven && after.observed == before.observed && !s.replacementsMoved(*st, before.replaced, after.replaced) {
		return false, read, after
	}
	st.RefusedHash = ""
	rearm(st)
	if moved {
		st.unverify()
	}
	st.LastEventAt = s.clock.Now().UnixMilli()
	return moved, read, after
}

type evidenceRefusal struct {
	message string
	item    slog.Attr
	err     error
}

type boundWrite struct {
	buf              []byte
	state            *sealedState // the state buf encodes, where the path that sealed buf reports it
	refused          error
	evidenceRefusals []evidenceRefusal
	refusedStatuses  []string
	refusedNotes     []string
	refusedFor       error
	dropped          int
	droppedFor       error
}

func (w boundWrite) warn(logger *logging.Logger, head State) {
	if len(w.evidenceRefusals) == 0 && len(w.refusedStatuses) == 0 && len(w.refusedNotes) == 0 && w.dropped == 0 {
		return
	}
	attrs := []slog.Attr{
		slog.String("owner", head.Owner),
		slog.String("repo", head.Repo),
		slog.String("number", head.Number),
		slog.String("sha", head.SHA),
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

func (s *Store) atBounds(key string, stored func() (State, error), existing bool, b *batch, refused error, markOverflow bool) (boundWrite, error) {
	bounded := boundWrite{refusedStatuses: b.statuses(), refusedNotes: b.notes(), refusedFor: refused}
	fit := func(drop bool) ([]byte, error) {
		st, err := stored()
		if err != nil {
			return nil, err
		}
		before := s.evidenceOf(st)
		if drop {
			st.Statuses = nil
		}
		if !b.apply(&st, false, existing) {
			return nil, nil
		}
		buf, written, err := s.sealChanged(key, &st, existing, before)
		bounded.state = written
		return buf, err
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
	bounded.refused = fmt.Errorf("%w: %w", contracts.ErrCIRecordBound, refused)
	if markOverflow {
		bounded.buf, err = encodeOverflowed(&st)
	}
	return bounded, err
}

func encodeOverflowed(st *State) ([]byte, error) {
	st.Overflowed, st.RunsWhole = true, false
	buf, err := encodeRecord(st)
	if err != nil || len(buf) <= maxRecordBytes {
		return buf, err
	}
	st.Runs, st.JobAttempts, st.DroppedRuns = nil, nil, nil
	if buf, err = encodeRecord(st); err != nil || len(buf) <= maxOverflowedBytes {
		return buf, err
	}
	*st = State{
		Owner: st.Owner, Repo: st.Repo, Number: st.Number, SHA: st.SHA, Checks: map[string]Check{}, Suites: map[string]Suite{},
		LastEventAt: st.LastEventAt, Generation: st.Generation, EmittedCount: st.EmittedCount, SettledEmitted: st.SettledEmitted,
		Webhook: st.Webhook, WebhookAt: st.WebhookAt, Overflowed: true,
	}
	return encodeRecord(st)
}

func recordRefusal(key string, record int) error {
	if record > maxRecordBytes {
		return fmt.Errorf("%w: head %s's record would be %d bytes, past its %d-byte bound",
			bus.ErrTooLarge, key, record, maxRecordBytes)
	}
	return nil
}

func settlementRefusal(key string, settlement int) error {
	if settlement > maxSettlementBytes {
		return fmt.Errorf("%w: head %s's settlement would be %d bytes, past its %d-byte bound",
			bus.ErrTooLarge, key, settlement, maxSettlementBytes)
	}
	return nil
}

func envelopeSize(env contracts.Envelope) (int, error) {
	data, err := json.Marshal(env)
	return len(data), err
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
