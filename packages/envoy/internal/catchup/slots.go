package catchup

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// R3's leased rate slots: R_max cut into 72 slots, each a key q.<i> of envoy_context_records whose
// value names its holder's NATS Services instance, which a replica takes after a wait, renews and
// covers only inside a cutoff, all on its own monotonic clock. R6 makes these constants of the
// program, never settings.
const (
	rateSlotCount = 72
	slotRenewal   = 5 * time.Second
	slotCutoff    = 15 * time.Second
	slotTakeWait  = 20 * time.Second
	// slotDrift is d, the stated bound on the drift of a monotonic clock's rate: slotTakeWait is
	// above slotCutoff × (1 + d) ÷ (1 − d), 18.3 seconds, so a holder whose clock runs d slow stops
	// covering before a taker whose clock runs d fast writes.
	slotDrift = 0.10
	// A replica counts the instances that answer its ping of the service within slotPingWait,
	// every slotPingEvery.
	slotPingEvery = 30 * time.Second
	slotPingWait  = time.Second
	// slotAnswerWait bounds the answer to one slot read or write on the real clock, below the
	// renewal period, so a turn's writes have ended before the next turn's are due.
	slotAnswerWait = 2 * time.Second
)

// SlotsHeldSeries is the gauge of the slots a replica covers now.
const SlotsHeldSeries = "envoy_catchup_slots_held"

// slotPhase is where a replica stands with one slot (rateSlot).
type slotPhase uint8

const (
	// slotFree: the replica neither holds nor takes the slot.
	slotFree slotPhase = iota
	// slotAfterCreate: its create was acknowledged at revision; the replica renews it, conditional on
	// that revision, once due, 20 s after the create's answer arrived, and covers nothing before.
	slotAfterCreate
	// slotAfterRead: the replica read the slot holding a value at revision; it writes the slot
	// conditional on that revision once due, 20 s after that answer arrived.
	slotAfterRead
	// slotHeld: the replica holds the slot, renewing it every slotRenewal, and covers it while less
	// than slotCutoff has passed since acked.
	slotHeld
)

// rateSlot is one slot as its replica stands with it: the revision its next write is conditional
// on, when the last write of the slot whose acknowledgement arrived was sent (acked), and when a
// waiting phase's write is due.
type rateSlot struct {
	phase    slotPhase
	revision uint64
	acked    time.Duration
	due      time.Duration
}

// slotWriteKind is what a write of a slot does: a never-written slot's guarded create, a take
// conditional on the revision a take round read, or a renewal conditional on the slot's revision.
type slotWriteKind string

const (
	writeCreate  slotWriteKind = "create"
	writeTake    slotWriteKind = "take"
	writeRenewal slotWriteKind = "renewal"
)

// slotFault is what the hook rateSlotWriting makes of a write: sent, sent with its answer lost, or
// lost unsent.
type slotFault uint8

const (
	slotSent slotFault = iota
	slotAnswerLost
	slotUnsent
)

// slotOutcome is what a write of a slot came to.
type slotOutcome string

const (
	slotAcknowledged slotOutcome = "acknowledged"
	slotRefused      slotOutcome = "refused"
	slotLost         slotOutcome = "lost"
)

// slotRead is what a leader read of a slot found: its revision, 0 for a slot never written, and the
// instance its value names.
type slotRead struct {
	revision uint64
	holder   string
	ok       bool
}

