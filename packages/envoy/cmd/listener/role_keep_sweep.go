package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
)

const roleKeepSweepHandovers = 16

func keptCopySweepWarnAge(window time.Duration) time.Duration {
	return max(window, roleKeepWindow) + time.Hour
}

const roleKeepWakeMargin = 20 * time.Minute

func startKeptRoleSweep(ctx context.Context, cfg listenerDeliveryHandlerConfig, interval, phase time.Duration) <-chan struct{} {
	if cfg.edge != nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	sweep := newKeptRoleSweep()
	return startSweep(ctx, cfg.clk(), interval, phase, func(ctx context.Context) { sweepKeptRoleLanes(ctx, cfg, sweep) })
}

// keptRoleSweep is one listener's kept-role sweep. Each pass reads only the kept messages the
// stream stored since the last completed pass read through (through), and carries in held, by
// exact sequence, every copy at or below through whose lane's cursor had not passed it. No read
// of a pass starts at the oldest copy a lane holds, so a copy no drain ends holds no pass's reads
// back: a filtered read of the stream walks every block from its start to its next match under
// the stream's read lock (nats-server's LoadNextMsg), and every publish waits behind it.
type keptRoleSweep struct {
	slots     chan struct{}
	stream    string
	through   uint64
	throughAt time.Time
	held      keptCopyWalk
	// from is the oldest sequence a held copy or open range rests at, or through+1: every kept
	// copy below it was passed by its lane's cursor when the last completed pass read the lane.
	from    uint64
	adopted bool
}

// keptOpenRange is a lane's stretch, from through through, whose copies past the lane's cursor
// a pass did not name: a pass that started with no recorded state names each lane's copies from
// its cursor up to the scan bound, and a reader reads the rest of the stretch by the lane's
// subject.
type keptOpenRange struct {
	from, through uint64
}

func newKeptRoleSweep() *keptRoleSweep {
	return &keptRoleSweep{slots: make(chan struct{}, roleKeepSweepHandovers)}
}

func sweepKeptRoleLanes(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) {
	last, ok := sweep.begin(ctx, cfg)
	if !ok {
		return
	}
	if sweep.through == 0 {
		cfg.keptIndex.clear()
		if !sweep.adopt(ctx, cfg, last) {
			return
		}
	}
	completed := false
	defer func() {
		if !completed {
			sweep.unstage()
		}
	}()
	end, endAt, ok := keptEnd(ctx, cfg)
	if !ok {
		return
	}
	var walk keptCopyWalk
	var err error
	if sweep.through == 0 {
		walk, err = seedKeptCopies(ctx, cfg, sweep.stream, end)
	} else {
		walk, err = walkKeptCopies(ctx, cfg.client, sweep.through+1, end)
	}
	cfg.roleKeptSweepWalked.Add(int64(walk.copies))
	walked := err == nil
	if err != nil && ctx.Err() == nil {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the kept copies",
			slog.Uint64("from", sweep.through+1),
			slog.Int("read", walk.copies),
			slog.String("error", err.Error()))
	}
	through, throughAt := sweep.through, sweep.throughAt
	if end >= through {
		through, throughAt = end, endAt
	}
	walk = sweep.held.before(walk)
	if walked {
		cfg.keptIndex.publish(walk, through, throughAt, sweep.stream)
	}
	taken := takenRoles(ctx, cfg)
	lanes := walk.roleLanes()
	roleNames := make([]string, 0, len(lanes)+len(taken))
	for role := range lanes {
		roleNames = append(roleNames, role)
	}
	for role := range taken {
		if _, found := lanes[role]; !found {
			roleNames = append(roleNames, role)
		}
	}
	slices.Sort(roleNames)
	var hold keptSweepHold
	for _, role := range roleNames {
		if ctx.Err() != nil {
			return
		}
		select {
		case sweep.slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		var left []keptLane
		for _, keepFor := range lanes[role] {
			lane := keptLane{role: role, keepFor: keepFor}
			if laneHasCopiesLeft(ctx, cfg, lane, walk.lanes[role][keepFor], walk.open[lane], &hold) {
				left = append(left, lane)
			}
		}
		records, takenRole := taken[role]
		if !takenRole && len(left) == 0 {
			<-sweep.slots
			continue
		}
		release, held := cfg.roleKeepDrains.tryHold(role)
		if !held {
			<-sweep.slots
			continue
		}
		admitted := cfg.roleKeepDrains.run(func(context.Context) {
			waiting := handOverSweptRole(ctx, cfg, role, records, left, release)
			if len(waiting) != 0 {
				raiseKeptRoleWake(ctx, cfg, role, waiting)
			}
			<-sweep.slots
		})
		if !admitted {
			release()
			<-sweep.slots
			return
		}
	}
	if !walked || ctx.Err() != nil {
		return
	}
	if len(hold.lanes) != 0 {
		firstCtx, cancelFirst := context.WithTimeout(ctx, keptLaneHeadReadBound())
		first, err := cfg.client.FirstStoredSequence(firstCtx)
		cancelFirst()
		if err != nil {
			cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep could not read the stream's first sequence, so it holds every copy its lane-head reads left it",
				slog.String("role", hold.role),
				slog.Uint64("sequence", hold.kept.seq),
				slog.String("error", err.Error()))
		} else {
			hold.leaveOutCopiesThatLeft(first)
		}
	}
	if ctx.Err() != nil {
		return
	}
	sweep.advance(cfg, walk.copies, hold, through, throughAt)
	cfg.keptIndex.publish(sweep.held, sweep.through, sweep.throughAt, sweep.stream)
	sweep.record(ctx, cfg)
	completed = true
	sweep.adopted = false
}

