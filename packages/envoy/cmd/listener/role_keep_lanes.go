package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
)

type keptLane struct {
	role         string
	keepFor      time.Duration
	ordinaryOnly bool
}

func (l keptLane) unreadCursor() error {
	return &bus.UnreadableSubjectError{Stream: bus.Stream, Subject: l.cursorSubject()}
}

func keptLaneOf(subject string) (keptLane, bool) {
	role, keepFor, ok := bus.ParseKeptRoleSubject(subject)
	return keptLane{role: role, keepFor: keepFor, ordinaryOnly: strings.HasPrefix(subject, bus.KeptRoleOrdinaryPrefix)}, ok
}

func (l keptLane) subject() string {
	if l.ordinaryOnly {
		return bus.KeptRoleOrdinarySubject(l.role)
	}
	if l.keepFor == 0 {
		return bus.KeptRoleSubject(l.role)
	}
	return bus.KeptRoleForSubject(l.keepFor, l.role)
}

func (l keptLane) cursorSubject() string {
	if l.ordinaryOnly {
		return bus.KeptRoleOrdinaryCursorSubject(l.role)
	}
	if l.keepFor == 0 {
		return bus.KeptRoleCursorSubject(l.role)
	}
	return bus.KeptRoleForCursorSubject(l.keepFor, l.role)
}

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
	return keptLanesOf(role, subjects), err
}

func keptLanesOf(role string, subjects map[string]uint64) []keptLane {
	lanes := make([]keptLane, 1, 1+len(subjects))
	lanes[0].role = role
	for subject, count := range subjects {
		lane, ok := keptLaneOf(subject)
		if count > 0 && ok && lane.role == role && (lane.keepFor > 0 || lane.ordinaryOnly) {
			lanes = append(lanes, lane)
		}
	}
	slices.SortFunc(lanes[1:], func(a, b keptLane) int { return cmp.Compare(a.keepFor, b.keepFor) })
	return lanes
}

func handOverKeptRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, now func() time.Time, guard *keptRoleGuard) ([]keptLaneOutcome, error) {
	ctx = bus.WithLockHeld(ctx)
	lanes, err := keptRoleLanes(ctx, cfg, role, guard)
	if !guard.held {
		return nil, err
	}
	outcomes, walkErr := handOverKeptLanes(ctx, cfg, lanes, now, guard)
	if err == nil || ctx.Err() != nil {
		return outcomes, walkErr
	}
	var failure *keptRoleDrainError
	if !errors.As(walkErr, &failure) {
		failure = &keptRoleDrainError{}
	}
	failure.discovery = err
	return outcomes, failure
}

