package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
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
	stream string
	base   uint64
	// mark is the message the last pass read through, which the next walk's start rests on: where the
	// sweep holds no copy at or before it, the walk reads on from the one after it (walkStart), and a
	// pass that finds the stream no longer holds it (its sequence and store time) walks every kept
	// copy again, as main's sweep does once its mark left. It is the one record of where the passes
	// read through.
	mark       bus.KeptPosition
	held       keptIndexWalk
	from       uint64
	adopted    bool
	now        func() time.Time
	recorded   []byte
	recordedAt time.Time
	leader     bus.StreamLeader
	// carried holds the copies another leader's reads named, from the state a leader change or an
	// unreadable end dropped, until a pass under the new leader completes and holds what is left of
	// them. The new leader's reads can pass over a copy that is damaged on its disk alone, and the
	// index the pass publishes names the copy, so a drain waits at it in place of reading past it.
	// carried.read is the message those reads rested on: once the stream shows that it left
	// (storedAtGone), the stream went back past them, and the sweep drops what it carries.
	carried keptIndexWalk
	// fromStart is a sweep that dropped its state because the reads it rested on no longer hold
	// (again): as main's sweep, it walks every kept copy from the stream's start, and adopts no
	// recorded state in their place, until a pass completes.
	fromStart bool
	// pass is what the first half of a pass (walkKeptRoles), which the loop of the walks runs,
	// leaves for its second half (sweepWalkedRoles), which the sweep runs.
	pass keptSweepWalked
}

// keptSweepWalked is what the first half of a pass hands to its second half. The first half reads
// the sweep's state and walks from where walkStart says, in the loop that also walks for the
// claims, so the claims can take the copies it finds; the second half reads the open stretches,
// publishes the index and hands the roles over, in the sweep's own loop, so a handover that holds a
// slot holds no walk back. takenOnly is a first half that could not read the kept copies: the
// second half hands over the taken roles alone. fresh and based are what a pass that does not
// complete keeps of its walk (keepProgress). handsNothing is a first half whose walk the stream's
// new leader cut short: it kept what it read, and its second half hands nothing over.
type keptSweepWalked struct {
	takenOnly    bool
	handsNothing bool
	walk         keptIndexWalk
	fresh        keptIndexWalk
	base         uint64
	based        bool
	through      uint64
	throughAt    time.Time
	floor        keptFloor
	floorRead    bool
}

type keptOpenRange struct {
	from, through uint64
	unseen        bool
}

func newKeptRoleSweep() *keptRoleSweep {
	return &keptRoleSweep{slots: make(chan struct{}, roleKeepSweepHandovers), now: time.Now}
}

const keptSweepRecordRefresh = 5 * time.Minute

// walkKeptRoles is the first half of a sweep pass, which the loop of the walks runs
// (startKeptRoleWalks). It reads the state the last pass left, or the record a pass left, and walks
// from where walkStart says, as one of the loop's walks, so a claim takes what it finds and the walks
// remember what it read (remember, reportMissingKept); a pass whose last read lies below the read
// floor lists the kept lanes in place of a walk. It returns the walk, with walked false where the
// pass could not read the kept copies, and nil where it could not read the stream's identity or the
// message the last pass read through, so it leaves the sweep as it was and hands nothing over.
func walkKeptRoles(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) (walk *keptCopyWalk, walked bool) {
	walks := &cfg.roleKeepDrains.walks
	pause := keptWalkRestartPause
	defer func() { walks.rest(cfg.clk(), pause) }()
	sweep.pass = keptSweepWalked{}
	count, countErr := cfg.client.CountKept(ctx)
	if ctx.Err() == nil && walks.goesUncounted(countErr != nil) {
		cfg.logger.LogEvent(slog.LevelWarn, keptUncountedLine, slog.String("error", countErr.Error()))
	}
	// A first half that cannot begin its walk fails the loop's walks as one that cannot begin does,
	// and its second half hands over the taken roles alone.
	takenOnly := func(leader bus.StreamLeader) (*keptCopyWalk, bool) {
		walks.fail(nil, walks.walksAgain(ctx, cfg, bus.StreamLeader{}))
		sweep.pass.takenOnly = true
		return &keptCopyWalk{leader: leader}, false
	}
	// The newest kept message is read before the message the last pass read through is read back:
	// the other way round, that one could stand, the stream then be restored and filled again past
	// it, and the walk start past copies that no pass read.
	end, endAt, leader, ok := keptEnd(ctx, cfg)
	if !ok {
		return takenOnly(bus.StreamLeader{})
	}
	last, ok := sweep.begin(ctx, cfg)
	if !ok {
		walks.fail(nil, walks.walksAgain(ctx, cfg, bus.StreamLeader{}))
		return nil, false
	}
	reopened := walks.openedAgain(ctx, cfg.client, leader)
	if reopened && sweep.mark.Sequence != 0 {
		// A stretch the stream's leader could not read answers again, so the copies in it were read
		// by no pass: the sweep walks every kept copy again from the stream's start (walkStart), as
		// main's sweep does, and keeps naming the copies its passes named.
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep found a stretch of the stream it could not read answering again, so it walks every kept copy again and keeps naming the copies its passes named",
			slog.Uint64("through", sweep.mark.Sequence),
			slog.String("leader", leader.Name))
		sweep.carry(sweep.held, keptIndexCopy{seq: sweep.mark.Sequence, stored: sweep.mark.Stored})
		sweep.again()
	}
	if sweep.mark.Sequence != 0 && !leader.Is(sweep.leader) {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's state rests on the reads of another leader of the stream, so it walks every kept copy again: a leader passes over a message that is damaged on its own disk",
			slog.Uint64("through", sweep.mark.Sequence),
			slog.String("leader", leader.Name),
			slog.String("former_leader", sweep.leader.Name))
		sweep.carry(sweep.held, keptIndexCopy{seq: sweep.mark.Sequence, stored: sweep.mark.Stored})
		sweep.again()
	}
	sweep.leader = leader
	if sweep.mark.Sequence == 0 {
		// The old carry is checked against its own end before other names join it. A pass can
		// publish its index and end before it records its state, so the copies the published index
		// names are carried too, under any leader, where their own end stands. While the sweep carries
		// names, that index stays for the drains, which read it as another leader's, by its named
		// copies alone, until this pass publishes its own: a pass that cannot read the record ends
		// before it publishes. The search progress drains noted under it goes: it rests on the
		// former leader's reads.
		if !sweep.keepCarried(ctx, cfg) {
			return takenOnly(leader)
		}
		if named, end, ok := cfg.keptIndex.publishedNamed(sweep.stream); ok && len(named.lanes) != 0 {
			gone, read := carriedEndGone(ctx, cfg, end)
			if !read {
				return takenOnly(leader)
			}
			if !gone {
				sweep.carry(named, end)
			}
		}
		if len(sweep.carried.lanes) == 0 {
			cfg.keptIndex.clear()
		} else {
			cfg.keptIndex.forgetFound()
		}
		if !reopened && !sweep.fromStart && !sweep.adopt(ctx, cfg, last, leader) {
			return takenOnly(leader)
		}
	}
	if !sweep.keepCarried(ctx, cfg) {
		return takenOnly(leader)
	}
	floor, floorRead := keptPassFloor(ctx, cfg)
	if !floorRead && sweep.mark.Sequence != 0 {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the read floor, so this pass does not walk the kept copies",
			slog.Uint64("through", sweep.mark.Sequence),
			slog.Uint64("end", end))
		sweep.unstage()
		return takenOnly(leader)
	}
	listBelowFloor := floorRead && sweep.mark.Sequence != 0 && sweep.mark.Sequence+1 < floor.seq
	cfg.logger.LogEvent(slog.LevelInfo, "listener kept role sweep pass started",
		slog.Uint64("through", sweep.mark.Sequence),
		slog.Uint64("end", end),
		slog.Uint64("floor", floor.seq),
		slog.Bool("skipped_walk_below_floor", listBelowFloor))
	sweep.takeFound(cfg.keptIndex.takeFound(sweep.stream))
	from := sweep.mark.Sequence + 1
	walk = &keptCopyWalk{leader: leader}
	var fresh keptIndexWalk
	var err error
	ended := false
	start := sweep.walkStart(walks, leader)
	switch {
	case listBelowFloor:
		// JetStream requests: one list of the kept lanes and the pass's bounded stretch reads
		// (keptPassReadBound), in place of a walk that would start below the floor.
		fresh, err = seedKeptCopies(ctx, cfg, sweep.stream, end)
	case end != 0 && end >= start:
		walk = walks.beginAt(start, bus.KeptPosition{Sequence: end, Stored: endAt}, leader, reopened)
		fresh, ended, err = walkKeptPass(ctx, cfg, walk, start, sweep.mark.Sequence, keptWalkFarHop(end, floor))
	}
	cfg.roleKeptSweepWalked.Add(int64(fresh.copies))
	walks.remember(walk)
	base, baseErr := sweep.coverageBase(ctx, cfg, from)
	// A walk that found another message at or past its end than the one it reads to ran while the
	// stream went back under it: the copies it passed before that can be gone and others kept at
	// their sequences. As a pass that cannot read back the message it read through, the pass keeps
	// none of what it read, and the next walk starts where this one did.
	based := baseErr == nil && !errors.Is(err, errKeptWalkEndGone)
	if err == nil {
		walks.finish(walk)
		countUnreadKept(ctx, cfg)
		if countErr == nil {
			reportMissingKept(ctx, cfg, count, end)
		}
		err = baseErr
	} else if again := walks.walksAgain(ctx, cfg, leader); again && walk.end.Sequence != 0 {
		// As after any walk of the loop that the stream's new leader cut short, this pass hands
		// nothing over and the next comes at once. The sweep keeps what the walk read, as after any
		// pass that does not complete, so the next pass carries the copies it named.
		walks.fail(walk, again)
		if walk.through >= from {
			pause = 0
		}
		if start == 0 {
			// A walk from the stream's start that the new leader cut short leaves the reopening
			// standing, as main's does: the next pass walks every kept copy again.
			walks.keepReopened()
		}
		walks.sweepAgain()
		if based {
			sweep.keepProgress(fresh, base, sweep.passedThrough(walks, leader, walk, start, fresh.read.seq))
		}
		sweep.unstage()
		sweep.pass = keptSweepWalked{handsNothing: true}
		return walk, false
	} else {
		walks.fail(walk, again)
	}
	walked = err == nil
	if err != nil && ctx.Err() == nil {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the kept copies",
			slog.Uint64("from", start),
			slog.Int("read", fresh.copies),
			slog.Uint64("read_through", fresh.read.seq),
			slog.String("error", err.Error()))
	}
	through, throughAt := sweep.mark.Sequence, sweep.mark.Stored
	switch {
	case ended && fresh.read.seq > through:
		through, throughAt = fresh.read.seq, fresh.read.stored
	case ended:
		// A slow read ended the walk at or before the last pass's end: the pass reads through nothing
		// past it.
	case end >= through:
		through, throughAt = end, endAt
	}
	named := sweep.carried.before(sweep.held.before(fresh))
	named.passed = sweep.passedThrough(walks, leader, walk, start, through)
	if walk.end.Sequence != 0 {
		closeReadStretches(walks, leader, &named, start, fresh)
	}
	sweep.pass = keptSweepWalked{
		walk:      named,
		fresh:     fresh,
		base:      base,
		based:     based,
		through:   through,
		throughAt: throughAt,
		floor:     floor,
		floorRead: floorRead,
	}
	return walk, walked
}

