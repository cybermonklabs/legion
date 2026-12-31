package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

const (
	keptGapsMax = 4

	keptGapLine = "listener kept role drain passed a part of the stream that this server cannot read, where messages of this role may lie: " +
		"they go out once another server leads the stream or this one can read them again. " +
		"Restart no server of the hub before somebody has looked. A person decides what is done"
	keptCursorGapLine = "listener kept role drain cannot read how far this role's messages were handed over: the record lies in a part of the stream that this server cannot read. " +
		"The role's messages up to the end of that part wait, and later ones go out. " +
		"Those that wait go out, where they are still owed, once another server leads the stream or this one can read the record again. " +
		"Restart no server of the hub before somebody has looked. A person decides what is done"
	keptCursorGoneLine = "listener kept role drain can no longer learn how far this role's messages were handed over: the record left the stream before a server could read it. " +
		"The role's messages from before the record have left too, and some of them may have reached nobody. Those from after it go out now"
)

const keptMissingLine = "listener kept role sweep misses kept messages of this role: the server that leads the stream counts them and cannot read them. " +
	"Nobody hands them over by itself. Another server of the hub may still have them whole, and a restart can delete that copy: " +
	"restart no server of the hub before somebody has looked, and follow the hub page, section \"A storage error, or a server that lacks messages\""

type keptMissing struct{ lack, told uint64 }

type keptUnread struct {
	leader     bus.StreamLeader
	stretches  []bus.KeptGap
	noted      int
	counted    bool
	lack       map[keptLane]uint64
	unnumbered bool
}

func (u keptUnread) next(leader bus.StreamLeader, after, before uint64) (bus.KeptGap, bool) {
	if !u.leader.Is(leader) {
		return bus.KeptGap{}, false
	}
	for _, stretch := range u.stretches {
		if stretch.Through > after && stretch.From <= before {
			stretch.From = max(stretch.From, after+1)
			return stretch, true
		}
	}
	return bus.KeptGap{}, false
}

type keptReads struct {
	leader  bus.StreamLeader
	through uint64
	lanes   map[keptLane][]uint64
}

func (r *keptReads) add(lane keptLane, seq uint64) {
	read := r.lanes[lane]
	if at, found := slices.BinarySearch(read, seq); !found {
		r.lanes[lane] = slices.Insert(read, at, seq)
	}
}

func (r *keptReads) leaveOut(stretch bus.KeptGap) (left uint64) {
	for lane, read := range r.lanes {
		kept := slices.DeleteFunc(read, stretch.Holds)
		left += uint64(len(read) - len(kept))
		if r.lanes[lane] = kept; len(kept) == 0 {
			delete(r.lanes, lane)
		}
	}
	return left
}

func (w *keptWalks) leadLocked(leader bus.StreamLeader) {
	if !w.unread.leader.Is(leader) {
		w.unread = keptUnread{leader: leader}
	}
	if !w.reads.leader.Is(leader) {
		w.reads, w.missing = keptReads{leader: leader, lanes: map[keptLane][]uint64{}}, nil
	}
}

func (w *keptWalks) noteUnread(leader bus.StreamLeader, stretch bus.KeptGap) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.leadLocked(leader)
	stretches := slices.DeleteFunc(slices.Clone(w.unread.stretches), func(noted bus.KeptGap) bool {
		if noted.From > stretch.Through+1 || noted.Through+1 < stretch.From {
			return false
		}
		stretch.From, stretch.Through = min(stretch.From, noted.From), max(stretch.Through, noted.Through)
		return true
	})
	stretches = append(stretches, stretch)
	slices.SortFunc(stretches, func(a, b bus.KeptGap) int { return cmp.Compare(a.From, b.From) })
	w.notes++
	w.unread = keptUnread{leader: leader, stretches: stretches, noted: w.notes, unnumbered: w.unread.unnumbered}
	w.reads.leaveOut(stretch)
}

func (w *keptWalks) goesPastCursorBefore(last uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.unread.unnumbered && slices.ContainsFunc(w.unread.stretches, func(stretch bus.KeptGap) bool { return stretch.Through < last })
}

