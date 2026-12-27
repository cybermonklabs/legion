package catchup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// confirmMargin is M: the most from a sending user's expiry to the last read of its socket by the
// server that holds it, summed from R9's terms (pause 240 s, stall 155 s, flush 20 s, wall-clock
// step 60 s, whole-second truncation 2 s, clock error 2.16 s), rounded up.
const confirmMargin = 480 * time.Second

const (
	// RecordFormRefusedSeries counts each confirmation record the replica read and could not take,
	// of a form it does not know or that does not decode, after which it serves nothing.
	RecordFormRefusedSeries = "envoy_catchup_record_form_refused_total"
	// confirmRetry is the wait before the next try while e stays above the newest record the
	// writer read or stored.
	confirmRetry = time.Second
	// confirmReadEvery is the longest the writer goes without reading the newest record, so a lower
	// record that another replica stored late is passed within it.
	confirmReadEvery = 10 * time.Second
)

// Each cause keepPinned reports for an end of the pinned connection, and dialPinned for a refused
// connect and for a storage connection that had a connection event between a planned end and the
// replacement's install (confirmationPinnedEnded).
const (
	pinnedEndPlanned         = "planned"
	pinnedEndConnection      = "connection"
	pinnedEndUnreadableToken = "unreadable_token"
	pinnedEndAuthRefused     = "authorization_refused"
	pinnedEndStorageChanged  = "storage_connection_changed"
)

// confirmationRead is a copy of ENVOY_CONTROL's pass subject as the writer read it: its sequence,
// its stored time by the leader's clock, when the answer carrying it reached the replica on the
// monotonic clock, which alone the wait runs on, and the replica's wall clock then, which the record
// carries for people to read.
type confirmationRead struct {
	seq     uint64
	stored  time.Time
	arrived time.Time
	wall    time.Time
}

// record is the confirmation of r under identity, whose writer waited life + margin from r's read
// until ended, by its wall clock.
func (r confirmationRead) record(identity string, ended time.Time, life, margin time.Duration) listenerwire.CatchupVisibilityConfirmation {
	return listenerwire.CatchupVisibilityConfirmation{
		StreamID:      identity,
		Confirmed:     r.seq,
		ConfirmedAt:   r.stored,
		SendingLifeMs: uint64(life / time.Millisecond),
		MarginMs:      uint64(margin / time.Millisecond),
		WaitBegan:     r.wall.UTC(),
		WaitEnded:     ended.UTC(),
	}
}

// confirmationState is the writer's state under one identity of ENVOY_CONTROL: the copies it read
// that are younger than the wait and above e, e itself (eligible), the newest record it read or
// stored, when its last try started, whether e rose since then, and a test's confirmReadEvery and
// confirmRetry where it sets them.
type confirmationState struct {
	identity  string
	reads     []confirmationRead
	eligible  confirmationRead
	newest    listenerwire.CatchupVisibilityConfirmation
	lastTry   time.Time
	rose      bool
	readEvery time.Duration
	retry     time.Duration
}

// observe keeps read unless e is at or above it, or a read of the same copy is kept: the first read
// of a copy is the one its wait runs from.
func (s *confirmationState) observe(read confirmationRead) {
	if read.seq == 0 || read.seq <= s.eligible.seq {
		return
	}
	for _, kept := range s.reads {
		if kept.seq == read.seq {
			return
		}
	}
	s.reads = append(s.reads, read)
}

// advance raises e to the newest kept copy read at least wait before now, and drops every kept
// read at or below e.
func (s *confirmationState) advance(now time.Time, wait time.Duration) {
	for _, read := range s.reads {
		if !now.Before(read.arrived.Add(wait)) && read.seq > s.eligible.seq {
			s.eligible = read
			s.rose = true
		}
	}
	kept := s.reads[:0]
	for _, read := range s.reads {
		if read.seq > s.eligible.seq {
			kept = append(kept, read)
		}
	}
	s.reads = kept
}

// needsStore reports whether a record naming e is to be stored: e names a copy, and the newest
// record names another identity, or none, or a copy below e.
func (s *confirmationState) needsStore() bool {
	return s.eligible.seq != 0 && (s.newest.StreamID != s.identity || s.newest.Confirmed < s.eligible.seq)
}

