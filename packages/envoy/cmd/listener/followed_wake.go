package main

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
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
	projects map[string]*followedProjectRead
}

type followedWakeKey struct {
	session string
	subject string
}

type followedWakeAttempt struct {
	done chan struct{}
	err  error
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

func (m *followedWakeMemo) begin(interval time.Time, key followedWakeKey) (*followedWakeAttempt, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if interval.Before(m.interval) {
		return &followedWakeAttempt{done: make(chan struct{})}, true
	}
	m.moveToLocked(interval)
	if pending, found := m.keys[key]; found {
		return pending, false
	}
	pending := &followedWakeAttempt{done: make(chan struct{})}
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

func (m *followedWakeMemo) moveToLocked(interval time.Time) {
	if !interval.Equal(m.interval) || m.keys == nil {
		m.interval = interval
		m.keys = make(map[followedWakeKey]*followedWakeAttempt)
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
	return pending.project
}

func (m *followedWakeMemo) forgetProject(sessionID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.projects, sessionID)
}

type followedWakesEnd uint8

const (
	followedWakesSettled followedWakesEnd = iota
	followedWakesFailed
	followedWakesHeld
	followedWakesLost
)

func (e followedWakesEnd) reply() durableReplyKind {
	if e == followedWakesLost {
		return durableGiveUp
	}
	return durableAck
}

func (cfg listenerDeliveryHandlerConfig) sentBackForWakes(message deliveryMessage, end followedWakesEnd) bool {
	switch end {
	case followedWakesFailed:
		cfg.messagesNAKed.Inc()
		message.finalize(true)
	case followedWakesHeld:
		cfg.messagesNAKed.Inc()
		message.retryAfter(heldWakeDelay(message.metadata.NumDelivered))
	default:
		return false
	}
	return true
}

func followedWakeOwed(cfg listenerDeliveryHandlerConfig, interval time.Time, key followedWakeKey, overlapsPrivate bool) bool {
	return cfg.edge == nil &&
		!(overlapsPrivate && bus.ReachesPrivateStreamSubject(key.session, contracts.PublicForm(key.subject), nil)) &&
		!cfg.followedWakes.stored(interval, key)
}

func reportFollowedWakes(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, owned []store.Interest, event wakeEvent) followedWakesEnd {
	if cfg.edge != nil {
		return followedWakesSettled
	}
	subject, spellings := item.Topic, []string{item.Topic}
	switch {
	case event.lane:
		subject = contracts.PrivateSubject(event.projects[0], item.Topic)
		spellings = contracts.PublicSpellings(subject)
	case message.msg != nil:
		subject = message.msg.Subject
	}
	var stopped []store.Interest
	for _, spelling := range spellings[:1] {
		stopped = append(stopped, cfg.registry.MatchStopped(spelling)...)
	}
	if len(owned) == 0 && len(stopped) == 0 {
		return followedWakesSettled
	}
	now := cfg.now()
	interval := now.Truncate(followedWakeInterval)
	canRetry := !cfg.lastTry(message)
	var reports errgroup.Group
	started := false
	var seen map[string]struct{}
	if len(spellings) > 1 || len(owned) > 0 && len(stopped) > 0 {
		seen = make(map[string]struct{})
	}
	var failed, held atomic.Int64
	var withheld atomic.Pointer[unsentWake]
	overlapsPrivate := bus.OverlapsPrivateStreamSubject(contracts.PublicForm(subject))
	privateCopyTopic := subject != item.Topic && bus.OverlapsPrivateStreamSubject(item.Topic)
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
			pending, publish := cfg.followedWakes.begin(interval, key)
			if pending == nil {
				return nil
			}
			if publish {
				project := cfg.followedWakes.project(interval, sessionID, func() wakeProject {
					return agentWakeProject(context.Background(), cfg.clk(), cfg.handoff, sessionID, legionEntryRead{})
				})
				project.event = event
				project = cfg.wakeStore.judgedSession(project, sessionID)
				cfg.wakeStore.countWithoutProject(cfg.wakesWithoutProject, wakeKindFollowed, project)
				err := cfg.wakeStore.storeKeyedWake(context.Background(), cfg.clk(), cfg.client, cfg.logger,
					wakeReport{Kind: wakeKindFollowed, Session: sessionID, Topic: item.Topic, At: now.UnixMilli()},
					followedWakeID(sessionID, item.Topic, interval), project)
				if unsent := asUnsentWake(err); unsent != nil && !unsent.waits {
					err = nil
				} else if unsent != nil && unsent.reason == unsentSessionUnread {
					cfg.followedWakes.forgetProject(sessionID)
				}
				cfg.followedWakes.finish(key, pending, err)
			} else {
				<-pending.done
			}
			switch {
			case pending.err == nil:
			case asUnsentWake(pending.err) != nil:
				held.Add(1)
				withheld.Store(asUnsentWake(pending.err))
			default:
				failed.Add(1)
				if !canRetry {
					logLostFollowedWake(cfg, item, event, sessionID, followedWakeID(sessionID, item.Topic, interval), pending.err)
				}
			}
			return nil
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
	_ = reports.Wait()
	switch {
	case failed.Load() == 0 && held.Load() == 0:
		return followedWakesSettled
	case failed.Load() > 0 && canRetry:
		return followedWakesFailed
	case held.Load() > 0 && cfg.holdsWake(message):
		return followedWakesHeld
	}
	if unsent := withheld.Load(); unsent != nil {
		cfg.wakeStore.unsent.givenUp(cfg.logger, int(held.Load()), unsent)
	}
	return followedWakesLost
}

func logLostFollowedWake(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, event wakeEvent, sessionID, key string, err error) {
	topic, attr := item.Topic, slog.String("dedupe_key", key)
	if event.lane {
		topic, attr = contracts.PrivatePrefix+event.projects[0], slog.String("wake_event_id", id.Keyed(key))
	}
	cfg.logger.DeliveryLog(slog.LevelWarn, "listener followed-topic wake not stored", sessionID, topic, item.EventID, "wake_not_stored",
		attr, slog.String("error", err.Error()))
}
