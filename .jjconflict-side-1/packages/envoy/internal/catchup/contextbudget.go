package catchup

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	contextBudgetBurst         int64     = 20157440
	contextBudgetRateNumerator int64     = 3937
	contextBudgetTTL                     = 6 * time.Hour
	contextTopicHeaderBytes    int64     = 2560
	contextPartHeaderBytes     int64     = 2304
	BudgetFaultsSeries                   = "envoy_catchup_budget_faults_total"
	kindBudgetCharge           writeKind = "byte-budget-charge"
	kindBudgetRefund           writeKind = "byte-budget-refund"
)

// inFlightRetry is the retry an unavailable answer carries while a store of its change is in
// flight: that store answers by recordAttemptWait from its send, so a retry past it reads the key
// after the store's own answer and never charges it twice.
func (s *Service) inFlightRetry() time.Duration {
	return s.hooks.recordAttemptWait() + listenerwire.CatchupUnavailableRetryAfterMs*time.Millisecond
}

func refillContextBudget(balance int64, at, now uint64, speed int64) (int64, uint64) {
	if now <= at {
		return balance, at
	}
	if speed <= 0 {
		speed = 1
	}
	elapsed := now - at
	missing := contextBudgetBurst - balance
	rate := contextBudgetRateNumerator * speed
	if elapsed >= uint64((missing*4000+rate-1)/rate) {
		return contextBudgetBurst, now
	}
	return balance + int64(elapsed)*rate/4000, now
}

func contextTopicCharge(values []int) int64 {
	var charge int64
	for _, size := range values {
		charge += int64(size) + contextTopicHeaderBytes
	}
	return charge
}

func contextPartCharge(size int) int64 { return int64(size) + contextPartHeaderBytes }

// keyCharge is the charge of a store of key, one of unit's keys, that holds no value.
func keyCharge(unit contextStoreUnit, key topicKey) int64 {
	if unit.part {
		return contextPartCharge(len(key.value))
	}
	return contextTopicCharge([]int{len(key.value)})
}

func (s *Service) budgetNow() uint64 {
	now := s.now
	if s.hooks.budgetClock != nil {
		now = s.hooks.budgetClock
	}
	return uint64(max(0, now().UnixMilli()))
}

func (s *Service) budgetSpeed() int64 {
	return max(1, s.hooks.budgetSpeedUp)
}

func (s *Service) readContextBudget(ctx context.Context, conn *bus.Client, subject string) (listenerwire.CatchupContextByteBudget, uint64, error) {
	for {
		read, err := bus.ReadSubject(ctx, s.guardAPI(conn), contextRecordsStream, subject, bus.CatchupWriter)
		if err != nil {
			return listenerwire.CatchupContextByteBudget{}, 0, err
		}
		if !read.Listed || read.Marker {
			return listenerwire.CatchupContextByteBudget{Balance: contextBudgetBurst, AtMs: s.budgetNow()}, read.Seq, nil
		}
		msg, err := conn.MessageAt(ctx, contextRecordsStream, read.Seq)
		if errors.Is(err, bus.ErrNoMessage) {
			continue
		}
		if err != nil {
			return listenerwire.CatchupContextByteBudget{}, 0, err
		}
		if msg.Subject != subject || markerMessage(msg) {
			return listenerwire.CatchupContextByteBudget{}, 0, errors.New("the guarded byte-budget read returned another record")
		}
		value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextByteBudget](msg.Data)
		return value, read.Seq, err
	}
}