// unstage drops the state a pass adopted from the record when the pass does not complete, so the
// next pass reads the record, and checks it, again.
func (s *keptRoleSweep) unstage() {
	if s.adopted {
		stream := s.stream
		s.reset()
		s.stream = stream
	}
}

// seedKeptCopies is the first pass's read when no pass recorded its state: it lists the kept
// lanes from the stream's per-subject index (filtered STREAM.INFO), reads each lane's last copy
// and cursor by subject, and reads a lane by subject from its cursor only when the lane holds a
// copy past it. No read walks the stream from its start under the whole kept prefix.
func seedKeptCopies(ctx context.Context, cfg listenerDeliveryHandlerConfig, stream string, end uint64) (keptCopyWalk, error) {
	var walk keptCopyWalk
	if end == 0 {
		return walk, nil
	}
	subjects, err := cfg.client.KeptLaneSubjects(ctx, stream, end)
	if err != nil {
		return walk, fmt.Errorf("list the kept lanes: %w", err)
	}
	for _, subject := range subjects {
		lane, ok := keptLaneOf(subject)
		if !ok {
			continue
		}
		if err := ctx.Err(); err != nil {
			return walk, err
		}
		headCtx, cancelHead := context.WithTimeout(ctx, keptLaneHeadReadBound())
		head, err := readKeptLaneHead(headCtx, cfg.client, lane)
		cancelHead()
		if err != nil || head.last == 0 {
			// The lane is listed, yet no read told its last copy or how far its cursor passed (the
			// server answers no message for a block it cannot read): the pass names the lane's copies
			// from its first, as a read by subject from the stream's start goes straight to the
			// subject's first block, and what it cannot name stays open.
			head = keptLaneHead{last: end, left: true}
		}
		stop := min(end, head.last)
		if !head.left || head.cursor.Kept >= stop {
			continue
		}
		// A read by subject past the lane's last copy ends at the block that read starts in, and
		// one from the cursor walks only the blocks between the cursor's copy and the lane's next.
		next := head.cursor.Kept + 1
		for range cfg.keptScanBound() {
			if next > stop {
				break
			}
			stored, err := cfg.client.NextStoredMessage(ctx, subject, next)
			if err == nil && stored.Sequence > stop {
				next = stop + 1
				break
			}
			if errors.Is(err, nats.ErrMsgNotFound) {
				// An answer of no message below a copy the lane was read to hold proves nothing.
				break
			}
			if err != nil {
				return walk, fmt.Errorf("read role %s's kept lane from %d: %w", lane.role, next, err)
			}
			walk.add(lane, walkedKeptCopy{seq: stored.Sequence, stored: stored.Time, window: keptCopyWindow(stored)})
			walk.copies++
			next = stored.Sequence + 1
		}
		if next <= stop {
			walk.openLane(lane, keptOpenRange{from: next, through: stop})
		}
	}
	return walk, nil
}

