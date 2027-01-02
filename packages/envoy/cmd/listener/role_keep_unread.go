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
	"time"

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
	keptGapsFullLine = "listener kept role drain stops before a part of the stream that this server cannot read: the role's record names as many such parts already as it can. " +
		"The role's later messages wait until another server leads the stream or this one can read one of the parts again. " +
		"Restart no server of the hub before somebody has looked. A person decides what is done"
	keptHubPage  = "follow the hub page, section \"A storage error, or a server that lacks messages\""
	keptPartLine = "listener goes past a part of the stream whose kept messages this server cannot read. " +
		"While it cannot, a single damaged message of a role can go untold. " +
		"That ends once another server leads the stream or this one gets a new disk: " + keptHubPage
	keptMissingLine = "listener kept role sweep misses kept messages of this role: the server that leads the stream counts them and cannot read them. " +
		"They can stay undelivered. Another server of the hub may still have them whole, and a restart can delete that copy: " +
		"restart no server of the hub before somebody has looked, and " + keptHubPage
	keptUncountedLine = "listener kept role sweep has no count of the stream's kept messages, for the reason in this line's error. " +
		"Until a later sweep has one, no missing message is told of. " +
		"Where a part of the stream cannot be read, each role whose record stops before the part's end gets nothing from behind it, until another server leads that can read it"
)

type keptMissing struct{ lack, told uint64 }

type keptUnderLeader struct {
	leader   bus.StreamLeader
	through  uint64
	subjects map[string][]uint64
	missing  map[keptLane]keptMissing

	stretches  []bus.KeptGap
	noted      int
	closed     uint64
	closedKept uint64
	counted    bool
	countRests bool
	countPause time.Duration
	lack       map[keptLane]uint64
	unnumbered bool
	records    map[keptLane]bool
	full       map[keptLane]bool
}

func (k *keptUnderLeader) next(leader bus.StreamLeader, after, before uint64) (bus.KeptGap, bool) {
	if !k.leader.Is(leader) {
		return bus.KeptGap{}, false
	}
	for _, stretch := range k.stretches {
		if stretch.Through > after && stretch.From <= before {
			stretch.From = max(stretch.From, after+1)
			return stretch, true
		}
	}
	return bus.KeptGap{}, false
}

func (k *keptUnderLeader) add(subject string, seq uint64) {
	read := k.subjects[subject]
	if at, found := slices.BinarySearch(read, seq); !found {
		k.subjects[subject] = slices.Insert(read, at, seq)
	}
}

func (k *keptUnderLeader) lackOn(count bus.KeptCount, subject string) uint64 {
	read := k.subjects[subject]
	first, _ := slices.BinarySearch(read, count.First)
	after, _ := slices.BinarySearch(read, count.Last+1)
	return count.Subjects[subject] - min(count.Subjects[subject], uint64(after-first))
}

func (k *keptUnderLeader) lackOf(count bus.KeptCount) map[keptLane]uint64 {
	lack := map[keptLane]uint64{}
	for subject := range count.Subjects {
		if lane, ok := keptLaneOf(subject); ok {
			if missing := k.lackOn(count, subject); missing != 0 {
				lack[lane] = missing
			}
		}
	}
	return lack
}

type keptOwedCopy struct {
	lane     keptLane
	sequence uint64
}

type keptOnStream struct {
	stream string
	former map[keptLane][]uint64
	owed   map[keptOwedCopy]bool
}

func (k *keptOnStream) readBefore(lane keptLane, seq uint64) {
	if k.former == nil {
		k.former = map[keptLane][]uint64{}
	}
	k.former[lane] = append(k.former[lane], seq)
}

func (w *keptWalks) leadLocked(leader bus.StreamLeader) {
	if !w.led.leader.Is(leader) {
		w.beginLocked(leader)
	}
}

func (w *keptWalks) beginLocked(leader bus.StreamLeader) {
	w.reopened = w.reopened || w.led.leader.Name != ""
	w.loseLocked(bus.KeptGap{Through: math.MaxUint64}, nil)
	if leader.Name != "" {
		if leader.Stream == "" || w.known.stream != "" && w.known.stream != leader.Stream {
			w.known = keptOnStream{}
		}
		w.known.stream = leader.Stream
	}
	w.walks = slices.DeleteFunc(w.walks, func(walk *keptCopyWalk) bool { return !walk.leader.Is(leader) })
	w.led = keptUnderLeader{leader: leader, subjects: map[string][]uint64{}}
}

