// The sweep of the listener's kept role lanes: the loop that runs every interval and once as the
// listener starts, and the pass it makes, which walks the kept copies no completed pass of its loop
// has left behind and hands over every lane among them that its cursor has not finished, whether or
// not a session claims the role. It is the backstop behind the handovers a running listener starts
// for itself - the claim route's, for a claim it grants and for each role of a claimant it read not
// live before its refresh (roleSetHandler), the keep's (role_keep.go), and the registration's that
// makes a holder live again (subscribeHandler): it ends each copy whose hour ended, and it raises
// the role's wake report again while a copy the listener kept waits for a live holder.

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
)

// roleKeepSweepHandovers is how many handovers one listener's sweep runs at once. A pass reads
// the head of every lane its walk found, and a lane with copies left costs a goroutine for its
// handover, which can run for roleKeepHandoverWindow when its holder's bus is not answering; a
// deployment that gathered copies on hundreds of lanes would otherwise start hundreds at once on
// the first pass after a restart, which walks every kept copy the stream holds. Sixteen keep a pass
// of short handovers - most of them a walk with no holder that reads one copy and stops - well
// inside one sweep interval, and a pass whose handovers are all running waits for one to end
// before it starts the next.
const roleKeepSweepHandovers = 16

// roleKeepSweepHoldWarnAge is how old the copy a pass holds the next pass's walk at may be before
// the pass names the role whose lane holds it at WARN (keptRoleSweep.advance): two hours, an hour
// past the end of the copy's hour, by which a handover of the sweep's has had twelve passes to end
// it. A copy that waits inside its hour holds the walk for up to that hour and one interval, so a
// copy this old is one no handover ends, and every pass meanwhile walks every kept copy stored since.
const roleKeepSweepHoldWarnAge = 2 * time.Hour

// roleKeepWakeAge is how old a copy the listener kept may be for the sweep to raise its role's
// wake report again (raiseKeptRoleWake): forty minutes, so a role woken by the report has at
// least twenty of the copy's hour left to claim the role before the walk drops the copy. A copy
// whose first forty minutes have passed raises no more reports.
const roleKeepWakeAge = roleKeepWindow - 20*time.Minute

