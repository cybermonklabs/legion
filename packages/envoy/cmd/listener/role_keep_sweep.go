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
	"slices"
	"sync"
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

type keptRoleSweep struct {
	slots      chan struct{}
	stream     string
	base       uint64
	through    uint64
	throughAt  time.Time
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
	// pass is what the first half of a pass (walkKeptRoles), which the loop of the walks runs,
	// leaves for its second half (sweepWalkedRoles), which the sweep runs.
	pass keptSweepWalked
}

// keptSweepWalked is what the first half of a pass hands to its second half. The first half reads
// the sweep's state and walks the stretch past it, in the loop that also walks for the claims, so
// the claims can take the copies it finds; the second half reads the open stretches, publishes the
// index and hands the roles over, in the sweep's own loop, so a handover that holds a slot holds no
// walk back. takenOnly is a first half that could not read the kept copies: the second half hands
// over the taken roles alone. fresh and based are what a pass that does not complete keeps of its
// walk (keepProgress). handsNothing is a first half whose walk the stream's new leader cut short:
// it kept what it read, and its second half hands nothing over.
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
// the stretch past it, as one of the loop's walks, so a claim takes what it finds; a pass with no
// state lists the kept lanes in place of a walk. It returns the walk, with walked false where the
// pass could not read the kept copies, and nil where it could not read the stream's identity or the
// message the last pass read through, so it leaves the sweep as it was and hands nothing over.
func walkKeptRoles(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) (walk *keptCopyWalk, walked bool) {
	walks := &cfg.roleKeepDrains.walks
	pause := keptWalkRestartPause
	defer func() { walks.rest(cfg.clk(), pause) }()
	sweep.pass = keptSweepWalked{}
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
	last, ok, unreadable := sweep.begin(ctx, cfg)
	if !ok {
		if unreadable {
			return takenOnly(leader)
		}
		walks.fail(nil, walks.walksAgain(ctx, cfg, bus.StreamLeader{}))
		return nil, false
	}
	if sweep.through != 0 && !leader.Is(sweep.leader) {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's state rests on the reads of another leader of the stream, so it lists the kept lanes again: a leader passes over a message that is damaged on its own disk",
			slog.Uint64("through", sweep.through),
			slog.String("leader", leader.Name),
			slog.String("former_leader", sweep.leader.Name))
		sweep.carry(sweep.held, keptIndexCopy{seq: sweep.through, stored: sweep.throughAt})
		sweep.restart()
	}
	sweep.leader = leader
	if sweep.through == 0 {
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
		if !sweep.adopt(ctx, cfg, last, leader) {
			return takenOnly(leader)
		}
	}
	if !sweep.keepCarried(ctx, cfg) {
		return takenOnly(leader)
	}
	floor, floorRead := keptPassFloor(ctx, cfg)
	if !floorRead && sweep.through != 0 {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the read floor, so this pass does not walk the kept copies",
			slog.Uint64("through", sweep.through),
			slog.Uint64("end", end))
		sweep.unstage()
		return takenOnly(leader)
	}
	listBelowFloor := floorRead && sweep.through != 0 && sweep.through+1 < floor.seq
	cfg.logger.LogEvent(slog.LevelInfo, "listener kept role sweep pass started",
		slog.Uint64("through", sweep.through),
		slog.Uint64("end", end),
		slog.Uint64("floor", floor.seq),
		slog.Bool("skipped_walk_below_floor", listBelowFloor))
	sweep.takeFound(cfg.keptIndex.takeFound(sweep.stream))
	from := sweep.through + 1
	walk = &keptCopyWalk{leader: leader}
	var fresh keptIndexWalk
	var err error
	ended := false
	switch {
	case sweep.through == 0 || listBelowFloor:
		fresh, err = seedKeptCopies(ctx, cfg, sweep.stream, end)
	case end >= from:
		walk = walks.begin(from, bus.KeptPosition{Sequence: end, Stored: endAt}, leader)
		fresh, ended, err = walkKeptStretch(ctx, cfg, walk, from, keptWalkFarHop(end, floor))
	}
	cfg.roleKeptSweepWalked.Add(int64(fresh.copies))
	base, baseErr := sweep.coverageBase(ctx, cfg, from)
	// A walk that found another message at or past its end than the one it reads to ran while the
	// stream went back under it: the copies it passed before that can be gone and others kept at
	// their sequences. As a pass that cannot read back the message it read through, the pass keeps
	// none of what it read, and the next walk starts where this one did.
	based := baseErr == nil && !errors.Is(err, errKeptWalkEndGone)
	if err == nil {
		walks.finish(walk)
		err = baseErr
	} else if again := walks.walksAgain(ctx, cfg, leader); again && walk.end.Sequence != 0 {
		// As after any walk of the loop that the stream's new leader cut short, this pass hands
		// nothing over and the next comes at once. The sweep keeps what the walk read, as after any
		// pass that does not complete, so the next pass carries the copies it named.
		walks.fail(walk, again)
		if walk.through >= from {
			pause = 0
		}
		walks.sweepAgain()
		if based {
			sweep.keepProgress(fresh, base)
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
			slog.Uint64("from", from),
			slog.Int("read", fresh.copies),
			slog.Uint64("read_through", fresh.read.seq),
			slog.String("error", err.Error()))
	}
	through, throughAt := sweep.through, sweep.throughAt
	switch {
	case ended:
		through, throughAt = fresh.read.seq, fresh.read.stored
	case end >= through:
		through, throughAt = end, endAt
	}
	sweep.pass = keptSweepWalked{
		walk:      sweep.carried.before(sweep.held.before(fresh)),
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
func sweepWalkedRoles(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep, _ *keptCopyWalk, walked bool) {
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
			sweep.keepProgress(pass.fresh, pass.base)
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
				hold.at(lane, keptSweepHoldUnseen, nil, open, false)
				continue
			}
			if laneHasCopiesLeft(ctx, cfg, lane, copies, open, through, &hold) {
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
				slog.Uint64("sequence", hold.kept.seq),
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
				slog.Uint64("from", sweep.through+1),
				slog.Uint64("sequence", through),
				slog.String("error", err.Error()))
		}
		return
	}
	sweep.advance(cfg, walk.copies, hold, pass.base, through, throughAt, first)
	cfg.keptIndex.publish(sweep.held, sweep.base, sweep.through, sweep.throughAt, sweep.stream, sweep.leader)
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
		slog.Uint64("through", sweep.through))
	completed = true
	sweep.adopted = false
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

