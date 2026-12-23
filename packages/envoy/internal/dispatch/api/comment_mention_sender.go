package api

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/poolguard"
)

const mentionSendLanes = 8

const maxQueuedMentionSends = 4096

const mentionDrainTimeout = 10 * time.Second

const mentionReleaseTimeout = 5 * time.Second

const (
	mentionOrderRetryFirst = 50 * time.Millisecond
	mentionOrderRetryMax   = 2 * time.Second
)

var mentionOrderRetry = retry.Backoff{Base: mentionOrderRetryFirst, Cap: mentionOrderRetryMax}

type mentionSend struct {
	comment      model.Comment
	created      model.Event
	mention      ResolvedMention
	actor        model.Actor
	attempt      int
	claimed      time.Time
	takeover     takeoverRetry
	fromHeldLane bool
	parks        int
	heldFor      mentionCopyRecipient
	heldBy       model.MentionCopyHolder
	heldSince    time.Time
	warned       bool
	unread       bool
}

func (m *mentionSend) held(h *mentionHeldForOrder, now time.Time) {
	m.unread = h.unread
	if recipient := mentionCopyRecipientOf(h.target); recipient != (mentionCopyRecipient{}) {
		m.heldFor = recipient
	}
	if h.unread {
		return
	}
	m.heldBy = h.by
	if m.heldSince.IsZero() {
		m.heldSince = now
	}
}

func (m mentionSend) owner() string {
	_, owner := commentEventOwner(m.comment)
	return owner
}

type mentionKey struct {
	comment, target string
	attempt         int
}

func (m mentionSend) key() mentionKey {
	return mentionKey{comment: m.comment.ID, target: m.mention.Target, attempt: m.attempt}
}

type laneKey struct {
	recipient string
	owner     string
	held      bool
}

func (m mentionSend) lane() laneKey {
	if m.mention.SessionID != nil {
		return laneKey{recipient: "session:" + *m.mention.SessionID}
	}
	return laneKey{recipient: m.mention.Target}
}

type mentionSender struct {
	lifetime      context.Context
	ctx           context.Context
	cancel        context.CancelFunc
	logs          *slog.Logger
	send          func(context.Context, mentionSend) (mentionSend, bool)
	refresh       func(context.Context, []mentionClaim) ([]mentionClaim, error)
	reread        func(context.Context, []mentionClaim) ([]mentionClaim, error)
	release       func(context.Context, []mentionClaim) error
	capacity      int
	claimRefresh  time.Duration
	heldWarnAfter time.Duration
	after         func(time.Duration, func())
	clock         clock.Clock

	mu      sync.Locker
	lanes   map[laneKey][]mentionSend
	waits   map[laneKey]heldWait
	ready   []laneKey
	serving int
	held    map[mentionKey]mentionClaimState
	stopped chan struct{}
	work    duty.Work
}

func (s *server) startMentionSender() *mentionSender {
	return newMentionSender(s.lifetime, s.deps.Logger, mentionClaimRefresh,
		s.sendCommentMention, s.refreshMentionClaims, s.rereadMentionClaims, s.releaseMentionClaims)
}

func newMentionSender(
	lifetime context.Context,
	logs *slog.Logger,
	claimRefresh time.Duration,
	send func(context.Context, mentionSend) (mentionSend, bool),
	refresh func(context.Context, []mentionClaim) ([]mentionClaim, error),
	reread func(context.Context, []mentionClaim) ([]mentionClaim, error),
	release func(context.Context, []mentionClaim) error,
) *mentionSender {
	return newMentionSenderOn(lifetime, logs, claimRefresh, clock.Real(), send, refresh, reread, release)
}

func newMentionSenderOn(
	lifetime context.Context,
	logs *slog.Logger,
	claimRefresh time.Duration,
	refreshes clock.Clock,
	send func(context.Context, mentionSend) (mentionSend, bool),
	refresh func(context.Context, []mentionClaim) ([]mentionClaim, error),
	reread func(context.Context, []mentionClaim) ([]mentionClaim, error),
	release func(context.Context, []mentionClaim) error,
) *mentionSender {
	ctx, cancel := context.WithCancel(context.WithoutCancel(lifetime))
	context.AfterFunc(lifetime, func() { time.AfterFunc(mentionDrainTimeout, cancel) })
	m := &mentionSender{
		lifetime: lifetime, ctx: ctx, cancel: cancel, logs: logs,
		send: send, refresh: refresh, reread: reread, release: release,
		capacity: maxQueuedMentionSends, claimRefresh: claimRefresh, heldWarnAfter: model.MentionCopyHeldWarnAfter,
		mu:    new(sync.Mutex),
		lanes: map[laneKey][]mentionSend{}, waits: map[laneKey]heldWait{},
		held: map[mentionKey]mentionClaimState{}, stopped: make(chan struct{}),
	}
	m.after = func(delay time.Duration, f func()) { m.sendClock().AfterFunc(delay, f) }
	m.work.Go(func() { m.keepClaims(refreshes) })
	return m
}

