// The sweep of the listener's kept role lanes: the loop that runs every interval and once as the
// listener starts, and the pass it makes, which walks the kept copies no completed pass of its loop
// has left behind and hands over every lane among them that its cursor has not finished, whether or
// not a session claims the role. It is the backstop behind the handovers a running listener starts
// for itself - the claim route's, for a claim it grants and for each role of a claimant it read not
// live before its refresh (roleSetHandler), the keep's (role_keep.go), and the registration's that
// makes a holder live again (subscribeHandler): it ends each copy whose keep window ended, and it raises
// the role's wake report again while a copy the listener kept waits for a live holder.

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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/roles"
)

// roleKeepSweepHandovers is how many handovers one listener's sweep runs at once. A pass reads
// the head of every lane its walk found, and a role with copies left costs a goroutine for its
// handover of those lanes, which can run for roleKeepHandoverWindow when its holder's bus is not answering; a
// deployment that gathered copies on hundreds of lanes would otherwise start hundreds at once on
// the first pass after a restart, which walks every kept copy the stream holds. Sixteen keep a pass
// of short handovers - most of them a walk with no holder that reads one copy and stops - well
// inside one sweep interval, and a pass whose handovers are all running waits for one to end
// before it starts the next.
const roleKeepSweepHandovers = 16

// keptCopySweepWarnAge is how old the copy a pass holds the next pass's walk at may be before
// the pass names the role whose lane holds it at WARN (keptRoleSweep.advance): an hour after the
// copy's keep window, with a minimum of two hours even for a shorter keep. An hour gives the
// sweep's handovers twelve passes to end the copy. A copy that waits inside its window holds
// the walk for up to that window and one interval, so a copy this old is one no handover ends,
// and every pass meanwhile walks every kept copy stored since.
func keptCopySweepWarnAge(window time.Duration) time.Duration {
	return max(window, roleKeepWindow) + time.Hour
}

// roleKeepWakeMargin is the time a copy leaves for a role woken by the sweep (raiseKeptRoleWake)
// to claim before the walk drops it: twenty minutes, so a copy with the default window raises
// no more reports after its first forty minutes. A copy kept for less than the margin raises
// no more reports once it has any age.
const roleKeepWakeMargin = 20 * time.Minute

// startKeptRoleSweep is the backstop for copies whose keep windows end. A handover runs
// in a goroutine of this process, so a listener restarted or replaced mid-handover ends it, and
// nothing starts another while the holder stays live: a keep happens only while a role has no live
// holder, a live holder claims no second time, and a heartbeat of a holder that was live already
// starts no handover, since only the registration that makes a holder live again
// (subscribeHandler) and the claim route's refresh of a claimant that was not live
// (roleSetHandler) start one. A role nobody claims is handed nothing at all, and its copies must
// still end at the end of their windows, with a dead letter to their senders or a notice to
// Dispatch for a copy it answers for. Every interval, at the
// phase phase in it (startSweep, sweepPhase), this walks the kept copies from where the last
// completed pass of this loop left off and hands over every lane among them with copies left
// (sweepKeptRoleLanes), at most roleKeepSweepHandovers at a time across the passes of this one
// loop. The loop's state (keptRoleSweep) is its own, made here, so a process's first pass walks
// every kept copy the stream holds. The loop reads the time and waits for each pass on the clock
// cfg's bounds and pauses run on (cfg.clk), not on the clock a copy's age is measured by (cfg.now).
//
// An edge listener runs none (cfg.edge) and returns a channel closed already: it hands no lane
// over (drainKeptRole). The shared listeners' sweeps hand over every lane, the lanes of a role held
// at the edge among them, whose holder's session consumer at the edge delivers each forward.
func startKeptRoleSweep(ctx context.Context, cfg listenerDeliveryHandlerConfig, interval, phase time.Duration) <-chan struct{} {
	if cfg.edge != nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	sweep := newKeptRoleSweep()
	return startSweep(ctx, cfg.clk(), interval, phase, func(ctx context.Context) { sweepKeptRoleLanes(ctx, cfg, sweep) })
}

