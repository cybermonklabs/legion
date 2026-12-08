//go:build cipher_renew_trace

package enroll

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"
)

const renewalTraceCapacity = 4096

// Append-only bounded retention. Formatting and output happen only after broker stop.
// Extra samples and this mutex can perturb tagged renewal, including issuance-to-Commit.
var renewalTraces = &renewalTraceStore{origin: time.Now()}

type renewalTraceStore struct {
	sync.Mutex
	origin                time.Time
	records               [renewalTraceCapacity]renewalTraceRecord
	used                  int
	dropped, next, active uint64
	sealed                bool
}

type renewalTraceRecord struct {
	id, event, class    string
	ordinal             uint64
	at, issued, expires time.Time
}

type renewalTrace struct {
	id      string
	ordinal uint64
}

func (s *renewalTraceStore) add(r renewalTraceRecord) {
	// Caller holds the mutex. First records survive capacity and a shutdown snapshot.
	if s.sealed || s.used == len(s.records) {
		s.dropped++
		return
	}
	s.records[s.used] = r
	s.used++
}

func beginRenewalTrace(id string) renewalTrace {
	at := time.Now()
	s := renewalTraces
	s.Lock()
	defer s.Unlock()
	s.next++
	s.active++
	r := renewalTrace{id: id, ordinal: s.next}
	s.add(renewalTraceRecord{id: id, ordinal: r.ordinal, event: "entry", at: at})
	return r
}

func renewalResult(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	default:
		return "error"
	}
}

func (r renewalTrace) exec(issued, expires time.Time, err error) {
	at := time.Now() // Exec returned before this sample, before any trace lock.
	s := renewalTraces
	s.Lock()
	defer s.Unlock()
	s.add(renewalTraceRecord{id: r.id, ordinal: r.ordinal, event: "exec", at: at,
		issued: issued, expires: expires, class: renewalResult(err)})
}

func (r renewalTrace) commit(err error) {
	at := time.Now() // Commit returned before this sample, before any trace lock.
	s := renewalTraces
	s.Lock()
	defer s.Unlock()
	s.add(renewalTraceRecord{id: r.id, ordinal: r.ordinal, event: "commit", at: at, class: renewalResult(err)})
}

func (r renewalTrace) end() {
	at := time.Now()
	s := renewalTraces
	s.Lock()
	defer s.Unlock()
	s.active--
	s.add(renewalTraceRecord{id: r.id, ordinal: r.ordinal, event: "end", at: at})
}

func renewalNS(n int64) string { return strconv.FormatInt(n, 10) }

func renewalMono(at, origin time.Time) string {
	if at == at.Round(0) || origin == origin.Round(0) {
		return ""
	}
	return renewalNS(int64(at.Sub(origin)))
}

// FlushRenewalTrace seals and emits the process's first events after the existing stop.
// Active calls make late events and final loss counts unknown, not complete. No wait
// or new lifecycle gate is added. The logger serializes these lines with other logs.
func FlushRenewalTrace(log *slog.Logger) { renewalTraces.flush(log) }

func (s *renewalTraceStore) flush(log *slog.Logger) {
	s.Lock()
	defer s.Unlock()
	s.sealed = true
	for _, r := range s.records[:s.used] {
		fields := []any{
			"side", "broker", "event", r.event, "enrollment_id", r.id,
			"ordinal", strconv.FormatUint(r.ordinal, 10), "class", r.class,
			"wall_ns", renewalNS(r.at.UnixNano()), "mono_ns", renewalMono(r.at, s.origin),
		}
		if !r.issued.IsZero() {
			fields = append(fields, "issued_wall_ns", renewalNS(r.issued.UnixNano()),
				"issued_mono_ns", renewalMono(r.issued, s.origin), "expires_ns", renewalNS(r.expires.UnixNano()))
		}
		log.Info("cipher renewal trace", fields...)
	}
	log.Info("cipher renewal trace", "side", "broker", "event", "footer",
		"records", strconv.Itoa(s.used), "capacity", strconv.Itoa(len(s.records)),
		"dropped", strconv.FormatUint(s.dropped, 10), "active", strconv.FormatUint(s.active, 10))
}
