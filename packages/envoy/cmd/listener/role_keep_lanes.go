// A role's kept lanes, their discovery, and the handover that walks them in turn.

package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
)

// keptLane identifies a role's default lane (zero keepFor) or a lane of one requested keep time.
type keptLane struct {
	role    string
	keepFor time.Duration
}

// keptLaneOf reads the lane that carried a copy, not a cursor or an expiry notice.
func keptLaneOf(subject string) (keptLane, bool) {
	role, keepFor, ok := bus.ParseKeptRoleSubject(subject)
	return keptLane{role: role, keepFor: keepFor}, ok
}

// subject is the subject that holds the lane's copies in their store order.
func (l keptLane) subject() string {
	if l.keepFor == 0 {
		return bus.KeptRoleSubject(l.role)
	}
	return bus.KeptRoleForSubject(l.keepFor, l.role)
}

// cursorSubject is the subject shared by the walks of this lane alone.
func (l keptLane) cursorSubject() string {
	if l.keepFor == 0 {
		return bus.KeptRoleCursorSubject(l.role)
	}
	return bus.KeptRoleForCursorSubject(l.keepFor, l.role)
}

// keptRoleLanes lists the default lane followed by the existing keep-time lanes in keep-time
// order. Discovery is bounded by roleKeepDrainWindow on the listener's clock. The default lane
// is returned even if discovery fails. A lookup lost with its connection is sent again within that
// window once the connection is back. guard is the role's guard its caller holds, which marks ctx
// with the guard's mark (bus.WithLockHeld), so a lookup made while the connection is down answers
// at once, and the wait for the connection is made with the guard let go, within the same window;
// discovery answers the loss once that window ends with the connection still down, with the guard
// taken again, or with the guard let go where it could not take it again.
func keptRoleLanes(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, guard *keptRoleGuard) ([]keptLane, error) {
	readCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepDrainWindow)
	var subjects map[string]uint64
	var err error
	for {
		subjects, err = cfg.client.KeptRoleForLaneSubjects(readCtx, role)
		if !errors.Is(err, bus.ErrRequestLostWithConnection) || readCtx.Err() != nil {
			break
		}
		guard.letGo()
		back := bus.Reconnected(readCtx, err)
		if !guard.retake(ctx) || !back {
			break
		}
	}
	cancel()
	lanes := make([]keptLane, 1, 1+len(subjects))
	lanes[0].role = role
	for subject, count := range subjects {
		lane, ok := keptLaneOf(subject)
		if count > 0 && ok && lane.role == role && lane.keepFor > 0 {
			lanes = append(lanes, lane)
		}
	}
	slices.SortFunc(lanes[1:], func(a, b keptLane) int { return cmp.Compare(a.keepFor, b.keepFor) })
	return lanes, err
}

// handOverKeptRole discovers and walks the role's lanes under guard, the role's guard its caller
// holds (drainKeptRole, handOverTakenRole). It still offers the default lane if discovery of the
// keep-time lanes fails, including when discovery reaches roleKeepDrainWindow before the handover's
// own context ends. Its error is handOverKeptLanes', with discovery's failure in it while that
// context has not ended.
//
// Its context-taking calls on the main client carry the guard mark (bus.WithLockHeld): a call made
// while that connection is down sends nothing and answers the loss at once, and a stored write whose
// answer the loss took is not sent again under the guard (bus.Client's sendStored). A discovery, a
// read, a resolution, a walk or a claim record read that answers the loss
// (bus.ErrRequestLostWithConnection) lets the guard go while the handover waits for the
// connection, and takes it again once the connection is back (keptRoleGuard.awaitReconnect); a
// discovery waits so within its own window (keptRoleLanes), a read made while the connection was
// down is made again at once, and every other call goes on as after any failed call
// (keptLaneHandover.pass). A handover that cannot take the guard again ends with the loss. A
// walk's forward carries the mark too (cfg.forwardAndWait, startRoleForward), so a forward made
// while the connection is down sends nothing and ends the walk with the loss, which the pass waits
// out with the guard let go, and a report of a walk's that publishes runs off the guard
// (keptRoleGuard.owe), waited for only with the guard let go. Once sent, the forward's answer wait
// ends at the drop (bus.PendingForward.Wait), not at the handover's window.
func handOverKeptRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, now func() time.Time, guard *keptRoleGuard) error {
	ctx = bus.WithLockHeld(ctx)
	lanes, err := keptRoleLanes(ctx, cfg, role, guard)
	if !guard.held {
		return err
	}
	_, walkErr := handOverKeptLanes(ctx, cfg, lanes, now, guard)
	if err == nil || ctx.Err() != nil {
		return walkErr
	}
	var failure *keptRoleDrainError
	if !errors.As(walkErr, &failure) {
		failure = &keptRoleDrainError{}
	}
	failure.discovery = err
	return failure
}

