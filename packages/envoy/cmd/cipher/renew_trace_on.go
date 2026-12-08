//go:build cipher_renew_trace

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"sync"
	"time"
)

const renewalTraceCapacity = 4096
const renewalTraceMessage = "cipher renewal trace"

// The store retains the first events. It neither writes nor formats during renewal.
// Its mutex and extra clock reads can perturb this diagnostic build.
var renewalTraces = &renewalTraceStore{origin: time.Now()}

type renewalTraceStore struct {
	sync.Mutex
	origin  time.Time
	records [renewalTraceCapacity]renewalTraceRecord
	used    int
	dropped uint64
}

type renewalTraceRecord struct {
	id, event, class string
	ordinal          uint64
	at, expires      time.Time
	requested        time.Duration
}

type renewalTrace struct {
	id      string
	ordinal uint64
}

func newRenewalTrace(id string) renewalTrace { return renewalTrace{id: id} }

func (s *renewalTraceStore) add(r renewalTraceRecord) {
	s.Lock()
	defer s.Unlock()
	if s.used == len(s.records) {
		s.dropped++
		return
	}
	s.records[s.used] = r
	s.used++
}

func (r *renewalTrace) attempt(tokenErr error) {
	at := time.Now()
	r.ordinal++
	class := "call"
	if tokenErr != nil {
		class = "token_unread_no_call"
	}
	renewalTraces.add(renewalTraceRecord{id: r.id, ordinal: r.ordinal, event: "attempt", at: at, class: class})
}

func (r *renewalTrace) answer(ctx context.Context, tokenErr error, expires time.Time, err error) {
	at := time.Now()
	class := "ok"
	var refused *apiError
	var notSent *signError
	var beforeCall *refusedBeforeCall
	var unreachable *unreachableError
	var cutOff *cutOffError
	switch {
	case tokenErr != nil:
		class = "token_unread_no_call"
	case err == nil:
	case errors.As(err, &notSent), errors.As(err, &beforeCall):
		class = "local_no_call"
	case ctx.Err() != nil:
		class = "canceled_call_unknown"
	case errors.As(err, &refused):
		class = "http_refused"
		if refused.Permanent() {
			class = "http_terminal"
		} else if refused.Code == issuerUnavailable {
			class = "http_issuer_unavailable"
		}
	case errors.As(err, &unreachable):
		class = "unreachable_call_unknown"
	case errors.As(err, &cutOff):
		class = "answer_cut_off"
	default:
		class = "answer_or_local_error_unknown"
	}
	renewalTraces.add(renewalTraceRecord{id: r.id, ordinal: r.ordinal, event: "answer", at: at, expires: expires, class: class})
}

func (r *renewalTrace) now(at time.Time) {
	renewalTraces.add(renewalTraceRecord{id: r.id, ordinal: r.ordinal, event: "now", at: at})
}

func (r *renewalTrace) sleep(wait time.Duration) {
	at := time.Now()
	renewalTraces.add(renewalTraceRecord{id: r.id, ordinal: r.ordinal, event: "sleep", at: at, requested: wait})
}

func (r *renewalTrace) wake(err error) {
	at := time.Now()
	class := "ok"
	if err != nil {
		class = "interrupted"
	}
	renewalTraces.add(renewalTraceRecord{id: r.id, ordinal: r.ordinal, event: "wake", at: at, class: class})
}

func traceNS(n int64) string { return strconv.FormatInt(n, 10) }

func traceMono(at, origin time.Time) string {
	if at == at.Round(0) || origin == origin.Round(0) {
		return ""
	}
	return traceNS(int64(at.Sub(origin)))
}

// flush runs only after cmdRenew's actual loop returns. All nanoseconds are strings,
// including the original loop Now, which can lack monotonic time in fake-clock controls.
func flushRenewalTrace(w io.Writer) { renewalTraces.flush(w) }

func (s *renewalTraceStore) flush(w io.Writer) {
	s.Lock()
	defer s.Unlock()
	out := json.NewEncoder(w)
	for _, r := range s.records[:s.used] {
		fields := map[string]string{
			"message": renewalTraceMessage, "side": "client", "event": r.event,
			"enrollment_id": r.id, "ordinal": strconv.FormatUint(r.ordinal, 10),
			"wall_ns": traceNS(r.at.UnixNano()), "mono_ns": traceMono(r.at, s.origin),
			"class": r.class,
		}
		if !r.expires.IsZero() {
			fields["expires_ns"] = traceNS(r.expires.UnixNano())
		}
		if r.event == "sleep" {
			fields["requested_ns"] = traceNS(int64(r.requested))
		}
		if out.Encode(fields) != nil {
			return // No footer: the consumer must report the incomplete output.
		}
	}
	_ = out.Encode(map[string]string{
		"message": renewalTraceMessage, "side": "client", "event": "footer",
		"records": strconv.Itoa(s.used), "dropped": strconv.FormatUint(s.dropped, 10),
		"capacity": strconv.Itoa(len(s.records)),
	})
}