func (w *keptWalks) namesNoCursor() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.unread.unnumbered = true
}

func (w *keptWalks) pastUnread(leader bus.StreamLeader, next uint64) uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if stretch, noted := w.unread.next(leader, max(next, 1)-1, max(next, 1)); noted {
		return stretch.Through + 1
	}
	return next
}

func (w *keptWalks) forgetUnread(leader bus.StreamLeader) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.unread.leader.Is(leader) || len(w.unread.stretches) == 0 {
		return
	}
	w.walks = slices.DeleteFunc(w.walks, func(walk *keptCopyWalk) bool {
		_, passed := w.unread.next(walk.leader, max(walk.from, 1)-1, walk.through)
		return passed
	})
	w.unread, w.reads, w.missing, w.reopened = keptUnread{}, keptReads{}, nil, true
	w.tellLocked()
}

func (w *keptWalks) openedAgain(ctx context.Context, client *bus.Client, leader bus.StreamLeader) bool {
	w.mu.Lock()
	unread := w.unread
	w.mu.Unlock()
	if unread.leader.Is(leader) {
		for _, stretch := range unread.stretches {
			if answers, err := client.AnswersKeptSearch(ctx, stretch.From); err == nil && answers {
				w.forgetUnread(leader)
				break
			}
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	reopened := w.reopened
	w.reopened = false
	return reopened
}

func (w *keptWalks) walkAnew(walk *keptCopyWalk, awaited *keptWalkAwaited) {
	w.mu.Lock()
	w.walks = slices.DeleteFunc(w.walks, func(held *keptCopyWalk) bool { return held == walk })
	w.mu.Unlock()
	w.ask(awaited)
}

func nextReadableKept(ctx context.Context, cfg listenerDeliveryHandlerConfig, leader bus.StreamLeader, next, end uint64) (bus.StoredMessage, error) {
	walks := &cfg.roleKeepDrains.walks
	for {
		next = walks.pastUnread(leader, next)
		stored, err := cfg.client.NextKeptOfAnyRole(ctx, next)
		if leader.Name == "" || !errors.Is(err, bus.ErrUnreadableSubject) {
			return stored, err
		}
		from := max(next, 1)
		through, endErr := cfg.client.UnreadKeptThrough(ctx, from, end)
		if endErr != nil || through < from {
			return bus.StoredMessage{}, cmp.Or(endErr, err)
		}
		now, err := streamLeaderNow(ctx, cfg)
		if err != nil {
			return bus.StoredMessage{}, err
		}
		if !now.Is(leader) {
			return bus.StoredMessage{}, errKeptWalkLeaderChanged
		}
		walks.noteUnread(leader, bus.KeptGap{From: from, Through: through})
		cfg.logger.LogEvent(slog.LevelWarn, "listener goes past a part of the stream whose kept messages this server cannot read",
			slog.Uint64("from_sequence", from),
			slog.Uint64("through_sequence", through),
			slog.String("leader", leader.Name))
	}
}

func (w *keptWalks) remember(walk *keptCopyWalk) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !slices.Contains(w.walks, walk) {
		return
	}
	w.leadLocked(walk.leader)
	if max(walk.began, 1) > w.reads.through+1 {
		return
	}
	for role, lanes := range walk.lanes {
		for keepFor, copies := range lanes {
			for _, listed := range copies {
				w.reads.add(keptLane{role: role, keepFor: keepFor}, listed.Sequence)
			}
		}
	}
	for _, stretch := range w.unread.stretches {
		w.reads.leaveOut(stretch)
	}
	w.reads.through = max(w.reads.through, walk.through)
}

var errKeptCountVoid = errors.New("the listener came to another part of the stream that this server cannot read")

func (w *keptWalks) countDue() (keptUnread, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.unread, len(w.unread.stretches) != 0 && !w.unread.counted && !w.countRests
}

func (w *keptWalks) countLater(ctx context.Context, clk clock.Clock) {
	w.mu.Lock()
	w.countPause = roleKeepDrainBackoff(w.countPause)
	pause := w.countPause
	w.countRests = true
	w.mu.Unlock()
	go func() {
		slept := clk.Sleep(ctx, pause)
		w.mu.Lock()
		w.countRests = false
		w.mu.Unlock()
		if slept == nil {
			w.wake()
		}
	}()
}

func (w *keptWalks) readsFrom(counting keptUnread) (uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case !w.unread.leader.Is(counting.leader):
		return 0, errKeptWalkLeaderChanged
	case w.unread.noted != counting.noted:
		return 0, errKeptCountVoid
	}
	w.leadLocked(counting.leader)
	return w.reads.through + 1, nil
}