func (w *keptWalks) loseLocked(where bus.KeptGap, listed map[string][]uint64) {
	for subject, read := range w.led.subjects {
		lane, isLane := keptLaneOf(subject)
		w.led.subjects[subject] = slices.DeleteFunc(read, func(seq uint64) bool {
			if !where.Holds(seq) {
				return false
			}
			if _, again := slices.BinarySearch(listed[subject], seq); again {
				return false
			}
			if isLane {
				w.known.readBefore(lane, seq)
			}
			return true
		})
	}
}

func (w *keptWalks) leaveOutLocked(gone bus.KeptGap) (left uint64) {
	for subject, read := range w.led.subjects {
		kept := slices.DeleteFunc(read, gone.Holds)
		left += uint64(len(read) - len(kept))
		if w.led.subjects[subject] = kept; len(kept) == 0 {
			delete(w.led.subjects, subject)
		}
	}
	for lane, former := range w.known.former {
		if w.known.former[lane] = slices.DeleteFunc(former, gone.Holds); len(w.known.former[lane]) == 0 {
			delete(w.known.former, lane)
		}
	}
	maps.DeleteFunc(w.known.owed, func(owed keptOwedCopy, _ bool) bool { return gone.Holds(owed.sequence) })
	return left
}

func (w *keptWalks) waits(lane keptLane, walked []walkedKeptCopy, cursor bus.KeptRoleCursor) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.known.owed == nil {
		w.known.owed = map[keptOwedCopy]bool{}
	}
	for _, listed := range walked {
		if at := (keptOwedCopy{lane: lane, sequence: listed.Sequence}); cursor.Standing(listed.Sequence) == bus.KeptOwed {
			w.known.owed[at] = true
		} else {
			delete(w.known.owed, at)
		}
	}
}

func (w *keptWalks) owes(lane keptLane, seq uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.known.owed[keptOwedCopy{lane: lane, sequence: seq}]
}

func (w *keptWalks) handed(lane keptLane, seq uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.known.owed, keptOwedCopy{lane: lane, sequence: seq})
	if w.term != nil {
		w.known.readBefore(lane, seq)
	}
}

func (w *keptWalks) noteUnread(leader bus.StreamLeader, stretch bus.KeptGap) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.leadLocked(leader)
	stretches := slices.DeleteFunc(slices.Clone(w.led.stretches), func(noted bus.KeptGap) bool {
		if noted.From > stretch.Through+1 || noted.Through+1 < stretch.From {
			return false
		}
		stretch.From, stretch.Through = min(stretch.From, noted.From), max(stretch.Through, noted.Through)
		return true
	})
	stretches = append(stretches, stretch)
	slices.SortFunc(stretches, func(a, b bus.KeptGap) int { return cmp.Compare(a.From, b.From) })
	w.notes++
	w.led.stretches, w.led.noted, w.led.counted, w.led.lack = stretches, w.notes, false, nil
	w.loseLocked(stretch, nil)
}

func (w *keptWalks) goesPastCursors() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.led.unnumbered && len(w.led.stretches) != 0
}

func (w *keptWalks) lanesThatLack() []keptLane {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Collect(maps.Keys(w.led.lack))
}

func (w *keptWalks) lacksPast(lane keptLane, kept uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.led.lack[lane] != 0 && w.led.stretches[len(w.led.stretches)-1].Through > kept
}

func (w *keptWalks) namesNoCursor() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.led.unnumbered = true
}

func (w *keptWalks) pastUnread(leader bus.StreamLeader, next uint64) uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if stretch, noted := w.led.next(leader, max(next, 1)-1, max(next, 1)); noted {
		return stretch.Through + 1
	}
	return next
}

func (w *keptWalks) forgetUnread(leader bus.StreamLeader) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.led.leader.Is(leader) || len(w.led.stretches) == 0 {
		return
	}
	w.walks = slices.DeleteFunc(w.walks, func(walk *keptCopyWalk) bool {
		_, passed := w.led.next(walk.leader, max(walk.from, 1)-1, walk.through)
		return passed || walk.running
	})
	w.beginLocked(leader)
	w.tellLocked()
}