// sweepWalkedRoles is the second half of a sweep pass, which the sweep runs: it reads the open
// stretches its budget allows, publishes the index, hands over each role with copies left or a
// takeover under way, and moves the sweep's state past what the pass read. A pass that does not
// complete keeps what its walk read (keepProgress).
func sweepWalkedRoles(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep, loop *keptCopyWalk, walked bool) {
	cfg.sweeping = true
	pass := sweep.pass
	sweep.pass = keptSweepWalked{}
	switch {
	case pass.handsNothing:
		return
	case pass.takenOnly:
		handOverTakenRoles(ctx, cfg, sweep)
		return
	}
	completed := false
	defer func() {
		if completed {
			return
		}
		if !walked && pass.based {
			sweep.keepProgress(pass.fresh, pass.base, pass.walk.passed)
		}
		sweep.unstage()
	}()
	walk, through, throughAt := pass.walk, pass.through, pass.throughAt
	budget := keptReadBudget{left: cfg.keptPassReadBound(), pacer: cfg.keptReads}
	if walked {
		if pass.floorRead {
			cfg.roleKeptSweepWalked.Add(int64(nameOpenCopies(ctx, cfg, sweep.stream, pass.floor, &walk, &budget)))
			cfg.roleKeptSweepStretchReads.Add(int64(budget.reads))
		}
		cfg.keptIndex.publish(walk, pass.base, through, throughAt, sweep.stream, sweep.leader)
	}
	taken := takenRoles(ctx, &cfg)
	lanes := walk.roleLanes()
	// A lane the count shows lacks copies in a stretch the stream's leader cannot read has its head
	// read as any lane the pass names, though the pass names no copy of it.
	for _, lane := range cfg.roleKeepDrains.walks.lanesThatLack() {
		if !slices.Contains(lanes[lane.role], lane.keepFor) {
			lanes[lane.role] = append(lanes[lane.role], lane.keepFor)
			slices.Sort(lanes[lane.role])
		}
	}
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
			copies, open := walk.lanes[role][keepFor], walk.open[lane]
			if open.unseen && len(copies) == 0 {
				hold.at(lane, keptSweepHoldUnseen, nil, open, false, nil)
				continue
			}
			if laneHasCopiesLeftIn(ctx, cfg, lane, copies, open, through, &hold) {
				left = append(left, lane)
			}
		}
		if !handOverSweptRoleOnce(ctx, cfg, sweep, role, taken, left, walk.walkedOf(role)) {
			return
		}
	}
	if !walked || ctx.Err() != nil {
		return
	}
	first := uint64(0)
	if len(hold.lanes) != 0 {
		firstCtx, cancelFirst := context.WithTimeout(ctx, keptLaneHeadReadBound())
		read, err := cfg.client.FirstStoredSequence(firstCtx)
		cancelFirst()
		if err != nil {
			cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep could not read the stream's first sequence, so it holds every stretch its lane-head reads left it and reports every copy",
				slog.String("role", hold.role),
				slog.Uint64("sequence", hold.kept.Sequence),
				slog.String("error", err.Error()))
		} else {
			first = read
			hold.settle(first)
		}
	}
	if ctx.Err() != nil {
		return
	}
	if stands, err := storedAtStands(ctx, cfg.client, through, throughAt); through != 0 && (err != nil || !stands) {
		if ctx.Err() == nil {
			if err == nil {
				err = nats.ErrMsgNotFound
			}
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read back a message its next walk's start would rest on, so the next walk starts where this one did",
				slog.Uint64("from", sweep.mark.Sequence+1),
				slog.Uint64("sequence", through),
				slog.String("error", err.Error()))
		}
		return
	}
	sweep.advance(cfg, walk.copies, hold, pass.base, through, throughAt, first, recordsReadLast(loop, through))
	sweep.held.passed = slices.DeleteFunc(slices.Clone(walk.passed), func(stretch bus.KeptGap) bool {
		return stretch.Through < max(first, sweep.base)
	})
	cfg.keptIndex.publish(sweep.held, sweep.base, sweep.mark.Sequence, sweep.mark.Stored, sweep.stream, sweep.leader)
	sweep.record(ctx, cfg, pass.floor)
	open, unseen := 0, 0
	for _, stretch := range sweep.held.open {
		open++
		if stretch.unseen {
			unseen++
		}
	}
	cfg.logger.LogEvent(slog.LevelInfo, "listener kept role sweep pass",
		slog.Int("lanes", len(lanes)),
		slog.Int("stretch_reads", budget.reads),
		slog.Int("copies", walk.copies),
		slog.Int("open_stretches", open),
		slog.Int("unseen_lanes", unseen),
		slog.Uint64("through", sweep.mark.Sequence))
	completed = true
	sweep.adopted, sweep.fromStart = false, false
}