// keptRoleSweep is one sweep loop's own state, kept across its passes and read by nothing else
// (startKeptRoleSweep): the pool of its handovers and where its next walk of the kept copies
// starts. A process starts with none of it, so the first pass of its loop walks every kept copy the
// stream holds; tests run listeners side by side in one binary, so it lives in the loop and not in
// the package.
type keptRoleSweep struct {
	// slots is the pool of roleKeepSweepHandovers the loop's handovers share across its passes
	// (sweepKeptRoleLanes).
	slots chan struct{}
	// from is the stream sequence the next pass's walk starts at, 0 for the stream's first
	// message. Every kept copy below it is one a completed pass of this loop read and either found
	// finished in the stream that pass read, its lane's cursor, as a head read returned it, past
	// the copy, or found gone from that stream at its age (keptSweepHold.leaveOutCopiesThatLeft):
	// within one stream a copy stored after a read takes a sequence above every one that read saw,
	// and advance moves from only on. A stream's sequences can go back, though:
	// a stream created again numbers its messages from 1 under a new identity, and a restore from an
	// older snapshot, or a one-copy stream that lost its messages, drops its newest messages under the
	// same identity and can store past from again. So a pass walks from 0 (reset) when it reads an
	// identity other than stream, or none, or a stream that no longer holds mark at its sequence with
	// its stored time (begin). That covers a stream that went back between two passes. A pass
	// checks these only before it walks. A stream that goes back while a pass runs - an operator's
	// restore after one lane's head read, with a later cursor of another lane read after it - can
	// leave a copy the first cursor finished below the next start, under a mark that stands, and this
	// loop then never walks that copy again.
	from uint64
	// mark is the message the next pass reads back by its sequence before it walks (begin): the
	// newest message any completed pass since the last reset rested on, with its stored time - a copy
	// a pass set from by (the held copy, else the last copy its walk read) or a drain cursor a head
	// read returned that found a walked copy finished (keptSweepHold.finishedBy), whose write follows
	// the dead letter, expiry notice or forward that ended the copy. Nothing deletes a message under
	// the kept prefix and messages leave only by age, also under interest retention, where the
	// stream's retention durable covers the kept lane, so a stream that holds mark holds every message
	// from rests on, and a restore that dropped one of them dropped mark too. mark never goes back
	// within one stream, and is zero while from is 0. It leaves the stream at the stream's age, 72
	// hours, on a stream that stored no kept message since or behind a lane that held the walk that
	// long; the walk from 0 then reads what a walk from from would, as the stream holds no message
	// older than mark.
	mark walkedKeptCopy
	// stream is the identity (bus.StreamIDMetadataKey) of the stream from counts in, empty until
	// the loop's first pass reads one and while the stream carries none.
	stream string
}

// newKeptRoleSweep is a sweep loop's state at the loop's start: an empty pool, and no place to
// start its walk from but the stream's first message.
func newKeptRoleSweep() *keptRoleSweep {
	return &keptRoleSweep{slots: make(chan struct{}, roleKeepSweepHandovers)}
}

