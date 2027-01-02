package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

const roleKeepSweepHandovers = 16

func keptCopySweepWarnAge(window time.Duration) time.Duration {
	return max(window, roleKeepWindow) + time.Hour
}

const roleKeepWakeMargin = 20 * time.Minute

func startKeptRoleSweep(ctx context.Context, cfg listenerDeliveryHandlerConfig) <-chan struct{} {
	if cfg.edge != nil {
		return endedKeptRoleLoop()
	}
	walks := &cfg.roleKeepDrains.walks
	term := walks.startTerm()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer walks.endTerm(term)
		for {
			select {
			case pass := <-term.walked:
				sweepWalkedRoles(ctx, cfg, &pass.sweep, pass.walk, pass.walked)
				walks.swept(term, pass.sweep)
			case <-ctx.Done():
				return
			}
		}
	}()
	return done
}

func endedKeptRoleLoop() <-chan struct{} {
	done := make(chan struct{})
	close(done)
	return done
}

func keptSweepConfig(cfg listenerDeliveryHandlerConfig, relays *sessionRelays) listenerDeliveryHandlerConfig {
	cfg.takeoverTerm = relays.termContext
	return cfg
}

type keptRoleSweep struct {
	slots  chan struct{}
	from   uint64
	mark   bus.KeptPosition
	leader bus.StreamLeader
}

func newKeptRoleSweep() *keptRoleSweep {
	return &keptRoleSweep{slots: make(chan struct{}, roleKeepSweepHandovers)}
}

func sweepWalkedRoles(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep, walk *keptCopyWalk, walked bool) {
	cfg.sweeping = true
	taken := takenRoles(ctx, cfg)
	if len(taken) != 0 {
		mail, err := listAllMail(ctx, cfg.client)
		if err != nil && ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not list the subjects that hold a session's mail, so each of its takeover passes lists its own former holder's",
				slog.String("error", err.Error()))
		}
		cfg.mailList = mail
	}
	walks := &cfg.roleKeepDrains.walks
	lanes := make(map[string][]keptLane, len(walk.lanes)+len(taken))
	for role, walkedLanes := range walk.lanes {
		for keepFor := range walkedLanes {
			lanes[role] = append(lanes[role], keptLane{role: role, keepFor: keepFor})
		}
	}
	for _, lane := range walks.lanesThatLack() {
		if _, listed := walk.lanes[lane.role][lane.keepFor]; !listed {
			lanes[lane.role] = append(lanes[lane.role], lane)
		}
	}
	for role := range taken {
		if _, found := lanes[role]; !found {
			lanes[role] = nil
		}
	}
	var hold keptSweepHold
	for _, role := range slices.Sorted(maps.Keys(lanes)) {
		if ctx.Err() != nil {
			return
		}
		select {
		case sweep.slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		slices.SortFunc(lanes[role], func(a, b keptLane) int { return cmp.Compare(a.keepFor, b.keepFor) })
		var left []keptLane
		for _, lane := range lanes[role] {
			if laneHasCopiesLeft(ctx, cfg, lane, walk.lanes[role][lane.keepFor], &hold) {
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
			if waiting := handOverSweptRole(ctx, cfg, role, records, left, release); len(waiting) != 0 {
				for i := range waiting {
					waiting[i].walked = walk.lanes[role][waiting[i].lane.keepFor]
				}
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
	if hold.kept.Sequence != 0 {
		firstCtx, cancelFirst := context.WithTimeout(ctx, keptLaneHeadReadBound())
		first, err := cfg.client.FirstStoredSequence(firstCtx)
		cancelFirst()
		if err != nil {
			cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep could not read the stream's first sequence, so its walk is held where its lane-head reads left it",
				slog.String("role", hold.role),
				slog.Uint64("sequence", hold.kept.Sequence),
				slog.String("error", err.Error()))
		} else {
			hold.leaveOutCopiesThatLeft(first)
		}
	}
	if gone, err := hold.readBack(ctx, cfg.client, walk.end); err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read back a message its next walk's start would rest on, so the next walk starts where this one did",
				slog.Uint64("from", sweep.from),
				slog.Uint64("sequence", gone.Sequence),
				slog.String("error", err.Error()))
		}
		return
	}
	sweep.advance(cfg, walk, hold)
}

const (
	keptSweepHoldLeft   = "copies_left"
	keptSweepHoldUnread = "head_unread"
)

type keptSweepHold struct {
	kept       walkedKeptCopy
	from       uint64
	role       string
	reason     string
	lanes      []keptSweepHeldLane
	finishedBy []bus.KeptPosition
}