func keptEnd(ctx context.Context, cfg listenerDeliveryHandlerConfig) (uint64, time.Time, bool) {
	const filter = bus.KeptTopicPrefix + ">"
	end, err := cfg.client.LastStoredSequence(ctx, filter)
	if err == nil && end != 0 {
		var stored bus.StoredMessage
		stored, err = cfg.client.StoredMessageAt(ctx, end)
		if err == nil {
			return end, stored.Time, true
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the last kept message, which its walk reads through",
				slog.Uint64("sequence", end),
				slog.String("error", err.Error()))
		}
		return 0, time.Time{}, false
	}
	return 0, time.Time{}, true
}

type walkedKeptCopy struct {
	seq    uint64
	stored time.Time
	window time.Duration
}

type keptCopyWalk struct {
	lanes  map[string]map[time.Duration][]walkedKeptCopy
	open   map[keptLane]keptOpenRange
	copies int
	last   walkedKeptCopy
}

func walkKeptCopies(ctx context.Context, client *bus.Client, from, last uint64) (keptCopyWalk, error) {
	var walk keptCopyWalk
	if last == 0 || last < from || from == 0 {
		return walk, nil
	}
	const filter = bus.KeptTopicPrefix + ">"
	for next := from; next <= last; {
		stored, err := client.NextStoredMessage(ctx, filter, next)
		if err == nil && stored.Sequence > last {
			break
		}
		if errors.Is(err, nats.ErrMsgNotFound) {
			return walk, fmt.Errorf("read the kept copies on %s from %d: the stream answered none though it holds one at %d, so the walk does not cover the range", filter, next, last)
		}
		if err != nil {
			return walk, fmt.Errorf("read the kept copies on %s from %d: %w", filter, next, err)
		}
		next = stored.Sequence + 1
		lane, ok := keptLaneOf(stored.Subject)
		if !ok {
			continue
		}
		walk.add(lane, walkedKeptCopy{seq: stored.Sequence, stored: stored.Time, window: keptCopyWindow(stored)})
		walk.copies++
	}
	return walk, nil
}

func (w *keptCopyWalk) add(lane keptLane, walked walkedKeptCopy) {
	if walked.seq > w.last.seq {
		w.last = walked
	}
	if w.lanes == nil {
		w.lanes = make(map[string]map[time.Duration][]walkedKeptCopy)
	}
	lanes := w.lanes[lane.role]
	if lanes == nil {
		lanes = make(map[time.Duration][]walkedKeptCopy)
		w.lanes[lane.role] = lanes
	}
	lanes[lane.keepFor] = append(lanes[lane.keepFor], walked)
}

func (w *keptCopyWalk) openLane(lane keptLane, open keptOpenRange) {
	if w.open == nil {
		w.open = make(map[keptLane]keptOpenRange)
	}
	w.open[lane] = open
}

// roleLanes lists, for each role, the keep times of its lanes that hold a named copy or an open
// range, in order.
func (w keptCopyWalk) roleLanes() map[string][]time.Duration {
	lanes := make(map[string][]time.Duration, len(w.lanes))
	for role, byKeep := range w.lanes {
		lanes[role] = slices.Sorted(maps.Keys(byKeep))
	}
	for lane := range w.open {
		if !slices.Contains(lanes[lane.role], lane.keepFor) {
			lanes[lane.role] = append(lanes[lane.role], lane.keepFor)
			slices.Sort(lanes[lane.role])
		}
	}
	return lanes
}

