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

type newPathLook struct {
	at    time.Time
	found sessionpath.There
}

type newPathLooks struct {
	mu              sync.Mutex
	last            map[string]newPathLook
	listRefused     sync.Once
	presenceRefused sync.Once
}

func (l *newPathLooks) note(sessionID string, now time.Time, found sessionpath.There) {
	l.mu.Lock()
	defer l.mu.Unlock()
	maps.DeleteFunc(l.last, func(_ string, look newPathLook) bool { return now.Sub(look.at) >= newPathLookEvery })
	if l.last == nil {
		l.last = make(map[string]newPathLook)
	}
	l.last[sessionID] = newPathLook{at: now, found: found}
}

func (l *newPathLooks) recent(sessionID string, now time.Time) (found sessionpath.There, looked bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	look, looked := l.last[sessionID]
	return look.found, looked && now.Sub(look.at) < newPathLookEvery
}

func (m *sessionDelivery) newPathLookDue(sessionID string, told sessionpath.Told, heartbeat bool) bool {
	if m == nil || m.paths == nil || told.Path != "" || !native.ValidNativeSessionID(sessionID) {
		return false
	}
	found, looked := m.newPath.recent(sessionID, m.clk().Now())
	return !looked || !heartbeat && found != sessionpath.NothingThere || m.lastSide(sessionID, nil).Word
}

func (m *sessionDelivery) lookAtNewPath(ctx context.Context, budgetEnds time.Time, sessionID string, told sessionpath.Told) sessionpath.There {
	if !m.newPathLookDue(sessionID, told, false) {
		return sessionpath.NothingThere
	}
	wait := max(budgetEnds.Sub(m.clk().Now())-knownRecordWriteBound(), sendRequestBound(sendSessionReadTimeout))
	there := m.shownThere(ctx, wait, sessionID)
	if there == sessionpath.NothingThere {
		m.newPath.note(sessionID, m.clk().Now(), there)
	}
	return there
}

func (m *sessionDelivery) lookAtHeartbeat(ctx context.Context, budgetEnds time.Time, sessionID string, told sessionpath.Told) sessionpath.There {
	wait := sendRequestBound(sendSessionReadTimeout)
	if !m.newPathLookDue(sessionID, told, true) || budgetEnds.Sub(m.clk().Now()) < wait+knownRecordWriteBound() {
		return sessionpath.NothingThere
	}
	there := m.shownThere(ctx, wait, sessionID)
	if there != sessionpath.ServedThere {
		m.newPath.note(sessionID, m.clk().Now(), there)
	}
	return there
}

func (m *sessionDelivery) shownThere(ctx context.Context, wait time.Duration, sessionID string) sessionpath.There {
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, wait)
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