func handOverTakenRoles(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) {
	taken := takenRoles(ctx, &cfg)
	roleNames := make([]string, 0, len(taken))
	for role := range taken {
		roleNames = append(roleNames, role)
	}
	slices.Sort(roleNames)
	for _, role := range roleNames {
		if ctx.Err() != nil {
			return
		}
		select {
		case sweep.slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		if !handOverSweptRoleOnce(ctx, cfg, sweep, role, taken, nil, nil) {
			return
		}
	}
}

func handOverSweptRoleOnce(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep, role string, taken map[string][]bus.StoredTakeoverRecord, left []keptLane, walked map[time.Duration][]walkedKeptCopy) bool {
	records, takenRole := taken[role]
	if !takenRole && len(left) == 0 {
		<-sweep.slots
		return true
	}
	release, held := cfg.roleKeepDrains.tryHold(role)
	if !held {
		<-sweep.slots
		return true
	}
	admitted := cfg.roleKeepDrains.run(func(context.Context) {
		if waiting := handOverSweptRole(ctx, cfg, role, records, left, release); len(waiting) != 0 {
			for i := range waiting {
				waiting[i].walked = walked[waiting[i].lane.keepFor]
			}
			raiseKeptRoleWake(ctx, cfg, role, waiting)
		}
		<-sweep.slots
	})
	if !admitted {
		release()
		<-sweep.slots
	}
	return admitted
}

func (s *keptRoleSweep) unstage() {
	if s.adopted {
		stream := s.stream
		s.restart()
		s.stream = stream
	}
}

// carry keeps the copies held names, not its open stretches, as copies another leader's reads
// named, with end, the message those reads rested on. A carry of no names keeps no end.
func (s *keptRoleSweep) carry(held keptIndexWalk, end keptIndexCopy) {
	var named keptIndexWalk
	held.each(named.add)
	if len(named.lanes) == 0 {
		return
	}
	read := end
	if len(s.carried.lanes) != 0 && s.carried.read.seq > end.seq {
		read = s.carried.read
	}
	s.carried = s.carried.before(named)
	s.carried.read = read
}

// restart drops the sweep's state, as reset does, and keeps what it carries.
func (s *keptRoleSweep) restart() {
	carried := s.carried
	s.reset()
	s.carried = carried
}

// again is restart where the reads the sweep's state rests on no longer hold: as main's sweep, each
// pass then walks every kept copy from the stream's start, and adopts no recorded state, until one
// completes (fromStart).
func (s *keptRoleSweep) again() {
	s.restart()
	s.fromStart = true
}

// keepCarried drops what the sweep carries once the stream shows that the message the carried
// copies' reads rested on left it: a stream whose sequences went back can hold another copy of a
// lane at a carried copy's sequence. A leader that cannot read that message shows only that.
func (s *keptRoleSweep) keepCarried(ctx context.Context, cfg listenerDeliveryHandlerConfig) bool {
	if len(s.carried.lanes) == 0 {
		s.carried = keptIndexWalk{}
		return true
	}
	gone, read := carriedEndGone(ctx, cfg, s.carried.read)
	if gone {
		s.carried = keptIndexWalk{}
	}
	return read
}

// carriedEndGone answers whether the stream shows that end, the message carried copies' reads
// rested on, left it, and false for read where it could not be read back to tell.
func carriedEndGone(ctx context.Context, cfg listenerDeliveryHandlerConfig, end keptIndexCopy) (gone, read bool) {
	if end.seq == 0 {
		return false, true
	}
	stands, err := storedAtStands(ctx, cfg.client, end.seq, end.stored)
	if errors.Is(err, bus.ErrUnreadableSubject) {
		return false, true
	}
	if err == nil && !stands {
		gone, err = storedAtGone(ctx, cfg.client, end.seq, end.stored)
	}
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read back the message the copies it carries rest on, so this pass does not walk the kept copies",
				slog.Uint64("sequence", end.seq),
				slog.String("error", err.Error()))
		}
		return false, false
	}
	if gone {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep found the stream no longer holding the message the copies it carries rest on, so it drops them: the stream went back past them",
			slog.Uint64("sequence", end.seq))
	}
	return gone, true
}

func (s *keptRoleSweep) takeFound(found map[keptLane]keptFound) {
	applyFound(&s.held, found)
}

func (s *keptRoleSweep) coverageBase(ctx context.Context, cfg listenerDeliveryHandlerConfig, from uint64) (uint64, error) {
	stream, first, _, err := cfg.client.StreamPosition(ctx)
	switch {
	case err != nil:
		return 0, fmt.Errorf("read the stream's first sequence after the read of the kept copies from %d: %w", from, err)
	case stream != s.stream:
		return 0, fmt.Errorf("the stream is %q after the read of the kept copies from %d, not %q, which the pass read", stream, from, s.stream)
	case first > from:
		return max(s.base, first), nil
	}
	return s.base, nil
}

func (s *keptRoleSweep) keepProgress(fresh keptIndexWalk, base uint64, passed []bus.KeptGap) {
	if s.mark.Sequence == 0 || fresh.read.seq <= s.mark.Sequence {
		return
	}
	s.held = s.held.before(keptIndexWalk{lanes: fresh.lanes, copies: fresh.copies, last: fresh.last})
	s.held.passed = passed
	s.base, s.mark, s.adopted = base, fresh.read.position(), false
	s.from = s.held.oldest(s.mark.Sequence+1, 0)
}

const (
	roleKeepPassReads   = 300
	roleKeepReadSpacing = 200 * time.Millisecond
)

type keptReadPacer struct {
	mu      sync.Mutex
	spacing time.Duration
	next    time.Time
}

func newKeptReadPacer(spacing time.Duration) *keptReadPacer {
	return &keptReadPacer{spacing: spacing}
}

func (p *keptReadPacer) wait(ctx context.Context) error {
	if p == nil {
		return ctx.Err()
	}
	at := time.Now()
	p.mu.Lock()
	if p.next.After(at) {
		at = p.next
	}
	p.next = at.Add(p.spacing)
	p.mu.Unlock()
	wait := time.NewTimer(time.Until(at))
	defer wait.Stop()
	select {
	case <-wait.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *keptReadPacer) holdFor(spacing time.Duration) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if at := time.Now().Add(spacing); at.After(p.next) {
		p.next = at
	}
}

func (p *keptReadPacer) after() {
	if p != nil {
		p.holdFor(p.spacing)
	}
}

const (
	roleKeepSlowRead       = time.Second
	roleKeepReadSpacingMax = 4 * time.Second
)

type keptReadBudget struct {
	left, reads int
	pacer       *keptReadPacer
}

func (b *keptReadBudget) take(ctx context.Context, n int) bool {
	if b.left < n {
		b.left = 0
		return false
	}
	for range n {
		if b.pacer.wait(ctx) != nil {
			return false
		}
	}
	b.left -= n
	b.reads += n
	return true
}

func (b *keptReadBudget) timed(cfg listenerDeliveryHandlerConfig, lane keptLane, took time.Duration) {
	if took <= roleKeepSlowRead {
		return
	}
	b.left = 0
	b.pacer.holdFor(roleKeepReadSpacingMax)
	cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep ended this pass's stretch reads at a slow read",
		slog.String("role", lane.role),
		slog.Duration("keep_for", lane.keepFor),
		slog.Duration("took", took))
}

var errKeptReadsSpent = errors.New("the kept-role sweep pass's read budget is spent")