func (w *keptWalks) openedAgain(ctx context.Context, client *bus.Client, leader bus.StreamLeader) bool {
	w.mu.Lock()
	led := w.led
	w.mu.Unlock()
	if led.leader.Is(leader) {
		for _, stretch := range led.stretches {
			if answers, err := client.AnswersKeptSearch(ctx, stretch.From); err == nil && answers {
				w.forgetUnread(leader)
				break
			}
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reopened
}

func (w *keptWalks) keepReopened() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reopened = true
}

func (w *keptWalks) walkAnew(walk *keptCopyWalk, awaited *keptWalkAwaited) {
	w.mu.Lock()
	w.walks = slices.DeleteFunc(w.walks, func(held *keptCopyWalk) bool { return held == walk })
	w.mu.Unlock()
	w.ask(awaited)
}

func (w *keptWalks) recordUnread(lane keptLane, err error) error {
	if errors.Is(err, bus.ErrUnreadableSubject) && w.tellsOfRecord(lane) {
		return reportedUnread(err)
	}
	return err
}

func (w *keptWalks) tellsOfRecord(lane keptLane) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.led.records == nil {
		w.led.records = map[keptLane]bool{}
	}
	told, seen := w.led.records[lane]
	w.led.records[lane] = seen || len(w.led.stretches) != 0
	if !w.led.records[lane] {
		w.reopened = true
	}
	return !told && w.led.records[lane]
}

func (w *keptWalks) stopsHere(lane keptLane) (first bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.led.full == nil {
		w.led.full = map[keptLane]bool{}
	}
	first = !w.led.full[lane]
	w.led.full[lane] = true
	return first
}

func reportedUnread(err error) error {
	unread, ok := errors.AsType[*bus.UnreadableSubjectError](err)
	if _, awaitsWalk := errors.AsType[*bus.UnreadKeptError](err); ok && !awaitsWalk {
		unread.Report()
	}
	return err
}

func keptWalkEnd(ctx context.Context, cfg listenerDeliveryHandlerConfig) (bus.KeptPosition, bus.StreamLeader, error) {
	ctx = bus.WithUnreadableUnreported(ctx)
	end, leader, unread := cfg.client.NewestKeptPosition(ctx)
	if !errors.Is(unread, bus.ErrUnreadableSubject) {
		return end, leader, unread
	}
	count, err := cfg.client.CountKept(ctx)
	if err != nil {
		return bus.KeptPosition{}, bus.StreamLeader{}, err
	}
	if count.Leader.Name == "" {
		return bus.KeptPosition{}, bus.StreamLeader{}, reportedUnread(unread)
	}
	walks, ends := &cfg.roleKeepDrains.walks, []uint64{count.Last}
	if closed := walks.closedBefore(count); closed != 0 {
		behind, err := cfg.client.NextKeptOfAnyRole(ctx, closed+1)
		switch {
		case err == nil:
			ends = append(ends, behind.Sequence)
		case errors.Is(err, nats.ErrMsgNotFound), errors.Is(err, bus.ErrUnreadableSubject):
			ends = []uint64{closed, count.Last}
		default:
			return bus.KeptPosition{}, bus.StreamLeader{}, err
		}
	}
	for _, at := range ends {
		stored, err := cfg.client.StoredMessageAt(ctx, bus.KeptFilter(), at)
		switch {
		case err == nil:
			walks.closed(count, at)
			return bus.KeptPosition{Sequence: at, Stored: stored.Time}, count.Leader, nil
		case !errors.Is(err, nats.ErrMsgNotFound) && !errors.Is(err, bus.ErrUnreadableSubject):
			return bus.KeptPosition{}, bus.StreamLeader{}, err
		}
	}
	return bus.KeptPosition{}, bus.StreamLeader{}, reportedUnread(unread)
}

func keptCounted(count bus.KeptCount) (kept uint64) {
	for _, on := range count.Subjects {
		kept += on
	}
	return kept
}

func (w *keptWalks) closedBefore(count bus.KeptCount) uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.led.leader.Is(count.Leader) || keptCounted(count) > w.led.closedKept {
		return 0
	}
	return w.led.closed
}

func (w *keptWalks) closed(count bus.KeptCount, at uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.leadLocked(count.Leader)
	w.led.closed, w.led.closedKept = at, keptCounted(count)
}

