package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

const (
	expirySearchBudget   = 5 * time.Second
	expirySearchesAtOnce = 4
	expirySearchSlack    = time.Hour
	expirySearchOverdue  = time.Hour
)

const expirySearchOverdueLine = "the search for the next message that a session is owed has not ended for more than an hour; each cycle goes on with it, and until it ends, mail that the session loses can join a notice that it has already had"

type expirySearches struct {
	mu      sync.Mutex
	slots   chan struct{}
	running map[string]bool
	round   bool
	undone  map[string]expiryUndone
}

type expiryUndone struct {
	since time.Time
	named bool
}

func (m *sessionRelays) searchBeside(sessionID string) {
	if m.expiry.searches.begin(sessionID, true) {
		m.lines.Go(func() { m.searchInTurn(sessionID) })
	}
}

func (m *sessionRelays) searchInTurn(sessionID string) {
	select {
	case m.expiry.searches.slots <- struct{}{}:
		defer func() { <-m.expiry.searches.slots }()
	case <-m.ctx.Done():
	}
	for again := true; again; again = m.expiry.searches.end(sessionID) {
		m.searchExpiry(m.ctx, sessionID)
	}
}

func (s *expirySearches) begin(sessionID string, ask bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if asked, running := s.running[sessionID]; running {
		s.running[sessionID] = asked || ask
		return false
	}
	if s.running == nil {
		s.running = map[string]bool{}
	}
	s.running[sessionID] = false
	return true
}

func (s *expirySearches) end(sessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[sessionID] {
		s.running[sessionID] = false
		return true
	}
	delete(s.running, sessionID)
	return false
}

func (m *sessionRelays) searchRound(walks bool) {
	searches := &m.expiry.searches
	searches.mu.Lock()
	defer searches.mu.Unlock()
	if searches.round {
		return
	}
	var own, stopped []string
	for _, sessionID := range m.cfg.known.OpenSessions() {
		entry, state := m.sessions.Lookup(sessionID)
		switch {
		case state == session.Live && entry.MachineID == m.machineID:
			own = append(own, sessionID)
		case state != session.Live && walks:
			stopped = append(stopped, sessionID)
		}
	}
	sessions := append(own, stopped...)
	for sessionID := range searches.undone {
		if !slices.Contains(sessions, sessionID) {
			delete(searches.undone, sessionID)
		}
	}
	if len(sessions) == 0 {
		return
	}
	searches.round = true
	m.lines.Go(func() {
		next := make(chan string)
		var wg sync.WaitGroup
		for range min(expirySearchesAtOnce, len(sessions)) {
			wg.Go(func() {
				for sessionID := range next {
					if searches.begin(sessionID, false) {
						m.searchInTurn(sessionID)
					}
				}
			})
		}
		for _, sessionID := range sessions {
			next <- sessionID
		}
		close(next)
		wg.Wait()
		searches.mu.Lock()
		searches.round = false
		searches.mu.Unlock()
	})
}

func (m *sessionRelays) searchExpiry(ctx context.Context, sessionID string) {
	reads, cancel := clock.WithShownTimeout(m.clk(), ctx, expirySearchBudget)
	defer cancel()
	var err error
	for again := true; again && err == nil; {
		again = false
		record, held := m.cfg.known.Get(sessionID)
		if !held || record.Expiry == nil || len(record.Expiry.Open) == 0 {
			break
		}
		search, readErr := m.readExpirySearch(reads, record)
		if search != nil {
			again, err = m.recordExpirySearch(ctx, sessionID, search)
		}
		err = errors.Join(readErr, err)
	}
	m.noteExpirySearch(ctx, sessionID, err)
}

func (m *sessionRelays) noteExpirySearch(ctx context.Context, sessionID string, err error) {
	if ctx.Err() != nil {
		return
	}
	record, held := m.cfg.known.Get(sessionID)
	searches := &m.expiry.searches
	searches.mu.Lock()
	defer searches.mu.Unlock()
	if !held || record.Expiry == nil || len(record.Expiry.Open) == 0 {
		delete(searches.undone, sessionID)
		return
	}
	now := m.clk().Now()
	undone, found := searches.undone[sessionID]
	if !found {
		undone.since = now
	}
	if !undone.named && now.Sub(undone.since) > expirySearchOverdue {
		undone.named = true
		m.logger.Warn(expirySearchOverdueLine, slog.String("session_id", sessionID), slog.Int("sets", len(record.Expiry.Open)), slog.Any("error", err))
	}
	if searches.undone == nil {
		searches.undone = map[string]expiryUndone{}
	}
	searches.undone[sessionID] = undone
}

type expiryFilterRead struct {
	filter  string
	through uint64
	stuck   bool
	stored  bus.StoredMessage
	err     error
}