// rateSlots is a replica's view of the 72 slots and the loop that takes, renews and releases them
// (run). Every read and write of a slot goes on the replica's pinned connection.
type rateSlots struct {
	s     *Service
	clock monotonic

	mu         sync.Mutex
	slots      [rateSlotCount]rateSlot
	sending    context.Context
	endSending context.CancelFunc
	// epoch counts dropAll's calls: a write sent under an earlier epoch changes no slot.
	epoch       uint64
	round       *takeRound
	subscribers []func(held int)
	notified    int
	// target is the share the replica's last ping gave it, 0 before its first, and self and ids
	// its own instance and the instances that answered that ping.
	target int
	self   string
	ids    []string
	// Tokens and coverage changes share an order because callbacks can run out of order.
	order       uint64
	loadChanges []func(held int, at time.Duration, order uint64)
	loadHeld    int
	observed    []slotChange

	// The loop's own state (run): the pinned client its last turn wrote on and the identity of
	// envoy_context_records read on it, whether the replica served at the last turn, and when the
	// next renewal and the next ping are due.
	conn        *bus.Client
	identity    string
	serving     bool
	nextRenewal time.Duration
	nextPing    time.Duration
}

// takeRound is a take round between its two reads: what the first read found of each slot, the
// shares of its ping, and when the second read is due.
type takeRound struct {
	epoch uint64
	first [rateSlotCount]slotRead
	ids   []string
	self  string
	due   time.Duration
}

func newRateSlots(s *Service, clock monotonic) *rateSlots {
	sending, endSending := context.WithCancel(context.Background())
	return &rateSlots{s: s, clock: clock, sending: sending, endSending: endSending}
}

// coversSlot reports whether the replica may admit on slot at monotonic time at: it holds the slot
// and less than slotCutoff has passed since it sent the last write of the slot whose
// acknowledgement arrived.
func (r *rateSlots) coversSlot(slot int, at time.Duration) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.coveredLocked(slot, at)
}

func (r *rateSlots) coveredLocked(slot int, at time.Duration) bool {
	held := r.slots[slot]
	return held.phase == slotHeld && at-held.acked < slotCutoff
}

// covers reports whether the replica covers any slot at at.
func (r *rateSlots) covers(at time.Duration) bool { return r.held(at) > 0 }

// heldFraction is the fraction of the 72 slots the replica covers at at.
func (r *rateSlots) heldFraction(at time.Duration) float64 {
	return float64(r.held(at)) / rateSlotCount
}

// held counts the slots the replica covers at at.
func (r *rateSlots) held(at time.Duration) int {
	r.mu.Lock()
	r.accountLocked(at)
	held := r.heldLocked(at)
	observed := r.takeObservedLocked()
	r.mu.Unlock()
	observed.tell()
	return held
}

func (r *rateSlots) heldLocked(at time.Duration) int {
	n := 0
	for i := range r.slots {
		if r.coveredLocked(i, at) {
			n++
		}
	}
	return n
}

// accountLocked refills the read buckets up to at under the slots covered before a change, and
// clampAdmissionLocked caps them to the slots covered after it, so no change of the slots refills
// time that passed before it. r.mu is held.
func (r *rateSlots) accountLocked(at time.Duration) {
	if r.s.admission != nil {
		r.s.admission.advanceLocked(at)
	}
}

func (r *rateSlots) clampAdmissionLocked(at time.Duration) {
	if r.s.admission != nil {
		at = max(at, r.s.admission.at)
		r.s.admission.clampLocked(at)
	}
	r.observeLocked(at)
}

type slotChange struct {
	held  int
	at    time.Duration
	order uint64
}

// Cutoffs retain their effective time even when a late wake discovers several at once.
func (r *rateSlots) observeLocked(at time.Duration) {
	if len(r.loadChanges) == 0 {
		return
	}
	held := r.heldLocked(at)
	if held == r.loadHeld {
		return
	}
	r.loadHeld = held
	r.order++
	r.observed = append(r.observed, slotChange{held: held, at: at, order: r.order})
}

type observedChanges struct {
	changes []slotChange
	to      []func(held int, at time.Duration, order uint64)
}

// Detaching the batch lets callbacks run without holding up admission or slot changes.
func (r *rateSlots) takeObservedLocked() observedChanges {
	if len(r.observed) == 0 {
		return observedChanges{}
	}
	o := observedChanges{changes: r.observed, to: r.loadChanges}
	r.observed = nil
	return o
}