// view is lane's part of w, as a drain reads it.
func (w keptCopyWalk) view(lane keptLane, stream string, through uint64, throughAt time.Time) keptIndexView {
	view := keptIndexView{ready: stream != "", stream: stream, through: through, throughAt: throughAt, open: w.open[lane]}
	for _, walked := range w.lanes[lane.role][lane.keepFor] {
		view.copies = append(view.copies, walked.seq)
	}
	return view
}

func nextStoredThrough(ctx context.Context, client *bus.Client, subject string, next, last uint64) (bus.StoredMessage, error) {
	stored, err := client.NextStoredMessage(ctx, subject, next)
	if err == nil && last != 0 && stored.Sequence > last {
		return bus.StoredMessage{}, nats.ErrMsgNotFound
	}
	return stored, err
}

const (
	keptSweepHoldLeft   = "copies_left"
	keptSweepHoldUnread = "head_unread"
)

// keptSweepHold is what a pass's lane-head reads leave held: each lane's copies past its cursor
// and open range, and the oldest held copy, which the pass reports.
type keptSweepHold struct {
	kept         walkedKeptCopy
	role, reason string
	lanes        []keptSweepHeldLane
}

type keptSweepHeldLane struct {
	lane   keptLane
	reason string
	copies []walkedKeptCopy
	open   keptOpenRange
}

func (h *keptSweepHold) at(lane keptLane, reason string, copies []walkedKeptCopy, open keptOpenRange) {
	h.lanes = append(h.lanes, keptSweepHeldLane{lane: lane, reason: reason, copies: copies, open: open})
	h.note(lane.role, reason, copies)
}

func (h *keptSweepHold) note(role, reason string, copies []walkedKeptCopy) {
	if len(copies) != 0 && (h.kept.seq == 0 || copies[0].seq < h.kept.seq) {
		h.kept, h.role, h.reason = copies[0], role, reason
	}
}

// leaveOutCopiesThatLeft drops every held copy, and every open stretch, below first, the stream's
// first sequence: the stream removed them by age.
func (h *keptSweepHold) leaveOutCopiesThatLeft(first uint64) {
	h.kept, h.role, h.reason = walkedKeptCopy{}, "", ""
	lanes := h.lanes[:0]
	for _, held := range h.lanes {
		stored, _ := slices.BinarySearchFunc(held.copies, first, func(c walkedKeptCopy, seq uint64) int { return cmp.Compare(c.seq, seq) })
		held.copies = held.copies[stored:]
		if held.open.from != 0 {
			held.open.from = max(held.open.from, first)
			if held.open.from > held.open.through {
				held.open = keptOpenRange{}
			}
		}
		if len(held.copies) == 0 && held.open.from == 0 {
			continue
		}
		lanes = append(lanes, held)
		h.note(held.lane.role, held.reason, held.copies)
	}
	h.lanes = lanes
}

func laneHasCopiesLeft(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, walked []walkedKeptCopy, open keptOpenRange, hold *keptSweepHold) bool {
	if len(walked) == 0 && open.from == 0 {
		return false
	}
	headCtx, cancelHead := context.WithTimeout(ctx, keptLaneHeadReadBound())
	head, err := readKeptLaneHead(headCtx, cfg.client, lane)
	cancelHead()
	if err != nil {
		hold.at(lane, keptSweepHoldUnread, walked, open)
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep could not read a role's kept lane",
			slog.String("role", lane.role),
			slog.String("error", err.Error()))
		return false
	}
	var left []walkedKeptCopy
	if first := slices.IndexFunc(walked, func(c walkedKeptCopy) bool { return c.seq > head.cursor.Kept }); first >= 0 {
		left = walked[first:]
	}
	if open.from != 0 {
		open.from = max(open.from, head.cursor.Kept+1)
		if open.from > open.through {
			open = keptOpenRange{}
		}
	}
	if len(left) != 0 || open.from != 0 {
		hold.at(lane, keptSweepHoldLeft, left, open)
	}
	if !head.left {
		return false
	}
	cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep found copies left on a role's kept lane",
		slog.String("role", lane.role),
		slog.Uint64("kept", head.cursor.Kept),
		slog.Uint64("last", head.last))
	return true
}