// startKeptRoleSweep is the backstop under which no kept copy waits past its hour. A handover runs
// in a goroutine of this process, so a listener restarted or replaced mid-handover ends it, and
// nothing starts another while the holder stays live: a keep happens only while a role has no live
// holder, a live holder claims no second time, and a heartbeat of a holder that was live already
// starts no handover, since only the registration that makes a holder live again
// (subscribeHandler) and the claim route's refresh of a claimant that was not live
// (roleSetHandler) start one. A role nobody claims is handed nothing at all, and its copies must
// still end at the end of their hour, with a dead letter to their senders. Every interval, at the
// phase phase in it (startSweep, sweepPhase), this walks the kept copies from where the last
// completed pass of this loop left off and hands over every lane among them with copies left
// (sweepKeptRoleLanes), at most roleKeepSweepHandovers at a time across the passes of this one
// loop. The loop's state (keptRoleSweep) is its own, made here, so a process's first pass walks
// every kept copy the stream holds.
//
// An edge listener runs none (cfg.edge) and returns a channel closed already: it hands no lane
// over (drainKeptRole). The shared listeners' sweeps hand over every lane, the lane of a role held
// at the edge among them, whose holder's session consumer at the edge delivers the forward.
func startKeptRoleSweep(ctx context.Context, cfg listenerDeliveryHandlerConfig, interval, phase time.Duration) <-chan struct{} {
	if cfg.edge != nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	sweep := newKeptRoleSweep()
	return startSweep(ctx, interval, phase, func(ctx context.Context) { sweepKeptRoleLanes(ctx, cfg, sweep) })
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
	// message. Every kept copy below it is one a completed pass of this loop read and found
	// finished - its lane's cursor, as a head read returned it, past the copy (keptRoleSweep.advance)
	// - in the stream that pass read: within one stream a copy stored after a read takes a
	// sequence above every one that read saw. A stream's sequences can go back, though: a stream
	// created again numbers its messages from 1 under a new identity, and a restore from an older
	// snapshot, or a one-copy stream that lost its messages, drops its newest messages under the same
	// identity, and can store past from again before the next pass. So each pass walks from 0 when
	// it reads another identity or none, a last sequence below from less one, or a message at mark's
	// sequence that is not mark (readBackStands). Since from only moves on within one stream, the
	// start rests on what every completed pass since the last reset rested on, and mark is the newest
	// message any of those passes rested on: each copy a walk read up to from, and each cursor write -
	// with the dead letter, expiry notice or forward before it - that found a walked copy finished. So
	// a stream that holds mark, with its sequence and its stored time, holds every message the start
	// rests on, and a restore that dropped one of them drops mark too. mark never goes back within one
	// stream; each reset sets it to zero. It also leaves the stream at the stream's age, 72 hours, on a
	// stream that stored no kept message since or behind a lane that held the walk that long; the walk
	// from 0 then reads what a walk from from would, as the stream holds no message older than mark.
	from uint64
	// mark is the message the next pass reads back by its sequence before it walks: the newest message
	// any completed pass since the last reset rested on - the copy a pass set from by (the copy the
	// next walk starts at when a lane holds it, else the last copy the walk read) or a drain cursor a
	// head read returned that found a walked copy finished (keptSweepHold.finished) - with its stored
	// time; its zero value while from is 0.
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

// sweepKeptRoleLanes is one pass of sweep's loop. It hands over every role whose lane holds a kept
// copy at or after the copy sweep's walk starts at that its cursor has not finished, and every role
// a takeover record that is not finished names (bus.TakeoverRecords). It reads the stream's
// identity and last sequence (bus.Client.StreamEnd), walks the kept copies from sweep's from to the
// stream's end (walkKeptCopies), one stream read for each and one more past the last, and reads every takeover
// record; a role the walk read a copy of costs the read of its lane head (readKeptLaneHead, two
// stream reads), and a lane with copies left a handover of its own. A role with a takeover record
// that is not finished is handed over whatever its lane head says, its record's passes first
// (handOverTakenRole), since a pass can put copies on a lane that held none: a release of the
// role, the reaper's delete of its claim and a claim no read answers leave the record where it is,
// so none of them ends a copy. The sweep reads no claim record: whether the role has a live holder,
// and whether it has any, is the handover's own resolution to make, and a role with no live holder
// is walked all the same, with no holder, so its copies end at the end of their hour.
//
// The walk is what keeps the pass off the stream's 72 hours: only the stream's leader answers a
// stored-message read, and each loads the file-store block that holds the message it answers, so a
// read of the newest copy and the cursor of every lane loaded about every block of the stream into
// the leader's memory each pass. Once a pass has completed, the next walks only the copies from the
// oldest one that pass could not say is finished, which a copy waiting inside its hour keeps about
// an hour and one interval behind the stream's end (keptRoleSweep.advance). A pass after one that
// left a start reads back the newest message that start rests on (keptRoleSweep.mark,
// readBackStands): one read, near the stream's end unless a lane holds the walk far back. A pass
// walks from the stream's first copy when it reads another stream identity than the last pass did,
// none, a last sequence below from less one, or a stream that no longer holds that message at its
// sequence with its stored time - a stream whose sequences went back, which dropped a copy or a
// cursor write the start rests on whether or not it has stored past from again since, or one that
// message left at its age; all but the first say so at WARN. A pass that cannot read the stream or
// that message reads nothing more, under a WARN, and the next pass reads again. A walk that fails is
// reported at WARN and its copies are handed over all the same, and the pass leaves where the next
// walk starts as it was.
//
// The pass waits for a slot of sweep's pool, which its loop shares across passes, before it takes a
// role's guard: a pass whose pool is full waits for the sweep's work on a role to end, or for ctx,
// and holds no guard while it waits, so a handover of a role that the claim route, a keep or a
// registration started waits only for the sweep's read of that role's lane head and for the
// handover the sweep starts on it, never for the whole pool nor for the wake read after that
// handover. A role whose handover is already running on this listener is left to it: the sweep
// takes that role's guard or passes the role over, and it never waits for one
// (roleKeepGuards.tryHold), so one slow handover holds up no other role's sweep; such a lane raises
// no wake report in this pass, and its lane head is still read, with no guard, since where the next
// walk starts rests on it. A lane whose head read did not answer is passed over under a debug line,
// and the next pass reads it again. A lane its cursor has finished costs its two reads and no
// goroutine. Each of those gives its guard and its slot back at once.
//
// A lane with copies left is handed over in a goroutine of its own, under the guard and the slot
// the sweep took. The handover reads the lane head again rather than taking this one, as each of
// its passes opens by reading it (handOverKeptRole). Each handover runs under
// roleKeepHandoverWindow on the listener's clock (handOverSweptLane). The goroutine gives the
// role's guard back once the handover has ended, and only then reads for the role's wake report,
// which it raises again when the handover found no live holder (raiseKeptRoleWake): that read, of
// up to roleKeepDrainWindow, and the report's publish hold no guard, so a handover of the role
// that the claim route, a keep or a registration started waits for the sweep's handover alone.
// The goroutine gives its slot back last, after the wake read and the report: the pool bounds the
// sweep's own work, the wake read included, and a pass that has every slot of its pool back knows
// that every handover it started, and every wake report behind one, has ended. Where the next walk
// starts is decided from the pass's own lane-head reads, before any handover it started has ended,
// never from what a handover did.
func sweepKeptRoleLanes(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) {
	end, err := cfg.client.StreamEnd(ctx)
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the stream's identity",
				slog.String("error", err.Error()))
		}
		return
	}
	switch {
	case end.ID == "":
		// No identity tells this stream from one created again, so the walk starts at its first
		// copy each pass until a program that keeps the stream gives it one again.
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep found the stream carrying no identity, so it walks every kept copy",
			slog.Uint64("from", sweep.from))
		sweep.from, sweep.mark, sweep.stream = 0, walkedKeptCopy{}, ""
	case end.ID != sweep.stream:
		sweep.from, sweep.mark, sweep.stream = 0, walkedKeptCopy{}, end.ID
	case sweep.from > end.LastSeq+1:
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's walk start is past the stream's end, so it walks every kept copy",
			slog.Uint64("from", sweep.from),
			slog.Uint64("last_seq", end.LastSeq),
			slog.String("stream", end.ID))
		sweep.from, sweep.mark = 0, walkedKeptCopy{}
	}
	if sweep.from != 0 {
		stands, err := readBackStands(ctx, cfg.client, sweep.mark)
		if err != nil {
			if ctx.Err() == nil {
				cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read back the message its walk start rests on",
					slog.Uint64("sequence", sweep.mark.seq),
					slog.String("error", err.Error()))
			}
			return
		}
		if !stands {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's walk start rests on a message the stream no longer holds at its sequence (its sequences went back, or the message left at its age), so it walks every kept copy",
				slog.Uint64("from", sweep.from),
				slog.Uint64("sequence", sweep.mark.seq),
				slog.String("stream", end.ID))
			sweep.from, sweep.mark = 0, walkedKeptCopy{}
		}
	}
	walk, err := walkKeptCopies(ctx, cfg.client, sweep.from)
	cfg.roleKeptSweepWalked.Add(int64(walk.copies))
	walked := err == nil
	if err != nil && ctx.Err() == nil {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the kept copies",
			slog.Uint64("from", sweep.from),
			slog.Int("read", walk.copies),
			slog.String("error", err.Error()))
	}
	taken := takenRoles(ctx, cfg)
	lanes := slices.Collect(maps.Keys(walk.lanes))
	for role := range taken {
		if _, found := walk.lanes[role]; !found {
			lanes = append(lanes, role)
		}
	}
	slices.Sort(lanes)
	var hold keptSweepHold
	for _, role := range lanes {
		if ctx.Err() != nil {
			return
		}
		select {
		case sweep.slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		release, held := cfg.roleKeepDrains.tryHold(role)
		left := laneHasCopiesLeft(ctx, cfg, role, walk.lanes[role], &hold)
		records, takenRole := taken[role]
		if !held || (!takenRole && !left) {
			if held {
				release()
			}
			<-sweep.slots
			continue
		}
		go func() {
			from := handOverSweptLane(ctx, cfg, role, records)
			release()
			if from != 0 {
				raiseKeptRoleWake(ctx, cfg, role, from)
			}
			<-sweep.slots
		}()
	}
	if walked && ctx.Err() == nil {
		sweep.advance(cfg, walk, hold)
	}
}