// sweepKeptRoleLanes is one pass of sweep's loop. It hands over every lane that holds a kept
// copy at or after the copy sweep's walk starts at that its cursor has not finished, and every role
// a takeover record that is not finished names (bus.TakeoverRecords). It settles where its walk
// starts (keptRoleSweep.begin), then walks both kept copy families up to the same stream bound
// (walkKeptCopies), one stream read per copy. It also reads the takeover records.
// A lane the walk found costs two reads of its head (readKeptLaneHead), and a pass in which a
// lane holds the walk costs one more read, of the stream's first sequence
// (bus.Client.FirstStoredSequenceBy), a stream info the server answers from its memory. A taken
// role's record passes run before its handover, even if the walk found no copies. For a lane the walk
// did not find, the sweep reads its head only if a takeover pass may have stored a copy there
// (handOverSweptRole). JetStream counts a read of an empty lane as an API error, so a failed walk
// leaves unreached taken lanes to the next pass unless a takeover pass may have stored a copy.
// The next walk can also find copies published after this walk's bound. The handover resolves
// whether the role has a live holder.
//
// The walk is what keeps the pass off the stream's 72 hours: only the stream's leader answers a
// stored-message read, and each loads the file-store block that holds the message it answers, so a
// read of the newest copy and the cursor of every lane would load about every block of the stream
// into the leader's memory each pass. A pass walks only from keptRoleSweep.from, which a copy
// waiting inside its keep window can hold back by that window and one interval. A pass that
// cannot settle its start reads nothing more, and the next pass reads again. A walk that fails is
// reported at WARN and its copies are handed over all the same, and only a pass that completed
// moves the start and is counted on envoy_role_kept_sweep_passes_total (keptRoleSweep.advance).
//
// A walked copy that left the stream at its age holds no walk. A copy at the stream's age limit,
// 72 hours, can be read by the walk and leave the stream before its lane's head read, and then reads
// as past its lane's cursor: the cursor of 0 of a lane it emptied or whose cursor left with it, or
// a stored cursor written after it that names an older copy. No handover can end such a copy, and
// a walk held at it would start at a message the stream no longer holds, whose read back finds
// another message there (readBackStands), and go back to the stream's oldest kept copies and read
// 72 hours of them, during which more copies leave the same way. So a pass in which a lane holds
// the walk reads the stream's first sequence once, within keptLaneHeadReadBound, after its last
// lane-head read, since a copy can leave the stream while the pass reads its lanes, and leaves out
// of the hold every copy below it (keptSweepHold.leaveOutCopiesThatLeft,
// bus.Client.FirstStoredSequenceBy).
//
// The pass's own requests and publishes count under bus.CallerKeptLane: its stream-state reads,
// its walk of the kept copies, its lane-head reads (readKeptLaneHead) and its wake report
// (publishSweptRoleWake), as do the walks of the handovers it starts (walkKeptRole). The takeover
// records it reads and the takeover passes it runs count as the takeover's (passRecords,
// runTakeoverPasses), but for each copy a pass writes, onto a kept lane (keepTakenRoleFrame) or
// onto a successor's agent subject (handOverDirectFrame), which counts under bus.CallerKeptLane.
//
// The pass waits for a slot of sweep's pool, which its loop shares across passes, before it takes a
// role's guard: a pass whose pool is full waits for the sweep's work on a role to end, or for ctx,
// and holds no guard while it waits, so a handover of a role that the claim route, a keep or a
// registration started waits only for the sweep's reads of that role's lane heads and for the
// handover the sweep starts on it, never for the whole pool nor for the wake read after that
// handover. A role whose handover is already running on this listener is left to it: the sweep
// takes that role's guard or passes the role over, and it never waits for one
// (roleKeepGuards.tryHold), so one slow handover holds up no other role's sweep; such a lane raises
// no wake report in this pass, and its lane head is still read, with no guard, since where the next
// walk starts rests on it. A lane whose head read did not answer is passed over under a debug line,
// and the next pass reads it again; a head read made under the guard that sent nothing because the
// main connection read down is made again once the connection is back, with the guard let go
// across that wait (laneHasCopiesLeft). A lane its cursor has finished costs its two reads and no
// goroutine. Each of those gives its guard and its slot back at once.
//
// The lanes of one role with copies left are handed over in a goroutine of their own, under the
// guard and the slot the sweep took. A listener whose stop has closed handover admission
// (roleKeepGuards.end) refuses that start: the pass gives the guard and the slot back and ends
// without advancing where its next walk starts, since no later role of this pass could start a
// handover either. Each lane's handover reads its head again rather than taking this one, as each
// of its passes opens by reading it (keptLaneHandover.pass). The role's handover runs within
// roleKeepHandoverWindow on the listener's clock (cfg.clk(), handOverSweptRole). The goroutine
// gives the role's guard back once its handover has ended, and only then reads each waiting lane
// for the role's wake report, which it raises again when a handover found no live holder
// (raiseKeptRoleWake): each read, of up to roleKeepDrainWindow, and the report's publish hold no
// guard, so a handover of the role that the claim route, a keep or a registration started waits
// for the sweep's handover alone.
// The goroutine gives its slot back last, after the wake read and the report: the pool bounds the
// sweep's own work, the wake read included, and a pass that has every slot of its pool back knows
// that every handover it started, and every wake report behind one, has ended. Where the next walk
// starts is decided from the pass's own lane-head reads and its read of the stream's first sequence
// after them, before any handover it started has ended, never from what a handover did.
func sweepKeptRoleLanes(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) {
	last, ok := sweep.begin(ctx, cfg)
	if !ok {
		return
	}
	walk, err := walkKeptCopies(ctx, cfg.client, sweep.from, last)
	cfg.roleKeptSweepWalked.Add(int64(walk.copies))
	walked := err == nil
	if err != nil && ctx.Err() == nil {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the kept copies",
			slog.Uint64("from", sweep.from),
			slog.Int("read", walk.copies),
			slog.String("error", err.Error()))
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
		release, held := cfg.roleKeepDrains.tryHold(role)
		guard := &keptRoleGuard{release: release, held: held, take: func(context.Context) (func(), bool) { return cfg.roleKeepDrains.tryHold(role) }}
		lanes := walk.lanes[role]
		var left []keptLane
		for _, keepFor := range slices.Sorted(maps.Keys(lanes)) {
			lane := keptLane{role: role, keepFor: keepFor}
			if laneHasCopiesLeft(ctx, cfg, lane, lanes[keepFor], &hold, guard) {
				left = append(left, lane)
			}
		}
		records, takenRole := taken[role]
		if !guard.held || (!takenRole && len(left) == 0) {
			guard.letGo()
			<-sweep.slots
			continue
		}
		// The handover runs under the sweep's context, which the listener's stop ends with the
		// sweep's loop (listenerLoops.stop); run counts it for the stop's join too. It gives the
		// role's guard back itself (handOverSweptRole).
		admitted := cfg.roleKeepDrains.run(func(context.Context) {
			waiting := handOverSweptRole(ctx, cfg, role, records, left, guard.release)
			if len(waiting) != 0 {
				raiseKeptRoleWake(ctx, cfg, role, waiting)
			}
			<-sweep.slots
		})
		if !admitted {
			guard.letGo()
			<-sweep.slots
			return
		}
	}
	if !walked || ctx.Err() != nil {
		return
	}
	if hold.kept.seq != 0 {
		firstCtx, cancelFirst := context.WithTimeout(ctx, keptLaneHeadReadBound())
		first, err := cfg.client.FirstStoredSequenceBy(firstCtx, bus.CallerKeptLane)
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

// walkedKeptCopy is one kept copy a pass's walk read: its stream sequence, when the stream
// stored it, and its keep window, which the pass needs if the copy holds the next walk.
type walkedKeptCopy struct {
	seq    uint64
	stored time.Time
	window time.Duration
}

// keptCopyWalk is what one walk of the kept copies read (walkKeptCopies): each role's lanes by
// keep time, each lane's copies in stream order, how many copies it read, and the newest copy
// across both families.
type keptCopyWalk struct {
	lanes  map[string]map[time.Duration][]walkedKeptCopy
	copies int
	last   walkedKeptCopy
}

// walkKeptCopies reads both kept copy families from the same position through the stream
// sequence read at the start of the pass. Two disjoint filters cost one bound read per family
// instead of reading every cursor write and expiry notice under the kept prefix. Each lane's
// copies are read in sequence order; across lanes only the newest copy matters to the position.
// An empty family or a bound before from costs no next-message read. If retention removes the
// rest, the walk ends at the last copy it read. Any other read failure returns the copies already
// walked with its error.
func walkKeptCopies(ctx context.Context, client *bus.Client, from, through uint64) (keptCopyWalk, error) {
	var walk keptCopyWalk
	if through == 0 || through < from {
		return walk, nil
	}
	for _, filter := range [...]string{bus.KeptRoleSubject(">"), bus.KeptRoleForSubjects(">")} {
		last, err := client.LastStoredSequenceBy(ctx, bus.CallerKeptLane, filter)
		if err != nil {
			return walk, fmt.Errorf("read the end of the kept copies on %s: %w", filter, err)
		}
		if last == 0 {
			continue
		}
		last = min(last, through)
		for next := from; next <= last; {
			stored, err := nextStoredThrough(ctx, client, bus.CallerKeptLane, filter, next, last)
			if errors.Is(err, nats.ErrMsgNotFound) {
				break
			}
			if err != nil {
				return walk, fmt.Errorf("read the kept copies on %s from %d: %w", filter, next, err)
			}
			next = stored.Sequence + 1
			lane, ok := keptLaneOf(stored.Subject)
			if !ok {
				continue
			}
			walked := walkedKeptCopy{seq: stored.Sequence, stored: stored.Time, window: keptCopyWindow(stored)}
			walk.copies++
			if walked.seq > walk.last.seq {
				walk.last = walked
			}
			if walk.lanes == nil {
				walk.lanes = make(map[string]map[time.Duration][]walkedKeptCopy)
			}
			lanes := walk.lanes[lane.role]
			if lanes == nil {
				lanes = make(map[time.Duration][]walkedKeptCopy)
				walk.lanes[lane.role] = lanes
			}
			lanes[lane.keepFor] = append(lanes[lane.keepFor], walked)
		}
	}
	return walk, nil
}

// nextStoredThrough reads the next message on subject, as a read of caller, or returns
// nats.ErrMsgNotFound if the message is past last. A last of zero leaves the read unbounded. The
// sweep's walk passes bus.CallerKeptLane, and a takeover pass's read of an agent subject
// bus.CallerStoredRead.
func nextStoredThrough(ctx context.Context, client *bus.Client, caller bus.JetStreamCaller, subject string, next, last uint64) (bus.StoredMessage, error) {
	stored, err := client.NextStoredMessageBy(ctx, caller, subject, next)
	if err == nil && last != 0 && stored.Sequence > last {
		return bus.StoredMessage{}, nats.ErrMsgNotFound
	}
	return stored, err
}

// readBackStands reports whether the stream still holds mark (keptRoleSweep.mark) at its sequence
// and with its stored time: one stored-message read of the first message of the kept prefix at or
// after mark's sequence (bus.Client.NextStoredMessage on bus.KeptTopicPrefix + ">", which holds the
// kept copies and their cursors), near the stream's end unless a lane holds the walk far back. A
// zero mark stands for nothing. A read that fails returns its error.
func readBackStands(ctx context.Context, client *bus.Client, mark walkedKeptCopy) (bool, error) {
	if mark.seq == 0 {
		return false, nil
	}
	stored, err := client.NextStoredMessageBy(ctx, bus.CallerKeptLane, bus.KeptTopicPrefix+">", mark.seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read back the kept message at %d: %w", mark.seq, err)
	}
	return stored.Sequence == mark.seq && stored.Time.Equal(mark.stored), nil
}

// The reasons a lane holds the next pass's walk back (keptSweepHold), which the WARN of a long hold
// names (keptRoleSweep.advance).
const (
	// keptSweepHoldLeft is a lane whose head read found copies past its cursor: the walk is held
	// at the oldest of them the walk read that the stream still holds
	// (keptSweepHold.leaveOutCopiesThatLeft).
	keptSweepHoldLeft = "copies_left"
	// keptSweepHoldUnread is a lane whose head read did not answer: the walk is held at the
	// oldest of its copies the walk read that the stream still holds
	// (keptSweepHold.leaveOutCopiesThatLeft), since none of them can be said to be finished.
	keptSweepHoldUnread = "head_unread"
)

// keptSweepHold is what a pass's lane-head reads leave for where the next walk starts: the copy the
// pass holds the next walk at - the oldest walked copy of a lane the pass cannot say is finished
// (at, leaveOutCopiesThatLeft), with that lane's role and the reason (keptSweepHoldLeft,
// keptSweepHoldUnread) - each such lane with its walked copies from the first the pass cannot say
// is finished on (lanes), and finishedBy, the newest drain cursor a head read returned that found a
// walked copy finished. Its zero value holds nothing and rests on no cursor, as no stream message
// has sequence 0.
type keptSweepHold struct {
	kept       walkedKeptCopy
	role       string
	reason     string
	lanes      []keptSweepHeldLane
	finishedBy walkedKeptCopy
}

// keptSweepHeldLane is one lane a pass cannot say is finished (keptSweepHold.at): its role, the
// reason it holds the walk, and its walked copies from the first the pass cannot say is finished
// on, in stream order, a part of the walk's own (keptCopyWalk.lanes).
type keptSweepHeldLane struct {
	role, reason string
	copies       []walkedKeptCopy
}

// at records role's lane as held for reason, with left, its walked copies from the first the pass
// cannot say is finished on, and makes the first of them the copy h holds the walk at when h holds
// none or holds a younger one.
func (h *keptSweepHold) at(role, reason string, left []walkedKeptCopy) {
	h.lanes = append(h.lanes, keptSweepHeldLane{role: role, reason: reason, copies: left})
	if h.kept.seq == 0 || left[0].seq < h.kept.seq {
		h.kept, h.role, h.reason = left[0], role, reason
	}
}

// leaveOutCopiesThatLeft leaves out of the copies h can hold the walk at those below first, which
// left the stream at their age: first is the stream's first sequence as the pass read it after its
// last lane-head read (sweepKeptRoleLanes).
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

// finished records cursor, a drain cursor message a head read returned that found a walked copy
// finished, as the cursor h rests on, when it is newer than the one h rests on.
func (h *keptSweepHold) finished(cursor walkedKeptCopy) {
	if cursor.seq > h.finishedBy.seq {
		h.finishedBy = cursor
	}
}

// laneHasCopiesLeft reports whether the lane holds a copy past its drain cursor, which a
// handover would offer its holder (readKeptLaneHead), read within keptLaneHeadReadBound, and holds the
// next pass's walk (hold) at the oldest of walked, the lane's copies this pass's walk read in stream
// order, that the read cannot say is finished: the oldest past the cursor, and the oldest of all of
// a lane whose head read failed. A lane whose head cannot be read is reported as holding none,
// logged at debug, and the next pass reads it again. The hold is taken from the cursor whatever the
// head read says is left: a head read that a stream leader answered from older state than the walk
// read can say a lane holds nothing past its cursor while a walked copy is past it, and that copy
// holds the walk until a pass reads the lane whole. A lane the walk read no copy of costs no
// head read here and holds nothing. A cursor that found a walked copy finished is recorded in hold
// (keptSweepHold.finished), for keptRoleSweep.mark.
//
// The read is made under guard, the role's guard as the pass holds it, when the pass holds it, and
// under a context marked so (bus.WithLockHeld). A read so made while the main connection reads down
// sends nothing and answers the loss at once (bus.RequestUnsent): the bus reads the connection down
// when a read of its state does not answer within bus.ConnLockWait, which a loaded machine can cause
// with the connection up. The pass then lets the guard go while it waits for the connection, takes
// it again, and reads the lane again (keptRoleGuard.awaitReconnect), as a handover's pass does with
// its own head read (keptLaneHandover.pass), all within keptLaneHeadReadBound; a lane passed over
// for such a read would raise no wake report on this listener until its next pass. Where another
// handover of the role took the guard meanwhile, the read is made again with no guard, for the
// hold, and the pass leaves the role to that handover. A read whose reply the loss took once it was
// sent is passed over as any read that did not answer.
//
// It records each lane it holds the walk for in hold, with the copies the read cannot say are
// finished (keptSweepHold.at), for the pass to leave out those that left the stream at their age
// once its last lane-head read is done (keptSweepHold.leaveOutCopiesThatLeft). It reads no first
// sequence itself, as a copy can also leave after this read and before a later lane's.
func laneHasCopiesLeft(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, walked []walkedKeptCopy, hold *keptSweepHold, guard *keptRoleGuard) bool {
	if len(walked) == 0 {
		return false
	}
	headCtx, cancelHead := context.WithTimeout(ctx, keptLaneHeadReadBound())
	defer cancelHead()
	readHead := func() (keptLaneHead, error) {
		if guard.held {
			return readKeptLaneHead(bus.WithLockHeld(headCtx), cfg.client, lane)
		}
		return readKeptLaneHead(headCtx, cfg.client, lane)
	}
	head, err := readHead()
	for guard.held && bus.RequestUnsent(err) {
		if !guard.awaitReconnect(headCtx, cfg, err) && guard.held {
			break
		}
		head, err = readHead()
	}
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

// reset makes the next walk start at the stream's first copy: from and mark go back to zero
// together (keptRoleSweep.from).
func (s *keptRoleSweep) reset() {
	s.from, s.mark = 0, walkedKeptCopy{}
}

// begin settles where this pass's walk starts, by keptRoleSweep.from's rules: one read of the
// stream's identity and scan bound (bus.Client.StreamIDAndLastSequenceBy), and, while from is above 0,
// one read back of mark (readBackStands). A stream that carries no identity (bus.ErrNoStreamID) is walked from its first
// copy each pass, under a WARN, until a program that keeps the stream gives it one again; a mark the
// stream no longer holds resets the start under a WARN too. begin reports false, under a WARN, when
// a read does not answer, and the pass then reads nothing more, with from and mark as they were.
func (s *keptRoleSweep) begin(ctx context.Context, cfg listenerDeliveryHandlerConfig) (uint64, bool) {
	stream, last, err := cfg.client.StreamIDAndLastSequenceBy(ctx, bus.CallerKeptLane)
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
	case s.from == 0:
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
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's walk start rests on a message the stream no longer holds at its sequence (its sequences went back, or the message left at its age), so it walks every kept copy",
			slog.Uint64("from", s.from),
			slog.Uint64("sequence", s.mark.seq),
			slog.String("stream", stream))
		s.reset()
	}
	return last, true
}