func (s *keptRoleSweep) reset() {
	s.from, s.through, s.throughAt, s.held, s.adopted = 0, 0, time.Time{}, keptCopyWalk{}, false
}

func (s *keptRoleSweep) begin(ctx context.Context, cfg listenerDeliveryHandlerConfig) (uint64, bool) {
	stream, last, err := cfg.client.StreamIDAndLastSequence(ctx)
	if errors.Is(err, bus.ErrNoStreamID) {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep found the stream carrying no identity, so it records nothing another listener starts from",
			slog.Uint64("through", s.through))
		stream, err = "", nil
	}
	switch {
	case err != nil:
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the stream's identity",
				slog.String("error", err.Error()))
		}
		return 0, false
	case stream != s.stream:
		s.reset()
		s.stream = stream
		return last, true
	case last < s.through:
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep found the stream ending before the sequence its last pass read through (its sequences went back), so it starts again from the state a pass recorded that the stream still holds, or from each kept lane's cursor",
			slog.Uint64("through", s.through),
			slog.Uint64("last", last),
			slog.String("stream", stream))
		s.reset()
		return last, true
	case s.through == 0:
		return last, true
	}
	stands, err := storedAtStands(ctx, cfg.client, s.through, s.throughAt)
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read back the message its last pass read through",
				slog.Uint64("sequence", s.through),
				slog.String("error", err.Error()))
		}
		return 0, false
	}
	if !stands {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's last pass read through a message the stream no longer holds at its sequence (its sequences went back), so it starts again from the state a pass recorded that the stream still holds, or from each kept lane's cursor",
			slog.Uint64("through", s.through),
			slog.String("stream", stream))
		s.reset()
	}
	return last, true
}

// adopt takes the state the last completed pass of any listener recorded, when the stream still
// holds what that pass read; with none, the pass seeds its state from each lane's cursor.
func (s *keptRoleSweep) adopt(ctx context.Context, cfg listenerDeliveryHandlerConfig, last uint64) bool {
	state, found, err := recordedSweep(ctx, cfg.client, s.stream, last)
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the state the last pass recorded",
				slog.String("error", err.Error()))
		}
		return false
	}
	if !found {
		return true
	}
	s.through, s.throughAt, s.held, s.adopted = state.through, state.throughAt, state.held, true
	s.from = state.held.oldest(state.through + 1)
	return true
}

func (s *keptRoleSweep) advance(cfg listenerDeliveryHandlerConfig, walked int, hold keptSweepHold, through uint64, throughAt time.Time) {
	after := s.through
	var held keptCopyWalk
	for _, lane := range hold.lanes {
		for _, walked := range lane.copies {
			held.add(lane.lane, walked)
		}
		if lane.open.from != 0 {
			held.openLane(lane.lane, lane.open)
		}
	}
	s.held, s.through, s.throughAt = held, through, throughAt
	s.from = held.oldest(through + 1)
	var age time.Duration
	if hold.kept.seq != 0 {
		age = max(0, cfg.now().Sub(hold.kept.stored))
	}
	cfg.roleKeptSweepHoldAge.Set(int64(age / time.Second))
	cfg.roleKeptSweepPasses.Inc()
	if age >= keptCopySweepWarnAge(hold.kept.window) {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's walk is held back at a copy two hours old or older",
			slog.String("role", hold.role),
			slog.String("reason", hold.reason),
			slog.Uint64("sequence", hold.kept.seq),
			slog.Duration("keep_window", hold.kept.window),
			slog.Duration("age", age))
	}
	cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep walked the kept copies",
		slog.Uint64("after", after),
		slog.Int("walked", walked),
		slog.Uint64("through", through),
		slog.Uint64("next", s.from))
}