func (w *keptWalks) closedAt(leader bus.StreamLeader) uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.led.leader.Is(leader) {
		return 0
	}
	return w.led.closed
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
		if closed := walks.closedAt(leader); errors.Is(endErr, bus.ErrUnreadableSubject) && closed != 0 {
			if from > closed {
				return bus.StoredMessage{}, nats.ErrMsgNotFound
			}
			through, endErr = closed, nil
		}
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
		cfg.logger.LogEvent(slog.LevelWarn, keptPartLine,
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
	if max(walk.began, 1) > w.led.through+1 {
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
	w.loseLocked(bus.KeptGap{From: max(walk.began, 1), Through: walk.through}, listed)
	for subject, sequences := range listed {
		for _, seq := range sequences {
			w.led.add(subject, seq)
		}
	}
	w.led.through = max(w.led.through, walk.through)
}

var errKeptCountVoid = errors.New("the listener came to another part of the stream that this server cannot read")

func (w *keptWalks) countDue() (keptUnderLeader, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.led, len(w.led.stretches) != 0 && !w.led.counted && !w.led.countRests
}

func (w *keptWalks) countLater(ctx context.Context, clk clock.Clock, leader bus.StreamLeader) {
	w.mu.Lock()
	if !w.led.leader.Is(leader) {
		w.mu.Unlock()
		return
	}
	w.led.countPause, w.led.countRests = roleKeepDrainBackoff(w.led.countPause), true
	pause := w.led.countPause
	w.mu.Unlock()
	go func() {
		slept := clk.Sleep(ctx, pause)
		w.mu.Lock()
		if w.led.leader.Is(leader) {
			w.led.countRests = false
		}
		w.mu.Unlock()
		if slept == nil {
			w.wake()
		}
	}()
}

func (w *keptWalks) countsLocked(counting keptUnderLeader) error {
	switch {
	case !w.led.leader.Is(counting.leader):
		return errKeptWalkLeaderChanged
	case w.led.noted != counting.noted:
		return errKeptCountVoid
	}
	return nil
}

func (w *keptWalks) readsFrom(counting keptUnderLeader) (uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.led.through + 1, w.countsLocked(counting)
}

func (w *keptWalks) readUp(leader bus.StreamLeader, from, through uint64, stored bus.StoredMessage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.led.leader.Is(leader) || w.led.through+1 != from {
		return
	}
	if w.led.through = through; stored.Sequence != 0 {
		w.led.add(stored.Subject, stored.Sequence)
	}
}

func (w *keptWalks) leftBefore(leader bus.StreamLeader, first, counted uint64) (countAgain bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.led.leader.Is(leader) {
		return false
	}
	if counted > 1 {
		w.leaveOutLocked(bus.KeptGap{Through: counted - 1})
	}
	return first > counted && w.leaveOutLocked(bus.KeptGap{Through: first - 1}) != 0
}

func (w *keptWalks) lackNow(counting keptUnderLeader, count bus.KeptCount) (lack map[keptLane]uint64, elsewhere map[keptLane][]uint64, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	elsewhere = map[keptLane][]uint64{}
	for owed := range w.known.owed {
		_, noted := w.led.next(counting.leader, owed.sequence-1, owed.sequence)
		_, read := slices.BinarySearch(w.led.subjects[owed.lane.subject()], owed.sequence)
		if !noted && !read && owed.sequence <= w.led.through {
			elsewhere[owed.lane] = append(elsewhere[owed.lane], owed.sequence)
		}
	}
	return w.led.lackOf(count), elsewhere, w.countsLocked(counting)
}

func (w *keptWalks) counts(counting keptUnderLeader, lack map[keptLane]uint64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.countsLocked(counting); err != nil {
		return err
	}
	w.led.lack, w.led.counted, w.led.countPause = lack, true, 0
	w.tellLocked()
	return nil
}

func (w *keptWalks) notReturned(count bus.KeptCount, first, end uint64) (lost map[keptLane][]uint64, whole bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.led.leader.Is(count.Leader) || w.led.through < end || len(w.led.stretches) != 0 && !w.led.counted {
		return nil, false
	}
	if count.First > 1 {
		w.leaveOutLocked(bus.KeptGap{Through: count.First - 1})
	}
	if first > count.First {
		w.loseLocked(bus.KeptGap{From: count.First, Through: first - 1}, nil)
	}
	lost = map[keptLane][]uint64{}
	for lane, former := range w.known.former {
		read := w.led.subjects[lane.subject()]
		w.known.former[lane] = slices.DeleteFunc(former, func(seq uint64) bool {
			if _, noted := w.led.next(count.Leader, seq-1, seq); noted || seq > w.led.through {
				return false
			}
			_, again := slices.BinarySearch(read, seq)
			if !again && !slices.Contains(lost[lane], seq) {
				lost[lane] = append(lost[lane], seq)
			}
			return again
		})
	}
	return lost, true
}

func (w *keptWalks) missingSince(count bus.KeptCount, lost, accounted, unsettled map[keptLane][]uint64) (tell map[keptLane]uint64, lookAgain bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.led.leader.Is(count.Leader) {
		return nil, false
	}
	for lane, sequences := range lost {
		w.known.former[lane] = slices.DeleteFunc(w.known.former[lane], func(seq uint64) bool {
			return slices.Contains(sequences, seq) && !slices.Contains(unsettled[lane], seq)
		})
		for _, seq := range accounted[lane] {
			w.led.add(lane.subject(), seq)
		}
	}
	missing, tell, firstMiss := map[keptLane]keptMissing{}, map[keptLane]uint64{}, false
	for lane, lack := range w.led.lackOf(count) {
		former := w.led.missing[lane]
		told := min(max(former.told, w.led.lack[lane]), lack)
		sinceBefore := lack - min(lack, uint64(len(lost[lane])-len(accounted[lane])))
		if twice := min(former.lack, sinceBefore); twice > told {
			tell[lane], told = twice-told, twice
		}
		firstMiss = firstMiss || lack > told
		missing[lane] = keptMissing{lack: lack, told: told}
	}
	w.led.missing = missing
	lookAgain = firstMiss && !w.lookedAgain
	w.lookedAgain = w.lookedAgain || lookAgain
	return tell, lookAgain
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
	if cfg.roleKeepDrains.walks.owes(lane, seq) {
		return false, nil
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
	lost, whole := walks.notReturned(count, first, end)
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
	tell, lookAgain := walks.missingSince(count, lost, accounted, unsettled)
	for lane, missing := range tell {
		cfg.client.CountUnreadKept(missing)
		cfg.logger.Error(keptMissingLine, lane.logged(
			slog.Uint64("missing", missing),
			slog.String("leader", count.Leader.Name))...)
	}
	if lookAgain {
		walks.sweepAgain()
	}
}

func (w *keptWalks) forgetFormer(leader bus.StreamLeader) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.led.leader.Is(leader) {
		w.beginLocked(bus.StreamLeader{})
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
				walks.countLater(ctx, cfg.clk(), counting.leader)
			}
			return counted
		}
	}
}