// handOverKeptLanes walks the lanes in order under guard, their role's guard, one pass per lane
// per turn. A lane that must pause waits while the other lanes are walked. Each lane's
// result can inform a wake without changing whether any other lane is walked. Results
// come in completion order, followed by the lanes still running when the context ended. Its
// error holds each lane's failure that still stands at its end (keptRoleDrainError), and is nil
// where none does. Its passes' calls carry the guard mark (bus.WithLockHeld), and a pass lets the
// guard go across each wait for the main client's connection (keptLaneHandover.pass); once the
// handover could not take the guard again, no lane is walked further.
func handOverKeptLanes(ctx context.Context, cfg listenerDeliveryHandlerConfig, lanes []keptLane, now func() time.Time, guard *keptRoleGuard) ([]keptLaneOutcome, error) {
	ctx = bus.WithLockHeld(ctx)
	walks := make([]keptLaneHandover, len(lanes))
	outcomes := make([]keptLaneOutcome, 0, len(lanes))
	for i, lane := range lanes {
		walks[i] = keptLaneHandover{lane: lane, cfg: &cfg, now: now, guard: guard}
	}
	clk := cfg.clk()
rounds:
	for {
		var earliest time.Time
		var ready bool
		for i := range walks {
			walk := &walks[i]
			if walk.done {
				continue
			}
			if ctx.Err() != nil {
				break rounds
			}
			if walk.due.IsZero() || !clk.Now().Before(walk.due) {
				walk.done = walk.pass(ctx)
				if walk.done {
					outcomes = append(outcomes, keptLaneOutcome{lane: walk.lane, handover: walk.outcome})
					if !guard.held {
						break rounds
					}
					continue
				}
				walk.due = time.Time{}
				if walk.pause > 0 {
					walk.due = clk.Now().Add(walk.pause)
				}
			}
			if walk.due.IsZero() {
				ready = true
			} else if earliest.IsZero() || walk.due.Before(earliest) {
				earliest = walk.due
			}
		}
		if ready {
			continue
		}
		if earliest.IsZero() {
			break
		}
		if wait := earliest.Sub(clk.Now()); wait > 0 && clk.Sleep(ctx, wait) != nil {
			break
		}
	}

	failure := endedKeptRoleDrain(ctx)
	for i := range walks {
		walk := &walks[i]
		if !walk.done {
			outcomes = append(outcomes, keptLaneOutcome{lane: walk.lane, handover: walk.outcome})
		}
		if lane := walk.failure(); lane.err != nil {
			failure.lanes = append(failure.lanes, lane)
		}
	}
	if len(failure.lanes) == 0 {
		return outcomes, nil
	}
	return outcomes, failure
}

// keptLaneOutcome pairs a lane with its handover result so the sweep can find the copy to read.
type keptLaneOutcome struct {
	lane     keptLane
	handover keptRoleHandover
}

// keptRoleHandover is how one handover of a role's kept lane ended (handOverKeptLanes): what its
// last pass found, which the sweep reads to decide whether the role's wake report is raised again
// (sweepKeptRoleLanes).
type keptRoleHandover struct {
	// resolved is the state the last pass's resolution of the role's holder found, empty when
	// that pass resolved nothing: its lane held nothing left, or the resolution did not answer.
	resolved roles.State
	// waiting is the stream sequence of the copy the last pass's walk with no live holder stopped
	// at (roleKeepDrainResult.waiting), 0 when that walk stopped at none.
	waiting uint64
}