func (w *keptWalks) readUp(leader bus.StreamLeader, from, through uint64, stored bus.StoredMessage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.reads.leader.Is(leader) || w.reads.through+1 != from {
		return
	}
	w.reads.through = through
	if lane, ok := keptLaneOf(stored.Subject); ok {
		w.reads.add(lane, stored.Sequence)
	}
}

func (w *keptWalks) leftBefore(leader bus.StreamLeader, first, counted uint64) (countAgain bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.reads.leader.Is(leader) {
		return false
	}
	if counted > 1 {
		w.reads.leaveOut(bus.KeptGap{Through: counted - 1})
	}
	return first > counted && w.reads.leaveOut(bus.KeptGap{Through: first - 1}) != 0
}

func (w *keptWalks) counts(counting keptUnread, count bus.KeptCount) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case !w.unread.leader.Is(counting.leader):
		return errKeptWalkLeaderChanged
	case w.unread.noted != counting.noted:
		return errKeptCountVoid
	}
	w.unread.lack, w.unread.counted, w.countPause = w.reads.lackOf(count), true, 0
	w.tellLocked()
	return nil
}

func (r *keptReads) lackOf(count bus.KeptCount) map[keptLane]uint64 {
	lack := map[keptLane]uint64{}
	for subject, counted := range count.Subjects {
		lane, ok := keptLaneOf(subject)
		if !ok {
			continue
		}
		read := r.lanes[lane]
		first, _ := slices.BinarySearch(read, count.First)
		after, _ := slices.BinarySearch(read, count.Last+1)
		if held := uint64(after - first); held < counted {
			lack[lane] = counted - held
		}
	}
	return lack
}

func (w *keptWalks) missingSince(count bus.KeptCount, end uint64) map[keptLane]uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.reads.leader.Is(count.Leader) || w.reads.through < end || len(w.unread.stretches) != 0 && !w.unread.counted {
		return nil
	}
	if count.First > 1 {
		w.reads.leaveOut(bus.KeptGap{Through: count.First - 1})
	}
	missing, tell := map[keptLane]keptMissing{}, map[keptLane]uint64{}
	for lane, lack := range w.reads.lackOf(count) {
		former := w.missing[lane]
		told := min(max(former.told, w.unread.lack[lane]), lack)
		if twice := min(former.lack, lack); twice > told {
			tell[lane], told = twice-told, twice
		}
		missing[lane] = keptMissing{lack: lack, told: told}
	}
	w.missing = missing
	return tell
}

func reportMissingKept(cfg listenerDeliveryHandlerConfig, count bus.KeptCount, end uint64) {
	for lane, missing := range cfg.roleKeepDrains.walks.missingSince(count, end) {
		cfg.client.CountMissingKept(missing)
		cfg.logger.Error(keptMissingLine, lane.logged(
			slog.Uint64("missing", missing),
			slog.String("leader", count.Leader.Name))...)
	}
}

func (w *keptWalks) forgetFormer(leader bus.StreamLeader) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.unread.leader.Is(leader) {
		w.unread, w.reads, w.missing = keptUnread{}, keptReads{}, nil
		w.tellLocked()
	}
}

func countUnreadKept(ctx context.Context, cfg listenerDeliveryHandlerConfig) (counted bool) {
	walks := &cfg.roleKeepDrains.walks
	for {
		counting, due := walks.countDue()
		if !due {
			return counted
		}
		err := countUnreadKeptOnce(ctx, cfg, counting)
		switch {
		case err == nil:
			counted = true
		case errors.Is(err, errKeptCountVoid):
		case errors.Is(err, errKeptWalkLeaderChanged):
			walks.forgetFormer(counting.leader)
			return true
		default:
			if ctx.Err() == nil {
				cfg.logger.LogEvent(slog.LevelWarn, "listener could not count the kept messages that this server cannot read",
					slog.String("error", err.Error()))
				walks.countLater(ctx, cfg.clk())
			}
			return counted
		}
	}
}