func nameOpenCopies(ctx context.Context, cfg listenerDeliveryHandlerConfig, stream string, floor keptFloor, walk *keptIndexWalk, budget *keptReadBudget) int {
	lanes := slices.SortedFunc(maps.Keys(walk.open), func(a, b keptLane) int {
		return cmp.Or(compareBools(!walk.open[a].unseen, !walk.open[b].unseen), cmp.Compare(a.role, b.role), cmp.Compare(a.keepFor, b.keepFor))
	})
	before := maps.Clone(walk.open)
	skipped := make(map[keptLane]uint64)
	defer keepStretchesReadBelowFirst(ctx, cfg, stream, walk, before, skipped)
	named := 0
	for _, lane := range lanes {
		if ctx.Err() != nil || budget.left == 0 {
			break
		}
		open := walk.open[lane]
		if !open.unseen && open.from < floor.seq {
			continue
		}
		if open.unseen {
			if budget.left < 2 {
				break
			}
			headCtx, cancelHead := context.WithTimeout(ctx, keptLaneHeadReadBound())
			var started time.Time
			timeRead := func() {
				if !started.IsZero() {
					budget.timed(cfg, lane, time.Since(started))
					started = time.Time{}
				}
			}
			head, err := readKeptLaneHeadSpaced(headCtx, cfg.client, lane, func() bool {
				timeRead()
				if !budget.take(ctx, 1) {
					return false
				}
				started = time.Now()
				return true
			})
			timeRead()
			cancelHead()
			if err != nil && (ctx.Err() != nil || errors.Is(err, errKeptReadsSpent) || keptReadUnanswered(err)) {
				continue
			}
			if err == nil && head.cursorSeq > open.through {
				// A cursor written past the pass's end can be lost with the stream's tail, so it
				// passes no copy here, as in laneHasCopiesLeft.
				head.cursor, head.left = bus.KeptRoleCursor{}, head.last != 0
			}
			if err != nil || head.last == 0 {
				head = keptLaneHead{last: open.through, left: true}
			}
			// The stretch starts at the first copy the cursor owes (keptOwedFrom), which a gap of the
			// cursor below kept can set before kept.
			stop := min(open.through, head.last)
			from := keptOwedFrom(head.cursor, open.from)
			if from > stop || !head.left && from > head.cursor.Kept {
				delete(walk.open, lane)
				continue
			}
			open = keptOpenRange{from: from, through: stop}
			walk.open[lane] = open
			if open.from < floor.seq {
				continue
			}
		}
		next := open.from
		read := 0
		for read < cfg.keptScanBound() && next <= open.through {
			if noted, ok := cfg.keptIndex.foundIn(stream, lane); ok && noted.from > next {
				walk.open[lane] = keptOpenRange{from: next, through: open.through}
				applyFoundLane(walk, lane, noted)
				moved, still := walk.open[lane]
				if !still {
					next = open.through + 1
					break
				}
				next = moved.from
				continue
			}
			if !budget.take(ctx, 1) {
				break
			}
			stored, _, took, err := readKeptLane(ctx, cfg, lane, next, bus.KeptSearch{}, keptReadSiteStretch)
			budget.timed(cfg, lane, took)
			if _, found := skipped[lane]; err == nil && stored.Sequence > next && !found {
				skipped[lane] = next
			}
			if err == nil && stored.Sequence > open.through {
				next = open.through + 1
				break
			}
			if err != nil {
				if ctx.Err() == nil && !errors.Is(err, nats.ErrMsgNotFound) {
					cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep could not read a role's open kept stretch",
						slog.String("role", lane.role),
						slog.Uint64("from", next),
						slog.String("error", err.Error()))
				}
				break
			}
			walk.add(lane, keptIndexCopy{seq: stored.Sequence, stored: stored.Time, window: bus.KeptCopyWindow(stored, listenerRoleKeepWindow)})
			walk.copies++
			named++
			read++
			next = stored.Sequence + 1
		}
		if read != 0 {
			walk.lanes[lane.role][lane.keepFor] = orderedOnce(walk.lanes[lane.role][lane.keepFor])
		}
		if next > open.through {
			delete(walk.open, lane)
		} else {
			walk.open[lane] = keptOpenRange{from: next, through: open.through}
		}
	}
	return named
}

func keepStretchesReadBelowFirst(ctx context.Context, cfg listenerDeliveryHandlerConfig, stream string, walk *keptIndexWalk, before map[keptLane]keptOpenRange, skipped map[keptLane]uint64) {
	if len(skipped) == 0 {
		return
	}
	now, first, _, err := cfg.client.StreamPosition(ctx)
	for lane, start := range skipped {
		if err == nil && now == stream && first <= start {
			continue
		}
		walk.open[lane] = before[lane]
		if ctx.Err() != nil {
			continue
		}
		attrs := []slog.Attr{slog.String("role", lane.role), slog.Duration("keep_for", lane.keepFor), slog.Uint64("start", start), slog.Uint64("first", first), slog.String("stream", now)}
		if err != nil {
			attrs = append(attrs, slog.String("error", err.Error()))
		}
		cfg.logger.LogEvent(slog.LevelInfo, "listener kept role sweep keeps a lane's open stretch as it was before this pass's reads: it cannot show that the stream held the start of a read that answered a later copy", attrs...)
	}
}

func keptReadUnanswered(err error) bool {
	return lostConnection(err) != nil ||
		errors.Is(err, nats.ErrConnectionClosed) ||
		errors.Is(err, nats.ErrTimeout) ||
		errors.Is(err, nats.ErrNoResponders) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled)
}

func compareBools(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	default:
		return -1
	}
}

func seedKeptCopies(ctx context.Context, cfg listenerDeliveryHandlerConfig, stream string, end uint64) (keptIndexWalk, error) {
	var walk keptIndexWalk
	if end == 0 {
		return walk, nil
	}
	subjects, err := cfg.client.KeptLaneSubjects(ctx, stream, end)
	if err != nil {
		return walk, fmt.Errorf("list the kept lanes: %w", err)
	}
	for _, subject := range subjects {
		if lane, ok := keptLaneOf(subject); ok {
			walk.openLane(lane, keptOpenRange{from: 1, through: end, unseen: true})
		}
	}
	return walk, nil
}

// keptEnd is the newest kept message, which a pass reads through, and the leader that answered for
// it (keptWalkEnd, which answers the newest readable kept message where the leader cannot read the
// newest).
func keptEnd(ctx context.Context, cfg listenerDeliveryHandlerConfig) (uint64, time.Time, bus.StreamLeader, bool) {
	end, leader, err := keptWalkEnd(ctx, cfg)
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the last kept message, which its walk reads through",
				slog.Uint64("sequence", end.Sequence),
				slog.String("error", err.Error()))
		}
		return 0, time.Time{}, bus.StreamLeader{}, false
	}
	return end.Sequence, end.Stored, leader, true
}

type keptIndexCopy struct {
	seq    uint64
	stored time.Time
	window time.Duration
}

func (c keptIndexCopy) position() bus.KeptPosition {
	return bus.KeptPosition{Sequence: c.seq, Stored: c.stored}
}

// keptIndexWalk is what a pass's reads named: each lane's copies, and the open stretches of the lanes
// whose copies in them are not all named. passed is each stretch the passes read through while the
// stream's leader could not read it, as main's walk passes over such a stretch (nextReadableKept):
// the walk named no copy of any lane there, so the index covers no lane in it (coverBySweep), and a
// drain reads a lane across it by its subject (nextKeptCopyIn), as main's drain reads every lane.
type keptIndexWalk struct {
	lanes  map[string]map[time.Duration][]keptIndexCopy
	open   map[keptLane]keptOpenRange
	passed []bus.KeptGap
	copies int
	last   keptIndexCopy
	read   keptIndexCopy
}

// passedThrough is what a pass that read from start through through leaves of the stretches its
// passes read through unread: those of the sweep's state that its walk did not read, and each one
// the walks noted, under leader, in what the walk read. A pass that made no walk leaves the sweep's.
func (s *keptRoleSweep) passedThrough(walks *keptWalks, leader bus.StreamLeader, walk *keptCopyWalk, start, through uint64) []bus.KeptGap {
	read := walk != nil && walk.end.Sequence != 0
	var passed []bus.KeptGap
	for _, stretch := range s.held.passed {
		if !read || stretch.From < start || stretch.Through > through {
			passed = append(passed, stretch)
		}
	}
	if read {
		passed = append(passed, walks.unreadBetween(leader, max(start, 1)-1, through)...)
	}
	slices.SortFunc(passed, func(a, b bus.KeptGap) int { return cmp.Compare(a.From, b.From) })
	var merged []bus.KeptGap
	for _, stretch := range passed {
		if last := len(merged) - 1; last >= 0 && stretch.From <= merged[last].Through+1 {
			merged[last].Through = max(merged[last].Through, stretch.Through)
			continue
		}
		merged = append(merged, stretch)
	}
	return merged
}