func (s *Service) writeContextBudget(ctx context.Context, conn *bus.Client, subject string, value listenerwire.CatchupContextByteBudget, revision uint64, kind writeKind, sent func()) (uint64, error) {
	body, err := listenerwire.EncodeCatchup(value)
	if err != nil {
		return 0, err
	}
	refusal := func(err error) error {
		if revision != 0 {
			return err
		}
		return s.budgetWriteRefusal(subject, err)
	}
	write := func(ctx context.Context, expected uint64) (uint64, error) {
		s.hooks.bucketWrites(ctx, subject)
		if kind == kindBudgetCharge {
			if err := headWriteError(ctx); err != nil {
				return 0, err
			}
			var cancel context.CancelFunc
			ctx, cancel = headWriteContext(ctx)
			defer cancel()
		}
		attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
		defer cancel()
		if err := s.hooks.conditional(attempt, writeKindAt(revision, kindBudgetFirst, kind), subject, expected); err != nil {
			return 0, refusal(err)
		}
		if err := attempt.Err(); err != nil {
			return 0, err
		}
		revision, err := conn.PublishIfLastSubjectSequenceSent(attempt, contextRecordsStream, bus.SubjectWrite{
			Subject: subject,
			Data:    body,
			Header:  map[string][]string{messageTTLHeader: {(contextBudgetTTL / time.Duration(s.budgetSpeed())).String()}},
		}, "", expected, sent)
		return revision, refusal(err)
	}
	if revision == 0 {
		return s.createIfAbsent(ctx, conn, contextRecordsStream, subject, kindBudgetFirst, write)
	}
	return write(ctx, revision)
}

type contextBudgetRequestKey struct{}

type contextBudgetRequest struct {
	s        *Service
	sid, cid string
	charges  []*contextCharge
	keys     map[string]*chargedContextKey
	planned  map[string]bool
	rate     error
	// mu guards finished, answered and the state of each charged key, which a store the request left
	// in flight settles after the request has returned (settleChargedStore).
	mu       sync.Mutex
	finished bool
	// answered is when the request answered, which a refund that a store left in flight starts
	// after that answer counts its lateness from.
	answered time.Time
}

type chargedContextKey struct {
	cost       int64
	stored     bool
	unanswered bool
	inFlight   bool
	group      *contextChargeUnit
}

type contextChargeUnit struct {
	unanswered bool
}

type contextCharge struct {
	keys map[string]*chargedContextKey
}

type contextStoreUnit struct {
	keys []topicKey
	part bool
}

type pendingContextCharge struct {
	subject string
	cost    int64
	group   int
}

func (s *Service) beginContextBudgetRequest(ctx context.Context, sid, cid string) (context.Context, *contextBudgetRequest, bool) {
	if request, ok := ctx.Value(contextBudgetRequestKey{}).(*contextBudgetRequest); ok {
		return ctx, request, false
	}
	request := &contextBudgetRequest{s: s, sid: sid, cid: cid, keys: map[string]*chargedContextKey{}, planned: map[string]bool{}}
	return context.WithValue(ctx, contextBudgetRequestKey{}, request), request, true
}

