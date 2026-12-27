package main

import (
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

const (
	undecidedWaitingMax = consumerMaxAckPending / 2
	undecidedDelayMax   = 5 * time.Minute
	undecidedWarnEvery  = time.Minute

	undecidedLastLine  = "listener could not decide a followed message before its last delivery"
	undecidedLimitLine = "listener could not hold followed messages for its unread copies"
)

var (
	errInterestCopyUnread = errors.New("the interest copy has not completed its first usable read")
	errSessionCopyUnread  = errors.New("the session copy has not completed its first usable read")
	errBothCopiesUnread   = errors.New("the interest copy and the session copy have not completed their first usable reads")
)

func (f *firstReadiness) unreadCopies(interests *store.Registry, sessions *session.SessionRegistry) error {
	interestsRead := latched(&f.interests, func() bool { return interests == nil || interests.Servable() == nil })
	sessionsRead := latched(&f.sessions, func() bool { return sessions.Servable() == nil })
	switch {
	case interestsRead && sessionsRead:
		return nil
	case sessionsRead:
		return errInterestCopyUnread
	case interestsRead:
		return errSessionCopyUnread
	default:
		return errBothCopiesUnread
	}
}

type undecidedMessages struct {
	copies *firstReadiness

	mu      sync.Mutex
	waiting int
	unheld  int
	warned  time.Time
}

func newUndecidedMessages(copies *firstReadiness) *undecidedMessages {
	return &undecidedMessages{copies: copies}
}

func (u *undecidedMessages) begin(outstanding int) {
	u.mu.Lock()
	u.waiting = outstanding
	u.mu.Unlock()
}

func (u *undecidedMessages) unread(cfg listenerDeliveryHandlerConfig) error {
	err := u.copies.unreadCopies(cfg.registry, cfg.sessions)
	if err == nil {
		u.warn(cfg, 0, 0)
	}
	return err
}

func (u *undecidedMessages) sendBack(cfg listenerDeliveryHandlerConfig, message deliveryMessage) bool {
	unread := u.unread(cfg)
	if unread == nil || message.metadata == nil {
		return false
	}
	delivered := message.metadata.NumDelivered
	if delivered >= consumerMaxDeliver {
		u.leave()
		cfg.logger.Warn(undecidedLastLine, slog.String("topic", message.msg.Subject), slog.Uint64("stream_seq", message.storedSeq()),
			slog.String("error", unread.Error()))
		return false
	}
	if delivered == 1 && !u.enter() {
		u.warn(cfg, 1, undecidedWarnEvery)
		return false
	}
	cfg.messagesNAKed.Inc()
	message.retryAfter(undecidedDelay(delivered))
	return true
}

func undecidedDelay(delivered uint64) time.Duration {
	delay := durableRetryDelay
	for ; delivered > 1 && delay < undecidedDelayMax; delivered-- {
		delay *= 2
	}
	return min(delay, undecidedDelayMax)
}

func (u *undecidedMessages) enter() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.waiting >= undecidedWaitingMax {
		return false
	}
	u.waiting++
	return true
}

func (u *undecidedMessages) leave() {
	u.mu.Lock()
	u.waiting = max(u.waiting-1, 0)
	u.mu.Unlock()
}

func (u *undecidedMessages) warn(cfg listenerDeliveryHandlerConfig, unheld int, every time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.unheld += unheld
	if u.unheld == 0 {
		return
	}
	now := cfg.now()
	if !u.warned.IsZero() && now.Sub(u.warned) < every {
		return
	}
	cfg.logger.Warn(undecidedLimitLine, slog.Int("messages", u.unheld), slog.Int("limit", undecidedWaitingMax))
	u.unheld, u.warned = 0, now
}