// walkedKeptCopy is one kept copy a pass's walk read: its stream sequence and when the stream
// stored it.
type walkedKeptCopy struct {
	seq    uint64
	stored time.Time
}

// keptCopyWalk is what one walk of the kept copies read (walkKeptCopies): each role's copies, in
// stream order, how many copies it read, and the last.
type keptCopyWalk struct {
	lanes  map[string][]walkedKeptCopy
	copies int
	last   walkedKeptCopy
}

// walkKeptCopies reads every kept copy of every role the stream holds at or after sequence from, in
// stream order, with one stored-message read each (bus.Client.NextStoredMessage on
// bus.KeptRoleSubject(">"), each within storedMessageWait when ctx sets no deadline) and one more
// that finds nothing past the last (nats.ErrMsgNotFound). A sequence below the stream's first reads
// from its first. The role of a copy is its subject's token after bus.KeptRoleSubjectPrefix. A
// read that fails ends the walk with its error, and the copies read before it are returned with it.
func walkKeptCopies(ctx context.Context, client *bus.Client, from uint64) (keptCopyWalk, error) {
	walk := keptCopyWalk{lanes: map[string][]walkedKeptCopy{}}
	subject := bus.KeptRoleSubject(">")
	for next := from; ; {
		stored, err := client.NextStoredMessage(ctx, subject, next)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return walk, nil
		}
		if err != nil {
			return walk, fmt.Errorf("read the kept copies from %d: %w", next, err)
		}
		walked := walkedKeptCopy{seq: stored.Sequence, stored: stored.Time}
		walk.copies++
		walk.last, next = walked, stored.Sequence+1
		if role, ok := strings.CutPrefix(stored.Subject, bus.KeptRoleSubjectPrefix); ok && role != "" {
			walk.lanes[role] = append(walk.lanes[role], walked)
		}
	}
}