func keptWalkFarHop(end uint64, floor keptFloor) uint64 {
	if floor.seq == 0 || floor.seq > end {
		return 1
	}
	return max(1, (end+1-floor.seq)/roleKeepPassReads)
}

// walkKeptStretch walks the stretch past the sweep's last pass as one of the loop's walks
// (walkKeptCopiesPaced), so a claim takes the copies it finds, at the pace of the sweep's reads: a
// hop past far makes the next read wait for the kept-read pacer, and a read slower than
// roleKeepSlowRead ends the walk there, with ended set, so the next pass reads on from there. It
// answers the copies it read and the last message it read, also where it failed part way.
func walkKeptStretch(ctx context.Context, cfg listenerDeliveryHandlerConfig, walk *keptCopyWalk, from, far uint64) (fresh keptIndexWalk, ended bool, err error) {
	return walkKeptPass(ctx, cfg, walk, from, 0, far)
}

// walkKeptPass is a pass's walk from from (walkStart): walkKeptStretch, where the held range up to
// past, the message the last pass read through, is read again at main's pace, as main's walk from
// its hold reads it (keptWalkPace.past).
func walkKeptPass(ctx context.Context, cfg listenerDeliveryHandlerConfig, walk *keptCopyWalk, from, past, far uint64) (fresh keptIndexWalk, ended bool, err error) {
	pace := &keptWalkPace{far: far, past: past}
	ended, err = walkKeptCopiesPaced(ctx, cfg, walk, from, pace)
	fresh.read = keptIndexCopy{seq: pace.read.Sequence, stored: pace.read.Stored}
	for role, lanes := range walk.lanes {
		for keepFor, copies := range lanes {
			for _, walked := range copies {
				fresh.add(keptLane{role: role, keepFor: keepFor}, keptIndexCopy{seq: walked.Sequence, stored: walked.Stored, window: walked.window})
				fresh.copies++
			}
		}
	}
	return fresh, ended, err
}

// closeReadStretches drops each open stretch of named that the pass's walk, which began at began,
// read through: the walk began at or before its start, read past its end and passed no stretch the
// stream's leader cannot read in it, so fresh names each copy in it that the leader reads, and the
// pass's stretch reads would read it again (nameOpenCopies).
func closeReadStretches(walks *keptWalks, leader bus.StreamLeader, named *keptIndexWalk, began uint64, fresh keptIndexWalk) {
	for lane, open := range named.open {
		if began > open.from || open.through > fresh.read.seq {
			continue
		}
		if _, unread := walks.unreadIn(leader, max(open.from, 1)-1, open.through); !unread {
			delete(named.open, lane)
		}
	}
}

func (w *keptIndexWalk) add(lane keptLane, walked keptIndexCopy) {
	if walked.seq > w.last.seq {
		w.last = walked
	}
	if w.lanes == nil {
		w.lanes = make(map[string]map[time.Duration][]keptIndexCopy)
	}
	lanes := w.lanes[lane.role]
	if lanes == nil {
		lanes = make(map[time.Duration][]keptIndexCopy)
		w.lanes[lane.role] = lanes
	}
	lanes[lane.keepFor] = append(lanes[lane.keepFor], walked)
}

func (w *keptIndexWalk) openLane(lane keptLane, open keptOpenRange) {
	if w.open == nil {
		w.open = make(map[keptLane]keptOpenRange)
	}
	w.open[lane] = open
}

func (w keptIndexWalk) roleLanes() map[string][]time.Duration {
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

func (w keptIndexWalk) view(lane keptLane, stream string, base, through uint64, throughAt time.Time) keptIndexView {
	view := keptIndexView{ready: stream != "", stream: stream, base: base, through: through, throughAt: throughAt, open: w.open[lane], passed: w.passed}
	for _, walked := range w.lanes[lane.role][lane.keepFor] {
		view.copies = append(view.copies, walked.seq)
		view.named = append(view.named, walked)
	}
	return view
}

const (
	keptSweepHoldLeft   = "copies_left"
	keptSweepHoldUnread = "head_unread"
	keptSweepHoldUnseen = "head_unseen"
)

// keptSweepHold holds a pass's walk at the oldest copy it found left on a lane. kept is that copy,
// as a walk of the loop lists it (walkedKeptCopy), so it reads as main's hold does.
type keptSweepHold struct {
	kept         walkedKeptCopy
	role, reason string
	lanes        []keptSweepHeldLane
}

// keptSweepHeldLane is a lane the pass holds. gaps are the gaps of its cursor where the pass held
// copies its cursor had not passed, as main's hold has them: one whose cursor nobody knows holds the
// next walk from its start where it holds the lane's first copy (keptRoleSweep.advance).
type keptSweepHeldLane struct {
	lane   keptLane
	reason string
	copies []keptIndexCopy
	open   keptOpenRange
	empty  bool
	gaps   []bus.KeptGap
}

func (h *keptSweepHold) at(lane keptLane, reason string, copies []keptIndexCopy, open keptOpenRange, empty bool, gaps []bus.KeptGap) {
	h.lanes = append(h.lanes, keptSweepHeldLane{lane: lane, reason: reason, copies: copies, open: open, empty: empty, gaps: gaps})
	h.note(lane.role, reason, copies)
}

func (h *keptSweepHold) note(role, reason string, copies []keptIndexCopy) {
	if len(copies) != 0 && (h.kept.Sequence == 0 || copies[0].seq < h.kept.Sequence) {
		h.kept, h.role, h.reason = walkedKeptCopy{KeptPosition: copies[0].position(), window: copies[0].window}, role, reason
	}
}

func (h *keptSweepHold) settle(first uint64) {
	h.kept, h.role, h.reason = walkedKeptCopy{}, "", ""
	lanes := h.lanes[:0]
	for _, held := range h.lanes {
		if held.empty && held.open.from >= first {
			held.open = keptOpenRange{}
		}
		if len(held.copies) == 0 && held.open.from == 0 {
			continue
		}
		lanes = append(lanes, held)
		stored, _ := slices.BinarySearchFunc(held.copies, first, func(c keptIndexCopy, seq uint64) int { return cmp.Compare(c.seq, seq) })
		h.note(held.lane.role, held.reason, held.copies[stored:])
	}
	h.lanes = lanes
}

// laneHasCopiesLeft is laneHasCopiesLeftIn for the copies a walk of the loop listed
// (walkedKeptCopy), with no open stretch and no pass end, so no cursor write counts as past it.
func laneHasCopiesLeft(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, walked []walkedKeptCopy, hold *keptSweepHold) bool {
	named := make([]keptIndexCopy, len(walked))
	for i, c := range walked {
		named[i] = keptIndexCopy{seq: c.Sequence, stored: c.Stored, window: c.window}
	}
	return laneHasCopiesLeftIn(ctx, cfg, lane, named, keptOpenRange{}, math.MaxUint64, hold)
}

// laneHasCopiesLeftIn reads a lane's head and holds the walked copies and open stretch its cursor has
// not passed. The pass validates what it read through its end, through, alone, so a cursor written
// past that end counts for nothing: a restore to a snapshot that keeps the message at through and
// drops that cursor write would otherwise leave a copy the pass let go named by no index and passed
// by no cursor. A later pass, whose end lies past the write, lets the copy go. Whether the cursor
// passed a copy is its standing (bus.KeptRoleCursor.Standing): a copy in a gap of the cursor below
// kept is still owed, as on main. A lane with none of these is handed over where its cursor is short
// of its last copy, tries its gaps on copies the pass named, holds a gap note no read showed
// stored, or lacks copies past its cursor in a stretch the stream's leader cannot read.
func laneHasCopiesLeftIn(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, walked []keptIndexCopy, open keptOpenRange, through uint64, hold *keptSweepHold) bool {
	walks := &cfg.roleKeepDrains.walks
	headCtx, cancelHead := context.WithTimeout(ctx, keptLaneHeadReadBound())
	unreported := bus.WithUnreadableUnreported(headCtx)
	head, err := readKeptLaneHead(unreported, cfg.client, lane)
	if err == nil {
		err = readCursorOfEmptyLane(unreported, cfg.client, lane, &head)
	}
	cancelHead()
	if head.cursorUnread && walks.goesPastCursors() {
		hold.at(lane, keptSweepHoldUnread, walked, open, false, nil)
		return true
	}
	if err != nil && !head.newestUnread {
		err = walks.recordUnread(lane, err)
		hold.at(lane, keptSweepHoldUnread, walked, open, false, nil)
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep could not read a role's kept lane",
			slog.String("role", lane.role),
			slog.String("error", err.Error()))
		return false
	}
	listed := make([]walkedKeptCopy, len(walked))
	for i, c := range walked {
		listed[i] = walkedKeptCopy{KeptPosition: c.position(), window: c.window}
	}
	walks.waits(lane, listed, head.cursor)
	if head.cursorSeq > through {
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep found a role's cursor written past the pass's end, so it holds every copy it walked on the lane",
			slog.String("role", lane.role),
			slog.Uint64("cursor_written_at", head.cursorSeq),
			slog.Uint64("through", through))
		head.cursor, head.left = bus.KeptRoleCursor{}, head.last != 0 || head.newestUnread
	}
	var left []keptIndexCopy
	if first := slices.IndexFunc(walked, func(c keptIndexCopy) bool { return head.cursor.Standing(c.seq) != bus.KeptDone }); first >= 0 {
		left = walked[first:]
	}
	if open.from != 0 {
		open.from, open.unseen = keptOwedFrom(head.cursor, open.from), false
		if open.from > open.through || head.last != 0 && !head.left && open.from > head.cursor.Kept {
			open = keptOpenRange{}
		}
	}
	triesGaps := len(walked) != 0 && len(head.cursor.Gaps) != 0
	_, untold := cfg.roleKeepDrains.notes.Load(lane.cursorSubject())
	if len(left) == 0 && open.from == 0 {
		return head.left || triesGaps || untold || head.newestUnread && walks.lacksPast(lane, head.cursor.Kept)
	}
	reason := keptSweepHoldLeft
	if head.newestUnread {
		reason = keptSweepHoldUnread
	}
	hold.at(lane, reason, left, open, head.last == 0 && !head.newestUnread, head.cursor.Gaps)
	cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep found copies left on a role's kept lane",
		slog.String("role", lane.role),
		slog.Uint64("kept", head.cursor.Kept),
		slog.Uint64("last", head.last),
		slog.Int("named", len(left)),
		slog.Uint64("open", open.from))
	return true
}