func countUnreadKeptOnce(ctx context.Context, cfg listenerDeliveryHandlerConfig, counting keptUnread) error {
	walks := &cfg.roleKeepDrains.walks
	end, leader, err := cfg.client.NewestKeptPosition(ctx)
	if err != nil {
		return fmt.Errorf("read the newest kept message: %w", err)
	}
	if !leader.Is(counting.leader) {
		return errKeptWalkLeaderChanged
	}
	if err := readKeptUpTo(ctx, cfg, counting, end.Sequence, end.Sequence); err != nil {
		return err
	}
	for {
		count, err := cfg.client.CountKept(ctx)
		if err != nil {
			return fmt.Errorf("count the kept messages: %w", err)
		}
		if !count.Leader.Is(counting.leader) {
			return errKeptWalkLeaderChanged
		}
		if err := readKeptUpTo(ctx, cfg, counting, count.Last, end.Sequence); err != nil {
			return err
		}
		first, err := nextReadableKept(ctx, cfg, counting.leader, count.First, end.Sequence)
		if errors.Is(err, nats.ErrMsgNotFound) {
			first.Sequence, err = count.Last+1, nil
		}
		if err != nil {
			return fmt.Errorf("read the first kept message: %w", err)
		}
		if !walks.leftBefore(counting.leader, first.Sequence, count.First) {
			return walks.counts(counting, count)
		}
	}
}

func readKeptUpTo(ctx context.Context, cfg listenerDeliveryHandlerConfig, counting keptUnread, until, end uint64) error {
	walks, clk := &cfg.roleKeepDrains.walks, cfg.clk()
	for {
		if walks.askWaits(clk) {
			walkForClaims(ctx, cfg)
		}
		from, err := walks.readsFrom(counting)
		if err != nil || from > until {
			return err
		}
		stored, err := nextReadableKept(ctx, cfg, counting.leader, from, end)
		if errors.Is(err, nats.ErrMsgNotFound) {
			walks.readUp(counting.leader, from, until, bus.StoredMessage{})
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the kept messages from %d: %w", from, err)
		}
		walks.readUp(counting.leader, from, stored.Sequence, stored)
	}
}

type keptUnreadAhead struct {
	stretch bus.KeptGap
	leader  bus.StreamLeader
	lack    uint64
	awaited *keptWalkAwaited
}

func (e *keptUnreadAhead) Error() string {
	return fmt.Sprintf("the server cannot read the kept messages from %d to %d, before the lane's next copy", e.stretch.From, e.stretch.Through)
}

func (e *keptUnreadAhead) Is(target error) bool { return target == bus.ErrUnreadableSubject }

func (v keptWalkView) ahead(lane keptLane, part keptWalkPart, after, before uint64) *keptUnreadAhead {
	stretch, noted := v.unread.next(part.walk.leader, after, before)
	if !noted {
		return nil
	}
	ahead := &keptUnreadAhead{stretch: stretch, leader: part.walk.leader, lack: v.unread.lack[lane]}
	if !v.unread.counted {
		ahead.awaited = &keptWalkAwaited{news: v.news, unread: &stretch}
	}
	return ahead
}

func (p keptWalkPart) stands(ctx context.Context, client *bus.Client) (bool, error) {
	if !p.walk.endStands(ctx, client) {
		return false, nil
	}
	leader, err := client.StreamLeader(ctx)
	return err == nil && leader.Is(p.walk.leader), err
}

func nextKeptCopyInGap(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, gap bus.KeptGap) (stored bus.StoredMessage, ended bool, err error) {
	if gap.From > gap.Through {
		return bus.StoredMessage{}, true, nil
	}
	owned := bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, lane.role)
	view, unread := cfg.roleKeepDrains.walks.view(lane, gap.From-1), false