func handOverKeptLanes(ctx context.Context, cfg listenerDeliveryHandlerConfig, lanes []keptLane, now func() time.Time, guard *keptRoleGuard) ([]keptLaneOutcome, error) {
	ctx = bus.WithLockHeld(ctx)
	if i := slices.IndexFunc(lanes, func(lane keptLane) bool { return lane.ordinaryOnly }); i > 0 {
		lanes = slices.Clone(lanes)
		ordinary := lanes[i]
		copy(lanes[1:i+1], lanes[:i])
		lanes[0] = ordinary
	}
	walks := make([]keptLaneHandover, len(lanes))
	outcomes := make([]keptLaneOutcome, 0, len(lanes))
	for i, lane := range lanes {
		walks[i] = keptLaneHandover{lane: lane, cfg: &cfg, now: now, guard: guard, searched: cfg.roleKeepDrains.takeSearch(lane)}
	}
	clk := cfg.clk()
rounds:
	for {
		var earliest time.Time
		var ready bool
		var news <-chan struct{}
		awaits := func(walk *keptLaneHandover) {
			ready = ready || news != nil && news != walk.awaited.news
			news = walk.awaited.news
		}
		for i := range walks {
			walk := &walks[i]
			if walk.done {
				continue
			}
			if ctx.Err() != nil {
				break rounds
			}
			if walk.awaited != nil {
				select {
				case <-walk.awaited.news:
					walk.awaited = nil
				default:
					awaits(walk)
					continue
				}
			}
			if walk.due.IsZero() || !clk.Now().Before(walk.due) {
				ordinary := &walks[0]
				ordinaryPending := i > 0 && ordinary.lane.ordinaryOnly &&
					(!ordinary.done || ordinary.outcome.waiting != 0 || ordinary.failure().err != nil)
				walk.done = walk.pass(ctx, ordinaryPending)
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
			if walk.awaited != nil {
				awaits(walk)
				continue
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
		if earliest.IsZero() && news == nil {
			break
		}
		if !awaitKeptLane(ctx, clk, earliest, news) {
			break
		}
	}

	failure := endedKeptRoleDrain(ctx)
	for i := range walks {
		walk := &walks[i]
		if walk.awaited != nil && failure.windowEnded {
			walk.err = walk.awaited
		}
		if !walk.done {
			outcomes = append(outcomes, keptLaneOutcome{lane: walk.lane, handover: walk.outcome})
		}
		if lane := walk.failure(); lane.err != nil {
			failure.lanes = append(failure.lanes, lane)
			if lane.unread {
				cfg.roleKeepDrains.keepSearch(walk.lane, walk.searched)
			}
		}
	}
	if len(failure.lanes) == 0 {
		return outcomes, nil
	}
	return outcomes, failure
}

func awaitKeptLane(ctx context.Context, clk clock.Clock, due time.Time, news <-chan struct{}) bool {
	if news == nil {
		wait := due.Sub(clk.Now())
		return wait <= 0 || clk.Sleep(ctx, wait) == nil
	}
	var paused <-chan time.Time
	if !due.IsZero() {
		timer := clk.NewTimer(due.Sub(clk.Now()))
		defer timer.Stop()
		paused = timer.C()
	}
	select {
	case <-paused:
		return true
	case <-news:
		return true
	case <-ctx.Done():
		return false
	}
}

type keptLaneOutcome struct {
	lane     keptLane
	handover keptRoleHandover
}

type keptRoleHandover struct {
	resolved       roles.State
	waiting        uint64
	cursor         bus.KeptRoleCursor
	unsettled      bool
	unconfirmedGap bool
}

type keptRoleDrainError struct {
	discovery             error
	lanes                 []keptLaneFailure
	shutDown, windowEnded bool
}

type keptLaneFailure struct {
	failed              string
	err                 error
	unconfirmed, unread bool
}

const keptLaneWalkFailed = "listener kept role drain could not walk the role's kept lane"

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

func unreadLanes(err error) (unread []keptLaneFailure, others error) {
	var failure *keptRoleDrainError
	if !errors.As(err, &failure) {
		return nil, err
	}
	left := *failure
	left.lanes = nil
	for _, lane := range failure.lanes {
		if lane.unread {
			unread = append(unread, lane)
		} else {
			left.lanes = append(left.lanes, lane)
		}
	}
	if left.discovery == nil && len(left.lanes) == 0 {
		return unread, nil
	}
	return unread, &left
}

type keptLaneHandover struct {
	lane           keptLane
	cfg            *listenerDeliveryHandlerConfig
	now            func() time.Time
	guard          *keptRoleGuard
	err, readErr   error
	unconfirmed    bool
	read           string
	idle           int
	backoff, pause time.Duration
	searched       bus.KeptSearch
	awaited        *keptWalkAwaited
	outcome        keptRoleHandover
	due            time.Time
	done           bool
}

func (s *keptLaneHandover) failure() keptLaneFailure {
	unread := errors.Is(s.err, bus.ErrUnreadableSubject) || errors.Is(s.readErr, bus.ErrUnreadableSubject)
	if s.err != nil {
		return keptLaneFailure{failed: keptLaneWalkFailed, err: s.err, unconfirmed: s.unconfirmed, unread: unread}
	}
	return keptLaneFailure{failed: s.read, err: s.readErr, unread: unread}
}

func (s *keptLaneHandover) waitOut() {
	s.backoff = roleKeepDrainBackoff(s.backoff)
	s.pause = s.backoff
}

func handoverShutDown(ctx context.Context) bool { return errors.Is(ctx.Err(), context.Canceled) }

func shutdownOwnFailure(err error) bool {
	return (errors.Is(err, context.Canceled) || errors.Is(err, bus.ErrPublishUnconfirmed)) &&
		!unanswered(err) && !errors.Is(err, bus.ErrPublishDenied)
}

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
		if errors.Is(cause, bus.ErrUnreadableSubject) {
			return false
		}
		s.waitOut()
		return true
	}
	s.cfg.logger.LogEvent(slog.LevelWarn, "listener kept role drain left the lane to the role's next claim",
		slog.String("role", role),
		slog.String("read", line),
		slog.Duration("bound", bound),
		slog.String("error", cause.Error()),
		slog.Bool("claim_read_failed", claimErr != nil))
	s.outcome.unsettled = claimErr != nil
	return false
}

func (s *keptLaneHandover) outlasts(ctx context.Context, err error) bool {
	if lostConnection(err) == nil {
		return true
	}
	s.guard.awaitReconnect(ctx, *s.cfg, err)
	return s.guard.held
}

func (s *keptLaneHandover) awaitsWalk(awaited *keptWalkAwaited) (done bool) {
	if s.cfg.sweeping {
		return true
	}
	s.cfg.roleKeepDrains.walks.ask(awaited)
	s.awaited, s.pause = awaited, 0
	return false
}

func (s *keptLaneHandover) pass(ctx context.Context, ordinaryPending bool) bool {
	role, cfg := s.lane.role, s.cfg
	const (
		unresolved = "listener kept role message could not resolve the role's holder"
		laneRead   = "listener kept role message could not read the role's kept lane"
	)
	s.readErr, s.read, s.outcome = nil, "", keptRoleHandover{}
	readHead := func() (keptLaneHead, error) {
		headCtx, cancelHead := context.WithTimeout(ctx, keptLaneHeadReadBound())
		defer cancelHead()
		headCtx = bus.WithUnreadableUnreported(headCtx)
		head, err := readKeptLaneHead(headCtx, cfg.client, s.lane)
		cfg.roleKeepDrains.settleNote(headCtx, *cfg, s.lane)
		if head.cursorUnread {
			return goPastUnreadCursor(headCtx, *cfg, s.lane, head, err)
		}
		return head, err
	}
	head, headErr := readHead()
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
	if awaited, waits := errors.AsType[*keptWalkAwaited](headErr); waits {
		return s.awaitsWalk(awaited)
	}
	if headErr != nil && !head.newestUnread {
		return !s.retry(ctx, laneRead, keptLaneHeadReadBound(), cfg.roleKeepDrains.walks.recordUnread(s.lane, headErr))
	}
	if !s.unconfirmed {
		s.err = nil
	}
	if s.refusedNoticeWaits(head) {
		return true
	}
	if !head.left && !head.newestUnread && len(head.cursor.Gaps) == 0 {
		return true
	}
	resolve := func() (roles.Resolution, error) {
		holderCtx, cancelHolder := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepHolderBound())
		defer cancelHolder()
		return roles.ResolveHolder(holderCtx, leaderRoleClaims{cfg.registry}, cachedThenLeaderHolderSessions{cfg.sessions, cfg.clk()}, role)
	}
	var resolved roles.Resolution
	var holderErr error
	if cfg.sides.of(role).listener() {
		resolved, holderErr = resolve()
	}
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
	head.searched = s.searched
	head.ordinaryPending = ordinaryPending
	result, err := walkKeptRole(ctx, *cfg, s.lane, holder, entry, head, s.now, s.guard.owe)
	s.searched = result.searched
	failure := walkFailure(err)
	if head.newestUnread && newestKeptUnread(failure, s.lane) {
		if result.forwarded > 0 || result.ended > 0 {
			s.err, s.unconfirmed = nil, false
		}
		return !s.retry(ctx, laneRead, keptLaneHeadReadBound(), headErr)
	}
	s.err, s.unconfirmed = failure, result.unconfirmed
	s.outcome.waiting, s.outcome.cursor, s.outcome.unconfirmedGap = result.waiting, result.cursor, result.unconfirmedGap
	if failure != nil && !result.unconfirmed && handoverShutDown(ctx) {
		if shutdownOwnFailure(failure) {
			s.err = nil
		}
		return true
	}
	if errors.Is(failure, bus.ErrPublishDenied) {
		return true
	}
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
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role drain walked the role's copies with no holder because the holder lookup failed",
			slog.String("role", role),
			slog.String("read", unresolved),
			slog.Duration("bound", roleKeepHolderBound()),
			slog.String("error", holderErr.Error()))
	}
	switch result.end {
	case roleKeepLaneDrained, roleKeepCopyWaits:
		return true
	case roleKeepAwaitsWalk:
		return s.awaitsWalk(result.awaited)
	case roleKeepDrainFailed:
		if errors.Is(failure, bus.ErrUnreadableSubject) {
			return true
		}
		var refused *refusedExpiryNotice
		if errors.As(failure, &refused) {
			s.err = nil
			cfg.roleKeepDrains.refuseNotice(*cfg, s.lane, refused, s.now())
			return true
		}
		s.waitOut()
		return false
	case roleKeepLaneBusy:
		if result.deferredFor > 0 {
			s.pause = min(result.deferredFor, bus.KeptRoleClaimWindow)
		} else {
			s.waitOut()
		}
		if faults := cfg.takeoverFaults.faults(); faults.laneBusyPause > 0 {
			s.pause = faults.laneBusyPause
		}
		if head.cursor.ClaimOutstanding(head.written, s.now) {
			return false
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
		s.outcome.unsettled = true
		return true
	}
	return false
}

// refusedNoticeWaits reports whether the lane still waits out the pause that began when the stream
// refused the expiry notice of the lane's copy. It forgets the refusal once the lane no longer
// holds that copy.
func (s *keptLaneHandover) refusedNoticeWaits(head keptLaneHead) bool {
	refusal, found := s.cfg.roleKeepDrains.noticeRefusal(s.lane)
	if !found {
		return false
	}
	if !head.left || head.cursor.Finished(refusal.sequence) {
		s.cfg.roleKeepDrains.forgetNoticeRefusal(s.lane)
		return false
	}
	if !s.now().Before(refusal.retryAt) {
		return false
	}
	s.cfg.logger.LogEvent(slog.LevelDebug, "listener kept role drain left the lane until the pause after a refused expiry notice ends",
		slog.String("role", s.lane.role),
		slog.Uint64("sequence", refusal.sequence),
		slog.Time("retry_at", refusal.retryAt))
	return true
}