// keptOwedFrom is the first sequence at or past from that the lane's cursor owes
// (bus.KeptRoleCursor.Standing): the start of its first gap that reaches from, or the one past kept.
// A gap whose cursor is unknown counts as owed, so a read passes no copy it holds.
func keptOwedFrom(cursor bus.KeptRoleCursor, from uint64) uint64 {
	owed := max(from, cursor.Kept+1)
	for _, gap := range cursor.Gaps {
		if gap.Through >= from {
			owed = min(owed, max(gap.From, from))
		}
	}
	return owed
}

func readCursorOfEmptyLane(ctx context.Context, client *bus.Client, lane keptLane, head *keptLaneHead) error {
	if head.last != 0 {
		return nil
	}
	stored, err := client.ReadKeptRoleCursorAt(ctx, lane.role, lane.cursorSubject())
	if err != nil {
		return err
	}
	head.cursorSeq, head.cursor, head.written = stored.Sequence, stored.Cursor, stored.Written
	return nil
}

func (s *keptRoleSweep) reset() {
	s.from, s.base, s.mark, s.held, s.adopted = 0, 0, bus.KeptPosition{}, keptIndexWalk{}, false
	s.recorded, s.recordedAt, s.carried = nil, time.Time{}, keptIndexWalk{}
}

func (s *keptRoleSweep) begin(ctx context.Context, cfg listenerDeliveryHandlerConfig) (last uint64, ok bool) {
	stream, last, err := cfg.client.StreamIDAndLastSequence(ctx)
	if errors.Is(err, bus.ErrNoStreamID) {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep found the stream carrying no identity, so it records nothing another listener starts from",
			slog.Uint64("through", s.mark.Sequence))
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
	case last < s.mark.Sequence:
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep found the stream ending before the sequence its last pass read through (its sequences went back), so it starts again from the state a pass recorded that the stream still holds, or walks every kept copy from the stream's start",
			slog.Uint64("through", s.mark.Sequence),
			slog.Uint64("last", last),
			slog.String("stream", stream))
		s.reset()
		return last, true
	case s.mark.Sequence == 0:
		return last, true
	}
	// Main's read back (keptSweepHold.readBack): a read at the mark's sequence alone, which the
	// leader's state and its list of removed messages judge (KeptMessageAt). It reads no newest
	// message, so a damaged newest kept message does not stop the pass.
	_, stands, err := cfg.client.KeptMessageAt(bus.WithUnreadableUnreported(ctx), s.mark)
	switch {
	case errors.Is(err, bus.ErrUnreadableSubject):
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep cannot read back the message its last pass read through, though the stream holds its place, so it walks every kept copy again and keeps naming the copies its passes named: a leader passes over a message that is damaged on its own disk",
			slog.Uint64("through", s.mark.Sequence),
			slog.String("stream", stream))
		s.carry(s.held, keptIndexCopy{seq: s.mark.Sequence, stored: s.mark.Stored})
		s.again()
	case err != nil:
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read back the message its last pass read through",
				slog.Uint64("sequence", s.mark.Sequence),
				slog.String("error", err.Error()))
		}
		return 0, false
	case !stands:
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's last pass read through a message the stream no longer holds at its sequence (its sequences went back), so it starts again from the state a pass recorded that the stream still holds, or walks every kept copy from the stream's start",
			slog.Uint64("through", s.mark.Sequence),
			slog.String("stream", stream))
		s.reset()
	}
	return last, true
}

func (s *keptRoleSweep) adopt(ctx context.Context, cfg listenerDeliveryHandlerConfig, last uint64, leader bus.StreamLeader) bool {
	state, found, err := recordedSweep(ctx, cfg.client, s.stream, last)
	if err == nil && found && (state.unproven || !state.leader.Is(leader)) {
		cfg.logger.LogEvent(slog.LevelInfo, "listener kept role sweep found the recorded state of another leader's reads, or one whose end this leader cannot read, so it walks every kept copy again and keeps naming the copies those reads named",
			slog.Uint64("through", state.through),
			slog.String("leader", leader.Name),
			slog.String("recorded_leader", state.leader.Name),
			slog.Bool("end_unread", state.unproven))
		s.carry(state.held, keptIndexCopy{seq: state.through, stored: state.throughAt})
		found = false
	}
	if err == nil && found && state.relist {
		err = relistKeptLanes(ctx, cfg, s.stream, &state)
	}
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
	s.base, s.mark, s.held, s.adopted = state.base, bus.KeptPosition{Sequence: state.through, Stored: state.throughAt}, state.held, true
	s.from = state.held.oldest(state.through+1, 0)
	for _, stretch := range state.held.passed {
		// A stretch the recording pass read through unread: the first walk reads it again, as main's
		// first walk on a listener that starts reads every kept copy from the stream's start. Where the
		// walks remember no reads under this leader, that walk begins at the stream's start anyway
		// (walkStart).
		s.from = min(s.from, stretch.From)
	}
	return true
}

func relistKeptLanes(ctx context.Context, cfg listenerDeliveryHandlerConfig, stream string, state *keptSweepState) error {
	listed, err := seedKeptCopies(ctx, cfg, stream, state.through)
	if err != nil {
		return err
	}
	for lane, open := range listed.open {
		if _, held := state.held.open[lane]; !held && len(state.held.lanes[lane.role][lane.keepFor]) == 0 {
			state.held.openLane(lane, open)
		}
	}
	now, first, _, err := cfg.client.StreamPosition(ctx)
	switch {
	case err != nil:
		return fmt.Errorf("read the stream's first sequence after the kept lanes were listed again: %w", err)
	case now != stream:
		return fmt.Errorf("the stream is %q after the kept lanes were listed again, not %q, which the record names", now, stream)
	}
	state.base = max(state.base, first)
	return nil
}