func (o observedChanges) tell() {
	for _, c := range o.changes {
		for _, f := range o.to {
			f(c.held, c.at, c.order)
		}
	}
}

// onChange calls f with the count of slots covered each time that count changes: at an
// acknowledged take or renewal, at a release, at a cutoff and at dropAll; and at the next turn
// after retell, whatever the count.
func (r *rateSlots) onChange(f func(held int)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.subscribers = append(r.subscribers, f)
}

// notify tells each subscriber of the count covered at at, where it changed or retell asked it.
func (r *rateSlots) notify(at time.Duration) {
	r.mu.Lock()
	r.accountLocked(at)
	observed := r.takeObservedLocked()
	held := r.heldLocked(at)
	if held == r.notified {
		r.mu.Unlock()
		observed.tell()
		return
	}
	r.notified = held
	subscribers := slices.Clone(r.subscribers)
	r.mu.Unlock()
	observed.tell()
	for _, f := range subscribers {
		f(held)
	}
}

func (r *rateSlots) retell() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notified = -1
}

// dropAll drops every slot at once, and the take round under way: the replica covers none, and a
// write sent before changes none. It writes nothing, so no slot key is deleted.
func (r *rateSlots) dropAll(context.Context) {
	r.mu.Lock()
	at := r.clock.Now()
	r.accountLocked(at)
	r.endSending()
	r.sending, r.endSending = context.WithCancel(context.Background())
	r.epoch++
	r.slots = [rateSlotCount]rateSlot{}
	r.round = nil
	r.clampAdmissionLocked(at)
	observed := r.takeObservedLocked()
	r.mu.Unlock()
	observed.tell()
	r.notify(r.clock.Now())
}

// run takes, renews and releases the replica's slots until ctx ends, one turn at each wake of its
// clock (turn), and drops every slot as it ends, so a stopped replica covers none and renews none.
func (r *rateSlots) run(ctx context.Context) {
	for {
		wait := r.turn(ctx)
		select {
		case <-r.clock.After(wait):
		case <-ctx.Done():
			r.dropAll(ctx)
			return
		}
	}
}

// turn does what is due now and answers how long the loop waits for its next turn. It takes,
// renews and pings only while the replica serves; serving again after it did not, it pings at once.
func (r *rateSlots) turn(ctx context.Context) time.Duration {
	now := r.clock.Now()
	if !r.s.serving() {
		r.serving = false
		r.notify(now)
		return r.untilNext(now, now+slotRenewal, false)
	}
	if !r.serving {
		r.serving = true
		r.nextPing, r.nextRenewal = now, now
	}
	conn, err := r.s.pinned()
	if err == nil && conn != r.conn && !r.newConnection(ctx, conn) {
		err = errors.New("the identity of envoy_context_records is not read on the new pinned connection")
	}
	if err != nil {
		if now >= r.nextRenewal {
			r.nextRenewal = now + slotRenewal
		}
		r.notify(now)
		return r.untilNext(now, r.nextRenewal, false)
	}
	// A slot released at this turn's ping is not renewed in it, so its revision stops changing
	// before any taker's read in the same moment.
	if now >= r.nextPing {
		r.nextPing = now + slotPingEvery
		r.share(ctx, conn)
	}
	r.writeDue(ctx, conn, now)
	r.finishRound(ctx, conn)
	now = r.clock.Now()
	r.notify(now)
	return r.untilNext(now, min(r.nextRenewal, r.nextPing), true)
}

// untilNext is how long from now until the earliest of next, the second read of the take round
// under way, a waiting slot's write and a covered slot's cutoff. A turn that could not read or
// write (able false), with no pinned connection or while the replica serves nothing, leaves out a
// read or a write already due, which waits for a turn that can make it: else the loop would turn
// again at once, and again, until it could.
func (r *rateSlots) untilNext(now, next time.Duration, able bool) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	pending := func(due time.Duration) {
		if able || due > now {
			next = min(next, due)
		}
	}
	if r.round != nil {
		pending(r.round.due)
	}
	for i, held := range r.slots {
		switch {
		case held.phase == slotAfterCreate || held.phase == slotAfterRead:
			pending(held.due)
		case r.coveredLocked(i, now):
			next = min(next, held.acked+slotCutoff)
		}
	}
	return max(next-now, 0)
}