// readBackStands reports whether the stream still holds mark, the newest message a sweep's walk
// start rests on (keptRoleSweep.mark) - a kept copy or a drain cursor - at its sequence and with
// its stored time: one stored-message read of the first message of the kept prefix at or after
// mark's sequence (bus.Client.NextStoredMessage on bus.KeptTopicPrefix + ">", which holds the kept
// copies and their cursors), near the stream's end on every pass but one whose walk a lane holds
// far back. A stream that went back under the same identity and stored past the walk start again
// holds another message there, or none. A zero mark, which no pass sets beside a start above 0,
// stands for nothing. A read that fails returns its error.
func readBackStands(ctx context.Context, client *bus.Client, mark walkedKeptCopy) (bool, error) {
	if mark.seq == 0 {
		return false, nil
	}
	stored, err := client.NextStoredMessage(ctx, bus.KeptTopicPrefix+">", mark.seq)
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
	// at the oldest of them the walk read.
	keptSweepHoldLeft = "copies_left"
	// keptSweepHoldUnread is a lane whose head read did not answer: the walk is held at the
	// oldest of its copies the walk read, since none of them can be said to be finished.
	keptSweepHoldUnread = "head_unread"
)

// keptSweepHold is what a pass's lane-head reads leave for where the next walk starts: the copy the
// pass holds the next walk at - the oldest walked copy of a lane the pass cannot say is finished,
// with that lane's role and the reason (keptSweepHoldLeft, keptSweepHoldUnread) - and finishedBy,
// the newest drain cursor a head read returned that found a walked copy finished. Its zero value
// holds nothing and rests on no cursor, as no stream message has sequence 0.
type keptSweepHold struct {
	kept       walkedKeptCopy
	role       string
	reason     string
	finishedBy walkedKeptCopy
}

// at makes held, a copy of role's lane held for reason, the copy h holds the walk at, when h holds
// none or holds a younger one.
func (h *keptSweepHold) at(role, reason string, held walkedKeptCopy) {
	if h.kept.seq == 0 || held.seq < h.kept.seq {
		h.kept, h.role, h.reason = held, role, reason
	}
}

// finished records cursor, a drain cursor message a head read returned that found a walked copy
// finished, as the cursor h rests on, when it is newer than the one h rests on.
func (h *keptSweepHold) finished(cursor walkedKeptCopy) {
	if cursor.seq > h.finishedBy.seq {
		h.finishedBy = cursor
	}
}

