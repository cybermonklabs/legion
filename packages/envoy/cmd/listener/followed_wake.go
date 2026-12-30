package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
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

const (
	followedWakeIntervals = 15
	followedWakesKept     = 10_000
	followedUnreadKept    = privateProjectsRefresh
)

func followedWakeID(sessionID, subject string, stored time.Time) string {
	return "legion.wake.followed." + sessionID + "." + subject + "." +
		strconv.FormatInt(followedInterval(stored), 10)
}

func followedInterval(at time.Time) int64 { return at.Truncate(followedWakeInterval).Unix() }

func (message deliveryMessage) storedAt(now time.Time) time.Time {
	if message.metadata == nil {
		return now
	}
	return message.metadata.Timestamp
}

type followedWakeMemo struct {
	mu        sync.Mutex
	intervals map[int64]map[followedWakeKey]*followedWakeAttempt
	readIn    int64
	projects  map[string]*followedProjectRead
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
	until   time.Time
}

func (m *followedWakeMemo) stored(interval int64, key followedWakeKey) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	pending, found := m.intervals[interval][key]
	return found && pending == nil
}

func (m *followedWakeMemo) begin(interval int64, key followedWakeKey) (*followedWakeAttempt, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := m.keysLocked(interval)
	if pending, found := keys[key]; found {
		return pending, false
	}
	pending := &followedWakeAttempt{done: make(chan struct{})}
	if keys != nil && len(keys) < followedWakesKept {
		keys[key] = pending
	}
	return pending, true
}

func (m *followedWakeMemo) keysLocked(interval int64) map[followedWakeKey]*followedWakeAttempt {
	if keys, found := m.intervals[interval]; found {
		return keys
	}
	if m.intervals == nil {
		m.intervals = make(map[int64]map[followedWakeKey]*followedWakeAttempt)
	}
	if len(m.intervals) >= followedWakeIntervals {
		oldest := slices.Min(slices.Collect(maps.Keys(m.intervals)))
		if interval < oldest {
			return nil
		}
		delete(m.intervals, oldest)
	}
	keys := make(map[followedWakeKey]*followedWakeAttempt)
	m.intervals[interval] = keys
	return keys
}

func (m *followedWakeMemo) finish(interval int64, key followedWakeKey, pending *followedWakeAttempt, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if keys := m.intervals[interval]; keys[key] == pending {
		if err == nil {
			keys[key] = nil
		} else {
			delete(keys, key)
		}
	}
	pending.err = err
	close(pending.done)
}