// newConnection reads the identity of envoy_context_records on conn, a pinned connection the
// replica has not written its slots on, before any renewal on it: an identity other than the one
// it read before, as after a restore, drops every slot, and the replica takes slots again as a
// taker does, so no renewal lands on a revision the restore reused. It reports whether it read the
// identity.
func (r *rateSlots) newConnection(ctx context.Context, conn *bus.Client) bool {
	read, cancel := context.WithTimeout(ctx, slotAnswerWait)
	defer cancel()
	status, err := conn.StreamStatus(read, contextRecordsStream, "")
	if err != nil {
		r.s.logger.Warn("catch-up reads the identity of the bucket on its new pinned connection again before it renews a slot", "error", err)
		return false
	}
	if r.identity != "" && status.ID != r.identity {
		r.s.logger.Warn("catch-up drops every rate slot: the bucket's identity changed", "bucket", native.ContextRecordsBucket, "before", r.identity, "now", status.ID)
		r.dropAll(ctx)
		r.nextPing = r.clock.Now()
	}
	r.conn, r.identity = conn, status.ID
	return true
}

// slotWrite is one write of a slot a turn sends: its kind, and the revision it is conditional on.
type slotWrite struct {
	slot     int
	kind     slotWriteKind
	revision uint64
}

// writeDue sends, all at once, every renewal due now, of each held slot every slotRenewal, and the
// write of each waiting slot whose wait has passed.
func (r *rateSlots) writeDue(ctx context.Context, conn *bus.Client, now time.Duration) {
	renew := now >= r.nextRenewal
	if renew {
		r.nextRenewal = now + slotRenewal
	}
	r.mu.Lock()
	var writes []slotWrite
	for i, held := range r.slots {
		switch {
		case held.phase == slotHeld && renew:
			writes = append(writes, slotWrite{slot: i, kind: writeRenewal, revision: held.revision})
		case held.phase == slotAfterCreate && held.due <= now:
			writes = append(writes, slotWrite{slot: i, kind: writeRenewal, revision: held.revision})
		case held.phase == slotAfterRead && held.due <= now:
			writes = append(writes, slotWrite{slot: i, kind: writeTake, revision: held.revision})
		}
	}
	epoch := r.epoch
	r.mu.Unlock()
	r.send(ctx, conn, epoch, writes)
}

// share pings the service, sets the replica's target among the instances that answered, releases
// the slots above it, and starts a take round where the replica covers or waits for fewer. A ping
// whose reply inbox or publish the server refuses stops the replica serving (servingReplyPrefix);
// one that the replica's own instance did not answer counts no share, so a replica takes no share
// of its own on a ping that answered nothing.
func (r *rateSlots) share(ctx context.Context, conn *bus.Client) {
	self, ids, ok := r.ping(ctx)
	if !ok {
		return
	}
	rank := slices.Index(ids, self)
	target := r.targetOf(len(ids), rank)
	now := r.clock.Now()
	r.mu.Lock()
	at := r.clock.Now()
	r.accountLocked(at)
	r.target, r.self, r.ids = target, self, ids
	wanted, covered := 0, 0
	for i, held := range r.slots {
		if held.phase != slotFree {
			wanted++
		}
		if r.coveredLocked(i, now) {
			covered++
		}
	}
	for i := rateSlotCount - 1; i >= 0 && wanted > target; i-- {
		if r.slots[i].phase != slotFree {
			r.slots[i] = rateSlot{}
			wanted--
		}
	}
	r.clampAdmissionLocked(at)
	pending := 0
	for _, held := range r.slots {
		if held.phase == slotAfterCreate || held.phase == slotAfterRead {
			pending++
		}
	}
	start := r.round == nil && covered+pending < target
	observed := r.takeObservedLocked()
	r.mu.Unlock()
	observed.tell()
	if start {
		r.startRound(ctx, conn, self, ids)
	}
}