type keptSweepHeldLane struct {
	role, reason string
	copies       []walkedKeptCopy
	gaps         []bus.KeptGap
}

func (h *keptSweepHold) at(role, reason string, left []walkedKeptCopy, gaps []bus.KeptGap) {
	lane := keptSweepHeldLane{role: role, reason: reason, copies: left, gaps: gaps}
	h.lanes = append(h.lanes, lane)
	h.hold(lane)
}

func (h *keptSweepHold) hold(lane keptSweepHeldLane) {
	if len(lane.copies) == 0 {
		return
	}
	first := lane.copies[0]
	if h.kept.Sequence == 0 || first.Sequence < h.kept.Sequence {
		h.kept, h.role, h.reason = first, lane.role, lane.reason
	}
	from := first.Sequence
	if at := slices.IndexFunc(lane.gaps, func(gap bus.KeptGap) bool { return gap.Cursor == 0 && gap.Holds(from) }); at >= 0 {
		from = lane.gaps[at].From
	}
	if h.from == 0 || from < h.from {
		h.from = from
	}
}

func (h *keptSweepHold) leaveOutCopiesThatLeft(first uint64) {
	if h.kept.Sequence == 0 || h.kept.Sequence >= first {
		return
	}
	h.kept, h.from, h.role, h.reason = walkedKeptCopy{}, 0, "", ""
	for _, lane := range h.lanes {
		stored, _ := slices.BinarySearchFunc(lane.copies, first, func(c walkedKeptCopy, seq uint64) int { return cmp.Compare(c.Sequence, seq) })
		lane.copies = lane.copies[stored:]
		h.hold(lane)
	}
}

func (h *keptSweepHold) finished(cursor bus.KeptPosition) {
	if n := len(h.finishedBy); n == 0 || cursor.Sequence > h.finishedBy[n-1].Sequence {
		h.finishedBy = append(h.finishedBy, cursor)
	}
}

func (h *keptSweepHold) readBack(ctx context.Context, client *bus.Client, end bus.KeptPosition) (bus.KeptPosition, error) {
	if end.Sequence == 0 {
		return bus.KeptPosition{}, nil
	}
	rests := []bus.KeptPosition{end}
	for _, cursor := range h.finishedBy {
		if cursor.Sequence > end.Sequence {
			rests = append(rests, cursor)
		}
	}
	for _, at := range rests {
		_, stands, err := client.KeptMessageAt(bus.WithUnreadableUnreported(ctx), at)
		if err == nil && !stands {
			err = nats.ErrMsgNotFound
		}
		if err != nil {
			return at, err
		}
	}
	return bus.KeptPosition{}, nil
}

func laneHasCopiesLeft(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, walked []walkedKeptCopy, hold *keptSweepHold) bool {
	walks := &cfg.roleKeepDrains.walks
	headCtx, cancelHead := context.WithTimeout(ctx, keptLaneHeadReadBound())
	head, err := readKeptLaneHead(bus.WithUnreadableUnreported(headCtx), cfg.client, lane)
	cancelHead()
	if head.cursorUnread && walks.goesPastCursors() {
		hold.at(lane.role, keptSweepHoldUnread, walked, nil)
		return true
	}
	if err != nil && !head.newestUnread {
		err = walks.recordUnread(lane, err)
		hold.at(lane.role, keptSweepHoldUnread, walked, nil)
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep could not read a role's kept lane",
			slog.String("role", lane.role),
			slog.String("error", err.Error()))
		return false
	}
	walks.waits(lane, walked, head.cursor)
	done := func(c walkedKeptCopy) bool { return head.cursor.Standing(c.Sequence) == bus.KeptDone }
	if len(walked) != 0 && head.cursorSeq != 0 && done(walked[0]) {
		hold.finished(bus.KeptPosition{Sequence: head.cursorSeq, Stored: head.written})
	}
	first := slices.IndexFunc(walked, func(c walkedKeptCopy) bool { return !done(c) })
	if first >= 0 {
		reason := keptSweepHoldLeft
		if head.newestUnread {
			reason = keptSweepHoldUnread
		}
		hold.at(lane.role, reason, walked[first:], head.cursor.Gaps)
	}
	triesGaps := len(walked) != 0 && len(head.cursor.Gaps) != 0
	_, untold := cfg.roleKeepDrains.notes.Load(lane.cursorSubject())
	if !head.left && !triesGaps && !untold && (!head.newestUnread || first < 0 && !walks.lacksPast(lane, head.cursor.Kept)) {
		return false
	}
	cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep found copies left on a role's kept lane",
		slog.String("role", lane.role),
		slog.Uint64("kept", head.cursor.Kept),
		slog.Uint64("last", head.last))
	return true
}