parts:
	for _, part := range view.parts {
		if part.began > gap.From {
			continue
		}
		read := min(part.through, gap.Through)
		if stretch, noted := view.unread.next(part.walk.leader, gap.From-1, gap.Through); noted {
			read, unread = min(read, stretch.From-1), true
		}
		for _, listed := range part.copies {
			if listed.Sequence > read {
				break
			}
			stored, stands, err := cfg.client.KeptMessageAt(owned, listed.KeptPosition)
			if errors.Is(err, bus.ErrUnreadableSubject) {
				cfg.roleKeepDrains.walks.walkAnew(part.walk, &keptWalkAwaited{news: view.news, from: gap.From})
				return bus.StoredMessage{}, false, nil
			}
			if err != nil {
				return bus.StoredMessage{}, false, err
			}
			if !stands {
				continue
			}
			if stands, _ := part.stands(ctx, cfg.client); !stands {
				continue parts
			}
			return stored, false, nil
		}
		if read < gap.Through {
			continue
		}
		if stands, _ := part.stands(ctx, cfg.client); stands {
			return bus.StoredMessage{}, true, nil
		}
	}
	if unread {
		return bus.StoredMessage{}, false, nil
	}
	first, err := cfg.client.FirstStoredSequence(ctx)
	return bus.StoredMessage{}, err == nil && first > gap.Through, nil
}

func newestKeptUnread(err error, lane keptLane) bool {
	unread, ok := errors.AsType[*bus.UnreadableSubjectError](err)
	return ok && unread.Subject == lane.subject()
}

func goPastUnreadCursor(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, head keptLaneHead, unread error) (keptLaneHead, error) {
	walks, owned := &cfg.roleKeepDrains.walks, bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, lane.role)
	view := walks.view(lane, 0)
	if len(view.unread.stretches) == 0 {
		walks.ask(&keptWalkAwaited{news: view.news, from: 1})
	}
	if !walks.goesPastCursorBefore(head.last) {
		return head, unread
	}
	sequence, stored, err := cfg.client.UnreadCursorSequence(ctx, lane.cursorSubject())
	switch {
	case errors.Is(err, bus.ErrUnreadableSubject):
		walks.namesNoCursor()
		return head, err
	case err != nil:
		return head, fmt.Errorf("ask for the sequence of role %s's kept-lane cursor: %w", lane.role, err)
	case stored:
		return readKeptLaneHead(ctx, cfg.client, lane)
	}
	block, noted := view.unread.next(view.unread.leader, sequence-1, sequence)
	if !noted || head.last <= block.Through {
		return head, unread
	}
	_, err = cfg.client.NextKeptOfAnyRole(owned, sequence)
	switch {
	case err == nil || errors.Is(err, nats.ErrMsgNotFound):
		walks.forgetUnread(view.unread.leader)
		walks.sweepAgain()
		return readKeptLaneHead(ctx, cfg.client, lane)
	case !errors.Is(err, bus.ErrUnreadableSubject):
		return head, err
	}
	report := func() {
		cfg.logger.Error(keptCursorGapLine, lane.logged(
			slog.Uint64("cursor_sequence", sequence),
			slog.Uint64("through_sequence", block.Through),
			slog.String("leader", view.unread.leader.Name))...)
	}
	cursor := &roleKeepLaneCursor{cfg: cfg, role: lane.role, subject: lane.cursorSubject(), seq: sequence}
	landed, err := cursor.confirm(ctx, bus.KeptRoleCursor{Kept: block.Through, Gaps: []bus.KeptGap{{Through: block.Through, Cursor: sequence}}})
	if !landed && !errors.Is(err, bus.ErrCursorMoved) {
		reportWhenSettled(err, report)
		return head, err
	}
	if landed {
		report()
	}
	return readKeptLaneHead(ctx, cfg.client, lane)
}

func (l keptLane) logged(attrs ...slog.Attr) []slog.Attr {
	attrs = append([]slog.Attr{slog.String("role", l.role)}, attrs...)
	if l.keepFor != 0 {
		attrs = append(attrs, slog.String("keep_for", l.keepFor.String()))
	}
	return attrs
}