func (m *followedWakeMemo) project(now time.Time, sessionID string, read func() wakeProject) wakeProject {
	interval := followedInterval(now)
	m.mu.Lock()
	if interval < m.readIn {
		m.mu.Unlock()
		return read()
	}
	if interval > m.readIn || m.projects == nil {
		m.readIn, m.projects = interval, make(map[string]*followedProjectRead)
	}
	pending, found := m.projects[sessionID]
	if found && !pending.until.IsZero() && !now.Before(pending.until) {
		delete(m.projects, sessionID)
		found = false
	}
	if !found && len(m.projects) >= followedWakesKept {
		m.mu.Unlock()
		return read()
	}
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

func (m *followedWakeMemo) forgetProjectAt(sessionID string, at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pending, found := m.projects[sessionID]
	if !found || !pending.until.IsZero() {
		return
	}
	select {
	case <-pending.done:
		if pending.project.session.unread {
			pending.until = at
		}
	default:
	}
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

func followedWakeOwed(cfg listenerDeliveryHandlerConfig, interval int64, key followedWakeKey, overlapsPrivate bool) bool {
	return cfg.edge == nil &&
		!(overlapsPrivate && bus.ReachesPrivateStreamSubject(key.session, contracts.PublicForm(key.subject), nil)) &&
		!cfg.followedWakes.stored(interval, key)
}

var errFollowerMayNotRead = errors.New("the stopped session may not read the message that the wake is for")

func followedWakeRefusal(cfg listenerDeliveryHandlerConfig, project wakeProject, sessionID string, published func() copyScope) error {
	if _, unsent := wakeSubjects(project, cfg.wakeStore.privateList(wakeKindFollowed), cfg.wakeStore.sharedOnly); unsent != nil {
		return unsent
	}
	if project.event.lane || cfg.private == nil {
		return nil
	}
	scopes, held, unread := lastScopes(cfg.sessions, cfg.known, sessionID)
	if !held {
		scopes = []sessionScope{{noToken: unread == nil}}
	}
	for _, last := range scopes {
		switch privateFrameVerdict(last.stoppedMail(), cfg.private.current, published()).action {
		case framePass:
		case frameGiveBack:
			return errPrivateProjectsUnknown
		default:
			if unread != nil {
				return unread
			}
			return errFollowerMayNotRead
		}
	}
	return nil
}

func judgedForOneMessage(err error, canRetry bool) bool {
	if unsent := asUnsentWake(err); unsent != nil {
		return !unsent.waits || !canRetry
	}
	return errors.Is(err, errFollowerMayNotRead) || errors.Is(err, errPrivateProjectsUnknown) || errors.Is(err, errSessionUnjudged)
}

func reportFollowedWakes(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, owned []store.Interest, lane string) followedWakesEnd {
	if cfg.edge != nil || (cfg.private == nil && cfg.consumerGrant.knownRefused()) {
		return followedWakesSettled
	}
	subject, spellings := item.Topic, []string{item.Topic}
	switch {
	case lane != "":
		subject = contracts.PrivateSubject(lane, item.Topic)
		spellings = contracts.PublicSpellings(subject)
	case message.msg != nil:
		subject = message.msg.Subject
	}
	var stopped []store.Interest
	for _, spelling := range spellings {
		stopped = append(stopped, cfg.registry.MatchStopped(spelling)...)
	}
	if len(owned) == 0 && len(stopped) == 0 {
		return followedWakesSettled
	}
	now := cfg.now()
	stored := message.storedAt(now)
	interval := followedInterval(stored)
	event := sync.OnceValue(func() wakeEvent {
		if lane != "" {
			return wakeEvent{projects: []string{lane}, lane: true}
		}
		return message.wakeEvent(item)
	})
	canRetry := !cfg.lastTry(message)
	var reports errgroup.Group
	started := false
	var seen map[string]struct{}
	if len(spellings) > 1 || len(owned) > 0 && len(stopped) > 0 {
		seen = make(map[string]struct{})
	}
	var failed, held atomic.Int64
	var withheld atomic.Pointer[unsentWake]
	published := sync.OnceValue(func() copyScope {
		read := bus.SessionMessage{Subject: subject, Data: message.data}
		if message.msg != nil {
			read.Header = message.msg.Header
		}
		return messageScope("", read)
	})
	overlapsPrivate := bus.OverlapsPrivateStreamSubject(contracts.PublicForm(subject))
	privateCopyTopic := subject != item.Topic && bus.OverlapsPrivateStreamSubject(item.Topic)
	wake := func(sessionID string) error {
		asked := false
		read := func() wakeProject {
			asked = true
			return agentWakeProject(context.Background(), cfg.clk(), cfg.handoff, sessionID, legionEntryRead{})
		}
		project := cfg.followedWakes.project(now, sessionID, read)
		if project.session.unread && !asked && !canRetry && message.metadata.NumDelivered == 0 {
			project = read()
		}
		entryUnread := project.session.unread
		project.event = event()
		project = cfg.wakeStore.judgedSession(project, sessionID)
		key := followedWakeID(sessionID, item.Topic, stored)
		err := followedWakeRefusal(cfg, project, sessionID, published)
		if err == nil {
			cfg.wakeStore.countWithoutProject(cfg.wakesWithoutProject, wakeKindFollowed, project)
			err = cfg.wakeStore.storeKeyedWake(context.Background(), cfg.clk(), cfg.client, cfg.logger,
				wakeReport{Kind: wakeKindFollowed, Session: sessionID, Topic: item.Topic, At: now.UnixMilli()}, key, project)
		} else if unsent := asUnsentWake(err); unsent != nil {
			cfg.wakeStore.unsent.withheld(cfg.logger, unsent, key, now)
		}
		if unsent := asUnsentWake(err); entryUnread && unsent != nil && unsent.reason == unsentSessionUnread {
			cfg.followedWakes.forgetProjectAt(sessionID, cfg.now().Add(followedUnreadKept))
		}
		return err
	}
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
			var pending *followedWakeAttempt
			for {
				var publish bool
				if pending, publish = cfg.followedWakes.begin(interval, key); pending == nil {
					return nil
				}
				if publish {
					cfg.followedWakes.finish(interval, key, pending, wake(sessionID))
				} else {
					<-pending.done
				}
				if publish || !judgedForOneMessage(pending.err, canRetry) {
					break
				}
			}
			switch unsent := asUnsentWake(pending.err); {
			case pending.err == nil || errors.Is(pending.err, errFollowerMayNotRead) || unsent != nil && !unsent.waits:
			case unsent != nil:
				held.Add(1)
				withheld.Store(unsent)
			default:
				failed.Add(1)
				if !canRetry {
					logLostFollowedWake(cfg, item, lane, sessionID, followedWakeID(sessionID, item.Topic, stored), pending.err)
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

func logLostFollowedWake(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, lane, sessionID, key string, err error) {
	topic, attr := item.Topic, slog.String("dedupe_key", key)
	if lane != "" {
		topic, attr = contracts.PrivatePrefix+lane, slog.String("wake_event_id", id.Keyed(key))
	}
	cfg.logger.DeliveryLog(slog.LevelWarn, "listener followed-topic wake not stored", sessionID, topic, item.EventID, "wake_not_stored",
		attr, slog.String("error", err.Error()))
}