func (s *keptRoleSweep) keepProgress(fresh keptIndexWalk, base uint64) {
	if s.through == 0 || fresh.read.seq <= s.through {
		return
	}
	s.held = s.held.before(keptIndexWalk{lanes: fresh.lanes, copies: fresh.copies, last: fresh.last})
	s.base, s.through, s.throughAt, s.adopted = base, fresh.read.seq, fresh.read.stored, false
	s.from = s.held.oldest(s.through+1, 0)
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
			stop := min(open.through, head.last)
			if !head.left || head.cursor.Kept >= stop {
				delete(walk.open, lane)
				continue
			}
			open = keptOpenRange{from: max(open.from, head.cursor.Kept+1), through: stop}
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
			walk.add(lane, keptIndexCopy{seq: stored.Sequence, stored: stored.Time, window: keptCopyWindow(stored)})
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
// it (bus.Client.NewestKeptPosition).
func keptEnd(ctx context.Context, cfg listenerDeliveryHandlerConfig) (uint64, time.Time, bus.StreamLeader, bool) {
	end, leader, err := cfg.client.NewestKeptPosition(ctx)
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

type keptIndexWalk struct {
	lanes  map[string]map[time.Duration][]keptIndexCopy
	open   map[keptLane]keptOpenRange
	copies int
	last   keptIndexCopy
	read   keptIndexCopy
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
	pace := &keptWalkPace{far: far}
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
	view := keptIndexView{ready: stream != "", stream: stream, base: base, through: through, throughAt: throughAt, open: w.open[lane]}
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

type keptSweepHold struct {
	kept         keptIndexCopy
	role, reason string
	lanes        []keptSweepHeldLane
}

type keptSweepHeldLane struct {
	lane   keptLane
	reason string
	copies []keptIndexCopy
	open   keptOpenRange
	empty  bool
}

func (h *keptSweepHold) at(lane keptLane, reason string, copies []keptIndexCopy, open keptOpenRange, empty bool) {
	h.lanes = append(h.lanes, keptSweepHeldLane{lane: lane, reason: reason, copies: copies, open: open, empty: empty})
	h.note(lane.role, reason, copies)
}

func (h *keptSweepHold) note(role, reason string, copies []keptIndexCopy) {
	if len(copies) != 0 && (h.kept.seq == 0 || copies[0].seq < h.kept.seq) {
		h.kept, h.role, h.reason = copies[0], role, reason
	}
}

func (h *keptSweepHold) settle(first uint64) {
	h.kept, h.role, h.reason = keptIndexCopy{}, "", ""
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

// laneHasCopiesLeft reads a lane's head and holds the walked copies and open stretch its cursor has
// not passed. The pass validates what it read through its end, through, alone, so a cursor written
// past that end counts for nothing: a restore to a snapshot that keeps the message at through and
// drops that cursor write would otherwise leave a copy the pass let go named by no index and passed
// by no cursor. A later pass, whose end lies past the write, lets the copy go.
func laneHasCopiesLeft(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, walked []keptIndexCopy, open keptOpenRange, through uint64, hold *keptSweepHold) bool {
	if len(walked) == 0 && open.from == 0 {
		return false
	}
	headCtx, cancelHead := context.WithTimeout(ctx, keptLaneHeadReadBound())
	head, err := readKeptLaneHead(headCtx, cfg.client, lane)
	if err == nil {
		err = readCursorOfEmptyLane(headCtx, cfg.client, lane, &head)
	}
	cancelHead()
	if err != nil {
		hold.at(lane, keptSweepHoldUnread, walked, open, false)
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep could not read a role's kept lane",
			slog.String("role", lane.role),
			slog.String("error", err.Error()))
		return false
	}
	if head.cursorSeq > through {
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep found a role's cursor written past the pass's end, so it holds every copy it walked on the lane",
			slog.String("role", lane.role),
			slog.Uint64("cursor_written_at", head.cursorSeq),
			slog.Uint64("through", through))
		head.cursor, head.left = bus.KeptRoleCursor{}, head.last != 0
	}
	var left []keptIndexCopy
	if first := slices.IndexFunc(walked, func(c keptIndexCopy) bool { return c.seq > head.cursor.Kept }); first >= 0 {
		left = walked[first:]
	}
	if open.from != 0 {
		open.from, open.unseen = max(open.from, head.cursor.Kept+1), false
		if open.from > open.through || head.last != 0 && !head.left {
			open = keptOpenRange{}
		}
	}
	if len(left) == 0 && open.from == 0 {
		return head.left
	}
	hold.at(lane, keptSweepHoldLeft, left, open, head.last == 0)
	cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep found copies left on a role's kept lane",
		slog.String("role", lane.role),
		slog.Uint64("kept", head.cursor.Kept),
		slog.Uint64("last", head.last),
		slog.Int("named", len(left)),
		slog.Uint64("open", open.from))
	return true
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
	s.from, s.base, s.through, s.throughAt, s.held, s.adopted = 0, 0, 0, time.Time{}, keptIndexWalk{}, false
	s.recorded, s.recordedAt, s.carried = nil, time.Time{}, keptIndexWalk{}
}

func (s *keptRoleSweep) begin(ctx context.Context, cfg listenerDeliveryHandlerConfig) (last uint64, ok, unreadable bool) {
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
		return 0, false, false
	case stream != s.stream:
		s.reset()
		s.stream = stream
		return last, true, false
	case last < s.through:
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep found the stream ending before the sequence its last pass read through (its sequences went back), so it starts again from the state a pass recorded that the stream still holds, or from each kept lane's cursor",
			slog.Uint64("through", s.through),
			slog.Uint64("last", last),
			slog.String("stream", stream))
		s.reset()
		return last, true, false
	case s.through == 0:
		return last, true, false
	}
	stands, err := storedAtStands(ctx, cfg.client, s.through, s.throughAt)
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read back the message its last pass read through",
				slog.Uint64("sequence", s.through),
				slog.String("error", err.Error()))
		}
		return 0, false, errors.Is(err, bus.ErrUnreadableSubject)
	}
	if !stands {
		gone, err := storedAtGone(ctx, cfg.client, s.through, s.throughAt)
		if err != nil {
			if ctx.Err() == nil {
				cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read back the message its last pass read through",
					slog.Uint64("sequence", s.through),
					slog.String("error", err.Error()))
			}
			return 0, false, false
		}
		if gone {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's last pass read through a message the stream no longer holds at its sequence (its sequences went back), so it starts again from the state a pass recorded that the stream still holds, or from each kept lane's cursor",
				slog.Uint64("through", s.through),
				slog.String("stream", stream))
			s.reset()
			return last, true, false
		}
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep cannot read back the message its last pass read through, though the stream holds its place, so it lists the kept lanes again and keeps naming the copies its passes named: a leader passes over a message that is damaged on its own disk",
			slog.Uint64("through", s.through),
			slog.String("stream", stream))
		s.carry(s.held, keptIndexCopy{seq: s.through, stored: s.throughAt})
		s.restart()
	}
	return last, true, false
}