// laneHasCopiesLeft reports whether role's kept lane holds a copy past its drain cursor, which a
// handover would offer its holder (readKeptLaneHead), read within roleKeepDrainWindow, and holds the
// next pass's walk (hold) at the oldest of walked, the lane's copies this pass's walk read in stream
// order, that the read cannot say is finished: the oldest past the cursor, and the oldest of all of
// a lane whose head read failed. A lane whose head cannot be read is reported as holding none,
// logged at debug, and the next pass reads it again. A copy at or below the cursor stays finished,
// since a walk only moves the cursor on, and a copy stored after this pass's walk has a sequence
// above all walked, so the next walk reads it. The hold is taken from the cursor whatever the head
// read says is left: a head read that a stream leader answered from older state than the walk read
// can say a lane holds nothing past its cursor while a walked copy is past it, and that copy holds
// the walk until a pass reads the lane whole. A role the walk read no copy of - a role a takeover
// record names, which the sweep hands over whatever its lane holds - costs no read and holds
// nothing. A cursor that found a walked copy finished is one the next walk start rests on, so it is
// recorded in hold (keptSweepHold.finished) for the next pass to read back.
func laneHasCopiesLeft(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, walked []walkedKeptCopy, hold *keptSweepHold) bool {
	if len(walked) == 0 {
		return false
	}
	headCtx, cancelHead := context.WithTimeout(ctx, roleKeepDrainWindow)
	head, err := readKeptLaneHead(headCtx, cfg.client, role)
	cancelHead()
	if err != nil {
		hold.at(role, keptSweepHoldUnread, walked[0])
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep could not read a role's kept lane",
			slog.String("role", role),
			slog.String("error", err.Error()))
		return false
	}
	if head.cursorSeq != 0 && walked[0].seq <= head.cursor.Kept {
		hold.finished(walkedKeptCopy{seq: head.cursorSeq, stored: head.written})
	}
	if first := slices.IndexFunc(walked, func(c walkedKeptCopy) bool { return c.seq > head.cursor.Kept }); first >= 0 {
		hold.at(role, keptSweepHoldLeft, walked[first])
	}
	if !head.left {
		return false
	}
	cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep found copies left on a role's kept lane",
		slog.String("role", role),
		slog.Uint64("kept", head.cursor.Kept),
		slog.Uint64("last", head.last))
	return true
}

// advance moves where s's next walk starts after a pass that completed - its walk read to the
// stream's end and ctx did not end - from walk, what that walk read, and hold, what the pass's
// lane-head reads left: to hold's copy when there is one, past the walk's last copy otherwise, and
// nowhere when the walk read none. It raises the message the next pass reads back (s.mark) to the
// newest of itself, the copy it moved the start to and the cursor hold rests on, so mark stays the
// newest message any completed pass since the last reset rested on and never goes back. A pass that
// did not complete never moves either. It sets the age of the copy the next walk is held at, by the
// listener's clock against the time the stream stored it, 0 when no copy holds it
// (envoy_role_kept_sweep_hold_age_seconds), and names at WARN the role whose lane holds it when that
// copy is roleKeepSweepHoldWarnAge old or older, once each pass, with the reason it holds the walk.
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
	if age >= roleKeepSweepHoldWarnAge {
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep's walk is held back at a copy two hours old or older",
			slog.String("role", hold.role),
			slog.String("reason", hold.reason),
			slog.Uint64("sequence", hold.kept.seq),
			slog.Duration("age", age))
	}
	cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep walked the kept copies",
		slog.Uint64("from", from),
		slog.Int("walked", walk.copies),
		slog.Uint64("next", s.from))
}

