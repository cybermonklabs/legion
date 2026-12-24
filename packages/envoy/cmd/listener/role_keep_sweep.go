package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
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

type keptRoleSweep struct {
	slots     chan struct{}
	from      uint64
	mark      walkedKeptCopy
	stream    string
	through   uint64
	throughAt time.Time
	carried   keptCopyWalk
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
	}
	start, ok := sweep.walkStart(ctx, cfg, last)
	if !ok {
		return
	}
	end, endAt, ok := keptEnd(ctx, cfg)
	if !ok {
		sweep.unstage()
		return
	}
	walk, err := walkKeptCopies(ctx, cfg.client, start, end)
	cfg.roleKeptSweepWalked.Add(int64(walk.copies))
	walked := err == nil
	if err != nil && ctx.Err() == nil {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the kept copies",
			slog.Uint64("from", start),
			slog.Int("read", walk.copies),
			slog.String("error", err.Error()))
	}
	walk = sweep.carried.before(walk)
	if walked {
		cfg.keptIndex.publish(walk, end, endAt, sweep.stream)
	}
	taken := takenRoles(ctx, cfg)
	roleNames := make([]string, 0, len(walk.lanes)+len(taken))
	for role := range walk.lanes {
		roleNames = append(roleNames, role)
	}
	for role := range taken {
		if _, found := walk.lanes[role]; !found {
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
		lanes := walk.lanes[role]
		var left []keptLane
		for _, keepFor := range slices.Sorted(maps.Keys(lanes)) {
			lane := keptLane{role: role, keepFor: keepFor}
			if laneHasCopiesLeft(ctx, cfg, lane, lanes[keepFor], &hold) {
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
		sweep.unstage()
		return
	}
	if hold.kept.seq != 0 {
		firstCtx, cancelFirst := context.WithTimeout(ctx, keptLaneHeadReadBound())
		first, err := cfg.client.FirstStoredSequence(firstCtx)
		cancelFirst()
		if err != nil {
			cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep could not read the stream's first sequence, so its walk is held where its lane-head reads left it",
				slog.String("role", hold.role),
				slog.Uint64("sequence", hold.kept.seq),
				slog.String("error", err.Error()))
		} else {
			hold.leaveOutCopiesThatLeft(first)
		}
	}
	if ctx.Err() != nil {
		sweep.unstage()
		return
	}
	sweep.advance(cfg, walk, hold)
	sweep.carry(walk, end, endAt)
	cfg.keptIndex.publish(sweep.carried, end, endAt, sweep.stream)
	sweep.record(ctx, cfg)
}

func (s *keptRoleSweep) unstage() {
	if s.through == 0 {
		s.from, s.mark = 0, walkedKeptCopy{}
	}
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

func nextStoredThrough(ctx context.Context, client *bus.Client, subject string, next, last uint64) (bus.StoredMessage, error) {
	stored, err := client.NextStoredMessage(ctx, subject, next)
	if err == nil && last != 0 && stored.Sequence > last {
		return bus.StoredMessage{}, nats.ErrMsgNotFound
	}
	return stored, err
}

func readBackStands(ctx context.Context, client *bus.Client, mark walkedKeptCopy) (bool, error) {
	if mark.seq == 0 {
		return false, nil
	}
	stored, err := client.StoredMessageAt(ctx, mark.seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read back the kept message at %d: %w", mark.seq, err)
	}
	return strings.HasPrefix(stored.Subject, bus.KeptTopicPrefix) && stored.Time.Equal(mark.stored), nil
}

const (
	keptSweepHoldLeft   = "copies_left"
	keptSweepHoldUnread = "head_unread"
)

type keptSweepHold struct {
	kept       walkedKeptCopy
	role       string
	reason     string
	lanes      []keptSweepHeldLane
	finishedBy walkedKeptCopy
}

type keptSweepHeldLane struct {
	role, reason string
	copies       []walkedKeptCopy
}

func (h *keptSweepHold) at(role, reason string, left []walkedKeptCopy) {
	h.lanes = append(h.lanes, keptSweepHeldLane{role: role, reason: reason, copies: left})
	if h.kept.seq == 0 || left[0].seq < h.kept.seq {
		h.kept, h.role, h.reason = left[0], role, reason
	}
}

func (h *keptSweepHold) leaveOutCopiesThatLeft(first uint64) {
	if h.kept.seq == 0 || h.kept.seq >= first {
		return
	}
	h.kept, h.role, h.reason = walkedKeptCopy{}, "", ""
	for _, lane := range h.lanes {
		stored, _ := slices.BinarySearchFunc(lane.copies, first, func(c walkedKeptCopy, seq uint64) int { return cmp.Compare(c.seq, seq) })
		if stored < len(lane.copies) && (h.kept.seq == 0 || lane.copies[stored].seq < h.kept.seq) {
			h.kept, h.role, h.reason = lane.copies[stored], lane.role, lane.reason
		}
	}
}

func (h *keptSweepHold) finished(cursor walkedKeptCopy) {
	if cursor.seq > h.finishedBy.seq {
		h.finishedBy = cursor
	}
}

func laneHasCopiesLeft(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, walked []walkedKeptCopy, hold *keptSweepHold) bool {
	if len(walked) == 0 {
		return false
	}
	headCtx, cancelHead := context.WithTimeout(ctx, keptLaneHeadReadBound())
	head, err := readKeptLaneHead(headCtx, cfg.client, lane)
	cancelHead()
	if err != nil {
		hold.at(lane.role, keptSweepHoldUnread, walked)
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep could not read a role's kept lane",
			slog.String("role", lane.role),
			slog.String("error", err.Error()))
		return false
	}
	if head.cursorSeq != 0 && walked[0].seq <= head.cursor.Kept {
		hold.finished(walkedKeptCopy{seq: head.cursorSeq, stored: head.written})
	}
	if first := slices.IndexFunc(walked, func(c walkedKeptCopy) bool { return c.seq > head.cursor.Kept }); first >= 0 {
		hold.at(lane.role, keptSweepHoldLeft, walked[first:])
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
	s.from, s.mark, s.through, s.throughAt, s.carried = 0, walkedKeptCopy{}, 0, time.Time{}, keptCopyWalk{}
}

func (s *keptRoleSweep) begin(ctx context.Context, cfg listenerDeliveryHandlerConfig) (uint64, bool) {
	stream, last, err := cfg.client.StreamIDAndLastSequence(ctx)
	switch {
	case errors.Is(err, bus.ErrNoStreamID):
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep found the stream carrying no identity, so it walks every kept copy",
			slog.Uint64("from", s.from))
		s.reset()
		s.stream = ""
		return last, true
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
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep found the stream ending before the sequence its last walk read through (its sequences went back), so it walks from the start a pass recorded that the stream still holds, or every kept copy",
			slog.Uint64("through", s.through),
			slog.Uint64("last", last),
			slog.String("stream", stream))
		s.reset()
		return last, true
	case s.from == 0 && s.through == 0:
		return last, true
	}
	if s.through != 0 {
		stands, err := storedAtStands(ctx, cfg.client, s.through, s.throughAt)
		if err != nil {
			if ctx.Err() == nil {
				cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read back the message its last walk read through",
					slog.Uint64("sequence", s.through),
					slog.String("error", err.Error()))
			}
			return 0, false
		}
		if !stands {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's last walk read through a message the stream no longer holds at its sequence (its sequences went back), so it walks from the start a pass recorded that the stream still holds, or every kept copy",
				slog.Uint64("through", s.through),
				slog.String("stream", stream))
			s.reset()
			return last, true
		}
	}
	if s.from == 0 {
		return last, true
	}
	stands, err := readBackStands(ctx, cfg.client, s.mark)
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read back the message its walk start rests on",
				slog.Uint64("sequence", s.mark.seq),
				slog.String("error", err.Error()))
		}
		return 0, false
	}
	if !stands {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's walk start rests on a message the stream no longer holds at its sequence (its sequences went back, or the message left at its age), so it walks from the start a pass recorded that the stream still holds, or every kept copy",
			slog.Uint64("from", s.from),
			slog.Uint64("sequence", s.mark.seq),
			slog.String("stream", stream))
		s.reset()
	}
	return last, true
}

