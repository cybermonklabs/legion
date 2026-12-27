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
	mark   walkedKeptCopy
	stream string
	judged map[keptLane]uint64
}

func newKeptRoleSweep() *keptRoleSweep {
	return &keptRoleSweep{slots: make(chan struct{}, roleKeepSweepHandovers)}
}

func sweepKeptRoleLanes(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) {
	last, err := sweep.begin(ctx, cfg)
	if err != nil && !errors.Is(err, bus.ErrUnreadableSubject) {
		return
	}
	walked := err == nil
	var walk keptCopyWalk
	if walked {
		walk, err = walkKeptCopies(ctx, cfg.client, sweep.from, last)
		cfg.roleKeptSweepWalked.Add(int64(walk.copies))
		walked = err == nil
		if err != nil && ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the kept copies",
				slog.Uint64("from", sweep.from),
				slog.Int("read", walk.copies),
				slog.String("error", err.Error()))
		}
		if walked {
			cfg.roleKeepDrains.walked.Store(sweep.leave(walk))
		}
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
		starts := map[keptLane]keptLaneStart{}
		var left []keptLane
		for _, keepFor := range slices.Sorted(maps.Keys(lanes)) {
			lane := keptLane{role: role, keepFor: keepFor}
			if laneHasCopiesLeft(ctx, cfg, lane, lanes[keepFor], &hold) {
				left = append(left, lane)
				starts[lane] = hold.start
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
			walked := context.WithValue(ctx, keptLaneStartsKey{}, starts)
			waiting := handOverSweptRole(walked, cfg, role, records, left, release)
			if len(waiting) != 0 {
				raiseKeptRoleWake(walked, cfg, role, waiting)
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
		return
	}
	sweep.advance(cfg, walk, hold)
}

type walkedKeptCopy struct {
	seq    uint64
	stored time.Time
	window time.Duration
}

func (c walkedKeptCopy) position() bus.KeptPosition {
	return bus.KeptPosition{Sequence: c.seq, Stored: c.stored}
}

type keptCopyWalk struct {
	// lanes is read-only once the walk returns: drains of other roles read it with no lock.
	lanes  map[string]map[time.Duration][]walkedKeptCopy
	copies int
	last   walkedKeptCopy
	end    walkedKeptCopy
}

func walkKeptCopies(ctx context.Context, client *bus.Client, from, through uint64) (keptCopyWalk, error) {
	var walk keptCopyWalk
	if through == 0 || through < from {
		return walk, nil
	}
	filter := bus.KeptTopicPrefix + ">"
	last, err := client.LastStoredSequence(ctx, filter)
	if err != nil {
		return walk, fmt.Errorf("read the end of the kept messages on %s: %w", filter, err)
	}
	if last == 0 {
		return walk, nil
	}
	last = min(last, through)
	for next := from; next <= last; {
		stored, err := nextStoredThrough(ctx, client, filter, next, last)
		if errors.Is(err, nats.ErrMsgNotFound) {
			break
		}
		if err != nil {
			return walk, fmt.Errorf("read the kept messages on %s from %d: %w", filter, next, err)
		}
		next = stored.Sequence + 1
		walk.end = walkedKeptCopy{seq: stored.Sequence, stored: stored.Time}
		lane, ok := keptLaneOf(stored.Subject)
		if !ok {
			continue
		}
		walk.last = walkedKeptCopy{seq: stored.Sequence, stored: stored.Time, window: keptCopyWindow(stored)}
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
	return walk, nil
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

type keptSweepHold struct {
	kept       walkedKeptCopy
	role       string
	reason     string
	lanes      []keptSweepHeldLane
	finishedBy walkedKeptCopy
	start      keptLaneStart
	judged     map[keptLane]uint64
}

// keptLaneStart is what a sweep read of a lane whose cursor stood at judged: past, its copies after
// that cursor, and last, where the drain that takes it up has checked how far that read went.
type keptLaneStart struct {
	judged uint64
	past   []walkedKeptCopy
	last   bus.KeptPosition
}

type keptLaneStartsKey struct{}

func sweptLane(ctx context.Context, lane keptLane) bool {
	starts, _ := ctx.Value(keptLaneStartsKey{}).(map[keptLane]keptLaneStart)
	return len(starts[lane].past) != 0
}

func nextKeptCopyOn(ctx context.Context, client *bus.Client, lane keptLane, search bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	ctx = bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, lane.role)
	starts, _ := ctx.Value(keptLaneStartsKey{}).(map[keptLane]keptLaneStart)
	if start := starts[lane]; search.After >= start.judged {
		next := slices.IndexFunc(start.past, func(c walkedKeptCopy) bool { return c.seq > search.After })
		if next >= 0 {
			stored, stands, err := client.KeptMessageAt(ctx, start.past[next].position())
			if stands || err != nil {
				return stored, search, err
			}
		} else if start.last.Sequence > search.Last.Sequence {
			search.Last = start.last
		}
	}
	return client.NextKeptMessage(ctx, lane.subject(), search)
}

// keptCopiesWalked is what a sweep's walk leaves for the drains that start before the next one: by
// lane, every copy up to mark that a role whose cursor stands at judged or later can still have to
// take. That holds while the stream it read still holds mark.
type keptCopiesWalked struct {
	stream string
	mark   walkedKeptCopy
	lanes  map[string]map[time.Duration][]walkedKeptCopy
	judged map[keptLane]uint64
}

func (s *keptRoleSweep) leave(walk keptCopyWalk) *keptCopiesWalked {
	left := &keptCopiesWalked{stream: s.stream, mark: s.mark, lanes: walk.lanes, judged: s.judged}
	if walk.end.seq > left.mark.seq {
		left.mark = walk.end
	}
	return left
}

func (g *roleKeepGuards) withWalked(ctx context.Context, client *bus.Client, lane keptLane, search bus.KeptSearch) context.Context {
	walked := g.walked.Load()
	if walked == nil || walked.mark.seq < search.Next() {
		return ctx
	}
	bound, cancel := context.WithTimeout(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, lane.role), roleKeepHolderBound())
	defer cancel()
	if stream, err := client.StreamID(bound); err != nil || stream != walked.stream {
		return ctx
	}
	if _, stands, err := client.KeptMessageAt(bound, walked.mark.position()); err != nil || !stands {
		return ctx
	}
	return context.WithValue(ctx, keptLaneStartsKey{}, map[keptLane]keptLaneStart{
		lane: {judged: walked.judged[lane], past: walked.lanes[lane.role][lane.keepFor], last: walked.mark.position()},
	})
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
	if hold.judged == nil {
		hold.judged = map[keptLane]uint64{}
	}
	hold.judged[lane] = head.cursor.Kept
	hold.start = keptLaneStart{judged: head.cursor.Kept}
	if first := slices.IndexFunc(walked, func(c walkedKeptCopy) bool { return c.seq > head.cursor.Kept }); first >= 0 {
		hold.at(lane.role, keptSweepHoldLeft, walked[first:])
		hold.start.past = walked[first:]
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
	s.from, s.mark, s.judged = 0, walkedKeptCopy{}, nil
}

func (s *keptRoleSweep) begin(ctx context.Context, cfg listenerDeliveryHandlerConfig) (uint64, error) {
	stream, last, err := cfg.client.StreamIDAndLastSequence(ctx)
	switch {
	case errors.Is(err, bus.ErrNoStreamID):
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep found the stream carrying no identity, so it walks every kept copy",
			slog.Uint64("from", s.from))
		s.reset()
		s.stream = ""
		return last, nil
	case err != nil:
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the stream's identity",
				slog.String("error", err.Error()))
		}
		return 0, err
	case stream != s.stream:
		s.reset()
		s.stream = stream
		return last, nil
	case s.from == 0:
		return last, nil
	}
	_, stands, err := cfg.client.KeptMessageAt(ctx, s.mark.position())
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read back the message its walk start rests on",
				slog.Uint64("sequence", s.mark.seq),
				slog.String("error", err.Error()))
		}
		return 0, err
	}
	if !stands {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's walk start rests on a message the stream no longer holds at its sequence (its sequences went back, or the message left at its age), so it walks every kept copy",
			slog.Uint64("from", s.from),
			slog.Uint64("sequence", s.mark.seq),
			slog.String("stream", stream))
		s.reset()
	}
	return last, nil
}