// advance moves from and mark after a pass that completed its bounded walk and whose context
// did not end, and counts that pass (envoy_role_kept_sweep_passes_total). It applies their rules
// (keptRoleSweep.from, keptRoleSweep.mark) to walk and hold: from to hold's copy when there is one,
// past the walk's last copy otherwise, and nowhere when the walk read none; mark to the newest of
// itself, that copy and the cursor hold rests on. It sets the age of the copy the next walk is held
// at, by the listener's clock against the time the stream stored it, 0 when no copy holds it
// (envoy_role_kept_sweep_hold_age_seconds), and names at WARN the role whose lane holds it when that
// copy's age reaches keptCopySweepWarnAge, once each pass, with the reason it holds the walk.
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

// keptLaneWait names the copy a lane's handover stopped at while waiting for a live holder.
type keptLaneWait struct {
	lane keptLane
	from uint64
}

// handOverSweptRole is one handover the sweep started, for a caller holding role's guard, which it
// gives back through release before it returns: it hands over the lanes with copies left within
// roleKeepHandoverWindow on the listener's clock (cfg.clk()), after the passes of records, the
// role's takeover records that are not finished as the sweep listed them (sweptRoleHandover). It
// discovers the role's lanes again only if a takeover pass may have stored a copy on a lane the
// sweep did not read. If discovery fails, it walks the lanes the sweep already found, adding the
// default lane first if it is missing, since a takeover pass can have stored a copy there. It logs
// failures (reportKeptRoleDrain) and returns each lane's sequence to start reading for the role's
// wake (raiseKeptRoleWake), only for the lanes that stopped at a copy inside its window after a
// resolution found no live holder - roles.Unclaimed or roles.Lapsed (roleKeepable). A resolution
// that did not answer raises none, since it says nothing about whether the role has a live holder;
// the handovers the claim route, a keep and a registration start raise none either, so the reports
// that follow the one a keep raises are the sweep's alone, one for each interval. It makes no read
// for the wake itself: it gives the role's guard back first, so no handover of the role waits on
// that read, and its caller keeps its sweep slot through the read and gives it back after it
// (sweepKeptRoleLanes).
//
// As drainKeptRole does, it holds the guard across no wait for the main client's connection: a
// pass, a discovery or a handover call that met the loss of that connection, or found it down, lets
// the guard go while the wait is made (keptRoleGuard.awaitReconnect), and takes it again without a
// wait (roleKeepGuards.tryHold) once the connection is back, within the same window, a cursor write
// its walk left unsent sent again before that: a handover of the role that took the guard meanwhile
// is the one that hands the lanes over, and this one ends with nothing to report.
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