// ping collects the instance ids that answer the service's ping within slotPingWait, or a test's
// (hooks.slotPingWait), sorted, and the replica's own, and reports false where the replica takes no
// share from it.
func (r *rateSlots) ping(ctx context.Context) (self string, ids []string, ok bool) {
	r.s.mu.Lock()
	answer, service := r.s.answer, r.s.service
	r.s.mu.Unlock()
	if answer == nil || service == nil {
		return "", nil, false
	}
	self = service.ID()
	ids, err := answer.PingService(ctx, ServiceName, cmp.Or(r.s.hooks.slotPingWait, slotPingWait))
	if errors.Is(err, bus.ErrPingRefused) {
		r.s.refuseReplyPrefix(err)
		return "", nil, false
	}
	if err != nil {
		r.s.logger.Warn("catch-up's ping of its replicas failed, and its share of the rate slots stays as it was", "error", err)
		return "", nil, false
	}
	if r.s.hooks.pingAnswers != nil {
		ids = r.s.hooks.pingAnswers(slices.Clone(ids))
		slices.Sort(ids)
	}
	if !slices.Contains(ids, self) {
		r.s.logger.Warn("catch-up's ping of its replicas was not answered by its own instance, so it takes no share of the rate slots from it", "instance", self, "answered", len(ids))
		return "", nil, false
	}
	return self, ids, true
}

// targetOf is the share of the replica of rank among n instances: ⌊72 ÷ n⌋, and one more where
// rank is below 72 mod n, so the shares of n instances sum to 72 exactly.
func (r *rateSlots) targetOf(n, rank int) int {
	if r.s.hooks.slotTarget != nil {
		if target, ok := r.s.hooks.slotTarget(n, rank); ok {
			return target
		}
	}
	target := rateSlotCount / n
	if rank < rateSlotCount%n {
		target++
	}
	return target
}

// startRound reads every slot at the leader, the first read of a take round, whose second read is
// due slotTakeWait after the last of these answers arrived.
func (r *rateSlots) startRound(ctx context.Context, conn *bus.Client, self string, ids []string) {
	r.mu.Lock()
	epoch := r.epoch
	r.mu.Unlock()
	first := r.readAll(ctx, conn)
	arrived := r.clock.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.epoch != epoch {
		return
	}
	r.round = &takeRound{epoch: epoch, first: first, ids: ids, self: self, due: arrived + slotTakeWait}
}