func (m *mentionSender) sendClock() clock.Clock {
	if m.clock == nil {
		return clock.Real()
	}
	return m.clock
}

func (m *mentionSender) log() *slog.Logger {
	if m.logs == nil {
		return slog.Default()
	}
	return m.logs
}

func (m *mentionSender) stoppedLocked() bool {
	return m.work.Stopped() || m.lifetime.Err() != nil
}

func (m *mentionSender) enqueue(ctx context.Context, item mentionSend) {
	m.mu.Lock()
	queued, full := m.queueLocked(item)
	m.mu.Unlock()
	if full {
		m.log().Warn("dispatch: comment mention queue full; the delivery sweep sends the pending attempt",
			"comment", item.comment.ID, "target", item.mention.Target)
	}
	if queued {
		return
	}
	if err := m.release(ctx, []mentionClaim{item.claim()}); err != nil {
		m.log().Error("dispatch: give back the claim of a comment mention this sender refused",
			"comment", item.comment.ID, "target", item.mention.Target, "error", err)
	}
}

func (m *mentionSender) queueLocked(item mentionSend) (queued, full bool) {
	if m.stoppedLocked() {
		m.log().Warn("dispatch: comment mention not sent: the mention sender has stopped; the delivery sweep sends the pending attempt",
			"comment", item.comment.ID, "target", item.mention.Target)
		return false, false
	}
	key := item.key()
	if state, mine := m.held[key]; mine {
		state.claimed, state.unsure = item.claimed, false
		m.held[key] = state
		return true, false
	}
	if len(m.held) >= m.capacity {
		return false, true
	}
	m.held[key] = mentionClaimState{claimed: item.claimed}
	lane := item.lane()
	if held := heldLane(lane, item.owner()); held != lane {
		if _, waits := m.lanes[held]; waits {
			lane = held
			if _, waiting := m.waits[held]; waiting && item.heldSince.IsZero() {
				item.heldSince = m.sendClock().Now()
			}
		}
	}
	waiting, scheduled := m.lanes[lane]
	m.lanes[lane] = append(waiting, item)
	switch {
	case scheduled:
	case m.serving < mentionSendLanes:
		m.serving++
		m.work.Go(func() { m.serve(lane) })
	default:
		m.ready = append(m.ready, lane)
	}
	return true, false
}

func (m *mentionSender) serve(lane laneKey) {
	var givenUp func()
	for {
		item, next, ok := m.next(lane)
		if givenUp != nil {
			givenUp()
			givenUp = nil
		}
		if !ok {
			return
		}
		lane = next
		item, known := m.claimKnown(item)
		again, waits := item, true
		for known {
			m.markTrying(item.key())
			if again, waits = m.send(m.ctx, item); waits {
				break
			}
			var moved bool
			if item.claimed, moved = m.claimedDuring(item); !moved {
				break
			}
		}
		if !waits {
			m.reportLate(lane, item)
			continue
		}
		claimed := !again.claimed.Equal(item.claimed)
		held, delay := m.park(lane, again, claimed, known && !again.unread)
		wake := func() { m.after(delay, func() { m.unpark(held) }) }
		if held == lane {
			lane, givenUp = laneKey{}, wake
			continue
		}
		wake()
	}
}

func (m *mentionSender) next(lane laneKey) (mentionSend, laneKey, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stoppedLocked() {
		m.serving--
		return mentionSend{}, laneKey{}, false
	}
	if len(m.lanes[lane]) > 0 && len(m.ready) > 0 {
		m.ready = append(m.ready, lane)
		lane, m.ready = m.ready[0], m.ready[1:]
	}
	for len(m.lanes[lane]) == 0 {
		delete(m.lanes, lane)
		delete(m.waits, lane)
		if len(m.ready) == 0 {
			m.serving--
			return mentionSend{}, laneKey{}, false
		}
		lane, m.ready = m.ready[0], m.ready[1:]
	}
	item := m.lanes[lane][0]
	m.lanes[lane][0] = mentionSend{}
	m.lanes[lane] = m.lanes[lane][1:]
	item.claimed = m.held[item.key()].claimed
	item.fromHeldLane = lane.held
	return item, lane, true
}

