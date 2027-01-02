package natscallout

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

const logInterval = time.Minute

const maxRefusedSessions = 1 << 15

type refusedSessions struct {
	mu     sync.Mutex
	clock  clock.Clock
	logged map[string]time.Time
	due    []refusedSession
}

type refusedSession struct{ id, label, person, memberKind string }

func (r *refusedSessions) add(refused refusedSession) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock.Now()
	last, known := r.logged[refused.id]
	if known && now.Sub(last) < logInterval || !known && len(r.logged) == maxRefusedSessions || len(r.due) == maxRefusedSessions {
		return
	}
	if r.logged == nil {
		r.logged = make(map[string]time.Time)
	}
	r.logged[refused.id] = now
	r.due = append(r.due, refused)
}

func (r *refusedSessions) take() []refusedSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock.Now()
	maps.DeleteFunc(r.logged, func(_ string, at time.Time) bool { return now.Sub(at) >= logInterval })
	due := r.due
	r.due = nil
	return due
}

type tally struct {
	mu     sync.Mutex
	counts map[string]int64
	first  map[string]string
	logged time.Time
	clock  clock.Clock
}

func (t *tally) add(key string, detail func() string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	if t.counts[key] == 0 {
		t.first[key] = detail()
	}
	t.counts[key]++
}

func (t *tally) addCount(key string, n int64, detail string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	if _, kept := t.first[key]; !kept && detail != "" {
		t.first[key] = detail
	}
	t.counts[key] += n
}

func (t *tally) init() {
	if t.counts == nil {
		t.counts, t.first = make(map[string]int64), make(map[string]string)
	}
}

func (t *tally) now() time.Time {
	if t.clock == nil {
		return time.Now()
	}
	return t.clock.Now()
}

func (t *tally) take(final bool) (map[string]int64, map[string]string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if len(t.counts) == 0 || (!final && !t.logged.IsZero() && now.Sub(t.logged) < logInterval) {
		return nil, nil, false
	}
	counts, first := t.counts, t.first
	t.counts, t.first, t.logged = make(map[string]int64), make(map[string]string), now
	return counts, first, true
}

func (s *Service) reportWhileRunning() {
	defer close(s.reported)
	ticker := time.NewTicker(s.settings.tick)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.report(false)
		case <-s.stopReport:
			s.report(true)
			return
		}
	}
}

func (s *Service) report(final bool) {
	s.reportLogin()
	if counts, first, ok := s.answer.dropped.take(final); ok {
		s.answer.logAt(slog.LevelWarn, "natscallout: dropped authorization requests unanswered; the hub refuses each client at its authorization timeout",
			append(countFields(counts, first), "waiting_bound", s.settings.maxWaiting, "refusing_bound", s.settings.maxRefusing)...)
	}
	if counts, first, ok := s.answer.refusals.take(final); ok {
		level := slog.LevelWarn
		message := "natscallout: refused NATS connections"
		if counts[labelUnsealed] > 0 {
			level = slog.LevelError
			message = "natscallout: refused NATS connections, among them requests that arrived in the clear: the hub's auth_callout names no xkey, so every token and proof crosses the wire unencrypted"
		}
		s.answer.logAt(level, message, countFields(counts, first)...)
	}
	for _, refused := range s.answer.sessions.take() {
		s.answer.logAt(slog.LevelWarn, "natscallout: refused a session for its mail path",
			"session", answer.MaskLogText(refused.id), "reason", refused.label, "person", refused.person, "member_kind", refused.memberKind)
	}
	if counts, first, ok := s.answer.shortTokens.take(final); ok {
		s.answer.logAt(slog.LevelWarn, "natscallout: admitted a service token with less than two minutes left; check that its source renews it", countFields(counts, first)...)
	}
	if counts, first, ok := s.answer.failures.take(final); ok {
		s.answer.logAt(slog.LevelWarn, "natscallout: answers that could not be sent", countFields(counts, first)...)
	}
	if counts, first, ok := s.answer.unread.take(final); ok {
		s.answer.logAt(slog.LevelWarn, "natscallout: admitted sessions that cannot send to a role, because the authority in the broker's answer cannot be read", countFields(counts, first)...)
	}
	s.answer.reportDecisions()
}

func (r *Refusal) detail(kind, host string, arrived, answered time.Time) string {
	detail := fmt.Sprintf("%s (%s from %s at %s)", r.Reason, kind, host, answered.UTC().Format("2006-01-02T15:04:05.000Z"))
	if r.Cause != nil {
		detail += ": " + r.Cause.Error()
	}
	var unread *sessionpath.Unread
	if errors.As(r.Cause, &unread) {
		detail += ";"
		for number := range slices.Chunk(unread.Fields(arrived), 2) {
			detail += fmt.Sprintf(" %v=%v", number...)
		}
	}
	return answer.MaskLogText(detail)
}

func countFields(counts map[string]int64, first map[string]string) []any {
	keys := make([]string, 0, len(counts))
	total := int64(0)
	for key, n := range counts {
		keys = append(keys, key)
		total += n
	}
	slices.Sort(keys)
	fields := []any{"count", total}
	for _, key := range keys {
		fields = append(fields, key, counts[key])
		if detail, kept := first[key]; kept {
			fields = append(fields, key+"_first", detail)
		}
	}
	return fields
}