// keptRoleDrainError is the error of a handover of a role's kept lanes that ended with a failure
// still standing (handOverKeptLanes, handOverKeptRole), which its report reads to decide the level
// of each (reportKeptRoleDrain). Its text is its failures' own, discovery's first, one to a line.
type keptRoleDrainError struct {
	// discovery is the failure of the discovery of the role's keep-time lanes (keptRoleLanes),
	// whose lanes the handover did not hand over.
	discovery error
	lanes     []keptLaneFailure
	// shutDown is whether the listener's shutdown had ended the handover (handoverShutDown), and
	// windowEnded whether its window had.
	shutDown, windowEnded bool
}

// keptLaneFailure is one lane's failure that still stands at the end of its handover
// (keptLaneHandover.failure): what failed, its error, and whether the walk it is from left a copy
// it forwarded, or sent the dead letter of, unconfirmed (roleKeepDrainResult.unconfirmed).
type keptLaneFailure struct {
	failed      string
	err         error
	unconfirmed bool
}

// keptLaneWalkFailed names a walk's failure where a read's is named by its line (retry).
const keptLaneWalkFailed = "listener kept role drain could not walk the role's kept lane"

// endedKeptRoleDrain is the error of a handover whose context is ctx, with no failure in it yet.
func endedKeptRoleDrain(ctx context.Context) *keptRoleDrainError {
	return &keptRoleDrainError{shutDown: handoverShutDown(ctx), windowEnded: errors.Is(ctx.Err(), context.DeadlineExceeded)}
}

func (e *keptRoleDrainError) Error() string { return errors.Join(e.Unwrap()...).Error() }

func (e *keptRoleDrainError) Unwrap() []error {
	errs := make([]error, 0, 1+len(e.lanes))
	if e.discovery != nil {
		errs = append(errs, e.discovery)
	}
	for _, lane := range e.lanes {
		errs = append(errs, lane.err)
	}
	return errs
}