func leaveOutWhatLiesElsewhere(ctx context.Context, client *bus.Client, lack map[keptLane]uint64, elsewhere map[keptLane][]uint64, part uint64) error {
	ctx = bus.WithUnreadableUnreported(ctx)
	for lane := range lack {
		for _, seq := range elsewhere[lane] {
			_, err := client.StoredMessageAt(ctx, lane.subject(), seq)
			switch {
			case errors.Is(err, bus.ErrUnreadableSubject):
				lack[lane] -= min(lack[lane], 1)
			case err != nil && !errors.Is(err, nats.ErrMsgNotFound):
				return fmt.Errorf("read role %s's kept message at %d: %w", lane.role, seq, err)
			}
		}
		last, err := client.LastStoredMessage(ctx, lane.subject())
		switch {
		case lack[lane] == 0 || err == nil && last.Sequence < part:
			delete(lack, lane)
		case err != nil && !errors.Is(err, bus.ErrUnreadableSubject) && !errors.Is(err, nats.ErrMsgNotFound):
			return fmt.Errorf("read the newest kept message of role %s: %w", lane.role, err)
		}
	}
	return nil
}

func countUnreadKeptOnce(ctx context.Context, cfg listenerDeliveryHandlerConfig, counting keptUnderLeader) error {
	walks := &cfg.roleKeepDrains.walks
	end, leader, err := keptWalkEnd(ctx, cfg)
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
		if walks.leftBefore(counting.leader, first.Sequence, count.First) {
			continue
		}
		lack, elsewhere, err := walks.lackNow(counting, count)
		if err == nil {
			err = leaveOutWhatLiesElsewhere(ctx, cfg.client, lack, elsewhere, counting.stretches[0].From)
		}
		if err == nil {
			err = walks.counts(counting, lack)
		}
		return err
	}
}

