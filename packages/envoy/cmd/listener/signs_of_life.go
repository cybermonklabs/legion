package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const (
	signsListTimeout    = 1500 * time.Millisecond
	signsCountTimeout   = 500 * time.Millisecond
	signsRefusedBackoff = time.Minute
	signsRefusedLine    = "listener may not read the sessions' presence records, so an agent that registers at no listener is missing from its answers; deploy this release's auth service, or the hub's users of this release, and let the listener connect again"
)

var errSignsUnread = errors.New("the listener cannot read now which agents run without a registration")

type signsOfLife struct {
	client     *bus.Client
	sessions   *session.SessionRegistry
	known      *session.KnownSessions
	clock      clock.Clock
	logger     *logging.Logger
	every, one signsRight
}

type signsRight struct {
	mu    sync.Mutex
	until time.Time
}

func (r *signsRight) heldOff(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return now.Before(r.until)
}

func (r *signsRight) refused(until time.Time) (first bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	first, r.until = r.until.IsZero(), until
	return first
}

func (r *signsRight) granted() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.until = time.Time{}
}

func readSigns[T any](ctx context.Context, s *signsOfLife, right *signsRight, bound time.Duration, read func(context.Context, jetstream.JetStream) (T, error)) (held T, known bool, err error) {
	if right.heldOff(s.clock.Now()) {
		return held, false, nil
	}
	if errors.Is(s.known.Look().Err(), kvwatch.ErrRefilling) {
		return held, false, errSignsUnread
	}
	js, err := jetstream.New(s.client.Connection())
	if err != nil {
		return held, false, err
	}
	bound = sendRequestBound(bound)
	ctx, cancel := clock.WithShownTimeout(s.clock, ctx, bound)
	defer cancel()
	readCtx, stop := clock.WithShownTimeout(s.clock, ctx, bound*9/10)
	defer stop()
	held, _, err = bus.BoundedOnConnection(ctx, s.client, func() (T, error) { return read(readCtx, js) })
	switch {
	case err == nil:
		right.granted()
		return held, true, nil
	case bus.BucketMissing(err):
		return held, false, nil
	case errors.Is(err, nats.ErrPermissionViolation):
		if right.refused(s.clock.Now().Add(signsRefusedBackoff)) {
			s.logger.Error(signsRefusedLine, slog.String("error", err.Error()))
		}
		return held, false, nil
	}
	s.logger.Warn("listener could not read the presence of the sessions", slog.String("error", err.Error()))
	return held, false, errSignsUnread
}

func registrationCounts(entry session.SessionEntry, state, sign session.State) bool {
	return !entry.ServedElsewhere() && (state == session.Live || state == session.Unresponsive && sign != session.Live)
}

func registrationAnswers(hold *privateHold, sessionID string, entry session.SessionEntry, state, sign session.State) bool {
	return registrationCounts(entry, state, sign) && hold.unseen(sessionID, entryScope(entry)) == nil
}

func (s *signsOfLife) sinceStop(sign presence.SessionPresence) presence.SessionPresence {
	if entry, _ := s.sessions.Lookup(sign.SessionID); weighsEntry(entry) {
		return sign
	}
	record, _ := s.known.Get(sign.SessionID)
	stopped := time.UnixMilli(record.LastSeen)
	sign.Entries = slices.DeleteFunc(sign.Entries, func(process presence.PresenceEntry) bool { return process.StoredAt.Before(stopped) })
	return sign
}

func (s *signsOfLife) reading(ids []string) (*signsRight, func(context.Context, jetstream.JetStream) ([]presence.SessionPresence, error)) {
	if ids == nil || len(ids) > listenerwire.MaxSessionQueryIDs {
		return &s.every, func(ctx context.Context, js jetstream.JetStream) ([]presence.SessionPresence, error) {
			return presence.ListSessions(ctx, js, s.clock.Now())
		}
	}
	return &s.one, func(ctx context.Context, js jetstream.JetStream) ([]presence.SessionPresence, error) {
		held, err := presence.ReadSessions(ctx, js, ids)
		return slices.Collect(maps.Values(held)), err
	}
}