// keptLaneHandover keeps one lane's result and retry state between passes so other lanes can
// be walked during its pause. Its caller holds the role's guard (drainKeptRole, sweepKeptRoleLanes).
//
// Each pass opens by reading the lane and its drain cursor (readKeptLaneHead) within
// keptLaneHeadReadBound, resolves the role's holder as every other read of this build does
// (roles.ResolveHolder), with the claim and the holder's session record read from the buckets'
// stream leaders (leaderRoleClaims, cachedThenLeaderHolderSessions), within roleKeepHolderBound
// only when that lane holds copies its cursor has not reached, and walks the lane for the holder
// it found, handing that walk the head it read (walkKeptRole). The lane is read before the holder,
// so a pass that finds the lane empty ends the handover with no resolution at all: every claim the
// claim route grants starts a handover, as do that route's refresh of a claimant it read not live
// and every registration that makes a holder live again, for each role of that session, and most
// roles have nothing kept for them, which would otherwise cost each of those starts a claim read
// and a session read, made from a goroutine its own answer has already outlived. The resolution is
// taken after the pause the walk before it earned rather than before it: a holder resolved before
// that pause can have released the role while it ran, and a walk started for it would find that
// out only at its first read of the role's claim record (roleKeepDrainHolds), ending as a walk
// that forwarded nothing and spending one of the handover's idle walks.
//
// A resolution that finds no live holder - roles.Unclaimed, or roles.Lapsed - walks the lane with
// no holder instead: the walk ends each copy whose keep window ended, and a copy under a dead-letter
// claim it takes over, and stops at the first other copy, which is inside its keep window and waits
// for the role's next live holder (roleKeepCopyWaits). That stop ends the lane's handover, as a drained
// lane does, which is what the keep that stored a copy for a role nobody holds wants: the walk reads
// the copy it kept and stops there. So a copy ends at the end of its keep window whether or not any
// session holds the role, and the sweep reads where the walk stopped to decide whether the role's
// wake report is raised again (keptRoleHandover).
//
// One walk of the lane is bounded - roleKeepDrainMax forwards, roleKeepScanMax copies read,
// roleKeepDrainWindow of time - and nothing but a claim the claim route grants, that route's
// refresh of a claimant that was not live, a keep, a registration that makes a holder live again
// or a sweep ever starts a handover. A keep happens only while a role has no live holder, a live
// holder claims no second time and its heartbeats start no handover, so a bound a walk stops on
// would strand the copies behind it on the lane until they aged out unread, with every one of their
// senders answered 202 kept. The handover walks the lane again instead, for
// the role's holder as it is then, until the lane is drained, a walk with no holder stops at a
// copy inside its keep window, or the walks stop making progress (roleKeepDrainIdleRounds). What
// ended the walk says how long that lane pauses before its next turn: a drained lane, and a copy
// a walk with no holder stopped at, end the lane's handover. A walk the budget or the scan ended
// needs no pause, since the copies behind it have senders answered 202 kept. A busy keep-time lane
// ends its handover, but the default lane pauses for the other walk's claim to expire. A walk whose
// holder moved needs no pause before the next pass resolves the holder again.
//
// A walk that failed is not one that made no progress: it is waited out on a widening cadence
// (roleKeepDrainBackoff) and its error is carried out of the handover. A walk or a read the
// server refused under the listener's grant (bus.ErrPublishDenied) is the exception: the server
// refuses it again however often it is sent, so the handover ends with the walk or the read that
// met the refusal, carrying it out, rather than holding the role's guard until its window ends,
// and the lane is left to the role's next claim and to the sweep. A refused cursor write is named
// as soon as the client records the refusal (sendStored), not when its publish's wait ends. A walk
// whose read of the role's claim record did not answer is a walk that failed (roleKeepDrainHolds),
// so the pass after its pause resolves the holder again rather than forwarding on a claim no read
// answered. A read that did not answer - the lane head's, on whichever pass it was made, or the
// holder's resolution behind one - says nothing about the holder, so the role's claim record
// decides whether the handover reads again (retry, readRoleClaimHolder): a record naming a
// session, live or lapsed, is a lane
// whose copies have a holder waiting, so the read is waited out the same way, on any pass
// including the first, and its failure is carried out too, which lifts a handover that ends still
// failing above debug; a role no record names - and a record that could not be read either, which
// shows no holder waiting - is the keep's own case, a copy kept for a role nobody holds or for a
// claim no read answered, so the handover ends with nothing to report, leaving the lane to the
// role's next claim and to the sweep (sweepKeptRoleLanes), and says so at WARN, naming the read
// that failed - one that did not answer, or answered something that does not decode - the window
// it was given and its error. A resolution that failed still walks the lane with no holder before
// the record decides, since a copy whose keep window ended needs no holder to end; that walk ends the
// handover only where it drained the lane, and there it writes a WARN line naming the resolution
// that failed, since no read of the record follows to say why the walk had no holder. That record
// is read under listenerClaimReadTimeout and not under ctx, since a handover whose window
// ended inside a read still decides by the record whether that read's failure is carried out; the
// listener's shutdown, which cancels ctx, is asked before the read and after it.
//
// The one failure carried out of nothing is a read's, or a walk's that forwarded nothing it did
// not confirm, that the shutdown made itself (shutdownOwnFailure): the listener's shutdown cancels
// its handovers (roleKeepGuards.end, sweepKeptRoleLanes), where an Error line would raise one on
// every deploy. A deadline is not a shutdown, and this window usually ends inside a read, whose
// failure it carries out as any other pass does. A failure that the shutdown finds standing, in a
// pause or in a later read, is carried out, and its report decides its level (reportKeptRoleDrain).
//
// The handover reports only a failure that still stands at its end: the error of its last walk,
// the walk with no holder included, or, while that walk has not failed, that of the read it was
// still retrying when its time ran out, so either is logged where every failed handover is
// (reportKeptRoleDrain). A pass that reads again drops the read before it, and a pass whose read
// of the lane answers drops the failure of the walk before it too, unless that walk left a copy it
// forwarded, or sent the dead letter of, unconfirmed: the answer says nothing of that copy, whose
// confirm can still be missing from a cursor that answers (roleKeepLaneCursor.confirm), so that
// failure stands until a later walk sets the lane's result. ctx - roleKeepHandoverWindow in the
// listener - bounds the whole handover, pauses included.
//
// A read, a resolution, a walk or a claim record read that answers the loss of the main client's
// connection (bus.ErrRequestLostWithConnection) lets guard go while the pass waits for the
// connection, and takes it again once the connection is back (keptRoleGuard.awaitReconnect): the
// pass then goes on as after any other failure of that call, a read to retry, a walk to wait out,
// and a walk whose cursor write that wait settled as stored no longer stands. A lane read or a
// resolution that sent nothing, the connection reading down when it was made (bus.RequestUnsent),
// is made again at once instead: the bus reads the connection down when a read of its state does
// not answer within bus.ConnLockWait, which a loaded machine causes with the connection up, and a
// resolution that did not answer leaves a role no record names with no wake report from this pass
// (retry, sweptRoleHandover). A cursor write of the walk's that the bus refused unsent, its release
// of its claim or its confirm, is sent again there as soon as the connection is back, before the
// guard is taken again, so the claim holds the lane no longer than the outage, whoever holds the
// guard by then; a confirm that then lands no longer stands either, while a walk that released its
// claim still failed. A wait that ends with the connection still down - ctx ended, the client
// stopped or its dial of a replacement failed - leaves that write unsent, and the claim then holds
// the lane until it is older than bus.KeptRoleClaimWindow. A pass that could not take the guard
// again ends with the loss, and so does the handover (handOverKeptLanes).
//
// now is the clock a copy's age is measured against, the listener's own (cfg.now, which main.go
// sets to time.Now) wherever the claim route, a registration, a keep or the sweep starts the
// handover: a test moves it rather than keeping a copy for an hour, since the age is taken from
// the stream's own store time, which no caller may choose. An outstanding claim's age is measured
// the same way, against the time the stream stored the cursor that carries it.
type keptLaneHandover struct {
	lane         keptLane
	cfg          *listenerDeliveryHandlerConfig
	now          func() time.Time
	guard        *keptRoleGuard
	err, readErr error
	// unconfirmed is whether the walk whose failure err is left a copy it forwarded, or sent the
	// dead letter of, unconfirmed (roleKeepDrainResult.unconfirmed), and read the line of the read
	// whose failure readErr is (retry).
	unconfirmed    bool
	read           string
	idle           int
	backoff, pause time.Duration
	// outcome is what the pass under way has found, which the handover returns at its end.
	outcome keptRoleHandover
	due     time.Time
	done    bool
}