func readNamedCursor(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, gap bus.KeptGap) (cursor bus.KeptRoleCursor, read, gone bool, err error) {
	view := cfg.roleKeepDrains.walks.view(lane, gap.Cursor-1)
	for _, part := range view.parts {
		if part.began > gap.Cursor || part.through < gap.Cursor {
			continue
		}
		if _, noted := view.unread.next(part.walk.leader, gap.Cursor-1, gap.Cursor); noted {
			break
		}
		if stands, _ := part.stands(ctx, cfg.client); !stands {
			continue
		}
		stored, err := cfg.client.StoredMessageAt(ctx, lane.cursorSubject(), gap.Cursor)
		if err == nil && stored.Subject == lane.cursorSubject() && json.Unmarshal(stored.Data, &cursor) == nil {
			return cursor, true, false, nil
		}
		if err != nil && !errors.Is(err, bus.ErrUnreadableSubject) && !errors.Is(err, nats.ErrMsgNotFound) {
			return bus.KeptRoleCursor{}, false, false, err
		}
		break
	}
	first, err := cfg.client.FirstStoredSequence(ctx)
	return bus.KeptRoleCursor{}, false, err == nil && first > gap.Cursor, nil
}

func (r *keptLaneReader) resolve(ctx context.Context, gap bus.KeptGap) (bool, error) {
	former, read, gone, err := readNamedCursor(ctx, r.cfg, r.lane, gap)
	if err != nil || !read && !gone {
		return false, err
	}
	if gone {
		former.Kept = gap.Cursor
	}
	gaps := slices.Clone(former.Gaps)
	if former.Kept < gap.Through {
		gaps = append(gaps, bus.KeptGap{From: former.Kept + 1, Through: gap.Through})
	}
	former.Gaps, former.EndID = nil, ""
	if former.Claiming != 0 && former.DeadLetter == "" {
		former.Claiming, former.ForwardUnconfirmed = 0, former.Claiming
	}
	if err := r.cursor.resolve(ctx, gap, gaps, former); err != nil {
		return false, err
	}
	if gone {
		r.cfg.logger.Error(keptCursorGoneLine, r.lane.logged(slog.Uint64("cursor_sequence", gap.Cursor), slog.Uint64("through_sequence", gap.Through))...)
	}
	r.claimed, r.gaps = r.cursor.cursor, slices.Concat(gaps, r.gaps[1:])
	return true, nil
}

type keptLaneReader struct {
	cfg      listenerDeliveryHandlerConfig
	lane     keptLane
	head     keptLaneHead
	cursor   *roleKeepLaneCursor
	gaps     []bus.KeptGap
	claimed  bus.KeptRoleCursor
	named    uint64
	atEnd    bool
	passed   uint64
	searched bus.KeptSearch
}

func newKeptLaneReader(cfg listenerDeliveryHandlerConfig, lane keptLane, head keptLaneHead, cursor *roleKeepLaneCursor) *keptLaneReader {
	named := max(head.cursor.Claiming, head.cursor.ForwardUnconfirmed)
	return &keptLaneReader{
		cfg: cfg, lane: lane, head: head, cursor: cursor, searched: head.searched,
		gaps: head.cursor.Gaps, claimed: head.cursor, named: named, atEnd: named > head.cursor.Kept,
	}
}

func (r *keptLaneReader) next(ctx context.Context, kept uint64) (bus.StoredMessage, uint64, error) {
	if r.atEnd && kept > r.head.cursor.Kept {
		r.atEnd = false
	}
	if r.atEnd {
		stored, position, err := r.nextAtEnd(ctx, kept)
		if len(r.gaps) == 0 || !errors.Is(err, nats.ErrMsgNotFound) {
			return stored, position, err
		}
		r.atEnd, kept = false, position
	}
	for len(r.gaps) != 0 {
		gap := r.gaps[0]
		if gap.Cursor != 0 {
			resolved, err := r.resolve(ctx, gap)
			if err != nil {
				return bus.StoredMessage{}, kept, err
			}
			if !resolved {
				r.gaps = r.gaps[1:]
			}
			continue
		}
		if r.cursor.within != gap.Through {
			r.cursor.within, kept = gap.Through, gap.From-1
		}
		stored, ended, err := nextKeptCopyInGap(ctx, r.cfg, r.lane, bus.KeptGap{From: kept + 1, Through: gap.Through})
		if err != nil || stored.Sequence != 0 {
			return stored, kept, err
		}
		if ended {
			r.cursor.ended = append(r.cursor.ended, gap.Through)
		}
		r.gaps, r.cursor.within, kept = r.gaps[1:], 0, r.cursor.cursor.Kept
	}
	stored, kept, err := r.nextAtEnd(ctx, kept)
	if errors.Is(err, nats.ErrMsgNotFound) {
		if ended := r.cursor.leaveEndedGaps(ctx); ended != nil {
			err = ended
		}
	}
	return stored, kept, err
}