func (s *Service) chargeContextStores(ctx context.Context, conn *bus.Client, sid, cid string, units []contextStoreUnit) error {
	request, ok := ctx.Value(contextBudgetRequestKey{}).(*contextBudgetRequest)
	if !ok {
		return errors.New("context stores have no request byte-budget ledger")
	}
	costs := make([]pendingContextCharge, 0, len(units))
	seen := make(map[string]bool)
	held := make(map[string]bool)
	nextUnit, fetched := 0, 0
	// fetch reads together (readContextKeys) the keys of units[from:to] that readMore reads: each
	// unit's keys up to its text first, then the rest of each unit whose text holds no value, since
	// readMore reads no key past a text that holds one.
	fetch := func(from, to int) error {
		readHeld := func(subjects []string) error {
			reads, err := s.readContextKeys(ctx, conn, subjects)
			if err != nil {
				return err
			}
			for n, subject := range subjects {
				held[subject] = reads[n].held
			}
			return nil
		}
		unread := func(subject string) bool {
			_, done := held[subject]
			return !done && !request.planned[subject]
		}
		var upToText, pastText []string
		for _, unit := range units[from:to] {
			for _, key := range unit.keys {
				if unread(key.subject) {
					upToText = append(upToText, key.subject)
				}
				if key.text {
					break
				}
			}
		}
		if err := readHeld(upToText); err != nil {
			return err
		}
		for _, unit := range units[from:to] {
			for n, key := range unit.keys {
				if !key.text {
					continue
				}
				if !held[key.subject] {
					for _, after := range unit.keys[n+1:] {
						if unread(after.subject) {
							pastText = append(pastText, after.subject)
						}
					}
				}
				break
			}
		}
		if err := readHeld(pastText); err != nil {
			return err
		}
		fetched = to
		return nil
	}
	readMore := func() (bool, error) {
		for nextUnit < len(units) {
			n := nextUnit
			if n >= fetched {
				if err := fetch(n, n+1); err != nil {
					return false, err
				}
			}
			unit := units[n]
			nextUnit++
			before := len(costs)
			for _, key := range unit.keys {
				if request.planned[key.subject] || seen[key.subject] {
					continue
				}
				seen[key.subject] = true
				if key.text && held[key.subject] {
					break
				}
				if held[key.subject] {
					continue
				}
				costs = append(costs, pendingContextCharge{subject: key.subject, cost: keyCharge(unit, key), group: n})
			}
			if len(costs) != before {
				return true, nil
			}
		}
		return false, nil
	}
	if found, err := readMore(); err != nil {
		return err
	} else if !found {
		return nil
	}
	if request.rate != nil {
		return request.rate
	}
	subject, err := native.ContextBudgetKeySubject(sid, cid)
	if err != nil {
		return err
	}
	nonce := nonce64()
	for {
		if err := headWriteError(ctx); err != nil {
			return err
		}
		value, revision, err := s.readContextBudget(ctx, conn, subject)
		if err != nil {
			return err
		}
		value.Balance, value.AtMs = refillContextBudget(value.Balance, value.AtMs, s.budgetNow(), s.budgetSpeed())
		charge := &contextCharge{keys: map[string]*chargedContextKey{}}
		var partial bool
		for n := 0; ; {
			if n == len(costs) {
				// This loop reads the next unit before it checks the balance, and the unit after a
				// charged one only while the balance stays above 0, so it reads each unit up to the
				// first that the balance cannot reach with every unit before it, but the last, taking
				// its whole charge: fetch reads those together.
				if nextUnit < len(units) && nextUnit >= fetched {
					to := nextUnit + 1
					for room := value.Balance; to < len(units) && room > 0; to++ {
						for _, key := range units[to-1].keys {
							room -= keyCharge(units[to-1], key)
						}
					}
					if err := fetch(nextUnit, to); err != nil {
						return err
					}
				}
				found, err := readMore()
				if err != nil {
					return err
				}
				if !found {
					break
				}
			}
			if value.Balance <= 0 {
				partial = true
				break
			}
			group := new(contextChargeUnit)
			first := costs[n].group
			for n < len(costs) && costs[n].group == first {
				key := costs[n]
				charge.keys[key.subject] = &chargedContextKey{cost: key.cost, group: group}
				value.Balance -= key.cost
				n++
			}
		}
		if len(charge.keys) == 0 {
			request.rate = s.contextRate(value.Balance)
			return request.rate
		}
		value.Nonce = nonce
		_, err = s.writeContextBudget(ctx, conn, subject, value, revision, kindBudgetCharge, nil)
		switch {
		case errors.Is(err, bus.ErrUnreadableSubject):
			return err
		case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectInFlight), errors.Is(err, bus.ErrSubjectExists):
			continue
		case errors.Is(err, bus.ErrConnectionEnded):
			retryCtx, cancel := headWriteContext(ctx)
			conn, err = s.nextBudgetConnection(retryCtx, conn)
			cancel()
			if err != nil {
				return err
			}
			continue
		case errors.Is(err, bus.ErrUnacknowledged):
			readConn := conn
			readErr := error(nil)
			if !conn.Connected() {
				readConn, readErr = s.nextBudgetConnection(ctx, conn)
			}
			var again listenerwire.CatchupContextByteBudget
			if readErr == nil {
				again, _, readErr = s.readContextBudget(ctx, readConn, subject)
			}
			if readErr != nil || again.Nonce != nonce {
				s.budgetFaults.Inc([2]string{"kind", "unanswered_counted"})
			}
		case err != nil:
			return s.fullBucket(err)
		}
		request.charges = append(request.charges, charge)
		for key := range seen {
			request.planned[key] = true
		}
		// Nested store helpers must use this admission, not reject its prefix while planning again.
		for _, unit := range units[nextUnit:] {
			for _, key := range unit.keys {
				request.planned[key.subject] = true
			}
		}
		for key, entry := range charge.keys {
			request.keys[key] = entry
		}
		if !conn.Connected() {
			return bus.ErrConnectionEnded
		}
		if partial {
			request.rate = s.contextRate(value.Balance)
		}
		return nil
	}
}