// oldest is the lowest sequence a copy or open range of w rests at, or past when w holds none.
func (w keptCopyWalk) oldest(past uint64) uint64 {
	oldest := past
	w.each(func(_ keptLane, walked walkedKeptCopy) { oldest = min(oldest, walked.seq) })
	for _, open := range w.open {
		oldest = min(oldest, open.from)
	}
	return oldest
}

// record writes the state of the pass that just completed on bus.KeptSweepSubject, once per pass,
// for the next listener that starts.
func (s *keptRoleSweep) record(ctx context.Context, cfg listenerDeliveryHandlerConfig) {
	if s.stream == "" || s.through == 0 {
		return
	}
	writeCtx, cancel := context.WithTimeout(ctx, keptLaneHeadReadBound())
	defer cancel()
	start := bus.KeptSweepStart{Stream: s.stream, Through: s.through, ThroughAt: s.throughAt, Held: s.held.sweepLanes()}
	if err := cfg.client.PublishKeptSweepStart(writeCtx, start); err != nil && ctx.Err() == nil {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not record its state for the next listener that starts",
			slog.Uint64("through", s.through),
			slog.Int("lanes", len(start.Held)),
			slog.String("error", err.Error()))
	}
}

func (w keptCopyWalk) sweepLanes() []bus.KeptSweepLane {
	byLane := map[keptLane]*bus.KeptSweepLane{}
	laneOf := func(lane keptLane) *bus.KeptSweepLane {
		held := byLane[lane]
		if held == nil {
			held = &bus.KeptSweepLane{Subject: lane.subject()}
			byLane[lane] = held
		}
		return held
	}
	w.each(func(lane keptLane, walked walkedKeptCopy) {
		held := laneOf(lane)
		held.Copies = append(held.Copies, bus.KeptSweepCopy{Seq: walked.seq, Stored: walked.stored, Window: walked.window})
	})
	for lane, open := range w.open {
		held := laneOf(lane)
		held.Open, held.OpenThrough = open.from, open.through
	}
	lanes := make([]bus.KeptSweepLane, 0, len(byLane))
	for _, held := range byLane {
		lanes = append(lanes, *held)
	}
	slices.SortFunc(lanes, func(a, b bus.KeptSweepLane) int { return cmp.Compare(a.Subject, b.Subject) })
	return lanes
}

func (w keptCopyWalk) before(walk keptCopyWalk) keptCopyWalk {
	if len(w.lanes) == 0 && len(w.open) == 0 {
		return walk
	}
	merged := keptCopyWalk{copies: walk.copies}
	w.each(merged.add)
	walk.each(merged.add)
	for _, open := range [...]map[keptLane]keptOpenRange{w.open, walk.open} {
		for lane, stretch := range open {
			merged.openLane(lane, stretch)
		}
	}
	return merged
}

func (w keptCopyWalk) each(visit func(keptLane, walkedKeptCopy)) {
	for role, lanes := range w.lanes {
		for keepFor, copies := range lanes {
			for _, walked := range copies {
				visit(keptLane{role: role, keepFor: keepFor}, walked)
			}
		}
	}
}

type keptLaneWait struct {
	lane keptLane
	from uint64
}

func handOverSweptRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, records []bus.StoredTakeoverRecord, lanes []keptLane, release func()) []keptLaneWait {
	handoverCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepHandoverWindow)
	defer cancel()
	guard := &keptRoleGuard{release: release, held: true, take: func(context.Context) (func(), bool) { return cfg.roleKeepDrains.tryHold(role) }}
	waiting, err := sweptRoleHandover(handoverCtx, cfg, role, records, lanes, guard)
	if !guard.held && handoverCtx.Err() == nil {
		return nil
	}
	guard.letGo()
	reportKeptRoleDrain(cfg, role, err)
	return waiting
}

