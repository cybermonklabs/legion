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

	mu       sync.Mutex
	sent     map[uint64]struct{}
	before   int
	through  uint64
	returned map[uint64]struct{}
	began    time.Time
	unheld   int
	warned   time.Time
}

func newUndecidedMessages(copies *firstReadiness) *undecidedMessages {
	return &undecidedMessages{copies: copies, sent: map[uint64]struct{}{}, returned: map[uint64]struct{}{}}
}

func (u *undecidedMessages) begin(outstanding int, through uint64, now time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	clear(u.sent)
	clear(u.returned)
	u.before, u.through, u.began = outstanding, through, now
}

func (u *undecidedMessages) arrive(sequence, delivered uint64, now func() time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.sent, sequence)
	if (u.before > 0 || len(u.returned) > 0) && now().Sub(u.began) >= undecidedDelayMax {
		u.before = 0
		clear(u.returned)
	}
	if u.before == 0 || delivered < 2 || sequence > u.through {
		return
	}
	if _, counted := u.returned[sequence]; counted {
		return
	}
	u.returned[sequence] = struct{}{}
	u.before--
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
	if cfg.lastTry(message) {
		cfg.logger.Warn(undecidedLastLine, slog.String("topic", loggedEventTopic(message.msg.Subject)), slog.Uint64("stream_seq", message.storedSeq()),
			slog.String("error", unread.Error()))
		return false
	}
	if !u.hold(message.storedSeq()) {
		u.warn(cfg, 1, undecidedWarnEvery)
		return false
	}
	cfg.messagesNAKed.Inc()
	message.retryAfter(undecidedDelay(message.metadata.NumDelivered))
	return true
}

func (u *undecidedMessages) youngTerm(now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return now.Sub(u.began) < undecidedDelayMax
}

func undecidedDelay(delivered uint64) time.Duration {
	return doublingDelay(durableRetryDelay, delivered)
}

func doublingDelay(delay time.Duration, delivered uint64) time.Duration {
	for ; delivered > 1 && delay < undecidedDelayMax; delivered-- {
		delay *= 2
	}
	return min(delay, undecidedDelayMax)
}

func (u *undecidedMessages) hold(sequence uint64) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	waiting := len(u.sent)
	if sequence > u.through {
		waiting += u.before
	}
	if waiting >= undecidedWaitingMax {
		return false
	}
	u.sent[sequence] = struct{}{}
	return true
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
