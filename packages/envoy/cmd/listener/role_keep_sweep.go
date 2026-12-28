package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleframe"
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
	slots  chan struct{}
	from   uint64
	mark   bus.KeptPosition
	stream string
	leader bus.StreamLeader
}

func newKeptRoleSweep() *keptRoleSweep {
	return &keptRoleSweep{slots: make(chan struct{}, roleKeepSweepHandovers)}
}

func sweepKeptRoleLanes(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) {
	end, leader, endErr := cfg.client.NewestKeptPosition(ctx)
	if endErr != nil {
		leader = sweep.leader
	}
	err := sweep.begin(ctx, cfg, leader)
	if err != nil {
		return
	}
	var walk keptCopyWalk
	if endErr != nil {
		err = fmt.Errorf("read the newest kept message: %w", endErr)
	} else {
		if end.Sequence < sweep.mark.Sequence {
			end = sweep.mark
		}
		walk, err = walkKeptCopies(ctx, &walkBehindClaims{keptSearcher: cfg.client, claims: &cfg.roleKeepDrains.claims, clk: cfg.clk(), left: bus.KeptRoleClaimWindow}, sweep.from, end)
	}
	cfg.roleKeptSweepWalked.Add(int64(walk.copies))
	walked := err == nil
	if err != nil && ctx.Err() == nil {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the kept copies",
			slog.Uint64("from", sweep.from),
			slog.Int("read", walk.copies),
			slog.String("error", err.Error()))
	}
	if walked && walk.end.Sequence != 0 {
		walk.leader = leader
		cfg.roleKeepDrains.walked.Store(&walk)
	}
	taken := takenRoles(ctx, cfg)
	if len(taken) != 0 {
		mail, err := listFormMail(ctx, cfg.client)
		if err != nil && ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not list the per-session forms that hold a message, so its takeover passes read each form",
				slog.String("error", err.Error()))
		}
		cfg.formMail = mail
	}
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
			if waiting := handOverSweptRole(ctx, cfg, role, records, left, release); len(waiting) != 0 {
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

type walkedKeptCopy struct {
	bus.KeptPosition
	window time.Duration
}

type keptCopyWalk struct {
	lanes  map[string]map[time.Duration][]walkedKeptCopy
	copies int
	last   walkedKeptCopy
	end    bus.KeptPosition
	leader bus.StreamLeader
}

type keptSearcher interface {
	NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error)
}

type claimSearches struct {
	mu    sync.Mutex
	out   int
	ended chan struct{}
}

func (s *claimSearches) begin() (end func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.out++; s.out == 1 {
		s.ended = make(chan struct{})
	}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.out--; s.out == 0 {
			close(s.ended)
			s.ended = nil
		}
	}
}

func (s *claimSearches) underWay() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended
}

// walkBehindClaims is a sweep's searches, each of which lets the searches of claims go first, for as
// long as left in all. Claims can follow each other without end, and the list that this walk makes is
// what ends the need for their searches.
type walkBehindClaims struct {
	keptSearcher
	claims *claimSearches
	clk    clock.Clock
	left   time.Duration
}

func (w *walkBehindClaims) NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	if ended := w.claims.underWay(); ended != nil && w.left > 0 {
		began, spent := w.clk.Now(), w.clk.NewTimer(w.left)
		select {
		case <-ended:
		case <-spent.C():
		case <-ctx.Done():
		}
		spent.Stop()
		w.left -= w.clk.Now().Sub(began)
	}
	return w.keptSearcher.NextStoredMessage(ctx, subject, seq)
}

func walkKeptCopies(ctx context.Context, client keptSearcher, from uint64, end bus.KeptPosition) (keptCopyWalk, error) {
	var walk keptCopyWalk
	filter := bus.KeptTopicPrefix + ">"
	if end.Sequence == 0 || end.Sequence < from {
		return walk, nil
	}
	for next := from; next <= end.Sequence; {
		stored, err := client.NextStoredMessage(ctx, filter, next)
		if err == nil && stored.Sequence >= end.Sequence && !end.Is(stored) {
			err = nats.ErrMsgNotFound
		}
		if err != nil {
			return walk, fmt.Errorf("read the kept messages on %s from %d to the one at %d: %w", filter, next, end.Sequence, err)
		}
		next = stored.Sequence + 1
		lane, ok := keptLaneOf(stored.Subject)
		if !ok {
			continue
		}
		walk.last = walkedKeptCopy{KeptPosition: bus.KeptPosition{Sequence: stored.Sequence, Stored: stored.Time}, window: keptCopyWindow(stored)}
		walk.copies++
		if walk.lanes == nil {
			walk.lanes = make(map[string]map[time.Duration][]walkedKeptCopy)
		}
		lanes := walk.lanes[lane.role]
		if lanes == nil {
			lanes = make(map[time.Duration][]walkedKeptCopy)
			walk.lanes[lane.role] = lanes
		}
		lanes[lane.keepFor] = append(lanes[lane.keepFor], walk.last)
	}
	walk.end = end
	return walk, nil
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
	finishedBy []bus.KeptPosition
}

func (w *keptCopyWalk) endStands(ctx context.Context, client *bus.Client) bool {
	_, stands, err := client.KeptMessageAt(ctx, w.end)
	return err == nil && stands
}

func (w *keptCopyWalk) leads(ctx context.Context, client *bus.Client) bool {
	leader, err := client.StreamLeader(ctx)
	return err == nil && leader.Is(w.leader)
}