// sweptRoleHandover is handOverSweptRole's handover under guard: the passes of records and the
// discovery of role's lanes, both made under a context marked as made under the guard
// (bus.WithLockHeld), as the handover's own calls are (handOverKeptLanes), and the handover of
// lanes. A pass or a discovery that answered the loss of the main client's connection is made again
// once the connection is back (keptRoleGuard.awaitReconnect); one whose wait did not find it back
// ends the handover with the loss. It returns the lanes whose wake the sweep raises again, with the
// handover's error.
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

// takenRoles is the takeover records that are not finished (passRecords), by the role each
// names, read once a sweep pass, for the sweep to run their passes. A read that failed is logged
// and names none, and the next pass reads again. A listener that runs no pass names none, so a
// role it would have handed over for a record alone is handed over by the listeners that run them.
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

// raiseKeptRoleWake raises role's wake report again when any waiting lane, read from the first
// copy still inside its keep window where that lane's handover with no holder stopped, holds a
// copy the listener kept with at least twenty minutes of its keep window left (keptLaneWakesItsRole).
// The report is published once, under the message id of the interval the listener's clock falls in
// (publishSweptRoleWake), on the shared wake subject and on the wake subject of the project the
// role's token names, so every listener that sweeps the role in that interval names the same
// report and the stream stores one on each subject; a role of no project is counted
// (wakesWithoutProjectMetric). A lane whose copies read nothing that answers is passed over
// under a debug line, and the next sweep reads it again. It runs after the
// sweep's handover of the role has given back the role's guard, so neither this read, which can
// take up to roleKeepDrainWindow, nor the report's publish holds up a handover of the role that
// the claim route, a keep or a registration started; it runs under that handover's sweep slot,
// which is given back after it (sweepKeptRoleLanes).
func raiseKeptRoleWake(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, waiting []keptLaneWait) {
	now := cfg.now()
	wakes := false
	for _, wait := range waiting {
		if ctx.Err() != nil {
			return
		}
		// On the machine's clock: the read stays inside the span the server's clock measures
		// (roleKeepDrainWindow's doc says why).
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
		publishSweptRoleWake(ctx, cfg.clk(), cfg.client, cfg.logger, cfg.wakesWithoutProject, role, now)
	}
}