// failure is the failure this handover reports at every exit, by the rule above.
func (s *keptLaneHandover) failure() keptLaneFailure {
	if s.err != nil {
		return keptLaneFailure{failed: keptLaneWalkFailed, err: s.err, unconfirmed: s.unconfirmed}
	}
	return keptLaneFailure{failed: s.read, err: s.readErr}
}

// waitOut earns the next of this handover's widening pauses (roleKeepDrainBackoff).
func (s *keptLaneHandover) waitOut() {
	s.backoff = roleKeepDrainBackoff(s.backoff)
	s.pause = s.backoff
}

// handoverShutDown reports whether the listener's shutdown, and not a deadline, ended ctx.
func handoverShutDown(ctx context.Context) bool { return errors.Is(ctx.Err(), context.Canceled) }

// shutdownOwnFailure reports whether err, the failure of a read or walk that the listener's
// shutdown ended, is the shutdown's own and no fault: its cancellation, or a publish it left
// unconfirmed (bus.ErrPublishUnconfirmed). A stored request whose publish NATS disconnected during
// returns that error alone once its context ends, with no cancellation in it. A failure its
// connection caused (unanswered) or the grant refused is not, whatever else it holds.
func shutdownOwnFailure(err error) bool {
	return (errors.Is(err, context.Canceled) || errors.Is(err, bus.ErrPublishUnconfirmed)) &&
		!unanswered(err) && !errors.Is(err, bus.ErrPublishDenied)
}