func readKeptUpTo(ctx context.Context, cfg listenerDeliveryHandlerConfig, counting keptUnderLeader, until, end uint64) error {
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
	stretch, noted := v.led.next(part.walk.leader, after, before)
	if !noted {
		return nil
	}
	ahead := &keptUnreadAhead{stretch: stretch, leader: part.walk.leader, lack: v.led.lack[lane]}
	if !v.led.counted {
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
	walks := &cfg.roleKeepDrains.walks
	owned := bus.WithUnreadableUnreported(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, lane.role))
	view := walks.view(lane, gap.From-1)
	slices.SortStableFunc(view.parts, byBegan)
	next, walking, unread := gap.From, false, false
parts:
	for _, part := range view.parts {
		if part.began > next {
			break
		}
		walking = walking || part.running
		read := min(part.through, gap.Through)
		stretch, noted := view.led.next(part.walk.leader, next-1, gap.Through)
		if noted {
			read = min(read, stretch.From-1)
		}
		for _, listed := range part.copies {
			if listed.Sequence > read {
				break
			}
			stored, stands, err := cfg.client.KeptMessageAt(owned, listed.KeptPosition)
			if errors.Is(err, bus.ErrUnreadableSubject) {
				walks.walkAnew(part.walk, &keptWalkAwaited{news: view.news, from: gap.From, whole: true})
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
		if !noted && read < next {
			continue
		}
		if stands, _ := part.stands(ctx, cfg.client); !stands {
			continue
		}
		unread = unread || noted
		if next = max(next, read+1); next > gap.Through {
			return bus.StoredMessage{}, true, nil
		}
	}
	if unread {
		return bus.StoredMessage{}, false, nil
	}
	first, err := cfg.client.FirstStoredSequence(ctx)
	if ended = err == nil && first > gap.Through; !ended && !walking {
		walks.ask(&keptWalkAwaited{news: view.news, from: next, whole: true})
	}
	return bus.StoredMessage{}, ended, nil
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
		next, searched, err := nextKeptCopy(ctx, l.cfg, l.lane, after, l.searched)
		l.searched = searched
		if gap, skipped := errors.AsType[*keptGap](err); skipped {
			if gap.to <= after {
				return bus.StoredMessage{}, fmt.Errorf("read role %s's kept lane after %d: %w", l.lane.role, after, gap)
			}
			after = gap.to
			continue
		}
		ahead, blocked := errors.AsType[*keptUnreadAhead](err)
		if !blocked {
			return next.stored, err
		}
		after = ahead.stretch.Through
		l.unread = l.unread || ahead.awaited != nil || ahead.lack != 0
	}
	return bus.StoredMessage{}, nats.ErrMsgNotFound
}

func goPastUnreadCursor(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, head keptLaneHead, unread error) (keptLaneHead, error) {
	walks := &cfg.roleKeepDrains.walks
	view := walks.view(lane, 0)
	if len(view.led.stretches) == 0 {
		walks.ask(&keptWalkAwaited{news: view.news, from: 1, whole: true})
		return head, unread
	}
	block := view.led.stretches[len(view.led.stretches)-1]
	if view.led.unnumbered {
		return head, unread
	}
	end, leader, err := keptWalkEnd(ctx, cfg)
	if err != nil || !leader.Is(view.led.leader) {
		return head, cmp.Or(err, unread)
	}
	var listed uint64
	for _, part := range view.parts {
		listed = max(listed, part.newestCursor)
	}
	var newer bool
	if listed > block.Through {
		var stored bus.StoredMessage
		if stored, err = nextReadableKept(ctx, cfg, leader, listed, end.Sequence); errors.Is(err, nats.ErrMsgNotFound) {
			err = nil
		}
		newer = stored.Subject == lane.cursorSubject()
	} else {
		newer, err = recordLiesBehind(ctx, cfg, lane, view, block.Through, end)
	}
	switch {
	case err != nil:
		return head, err
	case newer:
		return readKeptLaneHead(ctx, cfg.client, lane)
	case walks.view(lane, 0).led.noted != view.led.noted:
		walks.wake()
		return goPastUnreadCursor(ctx, cfg, lane, head, unread)
	case listed > block.Through:
		return head, unread
	}
	cursor := &roleKeepLaneCursor{cfg: cfg, role: lane.role, subject: lane.cursorSubject()}
	for gap := (bus.KeptGap{Through: block.Through, Cursor: block.Through}); ; {
		opened, err := cfg.client.AnswersKeptSearch(ctx, block.From)
		if err != nil {
			return head, err
		}
		if opened {
			walks.forgetUnread(leader)
			walks.sweepAgain()
			return readKeptLaneHead(ctx, cfg.client, lane)
		}
		err = cursor.note(ctx, bus.KeptRoleCursor{Kept: gap.Through, Gaps: []bus.KeptGap{gap}}, func() {
			cfg.client.CountUnreadKept(1)
			cfg.logger.Error(keptCursorGapLine, lane.logged(
				slog.Uint64("through_sequence", gap.Through),
				slog.String("leader", leader.Name))...)
		})
		if err == nil {
			return readKeptLaneHead(ctx, cfg.client, lane)
		}
		if errors.Is(err, bus.ErrUnreadableSubject) {
			walks.namesNoCursor()
			return head, unread
		}
		named := bus.NamedLastSequence(err)
		holding, noted := view.led.next(leader, named-min(named, 1), named)
		switch {
		case named == 0 || cursor.seq != 0:
			return head, err
		case !noted && named <= end.Sequence:
			return head, unread
		case !noted:
			return head, err
		}
		block, cursor.seq, gap = holding, named, bus.KeptGap{Through: holding.Through, Cursor: named}
	}
}

func byBegan(a, b keptWalkPart) int { return cmp.Compare(a.began, b.began) }

func recordLiesBehind(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, view keptWalkView, part uint64, end bus.KeptPosition) (bool, error) {
	next, leader := part+1, view.led.leader
	slices.SortStableFunc(view.parts, byBegan)
	for _, walked := range view.parts {
		if !walked.walk.leader.Is(leader) || walked.began > next || !walked.running && walked.through < next {
			continue
		}
		if walked.running {
			return false, &keptWalkAwaited{news: view.news, from: next, whole: true}
		}
		if walked.walk.endStands(ctx, cfg.client) {
			next = walked.through + 1
		}
	}
	unwalked := &keptWalkAwaited{news: view.news, from: next, whole: true}
	for range keptSearchMessages {
		if next > end.Sequence {
			return false, nil
		}
		stored, err := nextReadableKept(ctx, cfg, leader, next, end.Sequence)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return false, nil
		}
		if err != nil || stored.Subject == lane.cursorSubject() {
			return err == nil, err
		}
		next = stored.Sequence + 1
	}
	return false, unwalked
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
	if !w.led.leader.Is(leader) || !count.Leader.Is(leader) || w.led.through < newest || w.led.lackOn(count, subject) != 0 {
		return 0, false
	}
	read := w.led.subjects[subject]
	if behind, _ := slices.BinarySearch(read, gap.Cursor+1); behind != 0 {
		at = read[behind-1]
	}
	_, broken := w.led.next(leader, max(at, count.First)-1, gap.Cursor)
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

func (r *keptLaneReader) next(ctx context.Context, kept uint64) (keptNext, uint64, error) {
	if r.atEnd && kept > r.head.cursor.Kept {
		r.atEnd = false
	}
	if r.atEnd {
		next, position, err := r.nextAtEnd(ctx, kept)
		if len(r.gaps) == 0 || !errors.Is(err, nats.ErrMsgNotFound) {
			return next, position, err
		}
		r.atEnd, kept = false, position
	}
	for len(r.gaps) != 0 {
		gap := r.gaps[0]
		if gap.Cursor != 0 {
			resolved, err := r.resolve(ctx, gap)
			if err != nil {
				return keptNext{}, kept, err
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
			return keptNext{stored: stored}, kept, err
		}
		if stored.Sequence != 0 {
			return keptNext{stored: stored}, stored.Sequence - 1, nil
		}
		if ended {
			r.cursor.ended = append(r.cursor.ended, gap.Through)
		}
		r.gaps, r.cursor.within, kept = r.gaps[1:], 0, r.cursor.cursor.Kept
	}
	next, kept, err := r.nextAtEnd(ctx, kept)
	if errors.Is(err, nats.ErrMsgNotFound) {
		if ended := r.cursor.leaveEndedGaps(ctx); ended != nil {
			err = ended
		}
	}
	return next, kept, err
}

// nextAtEnd reads the lane past kept, past the cursor's gaps, with the sweep's index first
// (drainNextKeptCopy), which reads the lane the way a claim does (nextKeptCopyOn) where the index
// names nothing. A stretch the reader passed with no write, one below the copy a claim names or one
// the count shows holds no copy of the lane, counts in the evidence of the copy or gap it answers
// (keptNext.cover, keptGap.cover), so the cursor moves past it with no given-up notice, as it does
// on main. Where the lane's head shows no copy left and no unread newest copy, it reads only when
// the sweep's index names a copy or an open stretch past kept (keptIndexView.holdsPast), as
// keptLaneHandover.pass does before it walks the lane: those copies left the stream unended, and
// drainNextKeptCopy gives each up in a notice once the stream shows it left (readNamedKeptCopy).
// Else it answers nats.ErrMsgNotFound with no read. A copy the index names that the server cannot
// read, which readNamedKeptCopy passes over (a keptGap with no reason), moves the cursor only with
// what comes after it: the reader reads on past it, and the next copy's evidence covers it, so a
// copy that waits, a read that fails or a lane with nothing more keeps the cursor before it, as on
// main, where the server passes over the damaged copy in the drain's read from the cursor. A gap
// that the read past it answers comes after the gap of the copy passed over. Where the read finds
// nothing and the lane's head shows a copy past where it read from, it reads the lane from there, as
// main's drain does (drainLaneReadFrom), and takes the copy that read finds.
func (r *keptLaneReader) nextAtEnd(ctx context.Context, kept uint64) (keptNext, uint64, error) {
	if !r.head.left && !r.head.newestUnread && !r.cfg.keptIndex.view(r.lane).holdsPast(kept, r.head.last == 0) {
		return keptNext{}, kept, nats.ErrMsgNotFound
	}
	var over *keptGap
	for {
		after := max(kept, r.passed)
		next, searched, err := drainNextKeptCopy(ctx, r.cfg, r.lane, after, r.searched)
		if errors.Is(err, nats.ErrMsgNotFound) && r.head.last > after {
			// The lane's head holds a copy past after that no walk named: one the server could not
			// read while the walks passed it. Main's drain reads the lane from its cursor; a read that
			// finds no copy leaves the answer as it was.
			if read, readSearched, readErr := drainLaneReadFrom(ctx, r.cfg, r.lane, after, searched); readErr == nil {
				next, searched, err = read, readSearched, nil
			}
		}
		r.searched = searched
		if after > kept {
			if next.cover.after == after {
				next.cover.after = kept
			}
			if gap, skipped := errors.AsType[*keptGap](err); skipped && gap.cover.after == after {
				gap.cover.after = kept
			}
		}
		if gap, skipped := errors.AsType[*keptGap](err); skipped {
			switch {
			case over != nil:
				return keptNext{}, kept, over
			case gap.reason == "" && gap.cover.after == kept:
				over, r.passed = gap, gap.to
				continue
			}
		}
		ahead, blocked := errors.AsType[*keptUnreadAhead](err)
		switch {
		case blocked:
		case !newestKeptUnread(err, r.lane):
			return next, kept, err
		case len(r.cursor.cursor.Gaps) != 0:
			return keptNext{}, kept, nats.ErrMsgNotFound
		default:
			return next, kept, err
		}
		if ahead.stretch.Through < r.named {
			r.passed = ahead.stretch.Through
			continue
		}
		if nothing, err := r.endsBefore(ctx, after); err != nil || nothing {
			return keptNext{}, kept, cmp.Or[error](err, nats.ErrMsgNotFound)
		}
		switch {
		case ahead.awaited != nil:
			return keptNext{}, kept, ahead.awaited
		case ahead.lack == 0:
			r.passed = ahead.stretch.Through
		default:
			if kept, err = r.goPast(ctx, kept, ahead); err != nil {
				return keptNext{}, kept, err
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
		if r.cfg.roleKeepDrains.walks.stopsHere(r.lane) {
			r.cfg.client.CountUnreadKept(1)
			r.cfg.logger.Error(keptGapsFullLine, r.lane.logged(
				slog.Uint64("from_sequence", stretch.From),
				slog.Uint64("through_sequence", stretch.Through),
				slog.String("leader", ahead.leader.Name))...)
		}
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