func (s *keptRoleSweep) advance(cfg listenerDeliveryHandlerConfig, walk keptCopyWalk, hold keptSweepHold) {
	from := s.from
	var set walkedKeptCopy
	switch {
	case hold.kept.seq != 0:
		s.from, set = hold.kept.seq, hold.kept
	case walk.last.seq != 0:
		s.from, set = walk.last.seq+1, walk.last
	}
	for _, rested := range [...]walkedKeptCopy{set, hold.finishedBy} {
		if rested.seq > s.mark.seq {
			s.mark = rested
		}
	}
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
		slog.Uint64("from", from),
		slog.Int("walked", walk.copies),
		slog.Uint64("next", s.from))
}

func (s *keptRoleSweep) walkStart(ctx context.Context, cfg listenerDeliveryHandlerConfig, last uint64) (uint64, bool) {
	if s.through != 0 {
		return max(s.from, s.through+1), true
	}
	if s.from != 0 {
		return s.from, true
	}
	from, mark, err := recordedWalkStart(ctx, cfg.client, s.stream, last)
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the walk start the last pass recorded",
				slog.String("error", err.Error()))
		}
		return 0, false
	}
	if from == 0 {
		return 1, true
	}
	s.from, s.mark = from, mark
	return from, true
}

func (s *keptRoleSweep) record(ctx context.Context, cfg listenerDeliveryHandlerConfig) {
	if s.stream == "" || s.through == 0 {
		return
	}
	from := s.from
	if s.carried.last.seq == 0 {
		from = max(from, s.through+1)
	}
	writeCtx, cancel := context.WithTimeout(ctx, keptLaneHeadReadBound())
	defer cancel()
	start := bus.KeptSweepStart{Stream: s.stream, From: from, Through: s.through, ThroughAt: s.throughAt, Mark: s.mark.seq, MarkAt: s.mark.stored}
	if err := cfg.client.PublishKeptSweepStart(writeCtx, start); err != nil && ctx.Err() == nil {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not record where its next walk starts",
			slog.Uint64("from", from),
			slog.String("error", err.Error()))
	}
}

func (s *keptRoleSweep) carry(walk keptCopyWalk, through uint64, throughAt time.Time) {
	s.through, s.throughAt = through, throughAt
	var carried keptCopyWalk
	walk.each(func(lane keptLane, walked walkedKeptCopy) {
		if walked.seq >= s.from {
			carried.add(lane, walked)
		}
	})
	s.carried = carried
}

func (w keptCopyWalk) before(walk keptCopyWalk) keptCopyWalk {
	if len(w.lanes) == 0 {
		return walk
	}
	merged := keptCopyWalk{copies: walk.copies}
	w.each(merged.add)
	walk.each(merged.add)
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