func (s *keptRoleSweep) reset() {
	s.from, s.mark = 0, bus.KeptPosition{}
}

func (s *keptRoleSweep) begin(ctx context.Context, cfg listenerDeliveryHandlerConfig, leader bus.StreamLeader) error {
	stream, err := cfg.client.StreamID(ctx)
	switch {
	case errors.Is(err, bus.ErrNoStreamID):
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep found the stream carrying no identity, so it walks every kept copy",
			slog.Uint64("from", s.from))
		s.reset()
		s.leader = bus.StreamLeader{}
		return nil
	case err != nil:
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the stream's identity",
				slog.String("error", err.Error()))
		}
		return err
	case stream != s.leader.Stream || !leader.Is(s.leader):
		s.reset()
		s.leader = leader
		return nil
	}
	if cfg.roleKeepDrains.walks.openedAgain(ctx, cfg.client, leader) {
		s.reset()
	}
	if s.from == 0 {
		return nil
	}
	_, stands, err := cfg.client.KeptMessageAt(bus.WithUnreadableUnreported(ctx), s.mark)
	if errors.Is(err, bus.ErrUnreadableSubject) {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep cannot read the message its walk start rests on, so it walks every kept copy",
			slog.Uint64("from", s.from),
			slog.Uint64("sequence", s.mark.Sequence),
			slog.String("error", err.Error()))
		s.reset()
		return nil
	}
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read back the message its walk start rests on",
				slog.Uint64("sequence", s.mark.Sequence),
				slog.String("error", err.Error()))
		}
		return err
	}
	if !stands {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's walk start rests on a message the stream no longer holds at its sequence (its sequences went back, or the message left at its age), so it walks every kept copy",
			slog.Uint64("from", s.from),
			slog.Uint64("sequence", s.mark.Sequence),
			slog.String("stream", stream))
		s.reset()
	}
	return nil
}

func (s *keptRoleSweep) advance(cfg listenerDeliveryHandlerConfig, walk *keptCopyWalk, hold keptSweepHold) {
	from := s.from
	var set bus.KeptPosition
	switch {
	case hold.kept.Sequence != 0:
		s.from, set = hold.from, hold.kept.KeptPosition
	case walk.copies > 0:
		s.from, set = walk.last.Sequence+1, walk.last.KeptPosition
	}
	for _, rested := range append(hold.finishedBy, set) {
		if rested.Sequence > s.mark.Sequence {
			s.mark = rested
		}
	}
	var age time.Duration
	if hold.kept.Sequence != 0 {
		age = max(0, cfg.now().Sub(hold.kept.Stored))
	}
	cfg.roleKeptSweepHoldAge.Set(int64(age / time.Second))
	cfg.roleKeptSweepPasses.Inc()
	if age >= keptCopySweepWarnAge(hold.kept.window) {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's walk is held back at a copy two hours old or older",
			slog.String("role", hold.role),
			slog.String("reason", hold.reason),
			slog.Uint64("sequence", hold.kept.Sequence),
			slog.Duration("keep_window", hold.kept.window),
			slog.Duration("age", age))
	}
	cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep walked the kept copies",
		slog.Uint64("from", from),
		slog.Int("walked", walk.copies),
		slog.Uint64("next", s.from))
}

type keptLaneWait struct {
	lane   keptLane
	from   uint64
	cursor bus.KeptRoleCursor
	walked []walkedKeptCopy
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
	endKeptRoleDrain(cfg, role, err)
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
		if handover.waiting != 0 && roleKeepable(role, roles.Resolution{State: handover.resolved}) {
			waiting = append(waiting, keptLaneWait{lane: outcome.lane, from: handover.waiting, cursor: handover.cursor})
		}
	}
	return waiting, err
}