func (s *keptRoleSweep) advance(cfg listenerDeliveryHandlerConfig, walk keptCopyWalk, hold keptSweepHold) {
	from := s.from
	var set walkedKeptCopy
	switch {
	case hold.kept.seq != 0:
		s.from, set = hold.kept.seq, hold.kept
	case walk.copies > 0:
		s.from, set = walk.last.seq+1, walk.last
	}
	for _, rested := range [...]walkedKeptCopy{set, hold.finishedBy} {
		if rested.seq > s.mark.seq {
			s.mark = rested
		}
	}
	judged := make(map[keptLane]uint64, len(s.judged)+len(hold.judged))
	maps.Copy(judged, s.judged)
	maps.Copy(judged, hold.judged)
	s.judged = judged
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
		laneWakes, err := keptLaneWakesItsRole(readCtx, cfg.client, wait.lane, wait.from, now, cfg.keptScanBound())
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

func keptLaneWakesItsRole(ctx context.Context, client *bus.Client, lane keptLane, from uint64, now time.Time, scanMax int) (bool, error) {
	search := bus.KeptSearch{After: from - 1}
	for range scanMax {
		stored, searched, err := nextKeptCopyOn(ctx, client, lane, search)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read role %s's kept lane from %d: %w", lane.role, search.After+1, err)
		}
		search = searched
		search.After = stored.Sequence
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