func (r *keptLaneReader) nextAtEnd(ctx context.Context, kept uint64) (bus.StoredMessage, uint64, error) {
	if !r.head.left && !r.head.newestUnread {
		return bus.StoredMessage{}, kept, nats.ErrMsgNotFound
	}
	for {
		var stored bus.StoredMessage
		var err error
		after := max(kept, r.passed)
		stored, r.searched, err = nextKeptCopyOn(ctx, r.cfg, r.lane, after, r.searched)
		ahead, blocked := errors.AsType[*keptUnreadAhead](err)
		switch {
		case blocked:
		case newestKeptUnread(err, r.lane) && len(r.cursor.cursor.Gaps) != 0:
			return bus.StoredMessage{}, kept, nats.ErrMsgNotFound
		default:
			return stored, kept, err
		}
		if ahead.stretch.Through < r.named {
			r.passed = ahead.stretch.Through
			continue
		}
		if nothing, err := r.endsBefore(ctx, after); err != nil || nothing {
			return bus.StoredMessage{}, kept, cmp.Or(err, nats.ErrMsgNotFound)
		}
		switch {
		case ahead.awaited != nil:
			return bus.StoredMessage{}, kept, ahead.awaited
		case ahead.lack == 0:
			r.passed = ahead.stretch.Through
		default:
			if kept, err = r.goPast(ctx, kept, ahead); err != nil {
				return bus.StoredMessage{}, kept, err
			}
		}
	}
}

func (r *keptLaneReader) endsBefore(ctx context.Context, after uint64) (bool, error) {
	if after < r.head.last || r.head.newestUnread {
		return false, nil
	}
	last, err := r.cfg.client.LastStoredMessage(ctx, r.lane.subject())
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		return true, nil
	case errors.Is(err, bus.ErrUnreadableSubject):
		r.head.newestUnread = true
		return false, nil
	case err != nil:
		return false, err
	}
	r.head.last = last.Sequence
	return last.Sequence <= after, nil
}

func (r *keptLaneReader) goPast(ctx context.Context, kept uint64, ahead *keptUnreadAhead) (uint64, error) {
	stretch := ahead.stretch
	_, err := r.cfg.client.NextKeptOfAnyRole(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, r.lane.role), stretch.From)
	switch {
	case err == nil || errors.Is(err, nats.ErrMsgNotFound):
		walks := &r.cfg.roleKeepDrains.walks
		walks.forgetUnread(ahead.leader)
		walks.sweepAgain()
		return kept, nil
	case !errors.Is(err, bus.ErrUnreadableSubject):
		return kept, err
	case len(r.cursor.cursor.Gaps) >= keptGapsMax:
		return kept, fmt.Errorf("the lane's cursor names %d gaps already: %w", keptGapsMax, err)
	}
	report := func() {
		r.cfg.logger.Error(keptGapLine, r.lane.logged(
			slog.Uint64("from_sequence", stretch.From),
			slog.Uint64("through_sequence", stretch.Through),
			slog.String("leader", ahead.leader.Name))...)
	}
	landed, err := r.cursor.confirm(ctx, bus.KeptRoleCursor{Kept: stretch.Through, Gaps: []bus.KeptGap{stretch}})
	if !landed {
		reportWhenSettled(err, report)
		return kept, err
	}
	report()
	return stretch.Through, err
}