func takenRoles(ctx context.Context, cfg listenerDeliveryHandlerConfig) map[string][]bus.StoredTakeoverRecord {
	records, err := passRecords(ctx, cfg, "")
	if err != nil && ctx.Err() == nil {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the takeover records",
			slog.String("error", err.Error()))
	}
	if len(records) == 0 {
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
	bare := false
	var publish func(contracts.Envelope, bus.StoredMessage)
	carriesPublication := listenerwire.CanCarryKeptPublication(role)
	if carriesPublication {
		publish = func(item contracts.Envelope, stored bus.StoredMessage) {
			if publication := keptRolePublication(item, stored); publication != nil {
				cfg.wakeStore().publishSweptRoleWake(ctx, cfg.clk(), cfg.client, cfg.logger, cfg.wakesWithoutProject, role, now, publication)
			} else {
				bare = true
			}
		}
	}
	for _, wait := range waiting {
		if ctx.Err() != nil {
			return
		}
		readCtx, cancel := context.WithTimeout(ctx, roleKeepDrainWindow)
		laneWakes, err := scanKeptLaneWake(readCtx, cfg, wait, now, cfg.keptScanBound(), publish)
		if errors.As(err, new(*keptWalkAwaited)) || errors.Is(err, bus.ErrNotFromLeader) {
			laneWakes, err = scanWalkedCopyWake(readCtx, cfg, wait, now, err, publish)
		}
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep could not read the copies that wake a role",
					slog.String("role", role),
					slog.String("error", err.Error()))
			}
			continue
		}
		bare = bare || !carriesPublication && laneWakes
	}
	if bare {
		cfg.wakeStore().publishSweptRoleWake(ctx, cfg.clk(), cfg.client, cfg.logger, cfg.wakesWithoutProject, role, now, nil)
	}
}

func keptLaneWakesItsRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, wait keptLaneWait, now time.Time, scanMax int) (bool, error) {
	return scanKeptLaneWake(ctx, cfg, wait, now, scanMax, nil)
}

func scanKeptLaneWake(ctx context.Context, cfg listenerDeliveryHandlerConfig, wait keptLaneWait, now time.Time, scanMax int, publish func(contracts.Envelope, bus.StoredMessage)) (bool, error) {
	wakes := false
	look := keptLook{cfg: cfg, lane: wait.lane, cursor: wait.cursor, last: math.MaxUint64}
	for after := wait.from - 1; scanMax > 0; scanMax-- {
		stored, err := look.next(ctx, after)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return wakes, nil
		}
		if err != nil {
			if !newestKeptUnread(err, wait.lane) {
				err = reportedUnread(err)
			}
			return wakes, fmt.Errorf("read role %s's kept lane from %d: %w", wait.lane.role, after+1, err)
		}
		after = stored.Sequence
		if item, wakesCopy := keptCopyWakesItsRole(cfg, wait, stored, now); wakesCopy {
			if publish == nil {
				return true, nil
			}
			wakes = true
			publish(item, stored)
		}
	}
	return wakes, nil
}

func walkedCopyWakesItsRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, wait keptLaneWait, now time.Time, unread error) (bool, error) {
	return scanWalkedCopyWake(ctx, cfg, wait, now, unread, nil)
}

func scanWalkedCopyWake(ctx context.Context, cfg listenerDeliveryHandlerConfig, wait keptLaneWait, now time.Time, unread error, publish func(contracts.Envelope, bus.StoredMessage)) (bool, error) {
	wakes := false
	ctx = bus.WithUnreadableUnreported(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, wait.lane.role))
	left := slices.DeleteFunc(slices.Clone(wait.walked), func(listed walkedKeptCopy) bool {
		return listed.Sequence < wait.from || wait.cursor.Standing(listed.Sequence) != bus.KeptOwed
	})
	for _, listed := range left[:min(len(left), cfg.keptScanBound())] {
		stored, stands, err := cfg.client.KeptMessageAt(ctx, listed.KeptPosition)
		if err != nil {
			return wakes, errors.Join(unread, err)
		}
		if !stands {
			continue
		}
		if item, wakesCopy := keptCopyWakesItsRole(cfg, wait, stored, now); wakesCopy {
			if publish == nil {
				return true, nil
			}
			wakes = true
			publish(item, stored)
		}
	}
	if wakes {
		return true, nil
	}
	return false, unread
}

func keptCopyWakesItsRole(cfg listenerDeliveryHandlerConfig, wait keptLaneWait, stored bus.StoredMessage, now time.Time) (contracts.Envelope, bool) {
	if now.Sub(bus.KeptCopyStart(stored)) > max(0, bus.KeptCopyWindow(stored, listenerRoleKeepWindow)-roleKeepWakeMargin) {
		return contracts.Envelope{}, false
	}
	judged := judgeKeptRoleCopy(cfg, wait.lane.role, "", session.SessionEntry{}, stored,
		keptCopyClaimOf(wait.cursor, stored.Sequence), func() time.Time { return now }, nil)
	return judged.item, judged.step == keptCopyWait && bus.ClassifyKeptCopyFor(judged.item, stored.Keep.For) != bus.KeptCopyOutbox
}
