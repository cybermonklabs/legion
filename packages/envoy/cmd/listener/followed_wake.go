package main

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

// followedWakeInterval is the span in which messages on one subject wake one session once.
const followedWakeInterval = roleWakeInterval

// followedWakeID names one report across listeners. JetStream uses it as the message ID and
// the daemon reads it as the envelope's dedupe key. subject is the envelope's topic, which stays
// S in every form, so a report has one ID whichever form its message and the report itself are
// stored in, and the stream stores one report of the ID (storeKeyedWake).
func followedWakeID(sessionID, subject string, now time.Time) string {
	return "legion.wake.followed." + sessionID + "." + subject + "." +
		strconv.FormatInt(now.Truncate(followedWakeInterval).Unix(), 10)
}

// followedWakeMemo holds the current interval's keys. A nil entry means the stream stored the
// report. A non-nil entry lets overlapping deliveries share an attempt and its result. It holds
// the interval's read of each woken session's registry entry too (projects), so a session's
// followed-topic wakes read its entry at most once an interval however many subjects wake it.
type followedWakeMemo struct {
	mu       sync.Mutex
	interval time.Time
	keys     map[followedWakeKey]*followedWakeAttempt
	projects map[string]*followedProjectRead
}

// followedWakeKey names a session and the stored message's subject in its public form, S of
// private.<P>.<S>, which the durable also reads (durableNeedsDelivery), within the memo's own
// interval, so the wake the fan-out stored for one message is the one the durable skips for the
// next, whichever form each is stored in. The report and its ID (followedWakeID) use the
// envelope's topic, which can differ from the subject on a stored copy.
type followedWakeKey struct {
	session string
	subject string
}

// followedWakeAttempt is one publish of a report that is under way; done closes when it ends,
// and err is its outcome, which every delivery that waited on it reads.
type followedWakeAttempt struct {
	done chan struct{}
	err  error
}

// followedProjectRead is one interval's read of one session's project for its followed-topic
// wakes (followedWakeMemo.project): done closes when it ends, and project is what it found, which
// every report of the session in the interval takes.
type followedProjectRead struct {
	done    chan struct{}
	project wakeProject
}

// stored reports whether the stream stored the report of key in interval, as this listener saw.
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
		// An older delivery can still publish, but it cannot change the current memo.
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

// moveToLocked makes interval, no earlier than the memo's own, the memo's interval, with nothing
// held for it where it is a later one. The caller holds m.mu.
func (m *followedWakeMemo) moveToLocked(interval time.Time) {
	if !interval.Equal(m.interval) || m.keys == nil {
		m.interval = interval
		m.keys = make(map[followedWakeKey]*followedWakeAttempt)
		m.projects = make(map[string]*followedProjectRead)
	}
}

// project is the project of sessionID's followed-topic wakes in interval: read's answer, read once
// for the session in the interval, and shared by every report of it in the interval, the reports
// that wait for the read included. An older interval's delivery reads on its own and changes
// nothing the memo holds.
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

// followedWakeOwed is the part of the wake decision that does not need the envelope.
// The caller checks private overlap once per subject, not once per follower.
func followedWakeOwed(cfg listenerDeliveryHandlerConfig, interval time.Time, key followedWakeKey, overlapsPrivate bool) bool {
	return cfg.edge == nil &&
		!(overlapsPrivate && bus.ReachesPrivateStreamSubject(key.session, key.subject, nil)) &&
		!cfg.followedWakes.stored(interval, key)
}

// followedWakeSees reports whether sessionID, a follower of a message stored in project's private
// form, takes that message's followed-topic wake: the view's answer for the follower's stored record
// (privateProjects.owesFollowedWake), read through session.SessionRegistry.Get, whose one error,
// nats.ErrKeyNotFound, answers a record missing or past its deadline. The fan-out
// (reportFollowedWakes) and the durable (durableNeedsDelivery) both ask it, so each follower the
// fan-out wakes is one the durable keeps the message for.
func followedWakeSees(cfg listenerDeliveryHandlerConfig, sessionID, project string) bool {
	entry, err := cfg.sessions.Get(sessionID)
	return cfg.privateProjects.owesFollowedWake(project, err == nil, entry.Projects, entry.Person)
}

// reportFollowedWakes tries each gone local follower and each stopped follower before fan-out
// settles the message. A failed store needs redelivery unless this is the last delivery or the
// message has no delivery count. At that point each failed store is logged and fan-out settles
// the message normally. Private subjects, a session's own publishes, and followers
// whose stored record does not see a private source project get no report.
// The private-source check and memo use the stored subject's public form.
// Each session's registry project is read at most once an interval, under the
// registry-read bound, and no-project wakes retain their metric.
// A private source keeps its own shared lane. Its project copy is stored only
// when the registry project is the source project too, so neither project's
// private topic or token crosses into the other's lane.
func reportFollowedWakes(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, owned []store.Interest) (sendBack bool) {
	if cfg.edge != nil {
		return false
	}
	stopped := cfg.registry.MatchStopped(item.Topic)
	if len(owned) == 0 && len(stopped) == 0 {
		return false
	}
	now := cfg.now()
	interval := now.Truncate(followedWakeInterval)
	canRetry := message.metadata != nil && message.metadata.NumDelivered < consumerMaxDeliver
	var reports errgroup.Group
	// Set the limit only if there is something to publish or wait for.
	started := false
	var seen map[string]struct{}
	if len(owned) > 0 && len(stopped) > 0 {
		// The reaper can stop a row between the two matches.
		seen = make(map[string]struct{})
	}
	// Use the subject the durable saw, in its public form as the durable reads it
	// (durableNeedsDelivery), for both the private check and the memo. If a stored copy carries a
	// different envelope topic, check that topic for private reach as well. The memo key and the
	// report's ID both name the public subject, so neither changes with the form the message or its
	// report is stored in.
	subject := item.Topic
	if message.msg != nil {
		subject = contracts.PublicForm(message.msg.Subject)
	}
	overlapsPrivate := bus.OverlapsPrivateStreamSubject(subject)
	privateCopyTopic := subject != item.Topic && bus.OverlapsPrivateStreamSubject(item.Topic)
	report := func(sessionID string) {
		key := followedWakeKey{session: sessionID, subject: subject}
		if sessionID == item.SourceSession || (privateCopyTopic && bus.ReachesPrivateStreamSubject(sessionID, item.Topic, nil)) ||
			!followedWakeOwed(cfg, interval, key, overlapsPrivate) ||
			(message.project != "" && !followedWakeSees(cfg, sessionID, message.project)) {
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
				project.count(cfg.wakesWithoutProject, wakeKindFollowed)
				if message.project != "" {
					project.private = message.project
					if project.token != "" && !strings.EqualFold(project.token, message.project) {
						cfg.logger.LogEvent(slog.LevelInfo, "listener followed-topic wake project copy omitted: source and daemon projects differ",
							slog.String("session", sessionID), slog.String("source_project", strings.ToLower(message.project)),
							slog.String("daemon_project", project.token))
						project.token = ""
					}
				} else if project.token != "" {
					project = project.inView(cfg.privateProjects)
				}
				err := storeKeyedWake(context.Background(), cfg.clk(), cfg.client, cfg.logger,
					wakeReport{Kind: wakeKindFollowed, Session: sessionID, Topic: item.Topic, At: now.UnixMilli()},
					followedWakeID(sessionID, item.Topic, interval), project)
				cfg.followedWakes.finish(key, pending, err)
			} else {
				<-pending.done
			}
			if pending.err != nil && !canRetry {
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
	return reports.Wait() != nil && canRetry
}