// finishRound makes the take round's second read once it is due: a slot whose revision did not
// change between the two reads is free, and one whose revision changed is held by the instance its
// value names. The free slots go in index order to the instances below their targets, in rank
// order, each the number it lacks, as every taker that read the same frees hands them out, and the
// replica sends the write of each that falls to itself at once: a take conditional on the revision
// of the first read, or a never-written slot's guarded create. Where it then still covers or waits
// for fewer slots than its target, it starts the next round at once, on the instances of its last
// ping: a round that went on with the instances of its own ping, which a replica that stopped since
// answered, would hand out by the shares of that ping round after round and never take the slots
// the stopped replica left.
func (r *rateSlots) finishRound(ctx context.Context, conn *bus.Client) {
	r.mu.Lock()
	round := r.round
	r.mu.Unlock()
	if round == nil || r.clock.Now() < round.due {
		return
	}
	second := r.readAll(ctx, conn)
	held := map[string]int{}
	var free []int
	for i := range rateSlotCount {
		first, again := round.first[i], second[i]
		switch {
		case !first.ok || !again.ok:
		case first.revision == again.revision:
			free = append(free, i)
		default:
			held[again.holder]++
		}
	}
	var mine []int
	for rank, id := range round.ids {
		lack := min(r.targetOf(len(round.ids), rank)-held[id], len(free))
		if lack <= 0 {
			continue
		}
		if id == round.self {
			mine = free[:lack]
		}
		free = free[lack:]
	}
	r.mu.Lock()
	if r.epoch != round.epoch {
		r.mu.Unlock()
		return
	}
	r.round = nil
	var writes []slotWrite
	for _, i := range mine {
		// A slot the replica waits to write is its own already, and one it renewed since the first
		// read is held: a take beside either would race its own write and refuse one of them.
		own := r.slots[i]
		if own.phase == slotAfterCreate || own.phase == slotAfterRead || (own.phase == slotHeld && own.revision != round.first[i].revision) {
			continue
		}
		if round.first[i].revision == 0 {
			writes = append(writes, slotWrite{slot: i, kind: writeCreate})
		} else {
			writes = append(writes, slotWrite{slot: i, kind: writeTake, revision: round.first[i].revision})
		}
	}
	epoch, target, self, ids := r.epoch, r.target, r.self, r.ids
	r.mu.Unlock()
	r.send(ctx, conn, epoch, writes)
	now := r.clock.Now()
	r.mu.Lock()
	count := 0
	for i, slot := range r.slots {
		if r.coveredLocked(i, now) || slot.phase == slotAfterCreate || slot.phase == slotAfterRead {
			count++
		}
	}
	r.mu.Unlock()
	if count < target {
		r.startRound(ctx, conn, self, ids)
	}
}

// readAll reads every slot at the leader on conn, all at once, each read's answer bounded by
// slotAnswerWait. A read that fails is not ok, so its slot is neither free nor held.
func (r *rateSlots) readAll(ctx context.Context, conn *bus.Client) [rateSlotCount]slotRead {
	var reads [rateSlotCount]slotRead
	var wg sync.WaitGroup
	for i := range rateSlotCount {
		wg.Go(func() {
			read, cancel := context.WithTimeout(ctx, slotAnswerWait)
			defer cancel()
			msg, err := conn.LastBySubject(read, contextRecordsStream, slotSubject(i))
			switch {
			case errors.Is(err, bus.ErrNoMessage):
				reads[i] = slotRead{ok: true}
			case err == nil:
				reads[i] = slotRead{revision: msg.Sequence, holder: string(msg.Data), ok: true}
			}
			if r.s.hooks.rateSlotReading != nil {
				reads[i] = r.s.hooks.rateSlotReading(i, reads[i])
			}
		})
	}
	wg.Wait()
	return reads
}

// send sends writes all at once on conn, the replica's own instance id the value of each, and sets
// each slot by what its write came to, unless dropAll ran after epoch.
func (r *rateSlots) send(ctx context.Context, conn *bus.Client, epoch uint64, writes []slotWrite) {
	if len(writes) == 0 {
		return
	}
	r.s.mu.Lock()
	service := r.s.service
	r.s.mu.Unlock()
	if service == nil {
		return
	}
	value := []byte(service.ID())
	var wg sync.WaitGroup
	for _, w := range writes {
		wg.Go(func() { r.write(ctx, conn, epoch, w, value) })
	}
	wg.Wait()
}