// retry is what a pass does with a read that failed - it did not answer, or answered something
// that does not decode: it writes a line for that read and reports whether this handover reads
// again, which the rule above decides. Where it does not read again because no claim record
// names a holder, the handover returns no error of that read's (failure), so that exit logs the
// read at WARN: the role's next claim and the sweep then take the lane over with nothing else to
// say why. bound is the window the read was given, not how long it took: ctx, or a holder
// session read's roleHolderReadTimeout, can end it sooner, and a read that does not decode ends
// at once. A lane whose cursor does not decode, which any publisher on notifications.> can
// write, has this WARN written at every handover of a role no record names, the one each keep
// for that role starts included.
func (s *keptLaneHandover) retry(ctx context.Context, line string, bound time.Duration, cause error) bool {
	role := s.lane.role
	s.cfg.logger.LogEvent(slog.LevelDebug, line,
		slog.String("role", role),
		slog.String("error", cause.Error()))
	if errors.Is(cause, bus.ErrPublishDenied) {
		s.readErr, s.read = cause, line
		return false
	}
	if handoverShutDown(ctx) {
		if !shutdownOwnFailure(cause) {
			s.readErr, s.read = cause, line
		}
		return false
	}
	claimed, _, claimErr := readRoleClaimHolder(context.WithoutCancel(ctx), *s.cfg, role)
	for lostConnection(claimErr) != nil && s.guard.awaitReconnect(ctx, *s.cfg, claimErr) {
		claimed, _, claimErr = readRoleClaimHolder(context.WithoutCancel(ctx), *s.cfg, role)
	}
	if !s.guard.held {
		s.readErr, s.read = claimErr, line
		return false
	}
	if handoverShutDown(ctx) {
		if !shutdownOwnFailure(cause) {
			s.readErr, s.read = cause, line
		}
		return false
	}
	if claimErr == nil && claimed != "" {
		s.readErr, s.read = cause, line
		s.waitOut()
		return true
	}
	s.cfg.logger.LogEvent(slog.LevelWarn, "listener kept role drain left the lane to the role's next claim",
		slog.String("role", role),
		slog.String("read", line),
		slog.Duration("bound", bound),
		slog.String("error", cause.Error()),
		slog.Bool("claim_read_failed", claimErr != nil))
	return false
}

// outlasts lets the role's guard go across the wait for the main client's connection that err, a
// call of this pass, lost (keptRoleGuard.awaitReconnect), where err is that loss, and reports
// whether the pass goes on: false once the handover holds the guard no more.
func (s *keptLaneHandover) outlasts(ctx context.Context, err error) bool {
	if lostConnection(err) == nil {
		return true
	}
	s.guard.awaitReconnect(ctx, *s.cfg, err)
	return s.guard.held
}