func nextKeptCopyOn(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	if walk := cfg.roleKeepDrains.walked.Load(); walk != nil {
		copies := walk.lanes[lane.role][lane.keepFor]
		next := slices.IndexFunc(copies, func(c walkedKeptCopy) bool { return c.Sequence > after })
		switch {
		case next >= 0:
			owned := bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, lane.role)
			stored, stands, err := cfg.client.KeptMessageAt(owned, copies[next].KeptPosition)
			if err != nil {
				return bus.StoredMessage{}, searched, err
			}
			if stands && (stored.Sequence == walk.end.Sequence || walk.endStands(ctx, cfg.client)) && walk.leads(ctx, cfg.client) {
				return stored, searched, nil
			}
		case walk.end.Sequence > searched.Through && (!searched.Covers(after) || searched.Leader.Is(walk.leader) && walk.endStands(ctx, cfg.client)):
			searched = bus.KeptSearch{After: after, Through: walk.end.Sequence, Witness: walk.end, Leader: walk.leader}
		}
	}
	return cfg.client.NextKeptMessage(ctx, lane.subject(), after, searched)
}

type keptSweepHeldLane struct {
	role, reason string
	copies       []walkedKeptCopy
}

func (h *keptSweepHold) at(role, reason string, left []walkedKeptCopy) {
	h.lanes = append(h.lanes, keptSweepHeldLane{role: role, reason: reason, copies: left})
	if h.kept.Sequence == 0 || left[0].Sequence < h.kept.Sequence {
		h.kept, h.role, h.reason = left[0], role, reason
	}
}

func (h *keptSweepHold) leaveOutCopiesThatLeft(first uint64) {
	if h.kept.Sequence == 0 || h.kept.Sequence >= first {
		return
	}
	h.kept, h.role, h.reason = walkedKeptCopy{}, "", ""
	for _, lane := range h.lanes {
		stored, _ := slices.BinarySearchFunc(lane.copies, first, func(c walkedKeptCopy, seq uint64) int { return cmp.Compare(c.Sequence, seq) })
		if stored < len(lane.copies) && (h.kept.Sequence == 0 || lane.copies[stored].Sequence < h.kept.Sequence) {
			h.kept, h.role, h.reason = lane.copies[stored], lane.role, lane.reason
		}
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
		_, stands, err := client.KeptMessageAt(ctx, at)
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
	if head.cursorSeq != 0 && walked[0].Sequence <= head.cursor.Kept {
		hold.finished(bus.KeptPosition{Sequence: head.cursorSeq, Stored: head.written})
	}
	if first := slices.IndexFunc(walked, func(c walkedKeptCopy) bool { return c.Sequence > head.cursor.Kept }); first >= 0 {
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
	s.from, s.mark = 0, bus.KeptPosition{}
}

func (s *keptRoleSweep) begin(ctx context.Context, cfg listenerDeliveryHandlerConfig, leader bus.StreamLeader) error {
	stream, err := cfg.client.StreamID(ctx)
	switch {
	case errors.Is(err, bus.ErrNoStreamID):
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep found the stream carrying no identity, so it walks every kept copy",
			slog.Uint64("from", s.from))
		s.reset()
		s.stream = ""
		return nil
	case err != nil:
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the stream's identity",
				slog.String("error", err.Error()))
		}
		return err
	case stream != s.stream || !leader.Is(s.leader):
		s.reset()
		s.stream, s.leader = stream, leader
		return nil
	case s.from == 0:
		return nil
	}
	_, stands, err := cfg.client.KeptMessageAt(ctx, s.mark)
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

func (s *keptRoleSweep) advance(cfg listenerDeliveryHandlerConfig, walk keptCopyWalk, hold keptSweepHold) {
	from := s.from
	var set bus.KeptPosition
	switch {
	case hold.kept.Sequence != 0:
		s.from, set = hold.kept.Sequence, hold.kept.KeptPosition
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
	wakes := false
	for _, wait := range waiting {
		if ctx.Err() != nil {
			return
		}
		readCtx, cancel := context.WithTimeout(ctx, roleKeepDrainWindow)
		laneWakes, err := keptLaneWakesItsRole(readCtx, cfg, wait.lane, wait.from, now, cfg.keptScanBound())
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
		cfg.wakeStore.publishSweptRoleWake(ctx, cfg.clk(), cfg.client, cfg.logger, cfg.wakesWithoutProject, role, now)
	}
}

func keptLaneWakesItsRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, from uint64, now time.Time, scanMax int) (bool, error) {
	after, searched := from-1, bus.KeptSearch{}
	for range scanMax {
		var stored bus.StoredMessage
		var err error
		stored, searched, err = nextKeptCopyOn(ctx, cfg, lane, after, searched)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read role %s's kept lane from %d: %w", lane.role, after+1, err)
		}
		after = stored.Sequence
		if now.Sub(keptCopyStart(stored)) > max(0, keptCopyWindow(stored)-roleKeepWakeMargin) {
			continue
		}
		frame, err := roleframe.Read(stored.Data)
		if err != nil {
			continue
		}
		if item := frame.Envelope(); bus.ClassifyKeptCopyFor(item, stored.Keep.For) != bus.KeptCopyOutbox && !isWithdrawnFrame(item.DedupeKey, stored.MsgID, lane.role) {
			return true, nil
		}
	}
	return false, nil
}