// walkStart is where a pass's walk begins, and the bound on the pass's JetStream requests on each
// branch. The walk begins where the walks remember reads under this leader to (rememberedFrom), so
// that they remember it and the report of kept copies that went bad after they were read
// (reportMissingKept) tells what main's does:
//   - The stream's start, main's first walk, where the sweep has no state, or where the walks
//     remember no reads under this leader (a listener that adopted a recorded state). Main's sweep
//     walks from the stream's start on a new listener, a new leader and a stretch that answers again
//     too. Bound: main's requests and the pass's fixed four.
//   - from, where the sweep holds a copy at or before the message the last pass read through: the
//     oldest held copy, or the start of a gap of its lane's cursor that holds it (advance). That is
//     main's walk from its hold, so the walks read each held copy again and the report tells of one
//     that went bad after it was read. Bound: main's requests and the pass's fixed four.
//   - The message past mark, where the sweep holds no copy: the stretch the stream stored since the
//     last pass, which main's walk from past its last walked copy reads too, with none of what main
//     reads again before it. Bound: fewer than main's.
//   - The message past the reads the walks remember, where those end before either (a pass after one
//     that listed the lanes): main's walk begins at or before the message past its last walk's end.
//     Bound: main's requests and the pass's fixed four.
//
// A pass whose mark lies below the read floor lists the kept lanes in place of any walk
// (walkKeptRoles), as the floor bounds what one pass reads.
func (s *keptRoleSweep) walkStart(walks *keptWalks, leader bus.StreamLeader) uint64 {
	if s.mark.Sequence == 0 {
		return 0
	}
	return walks.rememberedFrom(leader, min(s.from, s.mark.Sequence+1))
}

func (s *keptRoleSweep) advance(cfg listenerDeliveryHandlerConfig, walked int, hold keptSweepHold, base, through uint64, throughAt time.Time, first, records uint64) {
	after := s.mark.Sequence
	var held keptIndexWalk
	for _, lane := range hold.lanes {
		for _, walked := range lane.copies {
			held.add(lane.lane, walked)
		}
		if lane.open.from != 0 {
			held.openLane(lane.lane, lane.open)
		}
	}
	s.held, s.base, s.mark, s.carried = held, base, bus.KeptPosition{Sequence: through, Stored: throughAt}, keptIndexWalk{}
	// As main's hold (keptSweepHold.hold): the next walk begins at the oldest held copy, or past
	// through where the sweep holds none. A lane's open stretch does not hold it back: the drain reads
	// that stretch (drainLaneRead), and main's walk begins past a stretch it walked.
	s.from = through + 1
	if records != 0 {
		// The sweep's records are no kept copies, and main's stream holds none: as main's walk begins
		// past the last copy it read, the next walk begins at the first of the records a walk that
		// read to its end read last (recordsReadLast), so a pass that finds nothing kept since leaves
		// the start where it was.
		s.from = records
	}
	held.each(func(_ keptLane, walked keptIndexCopy) {
		if walked.seq >= first {
			s.from = min(s.from, walked.seq)
		}
	})
	for _, lane := range hold.lanes {
		// As main's hold: a lane's first held copy in a gap of its cursor that no former cursor names
		// holds the next walk from the gap's start, so the walk reads the gap again.
		at := slices.IndexFunc(lane.copies, func(c keptIndexCopy) bool { return c.seq >= first })
		if at < 0 {
			continue
		}
		seq := lane.copies[at].seq
		if gap := slices.IndexFunc(lane.gaps, func(g bus.KeptGap) bool { return g.Cursor == 0 && g.Holds(seq) }); gap >= 0 {
			s.from = min(s.from, lane.gaps[gap].From)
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
		slog.Uint64("after", after),
		slog.Int("walked", walked),
		slog.Uint64("through", through),
		slog.Uint64("next", s.from))
}

// recordsReadLast is the first of the sweep's records (bus.KeptSweepSubject) that walk read at or
// before through with no other kept message read past it, or 0 where there is none. A walk that
// ended before the message it read to (a slow read, a stretch the leader cannot read) has none: the
// next pass reads on past what it read.
func recordsReadLast(walk *keptCopyWalk, through uint64) uint64 {
	if walk == nil || walk.end.Sequence == 0 || walk.end.Sequence != through {
		return 0
	}
	other := walk.last.Sequence
	for subject, read := range walk.cursors {
		if subject != bus.KeptSweepSubject && len(read) != 0 {
			other = max(other, read[len(read)-1])
		}
	}
	for _, seq := range walk.cursors[bus.KeptSweepSubject] {
		if seq > other && seq <= through {
			return seq
		}
	}
	return 0
}

func (w keptIndexWalk) oldest(past, first uint64) uint64 {
	oldest := past
	w.each(func(_ keptLane, walked keptIndexCopy) {
		if walked.seq >= first {
			oldest = min(oldest, walked.seq)
		}
	})
	for _, open := range w.open {
		oldest = min(oldest, max(open.from, first))
	}
	return oldest
}

const keptSweepRecordHeadroom = 4 << 10

func (s *keptRoleSweep) record(ctx context.Context, cfg listenerDeliveryHandlerConfig, floor keptFloor) {
	if s.stream == "" || s.mark.Sequence == 0 {
		return
	}
	limit := int(cfg.client.Conn.MaxPayload()) - keptSweepRecordHeadroom
	start := bus.KeptSweepStart{Version: bus.KeptSweepVersion, Stream: s.stream, Base: s.base, Through: s.mark.Sequence, ThroughAt: s.mark.Stored, Leader: s.leader.Name, LeaderSince: s.leader.Since, Passed: s.held.sweepPassed(s.mark.Sequence)}
	held, fits := fitKeptSweepLanes(start, s.held.sweepLanes(), limit, floor.seq)
	if !fits {
		start.Relist = true
		seen := slices.DeleteFunc(s.held.sweepLanes(), func(lane bus.KeptSweepLane) bool { return lane.Unseen && len(lane.Copies) == 0 })
		held, fits = fitKeptSweepLanes(start, seen, limit, floor.seq)
	}
	if !fits {
		cfg.roleKeptSweepRecordFailures.Inc()
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not record its state for the next listener that starts: it is larger than the server's max_payload even with each lane's copies kept as one range and its unseen lanes left to be listed again",
			slog.Uint64("through", s.mark.Sequence),
			slog.Int("lanes", len(held)),
			slog.Int64("max_payload", cfg.client.Conn.MaxPayload()))
		return
	}
	start.Held = held
	key, err := json.Marshal(struct {
		Base   uint64
		Held   []bus.KeptSweepLane
		Passed []bus.KeptGap
		Relist bool
	}{s.base, held, start.Passed, start.Relist})
	now := s.now()
	if err == nil && bytes.Equal(key, s.recorded) && now.Sub(s.recordedAt) < keptSweepRecordRefresh {
		return
	}
	if start.Relist {
		cfg.logger.LogEvent(slog.LevelInfo, "listener kept role sweep recorded its state without its unseen lanes, which the next listener that starts lists again: the whole state is larger than the server's max_payload",
			slog.Uint64("through", s.mark.Sequence),
			slog.Int("lanes", len(held)),
			slog.Int64("max_payload", cfg.client.Conn.MaxPayload()))
	}
	writeCtx, cancel := context.WithTimeout(ctx, keptLaneHeadReadBound())
	defer cancel()
	if err := cfg.client.PublishKeptSweepStart(writeCtx, start); err != nil {
		if ctx.Err() == nil {
			cfg.roleKeptSweepRecordFailures.Inc()
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not record its state for the next listener that starts",
				slog.Uint64("through", s.mark.Sequence),
				slog.Int("lanes", len(start.Held)),
				slog.String("error", err.Error()))
		}
		return
	}
	s.recorded, s.recordedAt = key, now
}