// write sends w and sets its slot by what it came to: an acknowledged take or renewal holds the slot
// from the moment the write was sent, an acknowledged create waits slotTakeWait from its answer's
// arrival before its renewal, a create over a value takes that value's slot as a written one, a
// refusal frees the slot, and a lost answer changes nothing, so a held slot counts from the write
// before it.
func (r *rateSlots) write(ctx context.Context, conn *bus.Client, epoch uint64, w slotWrite, value []byte) {
	fault := slotSent
	if r.s.hooks.rateSlotWriting != nil {
		fault = r.s.hooks.rateSlotWriting(w.slot, w.kind)
	}
	attempt, cancel := context.WithTimeout(ctx, slotAnswerWait)
	defer cancel()
	key := slotKey(w.slot)
	sent := r.clock.Now()
	var (
		revision uint64
		err      error
	)
	r.mu.Lock()
	sending, current := r.sending, r.epoch == epoch
	r.mu.Unlock()
	put := func(ctx context.Context, expected uint64) (uint64, error) {
		return conn.PublishIfLastSubjectSequenceSentWithin(ctx, sending, contextRecordsStream, bus.SubjectWrite{Subject: slotSubject(w.slot), Data: value}, "", expected)
	}
	switch {
	case !current:
		err = bus.ErrStoreUnsent
	case fault == slotUnsent:
		err = bus.ErrUnacknowledged
	case w.kind != writeCreate:
		kind := kindSlotTake
		if w.kind == writeRenewal {
			kind = kindSlotRenewal
		}
		if err = r.s.hooks.conditional(attempt, kind, slotSubject(w.slot), w.revision); err == nil {
			revision, err = put(attempt, w.revision)
		}
	case r.s.hooks.rateSlotCreate != nil && r.s.hooks.rateSlotCreate(w.slot):
		if sending.Err() != nil {
			err = bus.ErrStoreUnsent
		} else {
			revision, err = conn.PutKey(attempt, native.ContextRecordsBucket, key, value)
		}
	default:
		revision, err = r.s.createIfAbsent(attempt, conn, contextRecordsStream, slotSubject(w.slot), kindRateSlot, func(ctx context.Context, expected uint64) (uint64, error) {
			if err := r.s.hooks.conditional(ctx, kindRateSlot, slotSubject(w.slot), expected); err != nil {
				return 0, err
			}
			return put(ctx, expected)
		})
	}
	if fault == slotAnswerLost && err == nil {
		err = bus.ErrUnacknowledged
	}
	arrived := r.clock.Now()
	var exists *bus.SubjectExistsError
	outcome := slotLost
	r.mu.Lock()
	at := r.clock.Now()
	r.accountLocked(at)
	current = r.epoch == epoch
	switch {
	case err == nil:
		outcome = slotAcknowledged
		if !current {
			break
		}
		if w.kind == writeCreate {
			r.slots[w.slot] = rateSlot{phase: slotAfterCreate, revision: revision, due: arrived + slotTakeWait}
		} else {
			r.slots[w.slot] = rateSlot{phase: slotHeld, revision: revision, acked: sent}
		}
	case errors.Is(err, bus.ErrWrongLastSequence):
		outcome = slotRefused
		if current {
			r.slots[w.slot] = rateSlot{}
		}
	case w.kind == writeCreate && errors.As(err, &exists):
		outcome = slotRefused
		if current {
			r.slots[w.slot] = rateSlot{phase: slotAfterRead, revision: exists.Seq, due: arrived + slotTakeWait}
		}
	case w.kind == writeCreate:
		if current {
			r.slots[w.slot] = rateSlot{}
		}
	case current && r.slots[w.slot].phase != slotHeld:
		r.slots[w.slot].due = arrived + slotRenewal
	}
	r.clampAdmissionLocked(at)
	observed := r.takeObservedLocked()
	r.mu.Unlock()
	observed.tell()
	if r.s.hooks.rateSlotWritten != nil {
		r.s.hooks.rateSlotWritten(w.slot, w.kind, outcome)
	}
}

// slotKey is slot's key in envoy_context_records, q.<i>, and slotSubject its subject.
func slotKey(slot int) string { return "q." + strconv.Itoa(slot) }

func slotSubject(slot int) string { return keyPrefix() + slotKey(slot) }

// parseRateSlotKey answers the slot a key of envoy_context_records names: q.<i> with i from 0 to 71
// in its decimal form, with no sign and no leading zero, and nothing else.
func parseRateSlotKey(key string) (int, bool) {
	if len(key) < 2 || key[:2] != "q." {
		return 0, false
	}
	i, err := strconv.Atoi(key[2:])
	if err != nil || i < 0 || i >= rateSlotCount || strconv.Itoa(i) != key[2:] {
		return 0, false
	}
	return i, true
}