// pass reads and walks the lane once. It reports whether the handover ended and otherwise
// sets the pause before the next turn.
func (s *keptLaneHandover) pass(ctx context.Context) bool {
	role, cfg := s.lane.role, s.cfg
	// unresolved is the line a pass writes for a resolution of the role's holder that failed
	// (retry), which the WARN of a walk with no holder that drained the lane names too, and
	// laneRead the one it writes for a read of the lane that failed.
	const (
		unresolved = "listener kept role message could not resolve the role's holder"
		laneRead   = "listener kept role message could not read the role's kept lane"
	)
	// Past that pause, the read before this pass is behind this handover, answered or not,
	// and so is what the pass before this one found.
	s.readErr, s.read, s.outcome = nil, "", keptRoleHandover{}
	readHead := func() (keptLaneHead, error) {
		headCtx, cancelHead := context.WithTimeout(ctx, keptLaneHeadReadBound())
		defer cancelHead()
		return readKeptLaneHead(headCtx, cfg.client, s.lane)
	}
	head, headErr := readHead()
	// A read made while the connection was down sent nothing: once the connection is back it is
	// made again at once, as a read that waited for the connection would have been sent. A read
	// whose reply the loss took is retried as any failed read is.
	for lostConnection(headErr) != nil {
		back := s.guard.awaitReconnect(ctx, *cfg, headErr)
		if !s.guard.held {
			s.readErr, s.read = headErr, laneRead
			return true
		}
		if !back || !bus.RequestUnsent(headErr) {
			break
		}
		head, headErr = readHead()
	}
	if headErr != nil {
		return !s.retry(ctx, laneRead, keptLaneHeadReadBound(), headErr)
	}
	// The lane answered, so the failure of the walk before this pass no longer stands, unless
	// that walk left a copy unconfirmed (the rule above).
	if !s.unconfirmed {
		s.err = nil
	}
	if !head.left {
		return true
	}
	resolve := func() (roles.Resolution, error) {
		holderCtx, cancelHolder := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepHolderBound())
		defer cancelHolder()
		return roles.ResolveHolder(holderCtx, leaderRoleClaims{cfg.registry}, cachedThenLeaderHolderSessions{cfg.sessions, cfg.clk()}, role)
	}
	resolved, holderErr := resolve()
	// A resolution made while the connection read down sent nothing, as a read of the lane above:
	// once the connection is back it is made again at once. One whose reply the loss took goes on
	// as any resolution that did not answer.
	for lostConnection(holderErr) != nil {
		back := s.guard.awaitReconnect(ctx, *cfg, holderErr)
		if !s.guard.held {
			s.readErr, s.read = holderErr, unresolved
			return true
		}
		if !back || !bus.RequestUnsent(holderErr) {
			break
		}
		resolved, holderErr = resolve()
	}
	// The walk forwards to a live holder alone, and walks with no holder for every other
	// resolution, one that did not answer included.
	var (
		holder string
		entry  session.SessionEntry
	)
	if holderErr == nil {
		s.outcome.resolved = resolved.State
		if resolved.State == roles.Live {
			holder, entry = resolved.Holder, resolved.Entry
		}
	}
	result, err := walkKeptRole(ctx, *cfg, s.lane, holder, entry, head, s.now, s.guard.owe)
	failure := walkFailure(err)
	s.err, s.unconfirmed = failure, result.unconfirmed
	s.outcome.waiting = result.waiting
	// A walk the listener's shutdown ended on its own failure is as quiet as a read it ended
	// (retry), unless it left a copy it forwarded or sent the dead letter of unconfirmed, which the
	// next walk sends the dead letter of again, or forwards again where the delivery ledger holds
	// no record of this walk's forward (walkKeptRole).
	if failure != nil && !result.unconfirmed && handoverShutDown(ctx) {
		if shutdownOwnFailure(failure) {
			s.err = nil
		}
		return true
	}
	// A walk the grant refused ends the handover whatever else this pass found, a holder
	// resolution that did not answer included: the grant refuses the walk again however often
	// the lane is walked.
	if errors.Is(failure, bus.ErrPublishDenied) {
		return true
	}
	// A walk that lost its connection, or found it down, or whose release of its claim the bus
	// refused unsent, waits for it with the guard let go, which sends that release again, and is
	// then waited out as any failed walk is; one whose last cursor write that wait found stored
	// (settleConfirm), or sent again and saw land (unsentCursorWrite), left nothing unconfirmed, so
	// its failure no longer stands.
	if !s.outlasts(ctx, err) {
		return true
	}
	if cursorWriteSettled(err) {
		s.err, s.unconfirmed = nil, false
	}
	if result.end == roleKeepLaneBusy && s.lane.keepFor != 0 {
		return true
	}
	progressed := result.forwarded > 0 || result.ended > 0
	if progressed {
		s.idle, s.backoff = 0, 0
	}
	if holderErr != nil {
		if result.end != roleKeepLaneDrained {
			return !s.retry(ctx, unresolved, roleKeepHolderBound(), holderErr)
		}
		// A walk with no holder that drained the lane ends the handover with no read of the
		// role's claim record (retry), so this line is the one that says why it had no holder:
		// the dead letter it sent for a copy whose hour ended can say that no session held the
		// role while one did.
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role drain walked the role's copies with no holder because the holder lookup failed",
			slog.String("role", role),
			slog.String("read", unresolved),
			slog.Duration("bound", roleKeepHolderBound()),
			slog.String("error", holderErr.Error()))
	}
	switch result.end {
	case roleKeepLaneDrained, roleKeepCopyWaits:
		return true
	case roleKeepDrainFailed:
		s.waitOut()
		return false
	case roleKeepLaneBusy:
		s.pause = bus.KeptRoleClaimWindow
		if faults := cfg.takeoverFaults.faults(); faults.laneBusyPause > 0 {
			s.pause = faults.laneBusyPause
		}
	case roleKeepWorkLeft, roleKeepHolderMoved:
		s.pause = 0
	}
	if progressed {
		return false
	}
	if s.idle++; s.idle >= roleKeepDrainIdleRounds {
		cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain gave the lane up with copies left on it",
			slog.String("role", role),
			slog.String("session_id", holder),
			slog.Int("idle_walks", s.idle))
		return true
	}
	return false
}
