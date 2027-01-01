package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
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
	records    map[keptLane]bool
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
	leader   bus.StreamLeader
	stream   string
	through  uint64
	subjects map[string][]uint64
	lost     map[keptLane][]uint64
	former   map[keptLane][]uint64
}

func (r *keptReads) begin(leader bus.StreamLeader) {
	stream := leader.Stream
	if leader.Name == "" {
		stream = r.stream
	}
	r.setAside(bus.KeptGap{Through: math.MaxUint64})
	former := r.former
	if stream == "" || stream != r.stream {
		former = map[keptLane][]uint64{}
	}
	*r = keptReads{leader: leader, stream: stream, subjects: map[string][]uint64{}, lost: map[keptLane][]uint64{}, former: former}
}

func (r *keptReads) setAside(where bus.KeptGap) {
	aside := func(lane keptLane, read []uint64) []uint64 {
		return slices.DeleteFunc(read, func(seq uint64) bool {
			if !where.Holds(seq) {
				return false
			}
			r.former[lane] = append(r.former[lane], seq)
			return true
		})
	}
	for subject, read := range r.subjects {
		if lane, isLane := keptLaneOf(subject); isLane {
			r.subjects[subject] = aside(lane, read)
		} else {
			r.subjects[subject] = slices.DeleteFunc(read, where.Holds)
		}
	}
	for lane, lost := range r.lost {
		r.lost[lane] = aside(lane, lost)
	}
}

func (r *keptReads) loseFormer(unread func(seq uint64) bool) {
	for lane, former := range r.former {
		read := r.subjects[lane.subject()]
		r.former[lane] = slices.DeleteFunc(former, func(seq uint64) bool {
			if seq > r.through || unread(seq) {
				return false
			}
			if _, again := slices.BinarySearch(read, seq); !again && !slices.Contains(r.lost[lane], seq) {
				r.lost[lane] = append(r.lost[lane], seq)
			}
			return true
		})
		if len(r.former[lane]) == 0 {
			delete(r.former, lane)
		}
	}
}

func (r *keptReads) lose(where bus.KeptGap, listed map[string][]uint64) {
	for subject, read := range r.subjects {
		lane, isLane := keptLaneOf(subject)
		r.subjects[subject] = slices.DeleteFunc(read, func(seq uint64) bool {
			if !where.Holds(seq) {
				return false
			}
			if _, again := slices.BinarySearch(listed[subject], seq); again {
				return false
			}
			if isLane && !slices.Contains(r.lost[lane], seq) {
				r.lost[lane] = append(r.lost[lane], seq)
			}
			return true
		})
	}
}

func (r *keptReads) add(subject string, seq uint64) {
	read := r.subjects[subject]
	if at, found := slices.BinarySearch(read, seq); !found {
		r.subjects[subject] = slices.Insert(read, at, seq)
	}
}

func (r *keptReads) lack(count bus.KeptCount, subject string) uint64 {
	read := r.subjects[subject]
	first, _ := slices.BinarySearch(read, count.First)
	after, _ := slices.BinarySearch(read, count.Last+1)
	return count.Subjects[subject] - min(count.Subjects[subject], uint64(after-first))
}

func (r *keptReads) leaveOut(stretch bus.KeptGap) (left uint64) {
	for subject, read := range r.subjects {
		kept := slices.DeleteFunc(read, stretch.Holds)
		left += uint64(len(read) - len(kept))
		if r.subjects[subject] = kept; len(kept) == 0 {
			delete(r.subjects, subject)
		}
	}
	for lane, lost := range r.lost {
		if r.lost[lane] = slices.DeleteFunc(lost, stretch.Holds); len(r.lost[lane]) == 0 {
			delete(r.lost, lane)
		}
	}
	for lane, former := range r.former {
		if r.former[lane] = slices.DeleteFunc(former, stretch.Holds); len(r.former[lane]) == 0 {
			delete(r.former, lane)
		}
	}
	return left
}

