package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const newPathLookEvery = 5 * time.Minute

type newPathLooks struct {
	mu              sync.Mutex
	at              map[string]time.Time
	listRefused     sync.Once
	presenceRefused sync.Once
}

func (l *newPathLooks) note(sessionID string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	maps.DeleteFunc(l.at, func(_ string, at time.Time) bool { return now.Sub(at) >= newPathLookEvery })
	if l.at == nil {
		l.at = make(map[string]time.Time)
	}
	l.at[sessionID] = now
}

func (l *newPathLooks) recent(sessionID string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	at, looked := l.at[sessionID]
	return looked && now.Sub(at) < newPathLookEvery
}

func (m *sessionDelivery) newPathLookDue(sessionID string, told sessionpath.Told) bool {
	return m != nil && m.paths != nil && told.Path == "" && native.ValidNativeSessionID(sessionID) &&
		(!m.newPath.recent(sessionID, m.clk().Now()) || m.lastSide(sessionID, nil).Word)
}

func (m *sessionDelivery) lookAtNewPath(ctx context.Context, sessionID string, told sessionpath.Told) sessionpath.There {
	if !m.newPathLookDue(sessionID, told) {
		return sessionpath.NothingThere
	}
	there := m.shownThere(ctx, sessionID)
	if there == sessionpath.NothingThere {
		m.newPath.note(sessionID, m.clk().Now())
	}
	return there
}

func (m *sessionDelivery) lookAtHeartbeat(ctx context.Context, budgetEnds time.Time, sessionID string, told sessionpath.Told) sessionpath.There {
	if !m.newPathLookDue(sessionID, told) || budgetEnds.Sub(m.clk().Now()) < sendRequestBound(sendSessionReadTimeout)+knownRecordWriteBound() {
		return sessionpath.NothingThere
	}
	there := m.shownThere(ctx, sessionID)
	if there != sessionpath.ServedThere {
		m.newPath.note(sessionID, m.clk().Now())
	}
	return there
}

func (m *sessionDelivery) shownThere(ctx context.Context, sessionID string) sessionpath.There {
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, sendRequestBound(sendSessionReadTimeout))
	defer cancel()
	last, err := lastListEntry(ctx, m.stream, sessionID)
	switch {
	case errors.Is(err, bus.ErrPublishDenied):
		m.newPath.listRefused.Do(func() {
			m.logger.Warn("the hub refuses this listener the lists of sessions on the new path, so it serves a session that began there and names no path",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
		})
		return sessionpath.NothingThere
	case err != nil:
		m.logger.Warn("the listener could not read whether the new path serves a session that names no path",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return sessionpath.ThereUnread
	case last != nil && last.Kind() == listentry.MoveEnd:
		return sessionpath.NothingThere
	case last != nil:
		return sessionpath.ServedThere
	}
	return m.mailThere(ctx, sessionID)
}

func (m *sessionDelivery) mailThere(ctx context.Context, sessionID string) sessionpath.There {
	js, err := jetstream.New(m.stream.Connection())
	var held presence.SessionPresence
	if err == nil {
		held, _, err = bus.BoundedOnConnection(ctx, m.stream, func() (presence.SessionPresence, error) {
			return presence.ReadSession(ctx, js, sessionID)
		})
	}
	if err != nil {
		unread := func() {
			m.logger.Warn("the listener could not read whether a session that names no path reports mail on the new path, and its list there is missing, so it goes on without that",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
		}
		if refused := (*presence.Refused)(nil); errors.As(err, &refused) {
			m.newPath.presenceRefused.Do(unread)
		} else {
			unread()
		}
		return sessionpath.NothingThere
	}
	if slices.ContainsFunc(held.Entries, func(process presence.PresenceEntry) bool {
		return process.Record != nil && process.Record.Mail != nil
	}) {
		return sessionpath.ServedThere
	}
	return sessionpath.NothingThere
}