func (s *Service) contextRate(balance int64) error {
	debt := max(1, -balance)
	rate := contextBudgetRateNumerator * s.budgetSpeed()
	seconds := (debt*4 + rate - 1) / rate
	return &unavailableError{reason: "context_rate", retry: time.Duration(seconds) * time.Second}
}

func (s *Service) checkChargedStore(ctx context.Context, subject string) error {
	request, ok := ctx.Value(contextBudgetRequestKey{}).(*contextBudgetRequest)
	if !ok {
		return errors.New("context stores have no request byte-budget ledger")
	}
	if request.keys[subject] != nil {
		return nil
	}
	if request.rate != nil {
		return request.rate
	}
	return fmt.Errorf("the new key %s has no admitted byte charge", subject)
}

func (s *Service) contextStoreAcknowledged(ctx context.Context, subject string) {
	if request, ok := ctx.Value(contextBudgetRequestKey{}).(*contextBudgetRequest); ok {
		if key := request.keys[subject]; key != nil {
			request.mu.Lock()
			request.acknowledgedLocked(key)
			request.mu.Unlock()
		}
	}
}

func (s *Service) contextStoreUnanswered(ctx context.Context, subjects []string) {
	request, ok := ctx.Value(contextBudgetRequestKey{}).(*contextBudgetRequest)
	if !ok {
		return
	}
	request.mu.Lock()
	defer request.mu.Unlock()
	for _, subject := range subjects {
		if key := request.keys[subject]; key != nil {
			request.unansweredLocked(key)
		}
	}
}

func (r *contextBudgetRequest) acknowledgedLocked(key *chargedContextKey) {
	if !key.unanswered {
		key.stored = true
	}
}

func (r *contextBudgetRequest) unansweredLocked(key *chargedContextKey) {
	key.unanswered, key.stored = true, false
	if !key.group.unanswered {
		key.group.unanswered = true
		r.s.budgetFaults.Inc([2]string{"kind", "store_unanswered"})
	}
}

// sendChargedStore runs send, the one send of a store of the charged keys on subjects, under an
// attempt bounded by recordAttemptWait from the send and not by ctx, and answers its error. send
// calls dispatched just before it hands its write to the connection: a write dispatched once ctx
// has ended, request_time or the stop, is not sent, since dispatched ends its attempt, so a change
// answered sends no further write and the charge of the store, which stored nothing, is refunded.
// At ctx's end it answers ctx's error at once and leaves the store in flight: the change's answer
// does not wait for the store, and the charge of the store's keys follows the store's own answer
// (settleChargedStore), which the drain waits for.
func (s *Service) sendChargedStore(ctx context.Context, subjects []string, send func(attempt context.Context, dispatched func()) error) error {
	request, ok := ctx.Value(contextBudgetRequestKey{}).(*contextBudgetRequest)
	if !ok {
		return errors.New("context stores have no request byte-budget ledger")
	}
	if err := headWriteError(ctx); err != nil {
		return err
	}
	keys := make([]*chargedContextKey, 0, len(subjects))
	for _, subject := range subjects {
		if key := request.keys[subject]; key != nil {
			keys = append(keys, key)
		}
	}
	request.mu.Lock()
	for _, key := range keys {
		key.inFlight = true
	}
	request.mu.Unlock()
	s.refunds.mu.Lock()
	s.refunds.inFlight++
	s.refunds.signal()
	s.refunds.mu.Unlock()
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.hooks.recordAttemptWait())
	attempt, unsent := context.WithCancelCause(bounded)
	deadline, _ := attempt.Deadline()
	dispatched := func() {
		if err := headWriteError(ctx); err != nil {
			unsent(err)
		}
	}
	answered := make(chan error, 1)
	go func() {
		defer cancel()
		defer unsent(nil)
		answered <- send(attempt, dispatched)
	}()
	var err error
	select {
	case err = <-answered:
	case <-ctx.Done():
		select {
		case err = <-answered:
		default:
			go s.settleChargedStore(request, keys, deadline, answered)
			return ctx.Err()
		}
	}
	request.mu.Lock()
	for _, key := range keys {
		key.inFlight = false
	}
	request.mu.Unlock()
	s.endInFlightStore()
	return err
}