// next is when the next try starts: now for the first try and at a rise of e, a second after the
// last try while a record is to be stored, and otherwise confirmReadEvery after it, or earlier
// where a kept read turns wait old first.
func (s *confirmationState) next(now time.Time, wait time.Duration) time.Time {
	if s.lastTry.IsZero() || s.rose {
		return now
	}
	interval := cmp.Or(s.readEvery, confirmReadEvery)
	if s.needsStore() {
		interval = cmp.Or(s.retry, confirmRetry)
	}
	due := s.lastTry.Add(interval)
	for _, read := range s.reads {
		if at := read.arrived.Add(wait); at.Before(due) {
			due = at
		}
	}
	if due.Before(now) {
		return now
	}
	return due
}

// confirmationWriter is the replica's writer of the confirmation record. generation rises at each
// start again, so a try that began before one stores nothing it prepared; resetAt is when the
// writer last dropped its reads for the pinned connection (restartConfirmation), on the monotonic
// clock, and no copy that a read begun before it found is kept.
type confirmationWriter struct {
	mu          sync.Mutex
	state       confirmationState
	generation  uint64
	resetAt     time.Time
	formRead    bool
	formBad     bool
	wake        chan struct{}
	formRefused *metrics.Counter
}

func newConfirmationWriter(registry *metrics.Registry) *confirmationWriter {
	return &confirmationWriter{
		wake:        make(chan struct{}, 1),
		formRefused: registry.NewCounter(RecordFormRefusedSeries, "Confirmation records the replica read of a form it does not know, or that did not decode, after each of which it serves, sends and stores nothing."),
	}
}

func (w *confirmationWriter) notify() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// restart drops every kept read, e and the record the writer prepared, and starts it again under
// identity, as at the replica's start.
func (w *confirmationWriter) restart(identity string) {
	w.state = confirmationState{identity: identity}
	w.generation++
}

// confirmationPinnedEnded tells the writer an end of the pinned connection, or what ended its
// replacement's claim to the reads, by its cause. A planned end keeps the writer's reads, so R9's
// bound holds across the replica's own replacement, while the storage connection stays up until
// the replacement is installed; an end the replica did not make, a refused connect while the
// replacement is dialled, and a storage connection that had any connection event in that time
// start it again (restartConfirmation): a writer hold shows to catch-up only as such an end, and
// across a hold a read made before it, or a record prepared before it, may name a copy that a
// restore no longer holds.
func (s *Service) confirmationPinnedEnded(cause string) {
	if hook := s.hooks.pinnedEnded; hook != nil {
		hook(cause)
	}
	if cause != pinnedEndPlanned {
		s.restartConfirmation()
	}
}

func (s *Service) restartConfirmation() {
	w := s.confirmation
	if w == nil {
		return
	}
	w.mu.Lock()
	w.restart("")
	w.resetAt = time.Now()
	w.mu.Unlock()
	w.notify()
}

// copyAnswered is when the answer carrying the copy at seq reached the replica, on the monotonic
// clock, after the test's hold of that answer (HoldPassAnswer).
func (s *Service) copyAnswered(ctx context.Context, seq uint64) time.Time {
	if hook := s.hooks.holdPassAnswer; hook != nil {
		hook(ctx, seq)
	}
	return time.Now()
}

// confirmCopyRead hands the writer copy, a copy the replica applied or holds applied, that a read
// begun at began found, its answer reaching the replica at at, between two reads of ENVOY_CONTROL's
// identity that answered before and after. The caller holds s.passes.mu, so the writer learns
// copies in the order the replica applies them. A read under a new identity starts the writer again
// under it. The read's wall time is the replica's clock at at, its clock now less the monotonic time
// since at, so a record's WaitBegan is when its wait began however long the walk ran after the
// answer.
func (s *Service) confirmCopyRead(before string, copy chainLink[listenerwire.CatchupPassRecord], after string, began, at time.Time) {
	if before != after {
		return
	}
	w := s.confirmation
	if w == nil {
		return
	}
	w.mu.Lock()
	if began.Before(w.resetAt) {
		w.mu.Unlock()
		return
	}
	if w.state.identity != before {
		w.restart(before)
	}
	w.state.observe(confirmationRead{seq: copy.Seq, stored: copy.Time, arrived: at, wall: s.now().Add(-time.Since(at))})
	w.mu.Unlock()
	w.notify()
}