func (s *keptRoleSweep) adopt(ctx context.Context, cfg listenerDeliveryHandlerConfig, last uint64, leader bus.StreamLeader) bool {
	state, found, err := recordedSweep(ctx, cfg.client, s.stream, last)
	if err == nil && found && (state.unproven || !state.leader.Is(leader)) {
		cfg.logger.LogEvent(slog.LevelInfo, "listener kept role sweep found the recorded state of another leader's reads, or one whose end this leader cannot read, so it lists the kept lanes again and keeps naming the copies those reads named",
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
	s.base, s.through, s.throughAt, s.held, s.adopted = state.base, state.through, state.throughAt, state.held, true
	s.from = state.held.oldest(state.through+1, 0)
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

func (s *keptRoleSweep) advance(cfg listenerDeliveryHandlerConfig, walked int, hold keptSweepHold, base, through uint64, throughAt time.Time, first uint64) {
	after := s.through
	var held keptIndexWalk
	for _, lane := range hold.lanes {
		for _, walked := range lane.copies {
			held.add(lane.lane, walked)
		}
		if lane.open.from != 0 {
			held.openLane(lane.lane, lane.open)
		}
	}
	s.held, s.base, s.through, s.throughAt, s.carried = held, base, through, throughAt, keptIndexWalk{}
	s.from = held.oldest(through+1, first)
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
	if s.stream == "" || s.through == 0 {
		return
	}
	limit := int(cfg.client.Conn.MaxPayload()) - keptSweepRecordHeadroom
	start := bus.KeptSweepStart{Version: bus.KeptSweepVersion, Stream: s.stream, Base: s.base, Through: s.through, ThroughAt: s.throughAt, Leader: s.leader.Name, LeaderSince: s.leader.Since}
	held, fits := fitKeptSweepLanes(start, s.held.sweepLanes(), limit, floor.seq)
	if !fits {
		start.Relist = true
		seen := slices.DeleteFunc(s.held.sweepLanes(), func(lane bus.KeptSweepLane) bool { return lane.Unseen && len(lane.Copies) == 0 })
		held, fits = fitKeptSweepLanes(start, seen, limit, floor.seq)
	}
	if !fits {
		cfg.roleKeptSweepRecordFailures.Inc()
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not record its state for the next listener that starts: it is larger than the server's max_payload even with each lane's copies kept as one range and its unseen lanes left to be listed again",
			slog.Uint64("through", s.through),
			slog.Int("lanes", len(held)),
			slog.Int64("max_payload", cfg.client.Conn.MaxPayload()))
		return
	}
	start.Held = held
	key, err := json.Marshal(struct {
		Base   uint64
		Held   []bus.KeptSweepLane
		Relist bool
	}{s.base, held, start.Relist})
	now := s.now()
	if err == nil && bytes.Equal(key, s.recorded) && now.Sub(s.recordedAt) < keptSweepRecordRefresh {
		return
	}
	if start.Relist {
		cfg.logger.LogEvent(slog.LevelInfo, "listener kept role sweep recorded its state without its unseen lanes, which the next listener that starts lists again: the whole state is larger than the server's max_payload",
			slog.Uint64("through", s.through),
			slog.Int("lanes", len(held)),
			slog.Int64("max_payload", cfg.client.Conn.MaxPayload()))
	}
	writeCtx, cancel := context.WithTimeout(ctx, keptLaneHeadReadBound())
	defer cancel()
	if err := cfg.client.PublishKeptSweepStart(writeCtx, start); err != nil {
		if ctx.Err() == nil {
			cfg.roleKeptSweepRecordFailures.Inc()
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not record its state for the next listener that starts",
				slog.Uint64("through", s.through),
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

// before merges walk into w. Each lane's copies are kept in order of sequence, each once, and at a
// sequence both name, walk's copy wins: a pass under a new leader reads the copies another leader's
// reads named as well, and its own read of a sequence is newer than the position it carries.
func (w keptIndexWalk) before(walk keptIndexWalk) keptIndexWalk {
	if len(w.lanes) == 0 && len(w.open) == 0 {
		return walk
	}
	merged := keptIndexWalk{copies: walk.copies}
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
			waiting = append(waiting, keptLaneWait{lane: outcome.lane, from: handover.waiting})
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
		laneWakes, err := keptLaneWakesItsRole(readCtx, cfg, wait.lane, wait.from, now)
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

func keptLaneWakesItsRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, from uint64, now time.Time) (bool, error) {
	next := from
	var searched bus.KeptSearch
	for range cfg.keptScanBound() {
		got, read, err := nextKeptCopy(ctx, cfg, lane, next-1, searched)
		searched = read
		if errors.Is(err, nats.ErrMsgNotFound) {
			return false, nil
		}
		var gap *keptGap
		if errors.As(err, &gap) {
			if gap.to < next {
				return false, fmt.Errorf("read role %s's kept lane from %d: %w", lane.role, next, gap)
			}
			next = gap.to + 1
			continue
		}
		if err != nil {
			return false, fmt.Errorf("read role %s's kept lane from %d: %w", lane.role, next, err)
		}
		next = got.stored.Sequence + 1
		if keptCopyWakesItsRole(cfg, lane.role, got.stored, now) {
			return true, nil
		}
	}
	return false, nil
}

func walkedCopyWakesItsRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, wait keptLaneWait, now time.Time, unread error) (bool, error) {
	ctx = bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, wait.lane.role)
	left := wait.walked
	for len(left) != 0 && left[0].Sequence < wait.from {
		left = left[1:]
	}
	for _, listed := range left[:min(len(left), cfg.keptScanBound())] {
		stored, stands, err := cfg.client.KeptMessageAt(ctx, listed.KeptPosition)
		if err != nil {
			return false, errors.Join(unread, err)
		}
		if stands && keptCopyWakesItsRole(cfg, wait.lane.role, stored, now) {
			return true, nil
		}
	}
	return false, unread
}

func keptCopyWakesItsRole(cfg listenerDeliveryHandlerConfig, role string, stored bus.StoredMessage, now time.Time) bool {
	if now.Sub(keptCopyStart(stored)) > max(0, keptCopyWindow(stored)-roleKeepWakeMargin) {
		return false
	}
	item, reaches := readKeptCopy(cfg, stored, role)
	return reaches && bus.ClassifyKeptCopyFor(item, stored.Keep.For) != bus.KeptCopyOutbox && !isWithdrawnFrame(item, stored, role)
}
