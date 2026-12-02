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

// followedWakeInterval is the span in which messages on one subject wake one session once.
const followedWakeInterval = roleWakeInterval

// followedWakeID names one report across listeners. JetStream uses it as the message ID and
// the daemon reads it as the envelope's dedupe key.
func followedWakeID(sessionID, subject string, now time.Time) string {
	return "legion.wake.followed." + sessionID + "." + subject + "." +
		strconv.FormatInt(now.Truncate(followedWakeInterval).Unix(), 10)
}

// followedWakeMemo holds the current interval's keys. A nil entry means the stream stored the
// report. A non-nil entry lets overlapping deliveries share an attempt and its result.
type followedWakeMemo struct {
	mu       sync.Mutex
	interval time.Time
	keys     map[followedWakeKey]*followedWakeAttempt
}

// followedWakeKey names a session and the stored message's subject in its public form
// (contracts.PublicForm), which the durable also reads, within the memo's own interval. The report
// and its ID (followedWakeID) use the envelope's topic, which can differ from the subject on a
// stored copy.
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
	if !interval.Equal(m.interval) || m.keys == nil {
		m.interval = interval
		m.keys = make(map[followedWakeKey]*followedWakeAttempt)
	}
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

// followedWakeOwed is the part of the wake decision that does not need the envelope.
// The caller checks private overlap once per subject, not once per follower. A message in a
// closing or private project's form, private.<P>.<S>, whose project P is project ("" for a
// message in the public form), is owed only to a follower whose stored record sees P (entrySees),
// as the fan-out delivers it only to one; a follower with no record sees nothing. So a stopped
// follower whose record is gone - a released pod's clean stop deletes it, and a session that
// stopped otherwise keeps it only for the session bucket's age - gets no followed wake for a
// message in a private project's form, and still gets one for a message in the public form. Its
// stored interest row and its consumer's filter do not stand in for the record: neither says
// whether the session still sees the project, and the wake names the project's topic.
func followedWakeOwed(cfg listenerDeliveryHandlerConfig, interval time.Time, key followedWakeKey, overlapsPrivate bool, project string) bool {
	if cfg.edge != nil || overlapsPrivate && bus.ReachesPrivateStreamSubject(key.session, key.subject, nil) ||
		cfg.followedWakes.stored(interval, key) {
		return false
	}
	if project == "" {
		return true
	}
	entry, err := cfg.sessions.Get(key.session)
	return err == nil && entrySees(cfg.privateProjects, entry, project)
}

// reportFollowedWakes tries each gone local follower and each stopped follower before fan-out
// settles the message. A failed store needs redelivery unless this is the last delivery or the
// message has no delivery count. At that point each failed store is logged and fan-out settles
// the message normally. Private subjects and a session's own publishes do not wake it this way,
// and a message in a closing or private project's form (deliveryMessage.project) wakes only a
// follower whose stored record sees that project (followedWakeOwed). The report takes the
// message's form (inForm), as every copy of a message does: a private project's report is stored
// on private.<P>.notifications.legion.wake, which only that project's daemon reads, since the
// report names the project's topic and the follower.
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
	// Use the subject the durable saw, in its public form as durableNeedsDelivery reads it
	// (contracts.PublicForm), for both the private check and the memo. If a stored copy carries a
	// different envelope topic, check that topic for private reach as well.
	subject := item.Topic
	if message.msg != nil {
		subject = contracts.PublicForm(message.msg.Subject)
	}
	overlapsPrivate := bus.OverlapsPrivateStreamSubject(subject)
	privateCopyTopic := subject != item.Topic && bus.OverlapsPrivateStreamSubject(item.Topic)
	report := func(sessionID string) {
		key := followedWakeKey{session: sessionID, subject: subject}
		if sessionID == item.SourceSession || (privateCopyTopic && bus.ReachesPrivateStreamSubject(sessionID, item.Topic, nil)) ||
			!followedWakeOwed(cfg, interval, key, overlapsPrivate, message.project) {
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
				err := storeKeyedWake(context.Background(), cfg.client, cfg.logger, inForm(cfg.privateProjects, message.project, bus.LegionWakeTopic),
					wakeReport{Kind: wakeKindFollowed, Session: sessionID, Topic: item.Topic, At: now.UnixMilli()},
					followedWakeID(sessionID, item.Topic, interval))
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