func (w *keptWalks) leadLocked(leader bus.StreamLeader) {
	if !w.unread.leader.Is(leader) {
		w.unread = keptUnread{leader: leader}
	}
	if !w.reads.leader.Is(leader) {
		w.reads.begin(leader)
		w.missing = nil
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
	w.unread = keptUnread{leader: leader, stretches: stretches, noted: w.notes, unnumbered: w.unread.unnumbered, records: w.unread.records}
	w.reads.setAside(stretch)
}

func (w *keptWalks) goesPastCursors() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.unread.unnumbered && len(w.unread.stretches) != 0
}

func (w *keptWalks) lanesThatLack() []keptLane {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Collect(maps.Keys(w.unread.lack))
}

func (w *keptWalks) lacksPast(lane keptLane, kept uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.unread.lack[lane] != 0 && w.unread.stretches[len(w.unread.stretches)-1].Through > kept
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
		return passed || walk.running
	})
	w.unread, w.missing, w.reopened = keptUnread{}, nil, true
	w.reads.begin(bus.StreamLeader{})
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

func (w *keptWalks) recordUnread(lane keptLane, err error) error {
	if !errors.Is(err, bus.ErrUnreadableSubject) {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.unread.records == nil {
		w.unread.records = map[keptLane]bool{}
	}
	told, seen := w.unread.records[lane]
	w.unread.records[lane] = seen || len(w.unread.stretches) != 0
	switch {
	case told:
		return err
	case !w.unread.records[lane]:
		w.reopened = true
		return err
	}
	return reportedUnread(err)
}

func reportedUnread(err error) error {
	unread, ok := errors.AsType[*bus.UnreadableSubjectError](err)
	if _, awaitsWalk := errors.AsType[*bus.UnreadKeptError](err); ok && !awaitsWalk {
		unread.Report()
	}
	return err
}

func nextReadableKept(ctx context.Context, cfg listenerDeliveryHandlerConfig, leader bus.StreamLeader, next, end uint64) (bus.StoredMessage, error) {
	walks := &cfg.roleKeepDrains.walks
	for {
		next = walks.pastUnread(leader, next)
		stored, err := cfg.client.NextKeptOfAnyRole(bus.WithUnreadableUnreported(ctx), next)
		if !errors.Is(err, bus.ErrUnreadableSubject) {
			return stored, err
		}
		from := max(next, 1)
		if leader.Name == "" {
			return bus.StoredMessage{}, reportedUnread(err)
		}
		through, endErr := cfg.client.UnreadKeptThrough(ctx, from, end)
		if endErr != nil && !errors.Is(endErr, bus.ErrUnreadableSubject) {
			return bus.StoredMessage{}, endErr
		}
		if endErr != nil || through < from {
			return bus.StoredMessage{}, reportedUnread(err)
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
	listed := maps.Clone(walk.cursors)
	if listed == nil {
		listed = make(map[string][]uint64, len(walk.lanes))
	}
	for role, lanes := range walk.lanes {
		for keepFor, copies := range lanes {
			sequences := make([]uint64, len(copies))
			for i, listed := range copies {
				sequences[i] = listed.Sequence
			}
			listed[keptLane{role: role, keepFor: keepFor}.subject()] = sequences
		}
	}
	w.reads.lose(bus.KeptGap{From: max(walk.began, 1), Through: walk.through}, listed)
	for subject, sequences := range listed {
		for _, seq := range sequences {
			w.reads.add(subject, seq)
		}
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
	if w.reads.through = through; stored.Sequence != 0 {
		w.reads.add(stored.Subject, stored.Sequence)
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
	for subject := range count.Subjects {
		if lane, ok := keptLaneOf(subject); ok {
			if missing := r.lack(count, subject); missing != 0 {
				lack[lane] = missing
			}
		}
	}
	return lack
}

func (w *keptWalks) lostBefore(count bus.KeptCount, first, end uint64) (lost map[keptLane][]uint64, whole bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.reads.leader.Is(count.Leader) || w.reads.through < end || len(w.unread.stretches) != 0 && !w.unread.counted {
		return nil, false
	}
	if count.First > 1 {
		w.reads.leaveOut(bus.KeptGap{Through: count.First - 1})
	}
	if first > count.First {
		w.reads.lose(bus.KeptGap{From: count.First, Through: first - 1}, nil)
	}
	w.reads.loseFormer(func(seq uint64) bool {
		_, unread := w.unread.next(count.Leader, seq-1, seq)
		return unread
	})
	return maps.Clone(w.reads.lost), true
}

func (w *keptWalks) missingSince(count bus.KeptCount, lost, accounted, unsettled map[keptLane][]uint64) map[keptLane]uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.reads.leader.Is(count.Leader) {
		return nil
	}
	for lane, sequences := range accounted {
		for _, seq := range sequences {
			w.reads.add(lane.subject(), seq)
		}
	}
	w.reads.lost = unsettled
	missing, tell := map[keptLane]keptMissing{}, map[keptLane]uint64{}
	for lane, lack := range w.reads.lackOf(count) {
		former := w.missing[lane]
		told := min(max(former.told, w.unread.lack[lane]), lack)
		sinceBefore := lack - min(lack, uint64(len(lost[lane])-len(accounted[lane])))
		if twice := min(former.lack, sinceBefore); twice > told {
			tell[lane], told = twice-told, twice
		}
		missing[lane] = keptMissing{lack: lack, told: told}
	}
	w.missing = missing
	return tell
}

func firstReadableKept(ctx context.Context, cfg listenerDeliveryHandlerConfig, count bus.KeptCount, end uint64) (uint64, error) {
	if count.Removed == 0 {
		return count.First, nil
	}
	first, err := nextReadableKept(ctx, cfg, count.Leader, count.First, end)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return count.Last + 1, nil
	}
	return first.Sequence, err
}

func keptAccountedFor(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, seq uint64) (bool, error) {
	ctx = bus.WithUnreadableUnreported(ctx)
	switch _, err := cfg.client.StoredMessageAt(ctx, lane.subject(), seq); {
	case errors.Is(err, nats.ErrMsgNotFound):
		return false, nil
	case !errors.Is(err, bus.ErrUnreadableSubject):
		return err == nil, err
	}
	cursor, err := cfg.client.ReadKeptRoleCursorAt(ctx, lane.role, lane.cursorSubject())
	return err == nil && cursor.Cursor.Standing(seq) == bus.KeptDone, err
}

func reportMissingKept(ctx context.Context, cfg listenerDeliveryHandlerConfig, count bus.KeptCount, end uint64) {
	walks := &cfg.roleKeepDrains.walks
	first, err := firstReadableKept(ctx, cfg, count, end)
	if err != nil {
		return
	}
	lost, whole := walks.lostBefore(count, first, end)
	if !whole {
		return
	}
	accounted, unsettled := map[keptLane][]uint64{}, map[keptLane][]uint64{}
	for lane, sequences := range lost {
		for _, seq := range sequences {
			switch accountedFor, err := keptAccountedFor(ctx, cfg, lane, seq); {
			case err != nil:
				unsettled[lane] = append(unsettled[lane], seq)
			case accountedFor:
				accounted[lane] = append(accounted[lane], seq)
			}
		}
	}
	for lane, missing := range walks.missingSince(count, lost, accounted, unsettled) {
		cfg.client.CountUnreadKept(missing)
		cfg.logger.Error(keptMissingLine, lane.logged(
			slog.Uint64("missing", missing),
			slog.String("leader", count.Leader.Name))...)
	}
}

func (w *keptWalks) forgetFormer(leader bus.StreamLeader) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.unread.leader.Is(leader) {
		w.unread, w.missing = keptUnread{}, nil
		w.reads.begin(bus.StreamLeader{})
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

type keptLook struct {
	cfg      listenerDeliveryHandlerConfig
	lane     keptLane
	cursor   bus.KeptRoleCursor
	last     uint64
	searched bus.KeptSearch
	unread   bool
}

func (l *keptLook) next(ctx context.Context, after uint64) (bus.StoredMessage, error) {
	for _, gap := range l.cursor.Gaps {
		if gap.Through <= after {
			continue
		}
		if gap.Cursor != 0 {
			l.unread = true
			continue
		}
		gap.From = max(gap.From, after+1)
		stored, ended, err := nextKeptCopyInGap(ctx, l.cfg, l.lane, gap)
		if err != nil || stored.Sequence != 0 {
			return stored, err
		}
		l.unread = l.unread || !ended
	}
	for after = max(after, l.cursor.Kept); after < l.last; {
		stored, searched, err := nextKeptCopyOn(ctx, l.cfg, l.lane, after, l.searched)
		l.searched = searched
		ahead, blocked := errors.AsType[*keptUnreadAhead](err)
		if !blocked {
			return stored, err
		}
		after = ahead.stretch.Through
		l.unread = l.unread || ahead.awaited != nil || ahead.lack != 0
	}
	return bus.StoredMessage{}, nats.ErrMsgNotFound
}

func goPastUnreadCursor(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, head keptLaneHead, unread error) (keptLaneHead, error) {
	walks := &cfg.roleKeepDrains.walks
	view := walks.view(lane, 0)
	if len(view.unread.stretches) == 0 {
		walks.ask(&keptWalkAwaited{news: view.news, from: 1})
		return head, unread
	}
	block := view.unread.stretches[len(view.unread.stretches)-1]
	at := slices.IndexFunc(view.parts, func(part keptWalkPart) bool {
		return part.walk.leader.Is(view.unread.leader) && part.through > block.Through
	})
	if view.unread.unnumbered || at < 0 || slices.ContainsFunc(view.parts, func(part keptWalkPart) bool { return part.newestCursor > block.Through }) {
		return head, unread
	}
	if stands, err := view.parts[at].stands(ctx, cfg.client); !stands {
		return head, cmp.Or(err, unread)
	}
	cursor := &roleKeepLaneCursor{cfg: cfg, role: lane.role, subject: lane.cursorSubject()}
	for gap := (bus.KeptGap{Through: block.Through, Cursor: block.Through}); ; {
		opened, err := cfg.client.AnswersKeptSearch(ctx, block.From)
		if err != nil {
			return head, err
		}
		if opened {
			walks.forgetUnread(view.unread.leader)
			walks.sweepAgain()
			return readKeptLaneHead(ctx, cfg.client, lane)
		}
		err = cursor.note(ctx, bus.KeptRoleCursor{Kept: gap.Through, Gaps: []bus.KeptGap{gap}}, func() {
			cfg.client.CountUnreadKept(1)
			cfg.logger.Error(keptCursorGapLine, lane.logged(
				slog.Uint64("through_sequence", gap.Through),
				slog.String("leader", view.unread.leader.Name))...)
		})
		if err == nil {
			return readKeptLaneHead(ctx, cfg.client, lane)
		}
		if errors.Is(err, bus.ErrUnreadableSubject) {
			walks.namesNoCursor()
			return head, unread
		}
		named := bus.NamedLastSequence(err)
		holding, noted := view.unread.next(view.unread.leader, named-min(named, 1), named)
		if named == 0 || !noted || cursor.seq != 0 {
			return head, err
		}
		block, cursor.seq, gap = holding, named, bus.KeptGap{Through: holding.Through, Cursor: named}
	}
}

func (l keptLane) logged(attrs ...slog.Attr) []slog.Attr {
	attrs = append([]slog.Attr{slog.String("role", l.role)}, attrs...)
	if l.keepFor != 0 {
		attrs = append(attrs, slog.String("keep_for", l.keepFor.String()))
	}
	return attrs
}

func (w *keptWalks) formerCursor(leader bus.StreamLeader, count bus.KeptCount, subject string, gap bus.KeptGap, newest uint64) (at uint64, known bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.reads.leader.Is(leader) || !count.Leader.Is(leader) || w.reads.through < newest || w.reads.lack(count, subject) != 0 {
		return 0, false
	}
	read := w.reads.subjects[subject]
	if behind, _ := slices.BinarySearch(read, gap.Cursor+1); behind != 0 {
		at = read[behind-1]
	}
	_, broken := w.unread.next(leader, max(at, count.First)-1, gap.Cursor)
	return at, !broken
}

func readFormerCursor(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, gap bus.KeptGap, newest uint64) (former bus.KeptRoleCursor, read, gone bool, err error) {
	at := func(seq uint64) (bus.StoredMessage, error) {
		stored, err := cfg.client.StoredMessageAt(bus.WithUnreadableUnreported(ctx), lane.cursorSubject(), seq)
		if err == nil && stored.Subject != lane.cursorSubject() {
			err = nats.ErrMsgNotFound
		}
		return stored, err
	}
	stored, err := at(gap.Cursor)
	if errors.Is(err, nats.ErrMsgNotFound) {
		count, countErr := cfg.client.CountKept(ctx)
		switch {
		case countErr != nil:
			return former, false, false, countErr
		case count.First > gap.Cursor:
			return bus.KeptRoleCursor{Kept: gap.Cursor}, true, true, nil
		}
		seq, known := cfg.roleKeepDrains.walks.formerCursor(count.Leader, count, lane.cursorSubject(), gap, newest)
		switch {
		case !known:
			return former, false, false, nil
		case seq < count.First:
			return bus.KeptRoleCursor{Kept: count.First - 1}, true, true, nil
		}
		stored, err = at(seq)
	}
	switch {
	case errors.Is(err, bus.ErrUnreadableSubject), errors.Is(err, nats.ErrMsgNotFound):
		return former, false, false, nil
	case err != nil:
		return former, false, false, err
	}
	read = json.Unmarshal(stored.Data, &former) == nil
	return former, read, false, nil
}

func (r *keptLaneReader) resolve(ctx context.Context, gap bus.KeptGap) (bool, error) {
	former, read, gone, err := readFormerCursor(ctx, r.cfg, r.lane, gap, r.cursor.seq)
	if err != nil || !read {
		return false, err
	}
	gaps := slices.Clone(former.Gaps)
	if former.Kept < gap.Through {
		gaps = append(gaps, bus.KeptGap{From: former.Kept + 1, Through: gap.Through})
	}
	r.cursor.open = append(r.cursor.open, openClaims(former)...)
	if err := r.cursor.resolve(ctx, gap, gaps); err != nil {
		return false, err
	}
	if gone {
		r.cfg.logger.Error(keptCursorGoneLine, r.lane.logged(slog.Uint64("through_sequence", gap.Through))...)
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
		if err != nil {
			return stored, kept, err
		}
		if stored.Sequence != 0 {
			return stored, stored.Sequence - 1, nil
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
		case !newestKeptUnread(err, r.lane):
			return stored, kept, reportedUnread(err)
		case len(r.cursor.cursor.Gaps) != 0:
			return bus.StoredMessage{}, kept, nats.ErrMsgNotFound
		default:
			return stored, kept, err
		}
		if ahead.stretch.Through < r.named {
			r.passed = ahead.stretch.Through
			continue
		}
		if nothing, err := r.endsBefore(ctx, after); err != nil || nothing {
			return bus.StoredMessage{}, kept, cmp.Or[error](err, nats.ErrMsgNotFound)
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
	last, err := r.cfg.client.LastStoredMessage(bus.WithUnreadableUnreported(ctx), r.lane.subject())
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
	opened, err := r.cfg.client.AnswersKeptSearch(ctx, stretch.From)
	switch {
	case err != nil:
		return kept, err
	case opened:
		walks := &r.cfg.roleKeepDrains.walks
		walks.forgetUnread(ahead.leader)
		walks.sweepAgain()
		return kept, nil
	case len(r.cursor.openGaps()) >= keptGapsMax:
		r.cfg.client.CountUnreadKept(1)
		return kept, fmt.Errorf("the lane's cursor names %d gaps already: %w", keptGapsMax, ahead)
	}
	err = r.cursor.note(ctx, bus.KeptRoleCursor{Kept: stretch.Through, Gaps: []bus.KeptGap{stretch}}, func() {
		r.cfg.client.CountUnreadKept(1)
		r.cfg.logger.Error(keptGapLine, r.lane.logged(
			slog.Uint64("from_sequence", stretch.From),
			slog.Uint64("through_sequence", stretch.Through),
			slog.String("leader", ahead.leader.Name))...)
	})
	if err != nil {
		return kept, err
	}
	return stretch.Through, nil
}