// confirmationBounds are L and M, each a test's where it sets one.
func (s *Service) confirmationBounds() (life, margin time.Duration) {
	return cmp.Or(s.hooks.sendingLife, contracts.CatchupSendingLife), cmp.Or(s.hooks.confirmMargin, confirmMargin)
}

var errStoresHeld = errors.New("catch-up stores nothing while its hub check refuses or it reads a record of a form it cannot take")

// mayStore reports whether the replica may store now: its hub check passes (checkHub) and every
// record it read is of a form it knows, read after the check, which can wait for a connection. The
// replica's connections ask it just before each store, each retry's included (holdStores, their
// bus.WithStoreGate).
func (s *Service) mayStore(ctx context.Context) bool {
	return s.recordFormHolds() && s.checkHub(ctx) && s.recordFormHolds()
}

func (s *Service) holdStores(ctx context.Context) error {
	if !s.mayStore(ctx) {
		return errStoresHeld
	}
	return nil
}

func (s *Service) holdAnswer(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestWait)
	defer cancel()
	if err := s.holdStores(ctx); err != nil {
		return err
	}
	return ctx.Err()
}

func (s *Service) recordFormRefused() bool {
	w := s.confirmation
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.formBad
}

func (s *Service) recordFormHolds() bool {
	return !s.recordFormRefused() && s.causeHolds(servingRecordForm)
}

func (s *Service) storePermission() error {
	if s.recordFormRefused() || s.hub.refused.Load() {
		return errStoresHeld
	}
	return nil
}

// startConfirmation runs the writer (confirmationLoop) until the stop channel closes, from the
// replica's start, so it confirms during the start wait and while the replica serves nothing.
func (s *Service) startConfirmation(ctx context.Context) {
	writeCtx, stop := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
	if !s.goTracked(func() {
		defer stop()
		s.confirmationLoop(writeCtx)
	}) {
		stop()
	}
}

func (s *Service) confirmationLoop(ctx context.Context) {
	w := s.confirmation
	life, margin := s.confirmationBounds()
	for {
		s.hooks.writerTurns(ctx)
		if ctx.Err() != nil {
			return
		}
		now := time.Now()
		w.mu.Lock()
		w.state.readEvery, w.state.retry = s.hooks.confirmReadEvery, s.hooks.confirmRetry
		w.state.advance(now, life+margin)
		due := w.state.next(now, life+margin)
		if !due.After(now) {
			w.state.lastTry, w.state.rose = now, false
		}
		w.mu.Unlock()
		if due.After(now) {
			timer := time.NewTimer(due.Sub(now))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-w.wake:
				timer.Stop()
			case <-timer.C:
			}
			continue
		}
		if err := s.confirmationTry(ctx, now, life, margin); err != nil && ctx.Err() == nil {
			s.logger.Warn("catch-up's confirmation try stored nothing", "error", err)
		}
	}
}

