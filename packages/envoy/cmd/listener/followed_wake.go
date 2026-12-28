package main

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

const followedWakeInterval = roleWakeInterval

func followedWakeID(sessionID, subject string, now time.Time) string {
	return "legion.wake.followed." + sessionID + "." + subject + "." +
		strconv.FormatInt(now.Truncate(followedWakeInterval).Unix(), 10)
}

type followedWakeMemo struct {
	mu       sync.Mutex
	interval time.Time
	keys     map[followedWakeKey]*followedWakeAttempt
	lost     map[followedWakeKey]struct{}
	projects map[string]*followedProjectRead
}

type followedWakeKey struct {
	session string
	subject string
}

type followedWakeAttempt struct {
	done     chan struct{}
	err      error
	canRetry bool
	loss     sync.Once
}

type followedProjectRead struct {
	done    chan struct{}
	project wakeProject
}

func (m *followedWakeMemo) stored(interval time.Time, key followedWakeKey) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !interval.Equal(m.interval) {
		return false
	}
	pending, found := m.keys[key]
	return found && pending == nil
}

func (m *followedWakeMemo) begin(interval time.Time, key followedWakeKey, canRetry bool) (*followedWakeAttempt, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if interval.Before(m.interval) {
		return &followedWakeAttempt{done: make(chan struct{}), canRetry: canRetry}, true
	}
	m.moveToLocked(interval)
	if pending, found := m.keys[key]; found {
		if pending != nil {
			pending.canRetry = pending.canRetry || canRetry
		}
		return pending, false
	}
	pending := &followedWakeAttempt{done: make(chan struct{}), canRetry: canRetry}
	m.keys[key] = pending
	return pending, true
}

func (m *followedWakeMemo) finish(key followedWakeKey, pending *followedWakeAttempt, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.keys[key] == pending {
		if err == nil {
			m.keys[key] = nil
		} else {
			delete(m.keys, key)
		}
	}
	pending.err = err
	close(pending.done)
}

func (m *followedWakeMemo) firstLoss(interval time.Time, key followedWakeKey, pending *followedWakeAttempt) (first bool) {
	pending.loss.Do(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		first = true
		if !interval.Equal(m.interval) {
			return
		}
		if _, counted := m.lost[key]; counted {
			first = false
			return
		}
		if m.lost == nil {
			m.lost = make(map[followedWakeKey]struct{})
		}
		m.lost[key] = struct{}{}
	})
	return first
}

func (m *followedWakeMemo) moveToLocked(interval time.Time) {
	if !interval.Equal(m.interval) || m.keys == nil {
		m.interval = interval
		m.keys = make(map[followedWakeKey]*followedWakeAttempt)
		m.lost = nil
		m.projects = make(map[string]*followedProjectRead)
	}
}

func (m *followedWakeMemo) project(interval time.Time, sessionID string, read func() wakeProject) wakeProject {
	m.mu.Lock()
	if interval.Before(m.interval) {
		m.mu.Unlock()
		return read()
	}
	m.moveToLocked(interval)
	pending, found := m.projects[sessionID]
	if !found {
		pending = &followedProjectRead{done: make(chan struct{})}
		m.projects[sessionID] = pending
	}
	m.mu.Unlock()
	if found {
		<-pending.done
		return pending.project
	}
	pending.project = read()
	close(pending.done)
	// The session's entry can land within the interval, so the next wake reads a miss again.
	if pending.project.token == "" {
		m.mu.Lock()
		if m.projects[sessionID] == pending {
			delete(m.projects, sessionID)
		}
		m.mu.Unlock()
	}
	return pending.project
}

func followedWakeOwed(cfg listenerDeliveryHandlerConfig, interval time.Time, key followedWakeKey, overlapsPrivate bool) bool {
	return cfg.edge == nil &&
		!(overlapsPrivate && bus.ReachesPrivateStreamSubject(key.session, key.subject, nil)) &&
		!cfg.followedWakes.stored(interval, key)
}

func reportFollowedWakes(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, owned []store.Interest) (failed bool) {
	if cfg.edge != nil {
		return false
	}
	stopped := cfg.registry.MatchStopped(item.Topic)
	if len(owned) == 0 && len(stopped) == 0 {
		return false
	}
	now := cfg.now()
	interval := now.Truncate(followedWakeInterval)
	canRetry := message.canRetryWake()
	var reports errgroup.Group
	started := false
	var seen map[string]struct{}
	if len(owned) > 0 && len(stopped) > 0 {
		seen = make(map[string]struct{})
	}
	subject := item.Topic
	if message.msg != nil {
		subject = message.msg.Subject
	}
	overlapsPrivate := bus.OverlapsPrivateStreamSubject(subject)
	privateCopyTopic := subject != item.Topic && bus.OverlapsPrivateStreamSubject(item.Topic)
	wakes := cfg.handoff.wakeStore()
	report := func(sessionID string) {
		key := followedWakeKey{session: sessionID, subject: subject}
		if sessionID == item.SourceSession || (privateCopyTopic && bus.ReachesPrivateStreamSubject(sessionID, item.Topic, nil)) ||
			!followedWakeOwed(cfg, interval, key, overlapsPrivate) {
			return
		}
		if seen != nil {
			if _, already := seen[sessionID]; already {
				return
			}
			seen[sessionID] = struct{}{}
		}
		if !started {
			reports.SetLimit(wakeReportsInFlight)
			started = true
		}
		reports.Go(func() error {
			pending, publish := cfg.followedWakes.begin(interval, key, canRetry)
			if pending == nil {
				return nil
			}
			if publish {
				project := cfg.followedWakes.project(interval, sessionID, func() wakeProject {
					return agentWakeProject(context.Background(), cfg.clk(), cfg.handoff, sessionID, legionEntryRead{})
				})
				project.count(cfg.wakesWithoutProject, wakeKindFollowed)
				err := wakes.storeKeyedWake(context.Background(), cfg.clk(), cfg.client, cfg.logger,
					wakeReport{Kind: wakeKindFollowed, Session: sessionID, Topic: item.Topic, At: now.UnixMilli()},
					followedWakeID(sessionID, item.Topic, interval), project, message.revisit())
				cfg.followedWakes.finish(key, pending, err)
			} else {
				<-pending.done
			}
			if pending.err != nil && !canRetry {
				lossKey := followedWakeKey{session: sessionID, subject: item.Topic}
				if !pending.canRetry && cfg.followedWakes.firstLoss(interval, lossKey, pending) {
					wakes.countWakeLoss(wakeKindFollowed, message.wakeLossReason())
				}
				cfg.logger.DeliveryLog(slog.LevelWarn, "listener followed-topic wake not stored", sessionID, item.Topic, item.EventID, "wake_not_stored",
					slog.String("dedupe_key", followedWakeID(sessionID, item.Topic, interval)), slog.String("error", pending.err.Error()))
			}
			return pending.err
		})
	}
	for _, interest := range owned {
		if _, state := cfg.sessions.Lookup(interest.SessionID); state == session.Gone {
			report(interest.SessionID)
		}
	}
	for _, interest := range stopped {
		report(interest.SessionID)
	}
	return reports.Wait() != nil
}