// settleChargedStore decides the charge of keys, those of a store whose change answered without
// it, from the store's answer on answered: kept where it landed, refunded where it was refused, and
// refunded and counted store_unanswered where it went unanswered, as for a store answered in time.
// No answer by deadline, the attempt's bound, is unanswered whatever comes later, so the drain
// waits for no store past it. finish leaves keys in flight to this, so once finish has run it
// starts their refund itself, before the drain can end.
func (s *Service) settleChargedStore(request *contextBudgetRequest, keys []*chargedContextKey, deadline time.Time, answered <-chan error) {
	bound := time.NewTimer(time.Until(deadline))
	defer bound.Stop()
	var err error
	select {
	case err = <-answered:
	case <-bound.C:
		err = bus.ErrUnacknowledged
	}
	var refund int64
	request.mu.Lock()
	for _, key := range keys {
		switch {
		case err == nil:
			request.acknowledgedLocked(key)
		case errors.Is(err, bus.ErrUnacknowledged):
			request.unansweredLocked(key)
		}
		key.inFlight = false
		if request.finished && !key.stored {
			refund += key.cost
		}
	}
	answeredAt := request.answered
	request.mu.Unlock()
	if refund > 0 {
		s.startContextRefund(request.sid, request.cid, refund, answeredAt)
	}
	s.endInFlightStore()
}

func (s *Service) endInFlightStore() {
	s.refunds.mu.Lock()
	s.refunds.inFlight--
	s.refunds.signal()
	s.refunds.mu.Unlock()
}

// storeInFlight reports whether a store the request left at its answer is still in flight.
func (r *contextBudgetRequest) storeInFlight() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, key := range r.keys {
		if key.inFlight {
			return true
		}
	}
	return false
}

func (r *contextBudgetRequest) finish(answered time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished {
		return
	}
	r.finished, r.answered = true, answered
	for _, charge := range r.charges {
		var amount int64
		for _, key := range charge.keys {
			if !key.stored && !key.inFlight {
				amount += key.cost
			}
		}
		if amount > 0 {
			r.s.startContextRefund(r.sid, r.cid, amount, answered)
		}
	}
}

type contextRefund struct {
	sid, cid string
	charge   int64
	answered time.Time
	cancel   context.CancelFunc
	mu       sync.Mutex
	nonce    string
	finished bool
}

type contextRefunds struct {
	mu      sync.Mutex
	pending map[*contextRefund]struct{}
	// inFlight counts the charged stores in flight (sendChargedStore), whose answers may start
	// refunds the drain must send.
	inFlight int
	changed  chan struct{}
	draining bool
}

func (r *contextRefunds) signal() {
	if r.changed != nil {
		close(r.changed)
	}
	r.changed = make(chan struct{})
}