// confirmationTry is one try of the writer, begun at started: on the pinned connection standing
// now, it reads ENVOY_CONTROL's identity and the newest record by last-by-subject at the leader,
// takes that record (a form it cannot read stops the replica), and where the record is below e,
// reads the copy at e by sequence and the identity again, and stores a record naming e once the hub
// check passes and e's read is at least L + M old, on that same pinned connection.
func (s *Service) confirmationTry(ctx context.Context, started time.Time, life, margin time.Duration) error {
	if hook := s.hooks.confirmTry; hook != nil {
		hook(started, false)
		defer hook(started, true)
	}
	w := s.confirmation
	w.mu.Lock()
	bad := w.formBad
	w.mu.Unlock()
	if bad {
		return nil
	}
	conn, err := s.pinned()
	if err != nil {
		return err
	}
	w.mu.Lock()
	generation := w.generation
	w.mu.Unlock()
	before, err := s.readPassStream(ctx, conn, native.ControlStream)
	if err != nil {
		return err
	}
	var newest listenerwire.CatchupVisibilityConfirmation
	msg, err := conn.LastBySubject(ctx, native.ControlStream, native.CatchupVisibilitySubject)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
	case err != nil:
		return fmt.Errorf("read the newest confirmation record: %w", err)
	default:
		if newest, err = listenerwire.DecodeCatchupConfirmation(msg.Data); err != nil {
			w.mu.Lock()
			w.formBad = true
			w.mu.Unlock()
			w.formRefused.Inc()
			s.setServing(servingRecordForm, false, fmt.Sprintf("the confirmation record at %d: %v", msg.Sequence, err))
			s.logger.Error("catch-up read a confirmation record it cannot take, and serves, sends and stores nothing", "seq", msg.Sequence, "error", err)
			return nil
		}
	}
	w.mu.Lock()
	firstRead := !w.formRead
	w.formRead = true
	w.mu.Unlock()
	if firstRead {
		s.setServing(servingRecordForm, true, "")
	}
	w.mu.Lock()
	if generation != w.generation || w.state.identity != before.identity {
		w.mu.Unlock()
		return nil
	}
	w.state.newest = newest
	w.state.advance(time.Now(), life+margin)
	read, store := w.state.eligible, w.state.needsStore()
	w.mu.Unlock()
	if !store {
		return nil
	}
	held, err := conn.MessageAt(ctx, native.ControlStream, read.seq)
	if errors.Is(err, bus.ErrNoMessage) {
		s.logger.Warn("catch-up's confirmation names no copy, since ENVOY_CONTROL no longer holds the copy at e", "seq", read.seq)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the copy %d the record would name: %w", read.seq, err)
	}
	if held.Subject != native.ControlPassSubject || !held.Time.Equal(read.stored) {
		return fmt.Errorf("the message at %d is no longer the copy the writer read", read.seq)
	}
	copy, err := listenerwire.DecodeCatchup[listenerwire.CatchupPassRecord](held.Data)
	if err != nil {
		return fmt.Errorf("decode the copy the confirmation would name: %w", err)
	}
	if copy.ControlStreamID != before.identity {
		return fmt.Errorf("the copy at %d names ENVOY_CONTROL %s, not the identity %s it was read under", read.seq, copy.ControlStreamID, before.identity)
	}
	after, err := s.readPassStream(ctx, conn, native.ControlStream)
	if err != nil {
		return err
	}
	if after.identity != before.identity {
		return errPassIdentityChanged
	}
	if !s.checkHub(ctx) {
		return nil
	}
	record := read.record(before.identity, s.now(), life, margin)
	if hook := s.hooks.holdRecordPublish; hook != nil {
		hook(ctx, record)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	w.mu.Lock()
	prepared := generation == w.generation && !time.Now().Before(read.arrived.Add(life+margin))
	w.mu.Unlock()
	if current, err := s.pinned(); !prepared || err != nil || current != conn || !s.mayStore(ctx) {
		return nil
	}
	record.WaitEnded = s.now().UTC()
	data, err := listenerwire.EncodeCatchup(record)
	if err != nil {
		return err
	}
	published := time.Now()
	ack, err := conn.StoreUnconditional(ctx, native.ControlStream, bus.SubjectWrite{Subject: native.CatchupVisibilitySubject, Data: data})
	acked := time.Now()
	if hook := s.hooks.recordStored; hook != nil {
		hook(started, published, acked, ack.Sequence, record, err)
	}
	if err != nil {
		if errors.Is(err, bus.ErrStreamRefused) {
			s.leaseEvents.Inc([2]string{"event", "store_refused"})
			s.logger.Warn("catch-up sending lease event", "event", "store_refused", "connection", "pinned", "record", "confirmation", "error", err)
		}
		return fmt.Errorf("store the confirmation record of %d: %w", read.seq, err)
	}
	w.mu.Lock()
	if generation == w.generation {
		w.state.newest = record
	}
	w.mu.Unlock()
	return nil
}
