package main

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/visible"
)

const followedWakeInterval = roleWakeInterval

func followedWakeID(sessionID, subject string, lastSeen int64, now time.Time) string {
	key := "legion.wake.followed." + sessionID + "." + subject + "." +
		strconv.FormatInt(now.Truncate(followedWakeInterval).Unix(), 10)
	if lastSeen != 0 {
		key += "." + strconv.FormatInt(lastSeen, 10)
	}
	return key
}

type followedWakeMemo struct {
	mu       sync.Mutex
	interval time.Time
	keys     map[followedWakeKey]*followedWakeAttempt
	projects map[string]*followedProjectRead
}

type followedWakeKey struct {
	session  string
	subject  string
	lastSeen int64
}

// followedWakeKeyOf tells one stop of a session from the next by its known-session record's
// last_seen: a stop moves it, and no message moves it while the session is gone. The reaper moves it
// once more for a session that ended without a stop.
func followedWakeKeyOf(cfg listenerDeliveryHandlerConfig, sessionID, subject string) followedWakeKey {
	record, _ := cfg.known.Get(sessionID)
	return followedWakeKey{session: sessionID, subject: subject, lastSeen: record.LastSeen}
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

func (m *followedWakeMemo) project(interval time.Time, sessionID string, read func() wakeProject) *followedProjectRead {
	m.mu.Lock()
	if interval.Before(m.interval) {
		m.mu.Unlock()
		return &followedProjectRead{project: read()}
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
		return pending
	}
	pending.project = read()
	close(pending.done)
	return pending
}

// readAgain drops a failed read that a wake waits on, so that the next message reads the entry again.
func (m *followedWakeMemo) readAgain(sessionID string, failed *followedProjectRead) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.projects[sessionID] == failed {
		delete(m.projects, sessionID)
	}
}

func followedWakeOwed(cfg listenerDeliveryHandlerConfig, interval time.Time, key followedWakeKey, overlapsPrivate bool) bool {
	return cfg.edge == nil &&
		!(overlapsPrivate && bus.ReachesPrivateStreamSubject(key.session, key.subject, nil)) &&
		!cfg.followedWakes.stored(interval, key)
}

func followedWakeShown(cfg listenerDeliveryHandlerConfig, sessionID string, published func() visible.Copy) (bool, error) {
	if cfg.private == nil && published().Login == "" {
		return true, nil
	}
	if !published().Login.Fulfillable() {
		return false, nil
	}
	entry, _ := cfg.sessions.Lookup(sessionID)
	records := cfg.known.Look()
	read, _ := records.Lookup(sessionID)
	scopes, held, unread := stoppedScopes(records, entry, read.Record, read.Held)
	if !held {
		scopes = []sessionScope{{noToken: unread == nil}}
	}
	if read.Unread {
		scopes, unread = append(scopes, sessionScope{}), errRecordUnread
	}
	for _, last := range scopes {
		access := last.mail()
		if last.noToken || !last.known {
			access = mailAccess{known: true, noToken: last.noToken}
		}
		switch privateAnswerVerdict(visible.JudgeWake(privateReader("", access), cfg.private.visibilityList(), published())).action {
		case framePass:
		case frameGiveBack:
			return false, errPrivateProjectsUnknown
		default:
			return false, unread
		}
	}
	return true, nil
}

func reportFollowedWakes(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, owned []store.Interest) (sendBack, lost bool) {
	if cfg.edge != nil || cfg.besideDispatch {
		return false, false
	}
	stopped := cfg.registry.MatchStopped(item.Topic)
	if len(owned) == 0 && len(stopped) == 0 {
		return false, false
	}
	now := cfg.now()
	interval := now.Truncate(followedWakeInterval)
	canRetry := !cfg.lastTry(message)
	var reports errgroup.Group
	started := false
	var seen map[string]struct{}
	if len(owned) > 0 && len(stopped) > 0 {
		seen = make(map[string]struct{})
	}
	subject, origin := item.Topic, message.frame.Subject()
	if message.msg != nil {
		subject, origin = message.msg.Subject, bus.KeepOf(message.msg.Subject, message.msg.Header).Origin
	}
	published := sync.OnceValue(func() visible.Copy { return checkedCopyScope("", origin, message.frame).copied })
	undecided := false
	notStored := func(key followedWakeKey, err error) {
		if canRetry {
			logWakeRetry(cfg, message, item, key.session, err)
			return
		}
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener followed-topic wake not stored", key.session, item.Topic, item.EventID, "wake_not_stored",
			slog.String("dedupe_key", id.Keyed(followedWakeID(key.session, item.Topic, key.lastSeen, interval))), slog.String("error", err.Error()))
	}
	storeWake := func(key followedWakeKey) error {
		wakes := cfg.wakeStore()
		read := cfg.followedWakes.project(interval, key.session, func() wakeProject {
			return agentWakeProject(context.Background(), cfg.clk(), cfg.handoff, key.session, legionEntryRead{})
		})
		if wakes.waitsForEntry(read.project) {
			cfg.followedWakes.readAgain(key.session, read)
			if canRetry {
				return errWakeProjectUnread
			}
		}
		read.project.count(cfg.wakesWithoutProject, wakeKindFollowed)
		return wakes.storeKeyedWake(context.Background(), cfg.clk(), cfg.client, cfg.logger,
			wakeReport{Kind: wakeKindFollowed, Session: key.session, Topic: item.Topic, At: now.UnixMilli()},
			followedWakeID(key.session, item.Topic, key.lastSeen, interval), read.project)
	}
	overlapsPrivate := bus.OverlapsPrivateStreamSubject(subject)
	privateCopyTopic := subject != item.Topic && bus.OverlapsPrivateStreamSubject(item.Topic)
	report := func(sessionID string) {
		key := followedWakeKeyOf(cfg, sessionID, subject)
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
		if shown, err := followedWakeShown(cfg, sessionID, published); !shown {
			if err != nil {
				undecided = true
				notStored(key, err)
			}
			return
		}
		if !started {
			reports.SetLimit(wakeReportsInFlight)
			started = true
		}
		reports.Go(func() error {
			for {
				pending, publish := cfg.followedWakes.begin(interval, key)
				if pending == nil {
					return nil
				}
				if publish {
					cfg.followedWakes.finish(key, pending, storeWake(key))
				} else {
					<-pending.done
					// The message that read the entry has a later try, and this one may have none.
					if !canRetry && errors.Is(pending.err, errWakeProjectUnread) {
						continue
					}
				}
				if pending.err != nil {
					notStored(key, pending.err)
				}
				return pending.err
			}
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
	failed := reports.Wait() != nil || undecided
	return failed && canRetry, failed && !canRetry
}