func (m *sessionRelays) readExpirySearch(ctx context.Context, record session.KnownSession) (*session.ExpirySearch, error) {
	stream, err := m.cfg.client.ExpiryStream(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the stream for the search of %s: %w", record.SessionID, err)
	}
	floor, err := m.expiryFloor(ctx, record.SessionID)
	if err != nil {
		return nil, fmt.Errorf("read the position of %s for its search: %w", record.SessionID, err)
	}
	search := record.Expiry.Search(stream.StreamID, m.expiry.build)
	from := search.From()
	if from == math.MaxUint64 {
		return search, nil
	}
	walked, young := m.expiryWalked(stream)
	reach := expiryReachOf(record)
	answered := m.answeredExpiry(record.SessionID, stream.StreamID)
	filters := bus.SessionConsumerFilters(bus.SessionOwnSubjects(record.SessionID), sessionConsumerFilter(record.SessionID, record.Topics))
	reads := make([]*expiryFilterRead, len(filters))
	for i, filter := range filters {
		reads[i] = &expiryFilterRead{filter: filter, through: max(from, floor)}
	}
	owner := bus.WithStoredReadOwner(ctx, bus.AgentReadOwner, record.SessionID)
	var failed error
	for failed == nil {
		behind := expiryReadsBehind(reads, search.Enough())
		if len(behind) == 0 {
			break
		}
		sideBySide(len(behind), func(i int) {
			behind[i].stored, behind[i].err = m.cfg.client.NextStoredMessage(owner, behind[i].filter, behind[i].through+1)
		})
		for _, read := range behind {
			stored := read.stored
			read.stored = bus.StoredMessage{}
			switch {
			case errors.Is(read.err, nats.ErrMsgNotFound):
				read.through = math.MaxUint64
				continue
			case errors.Is(read.err, bus.ErrUnreadableSubject):
				read.stuck = true
				continue
			case read.err != nil:
				failed = cmp.Or(failed, fmt.Errorf("search what %s is owed after %d: %w", record.SessionID, read.through, read.err))
				continue
			case stored.Sequence > walked && stored.Time.After(young):
				read.through = math.MaxUint64
				continue
			}
			read.through = stored.Sequence
			if expirySkips(stored, stream.MaxAge) || !reach.owes(stream.StreamID, stored, m.expiryReceiptSubject(stored)) ||
				record.Expiry.Settles(stream.StreamID, stored.Sequence, stored.Sequence) || answered(stored.Sequence) {
				continue
			}
			search.Find(m.expiryCandidate(record.SessionID, stream.StreamID, stored))
		}
	}
	for _, read := range reads {
		search.Through = min(search.Through, read.through)
	}
	return search, failed
}

func (m *sessionRelays) expiryWalked(stream bus.ExpiryStreamState) (through uint64, young time.Time) {
	walk, _ := m.expiryWalkOf(stream.StreamID)
	now := m.clk().Now()
	if saved := time.UnixMilli(walk.StoredAt); saved.After(now) {
		now = saved
	}
	return walk.Through, now.Add(expirySearchSlack - stream.MaxAge/3*2)
}

func expiryReadsBehind(reads []*expiryFilterRead, enough uint64) []*expiryFilterRead {
	var behind []*expiryFilterRead
	for _, read := range reads {
		if !read.stuck && read.through < enough {
			behind = append(behind, read)
		}
	}
	slices.SortStableFunc(behind, func(a, b *expiryFilterRead) int { return cmp.Compare(a.through, b.through) })
	return behind[:min(len(behind), expiryWalkReadAhead)]
}

func (m *sessionRelays) recordExpirySearch(ctx context.Context, sessionID string, search *session.ExpirySearch) (again bool, err error) {
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	defer cancel()
	err = m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		stream, err := m.cfg.client.ExpiryStream(ctx)
		if err != nil {
			return err
		}
		again = record.Expiry.EndSearch(search, session.ExpiryRead{
			StreamID: stream.StreamID, First: stream.First, Answered: m.answeredExpiry(sessionID, stream.StreamID),
		})
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("record the search of %s: %w", sessionID, err)
	}
	return again, nil
}

func (m *sessionRelays) answeredExpiry(sessionID, streamID string) func(sequence uint64) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	var answered []seqRanges
	for record := range m.records {
		if done := record.done[streamID]; record.sessionID == sessionID && done != nil {
			answered = append(answered, slices.Clone(*done))
		}
	}
	return func(sequence uint64) bool {
		return slices.ContainsFunc(answered, func(done seqRanges) bool { return done.contains(sequence) })
	}
}

func sideBySide(count int, work func(i int)) {
	for first := 0; first < count; first += expiryWalkReadAhead {
		var wg sync.WaitGroup
		for i := first; i < min(count, first+expiryWalkReadAhead); i++ {
			wg.Go(func() { work(i) })
		}
		wg.Wait()
	}
}
