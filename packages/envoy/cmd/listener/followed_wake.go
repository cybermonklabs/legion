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
// the daemon reads it as the envelope's dedupe key. subject is the envelope's topic, which stays
// S in every form, so a report has one ID whichever form its message and the report itself are
// stored in, and the stream stores one report of the ID (storeKeyedWake).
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
// The caller checks private overlap once per subject, not once per follower.
func followedWakeOwed(cfg listenerDeliveryHandlerConfig, interval time.Time, key followedWakeKey, overlapsPrivate bool) bool {
	return cfg.edge == nil &&
		!(overlapsPrivate && bus.ReachesPrivateStreamSubject(key.session, key.subject, nil)) &&
		!cfg.followedWakes.stored(interval, key)
}

// followedWakeLane is the subject the followed-topic wake reports of a message stored in the
// private form of project ("" for one stored in the public form, privateProjectOf) are stored on,
// decided by the form the message is stored in and by no answer of the view. A report names its
// message's topic, which can hold an issue key of the message's project, so the report of a message
// stored in P's private form is stored on private.<P>.notifications.legion.wake, whatever the view
// answers P when the message is delivered, and the report of a message stored in the public form
// on bus.LegionWakeTopic: that message's topic is on a public subject already, so its report shows
// nothing the stream does not.
func followedWakeLane(project string) string {
	if project == "" {
		return bus.LegionWakeTopic
	}
	return contracts.PrivateSubject(project, bus.LegionWakeTopic)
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
// the message normally. Private subjects, a session's own publishes, and, for a message stored in a
// project's private form, a follower whose record exists and does not see the project
// (followedWakeSees) do not wake it this way, nor does anything on an edge listener, whose grant
// may not publish the wake topic.
// A message stored in a closing or private project's form, private.<P>.<S>, is read as S, the
// public subject a session follows, as the fan-out reads it: the followers are matched on the
// envelope's topic, which stays S in every form, and the private check and the memo read the
// stored subject in its public form. Each report is stored on the lane of the message's form
// (followedWakeLane).
func reportFollowedWakes(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, owned []store.Interest) (sendBack bool) {
	if cfg.edge != nil {
		return false
	}
	stopped := cfg.registry.MatchStopped(item.Topic)
	if len(owned) == 0 && len(stopped) == 0 {
		return false
	}
	lane := followedWakeLane(message.project)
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
				err := storeKeyedWake(context.Background(), cfg.clk(), cfg.client, cfg.logger, lane,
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
