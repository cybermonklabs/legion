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
	"github.com/sjawhar/envoy/streamfloor"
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
// stream stored since the last completed pass read through (through), or, when through lies below
// the read floor, lists the kept lanes as a pass with no record does, and carries in held, by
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
	// now is the wall clock that spaces the record's writes (keptSweepRecordRefresh), and recorded
	// the held state this listener last wrote in the record, at recordedAt by that clock.
	now        func() time.Time
	recorded   []byte
	recordedAt time.Time
}

// keptOpenRange is a lane's stretch, from through through, whose copies past the lane's cursor
// no pass named yet: the pass's budgeted reads (nameOpenCopies) name more of them each pass, and a
// drain reads the stretch by the lane's subject. An unseen stretch is a lane a pass with no record
// listed and whose cursor no read has read yet.
type keptOpenRange struct {
	from, through uint64
	unseen        bool
}

func newKeptRoleSweep() *keptRoleSweep {
	return &keptRoleSweep{slots: make(chan struct{}, roleKeepSweepHandovers), now: time.Now}
}

// keptSweepRecordRefresh is the longest a listener leaves the record unwritten while its held
// state does not change, by the wall clock: a listener that starts walks at most about this much
// of the kept prefix again in one read.
const keptSweepRecordRefresh = 5 * time.Minute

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
	var fresh keptCopyWalk
	walked := false
	defer func() {
		if completed {
			return
		}
		if !walked {
			sweep.keepProgress(fresh)
		}
		sweep.unstage()
	}()
	end, endAt, ok := keptEnd(ctx, cfg)
	if !ok {
		return
	}
	floor, floorRead := keptPassFloor(ctx, cfg)
	if !floorRead && sweep.through != 0 {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the read floor, so this pass does not walk the kept copies",
			slog.Uint64("through", sweep.through),
			slog.Uint64("end", end))
		return
	}
	// A walk from below the floor reads back to back every kept message the stream stored since
	// through, which after an adopted record can be hours of the stream. The lanes listed instead
	// load no block, and a held copy lies at or below through, so below the floor, where no stretch
	// read starts: none is named twice.
	listBelowFloor := floorRead && sweep.through != 0 && sweep.through+1 < floor.Seq
	cfg.logger.LogEvent(slog.LevelInfo, "listener kept role sweep pass started",
		slog.Uint64("through", sweep.through),
		slog.Uint64("end", end),
		slog.Uint64("floor", floor.Seq),
		slog.Bool("skipped_walk_below_floor", listBelowFloor))
	sweep.takeFound(cfg.keptIndex.takeFound(sweep.stream))
	var err error
	ended := false
	if sweep.through == 0 || listBelowFloor {
		fresh, err = seedKeptCopies(ctx, cfg, sweep.stream, end)
	} else {
		fresh, ended, err = walkKeptCopies(ctx, cfg, sweep.through+1, end, keptWalkFarHop(end, floor))
	}
	cfg.roleKeptSweepWalked.Add(int64(fresh.copies))
	walked = err == nil
	if err != nil && ctx.Err() == nil {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the kept copies",
			slog.Uint64("from", sweep.through+1),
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
	walk := sweep.held.before(fresh)
	budget := keptReadBudget{left: cfg.keptPassReadBound(), pacer: cfg.keptReads}
	if walked {
		if floorRead {
			cfg.roleKeptSweepWalked.Add(int64(nameOpenCopies(ctx, cfg, sweep.stream, floor, &walk, &budget)))
			cfg.roleKeptSweepStretchReads.Add(int64(budget.reads))
		}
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
			copies, open, lost := walk.lanes[role][keepFor], walk.open[lane], walk.lost[lane]
			if open.unseen && len(copies) == 0 {
				// No read has read this lane's cursor yet: the next pass's budgeted reads do.
				hold.at(lane, keptSweepHoldUnseen, nil, open, lost)
				continue
			}
			if laneHasCopiesLeft(ctx, cfg, lane, copies, open, lost, &hold) {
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

// unstage drops the state a pass adopted from the record when the pass does not complete, so the
// next pass reads the record, and checks it, again.
func (s *keptRoleSweep) unstage() {
	if s.adopted {
		stream := s.stream
		s.reset()
		s.stream = stream
	}
}

// takeFound moves each open stretch past the copies drains found in it since the last pass took
// them (keptLaneIndex.noteFound), naming those copies, so this pass does not read that part again.
func (s *keptRoleSweep) takeFound(found map[keptLane]keptFound) {
	applyFound(&s.held, found)
}

// keepProgress keeps what a walk that failed part way read: every kept message through
// fresh.read, its copies held by sequence for the next pass's lane-head reads, so the next pass
// reads on from there and not from where this one started. A pass that adopted the record, or
// seeded the sweep, keeps nothing: its next pass checks the record or seeds again.
func (s *keptRoleSweep) keepProgress(fresh keptCopyWalk) {
	if s.adopted || s.through == 0 || fresh.read.seq <= s.through {
		return
	}
	s.held = s.held.before(keptCopyWalk{lanes: fresh.lanes, copies: fresh.copies, last: fresh.last})
	s.through, s.throughAt = fresh.read.seq, fresh.read.stored
	s.from = s.held.oldest(s.through + 1)
}

// roleKeepPassReads is how many stored-message reads one sweep pass makes on the lanes' open
// stretches (nameOpenCopies), and roleKeepReadSpacing the least time between two of them. A read
// by subject loads every cold block between its start and the lane's next copy under the
// stream's read lock, so the pass makes them one at a time, spaced, and leaves the rest of each
// lane for the next pass.
const (
	roleKeepPassReads   = 300
	roleKeepReadSpacing = 200 * time.Millisecond
)

// keptReadPacer spaces the stored-message reads by subject that one listener makes on kept
// lanes whose copies no pass named (the sweep's open stretches, and a drain's read of such a
// stretch), and the hop of the sweep's walk of the kept prefix that follows one that loaded much
// (walkKeptCopies): one read starts at most every spacing. A nil pacer spaces nothing.
type keptReadPacer struct {
	mu      sync.Mutex
	spacing time.Duration
	// next is the earliest start of the next read.
	next time.Time
}

func newKeptReadPacer(spacing time.Duration) *keptReadPacer {
	return &keptReadPacer{spacing: spacing}
}

// wait reserves the next read slot and waits for it: a slot starts at least the pacer's spacing
// after the last one reserved, so no two reads of the listener, a pass's or a drain's, start
// closer together than that.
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

// holdFor moves the next read slot to at least spacing after now, so a hold after a slow read
// counts from the end of that read, not from its start.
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

// after makes the next read start at least the pacer's spacing from now, as after a read that
// loaded many blocks.
func (p *keptReadPacer) after() {
	if p != nil {
		p.holdFor(p.spacing)
	}
}

// roleKeepSlowRead is how long a read of a kept lane may take before the listener holds its next
// paced read for roleKeepReadSpacingMax and a pass ends its stretch reads. The pacing bounds how
// often a read starts, not how many blocks one read loads, so a pass that keeps reading after a
// slow read can stall the stream's leader again at once.
const (
	roleKeepSlowRead       = time.Second
	roleKeepReadSpacingMax = 4 * time.Second
)

// keptReadBudget is one pass's reads of the lanes' open stretches: at most left more, each
// spaced by the listener's pacer.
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

// timed reports a stretch read of lane that took took: one over roleKeepSlowRead ends the pass's
// stretch reads, holds the listener's next read for roleKeepReadSpacingMax from now, and logs the
// lane and the read's duration.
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

// errKeptReadsSpent ends a read the pass's read budget had no room for.
var errKeptReadsSpent = errors.New("the kept-role sweep pass's read budget is spent")

// nameOpenCopies spends the pass's read budget on the lanes' open stretches, the stretches no
// lane-head read has narrowed first (unseen: a lane a pass with no record listed), then the
// others. For an unseen stretch it reads the lane's last copy and cursor, and closes the stretch
// when the cursor passed the copy, or starts it after the cursor. Then it reads by subject up to
// the scan bound more copies, names them by sequence in walk, and moves the stretch's start past
// the last one read, so each pass reads a new part of a stretch and no pass reads one part twice.
// Before each read by subject it takes what drains found in the stretch meanwhile
// (keptLaneIndex.foundIn), so it does not read again what a drain already read. A read that
// fails, or answers no message, leaves the stretch as it is. Once the budget is spent, or a read
// was slow (keptReadBudget.timed), it reads nothing more: the next pass goes on. It reads no
// stretch below floor (readKeptLaneBySubject) and gives nothing up: a stretch that starts below the
// floor stays as it is, unread, until a drain gives the lane up from its stored cursor
// (roleKeepLaneCursor.giveUp) and the lane-head read past that cursor closes it.
func nameOpenCopies(ctx context.Context, cfg listenerDeliveryHandlerConfig, stream string, floor streamfloor.Floor, walk *keptCopyWalk, budget *keptReadBudget) int {
	lanes := slices.SortedFunc(maps.Keys(walk.open), func(a, b keptLane) int {
		return cmp.Or(compareBools(!walk.open[a].unseen, !walk.open[b].unseen), cmp.Compare(a.role, b.role), cmp.Compare(a.keepFor, b.keepFor))
	})
	named := 0
	for _, lane := range lanes {
		if ctx.Err() != nil || budget.left == 0 {
			break
		}
		open := walk.open[lane]
		if !open.unseen && open.from < floor.Seq {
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
				// The read got no answer: the lane stays unseen for the next pass.
				continue
			}
			if err != nil || head.last == 0 {
				// The lane is listed, yet the answers tell neither its last copy nor how far its
				// cursor passed (a cursor no read decodes, or no message for a block the server
				// cannot read): the pass names the lane's copies from the stretch's start.
				head = keptLaneHead{last: open.through, left: true}
			}
			stop := min(open.through, head.last)
			if !head.left || head.cursor.Kept >= stop {
				delete(walk.open, lane)
				continue
			}
			open = keptOpenRange{from: max(open.from, head.cursor.Kept+1), through: stop}
			walk.open[lane] = open
			if open.from < floor.Seq {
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
			stored, took, err := readKeptLaneBySubject(ctx, cfg, lane, next, floor, keptReadSiteStretch)
			budget.timed(cfg, lane, took)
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
			walk.add(lane, walkedKeptCopy{seq: stored.Sequence, stored: stored.Time, window: keptCopyWindow(stored)})
			walk.copies++
			named++
			read++
			next = stored.Sequence + 1
		}
		if read != 0 {
			copies := walk.lanes[lane.role][lane.keepFor]
			slices.SortFunc(copies, func(a, b walkedKeptCopy) int { return cmp.Compare(a.seq, b.seq) })
		}
		if next > open.through {
			delete(walk.open, lane)
		} else {
			walk.open[lane] = keptOpenRange{from: next, through: open.through}
		}
	}
	return named
}

// keptReadUnanswered reports whether a read failed for want of an answer (the connection, a
// timeout, no responder) rather than on an answer it could not use.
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

// seedKeptCopies is the first pass's read when no pass recorded its state: it lists the kept
// lanes from the stream's per-subject index (filtered STREAM.INFO), which loads no message block,
// and holds each as an unseen open stretch through end. The pass's budgeted reads
// (nameOpenCopies) then read each lane's head and copies, over as many passes as they take.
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
		if lane, ok := keptLaneOf(subject); ok {
			walk.openLane(lane, keptOpenRange{from: 1, through: end, unseen: true})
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
	// read is the last kept message the walk read, a copy or not: a walk that fails part way
	// has read every kept message through read.seq.
	read walkedKeptCopy
	// lost is, per lane, the lowest sequence of a held copy or open stretch the stream removed by
	// age before the lane's cursor passed it (keptSweepHold.leaveOutCopiesThatLeft), which no
	// drain read and no notice covers yet.
	lost map[keptLane]uint64
}

func (w *keptCopyWalk) loseFrom(lane keptLane, seq uint64) {
	if seq == 0 {
		return
	}
	if w.lost == nil {
		w.lost = make(map[keptLane]uint64)
	}
	if held, ok := w.lost[lane]; !ok || seq < held {
		w.lost[lane] = seq
	}
}

// keptWalkFarHop is how many sequences one hop of the walk may jump before the next hop waits on
// the pacer: the share of the stream from the read floor to end that one of a pass's
// roleKeepPassReads stretch reads may walk. Where the byte bound sets the floor, that is about
// streamfloor.Bytes/roleKeepPassReads (1 MB) of the stream by its mean message size, a few blocks
// at most; kept messages lie a few sequences apart, so a dense hop stays well under it.
func keptWalkFarHop(end uint64, floor streamfloor.Floor) uint64 {
	if floor.Seq == 0 || floor.Seq > end {
		return 1
	}
	return max(1, (end+1-floor.Seq)/roleKeepPassReads)
}

// walkKeptCopies reads every kept message from from through last by the kept prefix's wildcard
// filter, and reports whether it ended early. A hop loads every block from its start to the next
// kept message under the stream's read lock, so it is paced by what it cost, not by count: a hop
// answered within far sequences of its start loaded little, and the next goes on at once; one
// that jumped further makes the next wait its turn on the listener's pacer (keptReadPacer); one
// that took over roleKeepSlowRead ends the walk at its answer and holds the pacer for
// roleKeepReadSpacingMax, and the walk has read every kept message through walk.read.seq.
func walkKeptCopies(ctx context.Context, cfg listenerDeliveryHandlerConfig, from, last, far uint64) (keptCopyWalk, bool, error) {
	var walk keptCopyWalk
	if last == 0 || last < from || from == 0 {
		return walk, false, nil
	}
	const filter = bus.KeptTopicPrefix + ">"
	paced := false
	for next := from; next <= last; {
		if paced {
			if err := cfg.keptReads.wait(ctx); err != nil {
				return walk, false, fmt.Errorf("read the kept copies on %s from %d: %w", filter, next, err)
			}
		}
		began := time.Now()
		stored, err := cfg.client.NextStoredMessage(ctx, filter, next)
		took := time.Since(began)
		if err == nil && stored.Sequence > last {
			break
		}
		if errors.Is(err, nats.ErrMsgNotFound) {
			return walk, false, fmt.Errorf("read the kept copies on %s from %d: the stream answered none though it holds one at %d, so the walk does not cover the range", filter, next, last)
		}
		if err != nil {
			return walk, false, fmt.Errorf("read the kept copies on %s from %d: %w", filter, next, err)
		}
		start := next
		next = stored.Sequence + 1
		walk.read = walkedKeptCopy{seq: stored.Sequence, stored: stored.Time}
		if lane, ok := keptLaneOf(stored.Subject); ok {
			walk.add(lane, walkedKeptCopy{seq: stored.Sequence, stored: stored.Time, window: keptCopyWindow(stored)})
			walk.copies++
		}
		if took > roleKeepSlowRead {
			cfg.keptReads.holdFor(roleKeepReadSpacingMax)
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep ended its walk of the kept copies at a slow read, so the next pass reads on from there",
				slog.String("filter", filter),
				slog.Uint64("start", start),
				slog.Uint64("read_through", stored.Sequence),
				slog.Uint64("last", last),
				slog.Duration("took", took))
			return walk, true, nil
		}
		paced = stored.Sequence-start > far
		if paced {
			cfg.keptReads.after()
		}
	}
	return walk, false, nil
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

// roleLanes lists, for each role, the keep times of its lanes that hold a named copy, an open
// range or a lost copy, in order.
func (w keptCopyWalk) roleLanes() map[string][]time.Duration {
	lanes := make(map[string][]time.Duration, len(w.lanes))
	for role, byKeep := range w.lanes {
		lanes[role] = slices.Sorted(maps.Keys(byKeep))
	}
	for _, held := range [...][]keptLane{slices.Collect(maps.Keys(w.open)), slices.Collect(maps.Keys(w.lost))} {
		for _, lane := range held {
			if !slices.Contains(lanes[lane.role], lane.keepFor) {
				lanes[lane.role] = append(lanes[lane.role], lane.keepFor)
				slices.Sort(lanes[lane.role])
			}
		}
	}
	return lanes
}

// view is lane's part of w, as a drain reads it.
func (w keptCopyWalk) view(lane keptLane, stream string, through uint64, throughAt time.Time) keptIndexView {
	view := keptIndexView{ready: stream != "", stream: stream, through: through, throughAt: throughAt, open: w.open[lane], lost: w.lost[lane]}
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
	keptSweepHoldUnseen = "head_unseen"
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
	lost   uint64
}

func (h *keptSweepHold) at(lane keptLane, reason string, copies []walkedKeptCopy, open keptOpenRange, lost uint64) {
	h.lanes = append(h.lanes, keptSweepHeldLane{lane: lane, reason: reason, copies: copies, open: open, lost: lost})
	h.note(lane.role, reason, copies)
}

func (h *keptSweepHold) note(role, reason string, copies []walkedKeptCopy) {
	if len(copies) != 0 && (h.kept.seq == 0 || copies[0].seq < h.kept.seq) {
		h.kept, h.role, h.reason = copies[0], role, reason
	}
}

// leaveOutCopiesThatLeft drops every held copy, and every open stretch, below first, the stream's
// first sequence: the stream removed them by age. Each lane keeps as lost the lowest sequence
// of a copy or seen stretch it dropped, since no drain read those copies and no notice covers them
// (keptIndexView.provenEmpty). An unseen stretch starts at 1 for want of a cursor read, not
// because a copy lies there, so it loses nothing.
func (h *keptSweepHold) leaveOutCopiesThatLeft(first uint64) {
	h.kept, h.role, h.reason = walkedKeptCopy{}, "", ""
	lanes := h.lanes[:0]
	for _, held := range h.lanes {
		stored, _ := slices.BinarySearchFunc(held.copies, first, func(c walkedKeptCopy, seq uint64) int { return cmp.Compare(c.seq, seq) })
		if stored != 0 {
			held.lost = lowestLost(held.lost, held.copies[0].seq)
		}
		held.copies = held.copies[stored:]
		if held.open.from != 0 {
			if held.open.from < first && !held.open.unseen {
				held.lost = lowestLost(held.lost, held.open.from)
			}
			held.open.from = max(held.open.from, first)
			if held.open.from > held.open.through {
				held.open = keptOpenRange{}
			}
		}
		if len(held.copies) == 0 && held.open.from == 0 && held.lost == 0 {
			continue
		}
		lanes = append(lanes, held)
		h.note(held.lane.role, held.reason, held.copies)
	}
	h.lanes = lanes
}

func lowestLost(held, seq uint64) uint64 {
	if held == 0 {
		return seq
	}
	return min(held, seq)
}

// laneHasCopiesLeft reads lane's head and holds what of walked, open and lost its cursor has not
// passed. It reports whether the lane holds a copy past its cursor, or a lost sequence past it,
// which only a drain gives up in a notice: a lane the stream emptied has no copy to wake one.
func laneHasCopiesLeft(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, walked []walkedKeptCopy, open keptOpenRange, lost uint64, hold *keptSweepHold) bool {
	if len(walked) == 0 && open.from == 0 && lost == 0 {
		return false
	}
	headCtx, cancelHead := context.WithTimeout(ctx, keptLaneHeadReadBound())
	head, err := readKeptLaneHead(headCtx, cfg.client, lane)
	lostLeft := lost
	if err == nil {
		lostLeft, err = lostPastCursor(headCtx, cfg.client, lane, &head, lost)
	}
	cancelHead()
	if err != nil {
		hold.at(lane, keptSweepHoldUnread, walked, open, lost)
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
		open.from, open.unseen = max(open.from, head.cursor.Kept+1), false
		if open.from > open.through {
			open = keptOpenRange{}
		}
	}
	if len(left) != 0 || open.from != 0 || lostLeft != 0 {
		hold.at(lane, keptSweepHoldLeft, left, open, lostLeft)
	}
	if !head.left && lostLeft == 0 {
		return false
	}
	cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep found copies left on a role's kept lane",
		slog.String("role", lane.role),
		slog.Uint64("kept", head.cursor.Kept),
		slog.Uint64("last", head.last),
		slog.Uint64("lost", lostLeft))
	return true
}

// lostPastCursor is lost when it lies past lane's cursor, and 0 when the cursor passed it.
// readKeptLaneHead reads no cursor for a lane that holds no copy, so it reads the cursor into head
// then.
func lostPastCursor(ctx context.Context, client *bus.Client, lane keptLane, head *keptLaneHead, lost uint64) (uint64, error) {
	if lost == 0 {
		return 0, nil
	}
	if head.last == 0 {
		stored, err := client.ReadKeptRoleCursorAt(ctx, lane.role, lane.cursorSubject())
		if err != nil {
			return 0, err
		}
		head.cursorSeq, head.cursor, head.written = stored.Sequence, stored.Cursor, stored.Written
	}
	if lost <= head.cursor.Kept {
		return 0, nil
	}
	return lost, nil
}

func (s *keptRoleSweep) reset() {
	s.from, s.through, s.throughAt, s.held, s.adopted = 0, 0, time.Time{}, keptCopyWalk{}, false
	s.recorded, s.recordedAt = nil, time.Time{}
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
// holds what that pass read; with none, the pass seeds its state from each lane's cursor. A record
// that left its unseen lanes out (bus.KeptSweepStart.Relist) has them listed again, as seeding
// lists them, and held unseen through the record's Through.
func (s *keptRoleSweep) adopt(ctx context.Context, cfg listenerDeliveryHandlerConfig, last uint64) bool {
	state, found, err := recordedSweep(ctx, cfg.client, s.stream, last)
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
	s.through, s.throughAt, s.held, s.adopted = state.through, state.throughAt, state.held, true
	s.from = state.held.oldest(state.through + 1)
	return true
}

// relistKeptLanes holds each kept lane the stream lists through state's through, and state does
// not hold, as an unseen stretch.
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
	return nil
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
		held.loseFrom(lane.lane, lane.lost)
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

// keptSweepRecordHeadroom is the room the record leaves below the server's max_payload for the
// publish's headers.
const keptSweepRecordHeadroom = 4 << 10

// record writes the state of the pass that just completed on bus.KeptSweepSubject, for the next
// listener that starts: when its held state differs from the one this listener last wrote, or
// keptSweepRecordRefresh after that write by the wall clock, so a listener that starts walks at
// most about that much of the stream again in one read of the kept prefix. Each write stays in the
// stream for its retention, since the stream takes no rollup header, and counts toward the read
// floor's bytes. A state too large for the server's max_payload keeps the copies of its largest
// lanes as one open range each (fitKeptSweepLanes); one still too large leaves its unseen lanes
// out and marks the record to list them again (bus.KeptSweepStart.Relist).
func (s *keptRoleSweep) record(ctx context.Context, cfg listenerDeliveryHandlerConfig) {
	if s.stream == "" || s.through == 0 {
		return
	}
	limit := int(cfg.client.Conn.MaxPayload()) - keptSweepRecordHeadroom
	start := bus.KeptSweepStart{Version: bus.KeptSweepVersion, Stream: s.stream, Through: s.through, ThroughAt: s.throughAt}
	held, fits := fitKeptSweepLanes(start, s.held.sweepLanes(), limit)
	if !fits {
		start.Relist = true
		seen := slices.DeleteFunc(s.held.sweepLanes(), func(lane bus.KeptSweepLane) bool { return lane.Unseen && len(lane.Copies) == 0 && lane.Lost == 0 })
		held, fits = fitKeptSweepLanes(start, seen, limit)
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
		Held   []bus.KeptSweepLane
		Relist bool
	}{held, start.Relist})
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

// fitKeptSweepLanes keeps the record start with lanes at most limit bytes long: while it is
// longer, it keeps the copies of the lane that names the most of them as one open range, from its
// first to its last, which a reader reads by the lane's subject. It reports whether the record
// fits.
func fitKeptSweepLanes(start bus.KeptSweepStart, lanes []bus.KeptSweepLane, limit int) ([]bus.KeptSweepLane, bool) {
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
		if size <= limit || len(lanes[i].Copies) == 0 {
			break
		}
		before, _ := json.Marshal(lanes[i])
		lane := &lanes[i]
		first, last := lane.Copies[0].Seq, lane.Copies[len(lane.Copies)-1].Seq
		if lane.Open != 0 {
			first, last = min(first, lane.Open), max(last, lane.OpenThrough)
		}
		lane.Open, lane.OpenThrough, lane.Copies = first, last, nil
		after, _ := json.Marshal(*lane)
		size -= len(before) - len(after)
	}
	return lanes, size <= limit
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
		held.Open, held.OpenThrough, held.Unseen = open.from, open.through, open.unseen
	}
	for lane, lost := range w.lost {
		laneOf(lane).Lost = lost
	}
	lanes := make([]bus.KeptSweepLane, 0, len(byLane))
	for _, held := range byLane {
		lanes = append(lanes, *held)
	}
	slices.SortFunc(lanes, func(a, b bus.KeptSweepLane) int { return cmp.Compare(a.Subject, b.Subject) })
	return lanes
}

func (w keptCopyWalk) before(walk keptCopyWalk) keptCopyWalk {
	if len(w.lanes) == 0 && len(w.open) == 0 && len(w.lost) == 0 {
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
	for _, lost := range [...]map[keptLane]uint64{w.lost, walk.lost} {
		for lane, seq := range lost {
			merged.loseFrom(lane, seq)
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