func (m *mentionSender) claimedDuring(item mentionSend) (time.Time, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := item.key()
	if state, mine := m.held[key]; mine && !state.claimed.Equal(item.claimed) {
		return state.claimed, true
	}
	delete(m.held, key)
	return item.claimed, false
}

func heldLane(lane laneKey, owner string) laneKey {
	if lane.held {
		return lane
	}
	return laneKey{recipient: lane.recipient, owner: owner, held: true}
}

func (m *mentionSender) park(lane laneKey, item mentionSend, claimed, waited bool) (held laneKey, delay time.Duration) {
	item.parks++
	now := m.sendClock().Now()
	if waited && item.heldSince.IsZero() {
		item.heldSince = now
	}
	delay = mentionOrderRetry.Ceiling(item.parks)
	owner := item.owner()
	held = heldLane(lane, owner)
	m.mu.Lock()
	state := m.held[item.key()]
	state.trying = false
	if claimed {
		state.claimed, state.unsure = item.claimed, false
	}
	m.held[item.key()] = state
	if held == lane {
		m.lanes[held] = append([]mentionSend{item}, m.lanes[held]...)
	} else {
		moved := []mentionSend{item}
		waiting := m.lanes[lane]
		kept := waiting[:0]
		for _, queued := range waiting {
			if queued.owner() != owner {
				kept = append(kept, queued)
				continue
			}
			if waited && queued.heldSince.IsZero() {
				queued.heldSince = now
			}
			moved = append(moved, queued)
		}
		clear(waiting[len(kept):])
		m.lanes[lane] = kept
		m.lanes[held] = moved
	}
	wait := heldWait{recipient: item.heldFor, by: item.heldBy}
	var warned []mentionSend
	if waited {
		m.waits[held] = wait
		for index := range m.lanes[held] {
			send := &m.lanes[held][index]
			if send.heldSince.IsZero() {
				send.heldSince = now
			}
			if !send.warned && now.Sub(send.heldSince) >= m.heldWarnAfter {
				send.warned = true
				warned = append(warned, *send)
			}
		}
	}
	m.mu.Unlock()
	for _, send := range warned {
		m.warnHeld(send, wait, now)
	}
	return held, delay
}

func (m *mentionSender) unpark(lane laneKey) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stoppedLocked() {
		return
	}
	if m.serving < mentionSendLanes {
		m.serving++
		m.work.Go(func() { m.serve(lane) })
		return
	}
	m.ready = append(m.ready, lane)
}

func (m *mentionSender) wait() {
	m.mu.Lock()
	if !m.work.Stopped() {
		m.work.Stop()
		close(m.stopped)
	}
	m.mu.Unlock()
	m.work.Wait()
	m.mu.Lock()
	unstarted := make([]mentionClaim, 0, len(m.held))
	for key, state := range m.held {
		unstarted = append(unstarted, mentionClaim{key: key, claimedAt: state.claimed})
	}
	clear(m.held)
	m.mu.Unlock()
	if len(unstarted) > 0 {
		release, cancelRelease := context.WithTimeout(
			context.WithoutCancel(m.lifetime), mentionReleaseTimeout)
		defer cancelRelease()
		if err := m.release(release, unstarted); err != nil {
			m.log().Error("dispatch: give back the claims of the comment mentions this sender never started",
				"attempts", len(unstarted), "error", err)
		}
	}
	m.cancel()
}

func (s *server) sendCommentMention(ctx context.Context, item mentionSend) (mentionSend, bool) {
	ctx = poolguard.WithTransactionTracking(ctx)
	if item.heldFor != (mentionCopyRecipient{}) {
		by, err := s.mentionCopyHolderFor(ctx, item.created, item.heldFor)
		switch {
		case err != nil:
			s.mentions.log().Error("dispatch: read whether a comment mention's recipient must take an earlier event first; the send waits",
				"comment", item.comment.ID, "target", item.mention.Target, "attempt", item.attempt, "error", err)
			item.unread = true
			return item, true
		case by != nil:
			item.heldBy, item.unread = *by, false
			return item, true
		}
	}
	if item.fromHeldLane {
		item.takeover = s.newTakeoverRetry()
	}
	_, held, err := s.deliverResolvedCommentMention(
		ctx, item.comment, item.created, item.mention, item.actor,
		attemptClaim{attempt: item.attempt, claimedAt: item.claimed}, item.takeover,
	)
	if held != nil {
		item.claimed = held.claim.claimedAt
		item.held(held, s.mentions.sendClock().Now())
		return item, true
	}
	if err != nil {
		s.mentions.log().Error("dispatch: comment mention delivery",
			"comment", item.comment.ID, "target", item.mention.Target, "error", err)
	}
	return mentionSend{}, false
}