func (s *signsOfLife) running(ctx context.Context, ids []string) (count int, known bool) {
	ids = slices.DeleteFunc(ids, func(id string) bool { return !native.ValidNativeSessionID(id) })
	if s == nil || len(ids) == 0 {
		return 0, true
	}
	right, read := s.reading(ids)
	signs, known, err := readSigns(ctx, s, right, signsCountTimeout, read)
	now := s.clock.Now()
	if err != nil || !known && right.heldOff(now) {
		return 0, false
	}
	slices.Sort(ids)
	for _, sign := range signs {
		if _, asked := slices.BinarySearch(ids, sign.SessionID); asked && s.sinceStop(sign).StateAt(now) == session.Live {
			count++
		}
	}
	return count, true
}

func (s *signsOfLife) join(ctx context.Context, hold *privateHold, query listenerwire.SessionsQuery, entries []session.ListEntry) ([]session.ListEntry, map[string]bool, error) {
	if s == nil {
		return entries, nil, nil
	}
	ids := slices.DeleteFunc(slices.Clone(query.IDs), func(id string) bool {
		entry, state := s.sessions.Lookup(id)
		return !native.ValidNativeSessionID(id) || registrationAnswers(hold, id, entry, state, session.Live)
	})
	if query.IDs != nil && len(ids) == 0 {
		return entries, nil, nil
	}
	right, read := s.reading(ids)
	signs, known, err := readSigns(ctx, s, right, signsListTimeout, read)
	if err != nil || !known {
		return entries, nil, err
	}
	now, bySign, rows := s.clock.Now(), map[string]bool{}, []session.ListEntry(nil)
	for _, sign := range signs {
		sign = s.sinceStop(sign)
		state := sign.StateAt(now)
		entry, registered := s.sessions.Lookup(sign.SessionID)
		if state == session.Gone || registrationCounts(entry, registered, state) {
			continue
		}
		bySign[sign.SessionID] = true
		if state == session.Live || query.IncludeUnresponsive {
			rows = append(rows, session.ListEntry{SessionID: sign.SessionID, SessionEntry: signEntry(sign), State: state})
		}
	}
	if hold.mayHide() {
		if rows, err = s.placeEach(ctx, rows, ids); err != nil {
			return nil, nil, err
		}
	}
	entries = slices.DeleteFunc(entries, func(entry session.ListEntry) bool { return bySign[entry.SessionID] || entry.ServedElsewhere() })
	entries = append(entries, rows...)
	slices.SortFunc(entries, func(a, b session.ListEntry) int { return cmp.Compare(a.SessionID, b.SessionID) })
	return entries, bySign, nil
}

func (s *signsOfLife) placeEach(ctx context.Context, rows []session.ListEntry, asked []string) ([]session.ListEntry, error) {
	read := rows
	for _, id := range asked {
		if !slices.ContainsFunc(rows, func(row session.ListEntry) bool { return row.SessionID == id }) {
			read = append(read, session.ListEntry{SessionID: id})
		}
	}
	ctx, cancel := clock.WithShownTimeout(s.clock, ctx, sendRequestBound(sendSessionReadTimeout))
	defer cancel()
	reads, ctx := errgroup.WithContext(ctx)
	reads.SetLimit(listProbeConcurrency)
	for i := range read {
		reads.Go(func() error {
			_, err := s.place(ctx, read[i].SessionID, &read[i].SessionEntry)
			return err
		})
	}
	return read[:len(rows)], reads.Wait()
}

func (s *signsOfLife) place(ctx context.Context, sessionID string, entry *session.SessionEntry) (*loggedEntry, error) {
	last, err := lastListEntry(ctx, s.client, sessionID)
	if last == nil && err == nil {
		return nil, nil
	}
	var rights native.CanonicalScope
	if err == nil {
		rights, err = last.rights(sessionID)
	}
	if err != nil {
		s.logger.Warn("listener could not read which projects an agent's list names", slog.String("session_id", sessionID), slog.String("error", err.Error()))
		if errors.Is(err, errMalformedSessionList) || errors.Is(err, bus.ErrUnreadableSubject) {
			return nil, nil
		}
		return nil, errSignsUnread
	}
	entry.UpdatedAt = cmp.Or(entry.UpdatedAt, last.at.UnixMilli())
	entry.Projects, entry.BrokerToken, entry.CredentialAt = rights.Projects, true, entry.UpdatedAt
	return last, nil
}