func (s *Service) startContextRefund(sid, cid string, charge int64, answered time.Time) {
	ctx, cancel := context.WithCancel(context.Background())
	refund := &contextRefund{sid: sid, cid: cid, charge: charge, answered: answered, cancel: cancel}
	s.refunds.mu.Lock()
	if s.refunds.pending == nil {
		s.refunds.pending = make(map[*contextRefund]struct{})
	}
	if s.refunds.draining {
		s.refunds.mu.Unlock()
		s.endContextRefund(refund, "refund_dropped")
		return
	}
	s.refunds.pending[refund] = struct{}{}
	s.refunds.signal()
	s.refunds.mu.Unlock()
	go s.runContextRefund(ctx, refund)
}

func (s *Service) endContextRefund(refund *contextRefund, kind string) {
	refund.mu.Lock()
	defer refund.mu.Unlock()
	if refund.finished {
		return
	}
	refund.finished = true
	refund.cancel()
	s.budgetFaults.Inc([2]string{"kind", kind})
	if kind == "refunded" {
		if time.Since(refund.answered) > time.Second {
			s.budgetFaults.Inc([2]string{"kind", "refund_late"})
		}
	} else {
		s.logger.Error("budget refund lost", "kind", kind, "sid", refund.sid, "ctx", refund.cid, "charge", refund.charge, "nonce", refund.nonce)
	}
	s.refunds.mu.Lock()
	delete(s.refunds.pending, refund)
	s.refunds.signal()
	s.refunds.mu.Unlock()
}

func (s *Service) nextBudgetConnection(ctx context.Context, previous *bus.Client) (*bus.Client, error) {
	for {
		conn, err := s.finishingPinned()
		if err == nil && conn != previous {
			return conn, nil
		}
		if !budgetRetryWait(ctx) {
			return nil, ctx.Err()
		}
	}
}

func (s *Service) runContextRefund(ctx context.Context, refund *contextRefund) {
	subject, err := native.ContextBudgetKeySubject(refund.sid, refund.cid)
	if err != nil {
		s.endContextRefund(refund, "refund_unknown")
		return
	}
	for ctx.Err() == nil {
		conn, err := s.finishingPinned()
		if err != nil {
			if !budgetRetryWait(ctx) {
				return
			}
			continue
		}
		value, revision, err := s.readContextBudget(ctx, conn, subject)
		if err != nil {
			if !budgetRetryWait(ctx) {
				return
			}
			continue
		}
		value.Balance, value.AtMs = refillContextBudget(value.Balance, value.AtMs, s.budgetNow(), s.budgetSpeed())
		value.Balance = min(contextBudgetBurst, value.Balance+refund.charge)
		value.Nonce = nonce64()
		refund.mu.Lock()
		lastSent := refund.nonce
		refund.mu.Unlock()
		_, err = s.writeContextBudget(ctx, conn, subject, value, revision, kindBudgetRefund, func() {
			refund.mu.Lock()
			if !refund.finished {
				refund.nonce = value.Nonce
			}
			refund.mu.Unlock()
		})
		if errors.Is(err, bus.ErrReconnecting) || errors.Is(err, bus.ErrTooLarge) {
			refund.mu.Lock()
			if !refund.finished {
				refund.nonce = lastSent
			}
			refund.mu.Unlock()
		}
		switch {
		case err == nil:
			s.endContextRefund(refund, "refunded")
			return
		case errors.Is(err, bus.ErrUnacknowledged):
			readErr := error(nil)
			if !conn.Connected() {
				conn, readErr = s.nextBudgetConnection(ctx, conn)
			}
			var again listenerwire.CatchupContextByteBudget
			if readErr == nil {
				again, _, readErr = s.readContextBudget(ctx, conn, subject)
			}
			if ctx.Err() != nil {
				return
			}
			if readErr != nil || again.Nonce != value.Nonce {
				s.endContextRefund(refund, "refund_unknown")
			} else {
				s.endContextRefund(refund, "refunded")
			}
			return
		default:
			if !budgetRetryWait(ctx) {
				return
			}
		}
	}
}