func sweptRoleHandover(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, records []bus.StoredTakeoverRecord, lanes []keptLane, guard *keptRoleGuard) ([]keptLaneWait, error) {
	locked := bus.WithLockHeld(ctx)
	mayHaveCopied, err := runTakeoverPasses(locked, cfg, records)
	for err != nil {
		if !guard.awaitReconnect(ctx, cfg, err) {
			return nil, err
		}
		mayHaveCopied, err = runTakeoverPasses(locked, cfg, records)
	}
	if mayHaveCopied {
		discovered, err := keptRoleLanes(locked, cfg, role, guard)
		if !guard.held {
			return nil, err
		}
		if err != nil && !handoverShutDown(ctx) {
			failure := endedKeptRoleDrain(ctx)
			failure.discovery = err
			reportKeptRoleDrain(cfg, role, failure)
		}
		if err == nil || len(lanes) == 0 {
			lanes = discovered
		} else if !slices.Contains(lanes, discovered[0]) {
			lanes = slices.Insert(lanes, 0, discovered[0])
		}
	}
	var waiting []keptLaneWait
	outcomes, err := handOverKeptLanes(ctx, cfg, lanes, cfg.now, guard)
	for _, outcome := range outcomes {
		handover := outcome.handover
		if handover.waiting != 0 && roleKeepable(roles.Resolution{State: handover.resolved}) {
			waiting = append(waiting, keptLaneWait{lane: outcome.lane, from: handover.waiting})
		}
	}
	return waiting, err
}

func takenRoles(ctx context.Context, cfg listenerDeliveryHandlerConfig) map[string][]bus.StoredTakeoverRecord {
	records, err := passRecords(ctx, cfg, "")
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the takeover records",
				slog.String("error", err.Error()))
		}
		return nil
	}
	taken := map[string][]bus.StoredTakeoverRecord{}
	for _, stored := range records {
		if !stored.Record.Finished {
			taken[stored.Record.Role] = append(taken[stored.Record.Role], stored)
		}
	}
	return taken
}

func raiseKeptRoleWake(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, waiting []keptLaneWait) {
	now := cfg.now()
	wakes := false
	for _, wait := range waiting {
		if ctx.Err() != nil {
			return
		}
		readCtx, cancel := context.WithTimeout(ctx, roleKeepDrainWindow)
		laneWakes, err := keptLaneWakesItsRole(readCtx, cfg, wait.lane, wait.from, now)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep could not read the copies that wake a role",
					slog.String("role", role),
					slog.String("error", err.Error()))
			}
			continue
		}
		wakes = wakes || laneWakes
	}
	if wakes {
		publishSweptRoleWake(ctx, cfg.clk(), cfg.client, cfg.logger, cfg.wakesWithoutProject, role, now)
	}
}

func keptLaneWakesItsRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, from uint64, now time.Time) (bool, error) {
	next := from
	for range cfg.keptScanBound() {
		stored, err := nextKeptCopy(ctx, cfg, lane, next-1)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read role %s's kept lane from %d: %w", lane.role, next, err)
		}
		next = stored.Sequence + 1
		if now.Sub(keptCopyStart(stored)) > max(0, keptCopyWindow(stored)-roleKeepWakeMargin) {
			continue
		}
		frame, err := readRoleFrame(stored.Data)
		if err != nil {
			continue
		}
		if item := frame.envelope(); bus.ClassifyKeptCopyFor(item, stored.Keep.For) != bus.KeptCopyOutbox && !isWithdrawnFrame(item.DedupeKey, stored.MsgID, lane.role) {
			return true, nil
		}
	}
	return false, nil
}