// handOverSweptLane is one handover the sweep started, for a caller holding role's guard: it hands
// role's kept lane over within roleKeepHandoverWindow on the listener's clock (handOverKeptRole),
// after the passes of records, the role's takeover records that are not finished as the sweep
// listed them (handOverTakenRole), logs it where every failed handover is logged
// (reportKeptRoleDrain), and returns the sequence the role's wake read starts from
// (raiseKeptRoleWake), 0 for a handover after which the role's wake report is not raised again.
// That sequence is the copy inside its hour the handover's walk with no holder stopped at, when
// the handover's last pass resolved no live holder - roles.Unclaimed or roles.Lapsed
// (roleKeepable). A resolution that did not answer raises none, since it says nothing about
// whether the role has a live holder; the handovers the claim route, a keep and a registration
// start raise none either, so the reports that follow the one a keep raises are the sweep's
// alone, one for each interval. It makes no read for the wake itself: its caller gives the role's
// guard back first, so no handover of the role waits on that read, and keeps its sweep slot
// through the read and gives it back after it (sweepKeptRoleLanes).
func handOverSweptLane(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, records []bus.StoredTakeoverRecord) uint64 {
	handoverCtx, cancel := context.WithTimeout(ctx, roleKeepHandoverWindow)
	defer cancel()
	handover, err := handOverTakenRole(handoverCtx, cfg, role, records)
	reportKeptRoleDrain(cfg, role, err)
	if !roleKeepable(roles.Resolution{State: handover.resolved}) {
		return 0
	}
	return handover.waiting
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

// raiseKeptRoleWake raises role's wake report again when role's kept lane, read from the copy at
// from - the first copy still inside its hour, where the handover's walk with no holder stopped -
// holds a copy the listener kept with at least twenty minutes of its hour left
// (keptLaneWakesItsRole). The report is published once, under the message id of the interval the
// listener's clock falls in (publishSweptRoleWake), so every listener that sweeps the lane in that
// interval names the same report and the stream stores one. A lane whose copies read nothing that
// answers is passed over under a debug line, and the next sweep reads it again. It runs after the
// sweep's handover of the role has given back the role's guard, so neither this read, which can
// take up to roleKeepDrainWindow, nor the report's publish holds up a handover of the role that
// the claim route, a keep or a registration started; it runs under that handover's sweep slot,
// which is given back after it (sweepKeptRoleLanes).
func raiseKeptRoleWake(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, from uint64) {
	now := cfg.now()
	readCtx, cancel := context.WithTimeout(ctx, roleKeepDrainWindow)
	wakes, err := keptLaneWakesItsRole(readCtx, cfg.client, role, from, now)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelDebug, "listener kept role sweep could not read the copies that wake a role",
				slog.String("role", role),
				slog.String("error", err.Error()))
		}
		return
	}
	if wakes {
		publishSweptRoleWake(ctx, cfg.client, cfg.logger, role, now)
	}
}

// keptLaneWakesItsRole reports whether role's kept lane holds, from the copy stored at from on and
// within roleKeepScanMax copies, a copy the listener kept (any kind but bus.KeptCopyOutbox) whose
// age at now is at most roleKeepWakeAge - a copy of Dispatch's delivery of a post the publish
// route kept (bus.KeptCopyDispatchDelivery) among them, whose keep raised the role's wake as every
// keep of the route does. The read goes forward because the stream reads no message before a
// sequence; a lane's copies grow younger along it, so the read ends at the first copy that wakes
// the role. An outbox copy wakes nothing, as the outbox's own keep raises no report, and a copy
// whose role no read can tell (readRoleFrame) wakes nothing either, as the walk ends it, nor does a
// withdrawal mark (isWithdrawnFrame), which the walk ends and forwards to no one. A copy is read
// field by field, as the walk reads it (roleFrame.envelope), so a copy the walk forwards wakes the
// role, an expects_reply word this build does not know among it.
func keptLaneWakesItsRole(ctx context.Context, client *bus.Client, role string, from uint64, now time.Time) (bool, error) {
	subject := bus.KeptRoleSubject(role)
	next := from
	for range roleKeepScanMax {
		stored, err := client.NextStoredMessage(ctx, subject, next)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read role %s's kept lane from %d: %w", role, next, err)
		}
		next = stored.Sequence + 1
		if now.Sub(stored.Time) > roleKeepWakeAge {
			continue
		}
		frame, err := readRoleFrame(stored.Data)
		if err != nil {
			continue
		}
		if item := frame.envelope(); bus.ClassifyKeptCopy(item) != bus.KeptCopyOutbox && !isWithdrawnFrame(item, stored.MsgID, role) {
			return true, nil
		}
	}
	return false, nil
}
