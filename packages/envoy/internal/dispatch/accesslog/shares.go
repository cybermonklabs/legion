package accesslog

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

const ShareMessage = "dispatch: caller share"

const CallerDatabaseSeconds = "envoy_dispatch_caller_database_seconds_total"

const callerDatabaseSecondsHelp = "Database time of the server's requests, each request's db_ms, charged to its caller's kind: person, session, token or address"

type chargeKind uint8

const (
	chargePerson chargeKind = iota
	chargeSession
	chargeToken
	chargeAddress
	chargeKinds
)

var chargeKindNames = [chargeKinds]string{"person", "session", "token", "address"}

func (k chargeKind) String() string { return chargeKindNames[k] }

func (c callerFacts) chargeKey(address string) (chargeKind, string) {
	switch c.kind {
	case KindUser:
		return chargePerson, Clip(c.id)
	case KindSession:
		return chargeSession, Clip(c.id)
	case KindBrokerToken:
		if c.brokerSession != "" {
			return chargeSession, Clip(c.brokerSession)
		}
		return chargeAddress, Clip(address)
	case KindToken, KindService:
		if c.tokenID != "" {
			return chargeToken, Clip(c.tokenID)
		}
		return chargeAddress, Clip(address)
	default:
		return chargeAddress, Clip(address)
	}
}

type Shares struct {
	clock    clock.Clock
	seconds  [chargeKinds]*metrics.SecondsSeries
	observed atomic.Bool

	mu      sync.Mutex
	minutes []*heldMinute
	observe func(kind, key string, milliseconds int64)
}

type chargedCaller struct {
	kind chargeKind
	key  string
}

type heldMinute struct {
	start    time.Time
	callers  map[chargedCaller]int64
	total    int64
	reported bool
}

func NewShares(registry *metrics.Registry, clk clock.Clock) *Shares {
	s := &Shares{clock: cmp.Or[clock.Clock](clk, clock.Real())}
	counter := registry.NewSecondsCounter(CallerDatabaseSeconds, callerDatabaseSecondsHelp)
	for kind := range chargeKinds {
		s.seconds[kind] = counter.Series([2]string{"caller_kind", kind.String()})
	}
	return s
}

func (s *Shares) OnChargeForTest(observe func(kind, key string, milliseconds int64)) {
	s.mu.Lock()
	s.observe = observe
	s.observed.Store(observe != nil)
	s.mu.Unlock()
}

func (s *Shares) charge(kind chargeKind, key string, milliseconds int64) {
	if s == nil {
		return
	}
	s.seconds[kind].AddMilliseconds(milliseconds)
	if milliseconds <= 0 && !s.observed.Load() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.observe != nil {
		s.observe(kind.String(), key, milliseconds)
	}
	if milliseconds <= 0 {
		return
	}
	held := s.minuteLocked(minuteOf(s.clock.Now()))
	if held.reported {
		return
	}
	held.callers[chargedCaller{kind, key}] += milliseconds
	held.total += milliseconds
}

func (s *Shares) minuteLocked(start time.Time) *heldMinute {
	for _, held := range s.minutes {
		if held.start.Equal(start) {
			return held
		}
	}
	held := &heldMinute{start: start, callers: map[chargedCaller]int64{}}
	s.minutes = append(s.minutes, held)
	slices.SortFunc(s.minutes, func(a, b *heldMinute) int { return a.start.Compare(b.start) })
	if len(s.minutes) > 2 {
		s.minutes = slices.Delete(s.minutes, 0, len(s.minutes)-2)
	}
	return held
}

func (s *Shares) Run(ctx context.Context) {
	if s == nil {
		return
	}
	now := s.clock.Now()
	boundary := s.clock.NewTimer(minuteOf(now).Add(time.Minute).Sub(now))
	defer boundary.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-boundary.C():
		}
		if ctx.Err() != nil {
			return
		}
		boundary.ResetAt(s.report())
	}
}

type callerShare struct {
	minute       time.Time
	caller       chargedCaller
	milliseconds int64
	total        int64
}

func (s *Shares) report() (next time.Time) {
	s.mu.Lock()
	current := minuteOf(s.clock.Now())
	var ended []heldMinute
	for _, held := range s.minutes {
		if held.reported || !held.start.Before(current) {
			continue
		}
		held.reported = true
		ended = append(ended, *held)
		held.callers = nil
	}
	before := current.Add(-time.Minute)
	s.minutes = slices.DeleteFunc(s.minutes, func(held *heldMinute) bool { return held.start.Before(before) })
	s.mu.Unlock()
	var lines []callerShare
	for _, held := range ended {
		first := len(lines)
		for caller, milliseconds := range held.callers {
			if milliseconds*10 > held.total {
				lines = append(lines, callerShare{minute: held.start, caller: caller, milliseconds: milliseconds, total: held.total})
			}
		}
		slices.SortFunc(lines[first:], func(a, b callerShare) int {
			return cmp.Or(cmp.Compare(b.milliseconds, a.milliseconds), cmp.Compare(a.caller.kind, b.caller.kind), strings.Compare(a.caller.key, b.caller.key))
		})
	}
	for _, line := range lines {
		slog.Info(ShareMessage,
			"minute", line.minute.Format(time.RFC3339),
			"caller_kind", line.caller.kind.String(),
			"caller", line.caller.key,
			"db_ms", line.milliseconds,
			"share", strconv.FormatFloat(float64(line.milliseconds)/float64(line.total), 'f', 3, 64),
			"process_db_ms", line.total,
		)
	}
	return current.Add(time.Minute)
}

func minuteOf(at time.Time) time.Time {
	return at.UTC().Truncate(time.Minute)
}