func budgetRetryWait(ctx context.Context) bool {
	timer := time.NewTimer(10 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// drainContextRefunds waits, until ctx ends, for each pending refund and each charged store in
// flight, which answers by recordAttemptWait from its send, and so for the refunds those answers
// start; only then does a refund started count refund_dropped unsent.
func (s *Service) drainContextRefunds(ctx context.Context) {
	for {
		s.refunds.mu.Lock()
		if len(s.refunds.pending) == 0 && s.refunds.inFlight == 0 {
			s.refunds.draining = true
			s.refunds.mu.Unlock()
			return
		}
		changed := s.refunds.changed
		s.refunds.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			s.dropContextRefunds()
			return
		}
	}
}

// DiscardPendingRefunds finalizes refunds locally before a program exits on its drain deadline,
// even when the outer drain bound returned before Stop reached its own deadline branch.
func (s *Service) DiscardPendingRefunds() {
	s.dropContextRefunds()
}

func (s *Service) dropContextRefunds() {
	s.refunds.mu.Lock()
	s.refunds.draining = true
	pending := make([]*contextRefund, 0, len(s.refunds.pending))
	for refund := range s.refunds.pending {
		pending = append(pending, refund)
	}
	s.refunds.mu.Unlock()
	for _, refund := range pending {
		s.endContextRefund(refund, "refund_dropped")
	}
}

func contextTopicUnits(sid, cid string, topics []string) ([]contextStoreUnit, error) {
	units := make([]contextStoreUnit, 0, len(topics))
	for _, topic := range topics {
		keys, err := topicKeys(sid, cid, topic)
		if err != nil {
			return nil, err
		}
		units = append(units, contextStoreUnit{keys: keys})
	}
	return units, nil
}

func contextAuthorityUnits(sid, cid, scope string, readOnly bool, projects []string) ([]contextStoreUnit, error) {
	parts, err := listenerwire.EncodeCatchupAuthorityParts(sid, scope, readOnly, projects)
	if err != nil {
		return nil, err
	}
	units := make([]contextStoreUnit, 0, len(parts))
	for n, part := range parts {
		key, err := native.ContextAuthorityKeySubject(sid, cid, uint64(n))
		if err != nil {
			return nil, err
		}
		units = append(units, contextStoreUnit{keys: []topicKey{{subject: key, value: part}}, part: true})
	}
	return units, nil
}

func contextPartUnits(sid, cid string, request native.ContextPartRequest, follows bool) ([]contextStoreUnit, error) {
	units := make([]contextStoreUnit, 0, len(request.Items))
	for _, item := range request.Items {
		switch item.Kind {
		case native.ContextPartTopicText:
			topic, err := listenerwire.DecodeCatchupTopicText(item.Bytes)
			if err != nil {
				return nil, err
			}
			if follows {
				keys, err := topicKeys(sid, cid, topic)
				if err != nil {
					return nil, err
				}
				units = append(units, contextStoreUnit{keys: keys})
			} else {
				digest, err := native.TopicDigest(topic)
				if err != nil {
					return nil, err
				}
				key, err := native.ContextTopicKeySubject(sid, cid, digest)
				if err != nil {
					return nil, err
				}
				units = append(units, contextStoreUnit{keys: []topicKey{{subject: key, value: item.Bytes}}})
			}
		case native.ContextPartStagedAuthorityPart:
			key, err := native.ContextStagedKeySubject(sid, cid, request.Change, item.Index)
			if err != nil {
				return nil, err
			}
			units = append(units, contextStoreUnit{keys: []topicKey{{subject: key, value: item.Bytes}}, part: true})
		default:
			return nil, fmt.Errorf("unknown context part kind %q", item.Kind)
		}
	}
	return units, nil
}

func (s *Service) budgetWriteRefusal(subject string, err error) error {
	if errors.Is(err, bus.ErrUnreadableSubject) || !errors.Is(err, bus.ErrLastSequenceZero) {
		return err
	}
	s.countUnreadable(contextRecordsStream)
	return fmt.Errorf("%w: %w", &bus.UnreadableSubjectError{Stream: contextRecordsStream, Subject: subject}, err)
}