func (s *signsOfLife) lookup(ctx context.Context, hold *privateHold, sessionID string, found session.SessionEntry, state session.State, err error, accept func(session.State) bool) (session.SessionEntry, session.State, []string, error) {
	if s == nil || err != nil && !errors.Is(err, nats.ErrKeyNotFound) ||
		!native.ValidNativeSessionID(sessionID) || registrationAnswers(hold, sessionID, found, state, session.Live) {
		return found, state, nil, err
	}
	held, known, readErr := readSigns(ctx, s, &s.one, sendSessionReadTimeout, func(ctx context.Context, js jetstream.JetStream) (heardPresence, error) {
		return hearSession(ctx, js, sessionID)
	})
	if readErr != nil {
		return session.SessionEntry{}, session.Gone, nil, readErr
	}
	if !known {
		return found, state, nil, err
	}
	now := s.clock.Now()
	held.SessionPresence = s.sinceStop(held.SessionPresence)
	sign := held.StateAt(now)
	if registrationAnswers(hold, sessionID, found, state, sign) {
		return found, state, nil, err
	}
	var entry session.SessionEntry
	if sign != session.Gone {
		entry = signEntry(held.SessionPresence)
	}
	readCtx, cancel := clock.WithShownTimeout(s.clock, ctx, sendRequestBound(sendSessionReadTimeout))
	defer cancel()
	last, readErr := s.place(readCtx, sessionID, &entry)
	switch {
	case readErr != nil:
		return session.SessionEntry{}, session.Gone, nil, readErr
	case registrationCounts(found, state, sign):
		return found, state, nil, err
	case sign != session.Live && last != nil && last.Kind() != listentry.MoveEnd && !held.service.AbsenceKnown(now) && hold.unseen(sessionID, entryScope(entry)) == nil:
		if held.serviceErr != nil {
			s.logger.Warn("listener could not read whether the service that hears the sessions runs", slog.String("error", held.serviceErr.Error()))
		}
		return session.SessionEntry{}, session.Gone, nil, errRecipientAbsenceUnknown
	case accept(sign):
		topics := []string{}
		if last != nil {
			topics = append(topics, last.List.Topics...)
		}
		return entry, sign, topics, nil
	case sign != session.Gone:
		return entry, sign, nil, nats.ErrKeyNotFound
	}
	return found, session.Gone, nil, nats.ErrKeyNotFound
}

func signEntry(sign presence.SessionPresence) session.SessionEntry {
	newest := slices.MaxFunc(sign.Entries, func(a, b presence.PresenceEntry) int { return a.StoredAt.Compare(b.StoredAt) })
	entry := session.SessionEntry{
		SessionID: sign.SessionID, ClientInstanceID: newest.ClientInstanceID, UpdatedAt: newest.StoredAt.UnixMilli(),
		SelfSubscribed: true, Delivery: session.DeliveryConsumer,
	}
	record := newest.Record
	if record == nil {
		return entry
	}
	entry.MachineID, entry.Host, entry.MachineLabel = record.MachineID, record.Host, record.MachineLabel
	entry.Dir, entry.Title, entry.Capabilities = record.Dir, record.Title, record.Capabilities
	entry.Plugin, entry.PluginVersion = record.Plugin, record.PluginVersion
	if place := record.TmuxPlace; place != nil {
		entry.TmuxPlace = &session.TmuxPlace{
			Socket: place.Socket, ServerPID: place.ServerPID, SessionName: place.SessionName,
			WindowID: place.WindowID, WindowIndex: int(place.WindowIndex), WindowName: place.WindowName,
			PaneID: place.PaneID, PaneIndex: int(place.PaneIndex), Layout: place.Layout, Zoomed: place.Zoomed,
		}
	}
	return entry
}