// keptLaneWakesItsRole reports whether the lane holds, from the copy stored at from on and
// within scanMax copies, the configuration's scan bound (keptScanBound), a copy the listener kept
// (any kind but bus.KeptCopyOutbox) whose age at now is at most its keep window less
// roleKeepWakeMargin, clamped at zero. Dispatch's delivery of a post (bus.KeptCopyDispatchDelivery)
// and a copy kept for a time Dispatch chose (bus.KeptCopyDispatchKept) both qualify, since the
// route's keep raised the role's wake for both. The read goes forward because the stream reads
// no message before a sequence, and ends at the first copy that wakes the role.
// An outbox copy wakes nothing, as the outbox's own keep raises no report, and a copy whose
// role no read can tell (readRoleFrame) wakes nothing either, as the walk ends it, nor does a
// withdrawal mark (isWithdrawnFrame), which the walk ends and forwards to no one. A copy is read
// field by field, as the walk reads it
// (roleFrame.envelope), so a copy the walk forwards wakes the role, an expects_reply word this
// build does not know among it.
func keptLaneWakesItsRole(ctx context.Context, client *bus.Client, lane keptLane, from uint64, now time.Time, scanMax int) (bool, error) {
	subject := lane.subject()
	next := from
	for range scanMax {
		stored, err := client.NextStoredMessageBy(ctx, bus.CallerKeptLane, subject, next)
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