func fitKeptSweepLanes(start bus.KeptSweepStart, lanes []bus.KeptSweepLane, limit int, floor uint64) ([]bus.KeptSweepLane, bool) {
	start.Held = lanes
	whole, err := json.Marshal(start)
	if err != nil {
		return lanes, false
	}
	size := len(whole)
	if size <= limit {
		return lanes, true
	}
	order := make([]int, len(lanes))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int { return cmp.Compare(len(lanes[b].Copies), len(lanes[a].Copies)) })
	for _, i := range order {
		if size <= limit {
			break
		}
		lane := &lanes[i]
		at := slices.IndexFunc(lane.Copies, func(c bus.KeptSweepCopy) bool { return c.Seq >= floor })
		if at < 0 {
			continue
		}
		before, _ := json.Marshal(*lane)
		first, last := lane.Copies[at].Seq, lane.Copies[len(lane.Copies)-1].Seq
		if lane.Open != 0 {
			first, last = min(first, lane.Open), max(last, lane.OpenThrough)
		}
		lane.Open, lane.OpenThrough, lane.Copies = first, last, lane.Copies[:at:at]
		after, _ := json.Marshal(*lane)
		size -= len(before) - len(after)
	}
	return lanes, size <= limit
}

func (w keptIndexWalk) sweepLanes() []bus.KeptSweepLane {
	byLane := map[keptLane]*bus.KeptSweepLane{}
	laneOf := func(lane keptLane) *bus.KeptSweepLane {
		held := byLane[lane]
		if held == nil {
			held = &bus.KeptSweepLane{Subject: lane.subject()}
			byLane[lane] = held
		}
		return held
	}
	w.each(func(lane keptLane, walked keptIndexCopy) {
		held := laneOf(lane)
		held.Copies = append(held.Copies, bus.KeptSweepCopy{Seq: walked.seq, Stored: walked.stored, Window: walked.window})
	})
	for lane, open := range w.open {
		held := laneOf(lane)
		held.Open, held.OpenThrough, held.Unseen = open.from, open.through, open.unseen
	}
	for _, held := range byLane {
		slices.SortFunc(held.Copies, func(a, b bus.KeptSweepCopy) int { return cmp.Compare(a.Seq, b.Seq) })
	}
	lanes := make([]bus.KeptSweepLane, 0, len(byLane))
	for _, held := range byLane {
		lanes = append(lanes, *held)
	}
	slices.SortFunc(lanes, func(a, b bus.KeptSweepLane) int { return cmp.Compare(a.Subject, b.Subject) })
	return lanes
}

// sweepPassed is what the sweep's record says of the stretches its passes read through unread
// (KeptSweepStart.Passed), each at or below through.
func (w keptIndexWalk) sweepPassed(through uint64) []bus.KeptGap {
	var passed []bus.KeptGap
	for _, stretch := range w.passed {
		if stretch.From <= through {
			passed = append(passed, bus.KeptGap{From: stretch.From, Through: min(stretch.Through, through)})
		}
	}
	return passed
}

// before merges walk into w. Each lane's copies are kept in order of sequence, each once, and at a
// sequence both name, walk's copy wins: a pass under a new leader reads the copies another leader's
// reads named as well, and its own read of a sequence is newer than the position it carries.
func (w keptIndexWalk) before(walk keptIndexWalk) keptIndexWalk {
	if len(w.lanes) == 0 && len(w.open) == 0 && len(w.passed) == 0 {
		return walk
	}
	merged := keptIndexWalk{copies: walk.copies, passed: slices.Concat(w.passed, walk.passed)}
	w.each(merged.add)
	walk.each(merged.add)
	for _, lanes := range merged.lanes {
		for keepFor, copies := range lanes {
			lanes[keepFor] = orderedOnce(copies)
		}
	}
	for _, open := range [...]map[keptLane]keptOpenRange{w.open, walk.open} {
		for lane, stretch := range open {
			merged.openLane(lane, stretch)
		}
	}
	return merged
}

// orderedOnce sorts a lane's copies by sequence and keeps one copy at each sequence, the one added
// last: a read this pass made wins over a position carried from earlier reads.
func orderedOnce(copies []keptIndexCopy) []keptIndexCopy {
	slices.SortStableFunc(copies, func(a, b keptIndexCopy) int { return cmp.Compare(a.seq, b.seq) })
	kept := copies[:0]
	for i, walked := range copies {
		if i+1 < len(copies) && copies[i+1].seq == walked.seq {
			continue
		}
		kept = append(kept, walked)
	}
	return kept
}

// walkedOf is what w names on each lane of role, as the loop's walks name their copies: a handover
// whose lane waits for a walk reads the copies that wake the role from them (walkedCopyWakesItsRole).
func (w keptIndexWalk) walkedOf(role string) map[time.Duration][]walkedKeptCopy {
	named := make(map[time.Duration][]walkedKeptCopy, len(w.lanes[role]))
	for keepFor, copies := range w.lanes[role] {
		for _, c := range copies {
			named[keepFor] = append(named[keepFor], walkedKeptCopy{KeptPosition: c.position(), window: c.window})
		}
	}
	return named
}

func (w keptIndexWalk) each(visit func(keptLane, keptIndexCopy)) {
	for role, lanes := range w.lanes {
		for keepFor, copies := range lanes {
			for _, walked := range copies {
				visit(keptLane{role: role, keepFor: keepFor}, walked)
			}
		}
	}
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

func takenRoles(ctx context.Context, cfg *listenerDeliveryHandlerConfig) map[string][]bus.StoredTakeoverRecord {
	records, err := passRecords(ctx, *cfg, "")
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
	if len(taken) != 0 {
		mail, err := listAllMail(ctx, cfg.client)
		if err != nil && ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not list the subjects that hold a session's mail, so each of its takeover passes lists its own former holder's",
				slog.String("error", err.Error()))
		}
		cfg.mailList = mail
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
		laneWakes, err := keptLaneWakesItsRole(readCtx, cfg, wait, now, cfg.keptScanBound())
		if errors.As(err, new(*keptWalkAwaited)) || errors.Is(err, bus.ErrNotFromLeader) {
			laneWakes, err = walkedCopyWakesItsRole(readCtx, cfg, wait, now, err)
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
		wakes = wakes || laneWakes
	}
	if wakes {
		cfg.wakeStore.publishSweptRoleWake(ctx, cfg.clk(), cfg.client, cfg.logger, cfg.wakesWithoutProject, role, now)
	}
}

func keptLaneWakesItsRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, wait keptLaneWait, now time.Time, scanMax int) (bool, error) {
	look := keptLook{cfg: cfg, lane: wait.lane, cursor: wait.cursor, last: math.MaxUint64}
	for after := wait.from - 1; scanMax > 0; scanMax-- {
		stored, err := look.next(ctx, after)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return false, nil
		}
		if err != nil {
			if !newestKeptUnread(err, wait.lane) {
				err = reportedUnread(err)
			}
			return false, fmt.Errorf("read role %s's kept lane from %d: %w", wait.lane.role, after+1, err)
		}
		after = stored.Sequence
		if keptCopyWakesItsRole(cfg, wait, stored, now) {
			return true, nil
		}
	}
	return false, nil
}

func walkedCopyWakesItsRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, wait keptLaneWait, now time.Time, unread error) (bool, error) {
	ctx = bus.WithUnreadableUnreported(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, wait.lane.role))
	left := slices.DeleteFunc(slices.Clone(wait.walked), func(listed walkedKeptCopy) bool {
		return listed.Sequence < wait.from || wait.cursor.Standing(listed.Sequence) != bus.KeptOwed
	})
	for _, listed := range left[:min(len(left), cfg.keptScanBound())] {
		stored, stands, err := cfg.client.KeptMessageAt(ctx, listed.KeptPosition)
		if err != nil {
			return false, errors.Join(unread, err)
		}
		if stands && keptCopyWakesItsRole(cfg, wait, stored, now) {
			return true, nil
		}
	}
	return false, unread
}

func keptCopyWakesItsRole(cfg listenerDeliveryHandlerConfig, wait keptLaneWait, stored bus.StoredMessage, now time.Time) bool {
	if now.Sub(bus.KeptCopyStart(stored)) > max(0, bus.KeptCopyWindow(stored, listenerRoleKeepWindow)-roleKeepWakeMargin) {
		return false
	}
	judged := judgeKeptRoleCopy(cfg, wait.lane.role, "", session.SessionEntry{}, stored,
		keptCopyClaimOf(wait.cursor, stored.Sequence), func() time.Time { return now }, nil)
	return judged.step == keptCopyWait && bus.ClassifyKeptCopyFor(judged.item, stored.Keep.For) != bus.KeptCopyOutbox
}
