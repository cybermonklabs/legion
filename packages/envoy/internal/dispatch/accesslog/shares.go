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

// ShareMessage is the message of the line Run logs, once a minute, for each caller that held more
// than a tenth of the database time the process charged in the minute that ended.
const ShareMessage = "dispatch: caller share"

// CallerDatabaseSeconds is the counter of the database time charged to the callers of a server's
// requests, one series for each caller kind (caller_kind) and none for a caller's key.
const CallerDatabaseSeconds = "envoy_dispatch_caller_database_seconds_total"

const callerDatabaseSecondsHelp = "Database time of the server's requests, each request's database time charged to its caller's kind: person, session, token or address"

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
	if c.actingSession != "" {
		return chargeSession, Clip(c.actingSession)
	}
	switch c.kind {
	case KindUser:
		return chargePerson, Clip(c.id)
	case KindSession:
		return chargeSession, Clip(c.id)
	case KindToken, KindService:
		if c.tokenID != "" {
			return chargeToken, Clip(c.tokenID)
		}
		return chargeAddress, Clip(address)
	default:
		return chargeAddress, Clip(address)
	}
}

// Shares is one server's ledger of the database time its requests spend, charged to each request's
// caller when its access line is written (recorder.write): each request's database time, which its
// line writes cut to the millisecond as db_ms, is added to the counter of the caller's kind
// (CallerDatabaseSeconds) and to the caller's time in the UTC minute the line is written in, on
// the ledger's clock. Once a minute Run logs a line for each caller that held more than a tenth of
// the minute that ended. It shows a caller's share and refuses no request for it, and a charge
// sends no statement.
//
// It holds the current minute and the one before, no more, and a minute's map from caller to time
// only until Run reports the minute, so its size is at most the callers of two minutes, at most
// one entry for each request, and it needs no cap of its own. A charge allocates nothing for a
// caller already charged in its minute. Each server builds its own (cmd/dispatch, on the
// process's registry and clock.Real()), so the tests of a package whose servers run beside each
// other keep their own. A nil *Shares charges nothing and runs no loop, for a server a test
// builds that reads no charge.
type Shares struct {
	clock    clock.Clock
	seconds  [chargeKinds]*metrics.SecondsSeries
	observed atomic.Bool

	mu      sync.Mutex
	minutes []*heldMinute
	observe func(kind, key string, spent time.Duration)
}

type chargedCaller struct {
	kind chargeKind
	key  string
}

type heldMinute struct {
	start    time.Time
	callers  map[chargedCaller]*time.Duration
	total    time.Duration
	reported bool
}

// NewShares is a ledger whose counter registry serves, with each kind's series at 0 from the first
// scrape, and whose minutes clk reads; a nil clk is clock.Real().
func NewShares(registry *metrics.Registry, clk clock.Clock) *Shares {
	s := &Shares{clock: cmp.Or[clock.Clock](clk, clock.Real())}
	counter := registry.NewSecondsCounter(CallerDatabaseSeconds, callerDatabaseSecondsHelp)
	for kind := range chargeKinds {
		s.seconds[kind] = counter.Series([2]string{"caller_kind", kind.String()})
	}
	return s
}

// OnChargeForTest hands observe each charge the ledger makes from now on, a charge of 0 included,
// with its kind, key and time, for a test that holds every line a server writes to its charge
// where the line's db_ms, cut to the millisecond and often 0, cannot show it. observe runs under
// the ledger's lock, so it must not call the ledger.
func (s *Shares) OnChargeForTest(observe func(kind, key string, spent time.Duration)) {
	s.mu.Lock()
	s.observe = observe
	s.observed.Store(observe != nil)
	s.mu.Unlock()
}

func (s *Shares) charge(kind chargeKind, key string, spent time.Duration) {
	if s == nil {
		return
	}
	s.seconds[kind].Add(spent)
	if spent <= 0 && !s.observed.Load() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.observe != nil {
		s.observe(kind.String(), key, spent)
	}
	if spent <= 0 {
		return
	}
	held := s.minuteLocked(minuteOf(s.clock.Now()))
	if held.reported {
		return
	}
	caller := chargedCaller{kind, key}
	charged, ok := held.callers[caller]
	if !ok {
		caller.key = strings.Clone(key)
		charged = new(time.Duration)
		held.callers[caller] = charged
	}
	*charged += spent
	held.total += spent
}

func (s *Shares) minuteLocked(start time.Time) *heldMinute {
	for _, held := range s.minutes {
		if held.start.Equal(start) {
			return held
		}
	}
	held := &heldMinute{start: start, callers: map[chargedCaller]*time.Duration{}}
	s.minutes = append(s.minutes, held)
	slices.SortFunc(s.minutes, func(a, b *heldMinute) int { return a.start.Compare(b.start) })
	if len(s.minutes) > 2 {
		s.minutes = slices.Delete(s.minutes, 0, len(s.minutes)-2)
	}
	return held
}

// Run logs the share lines of each minute once it has ended, until ctx ends. It arms its clock for
// each UTC minute boundary rather than on a ticker's grid, which starts where the ticker first read
// the clock. At a boundary it logs, at INFO, one line for each caller whose time is more than a
// tenth of the minute that ended, strictly, largest first, then drops every minute but the current
// one and the one before. A minute with no charge logs nothing. A boundary that passed while the
// process could not run (a clock that jumped several minutes) logs each held minute that has
// ended, oldest first, once, and then drops it. Once ctx ends it logs nothing more: the counter
// holds the time of the minute it did not report. A line's db_ms and process_db_ms are the
// caller's time and the minute's, cut to the millisecond, and its share is their ratio before the
// cut.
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
	minute time.Time
	caller chargedCaller
	spent  time.Duration
	total  time.Duration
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
		for caller, charged := range held.callers {
			if spent := *charged; spent*10 > held.total {
				lines = append(lines, callerShare{minute: held.start, caller: caller, spent: spent, total: held.total})
			}
		}
		slices.SortFunc(lines[first:], func(a, b callerShare) int {
			return cmp.Or(cmp.Compare(b.spent, a.spent), cmp.Compare(a.caller.kind, b.caller.kind), strings.Compare(a.caller.key, b.caller.key))
		})
	}
	for _, line := range lines {
		slog.Info(ShareMessage,
			"minute", line.minute.Format(time.RFC3339),
			"caller_kind", line.caller.kind.String(),
			"caller", line.caller.key,
			"db_ms", line.spent.Milliseconds(),
			"share", strconv.FormatFloat(float64(line.spent)/float64(line.total), 'f', 3, 64),
			"process_db_ms", line.total.Milliseconds(),
		)
	}
	return current.Add(time.Minute)
}

func minuteOf(at time.Time) time.Time {
	return at.UTC().Truncate(time.Minute)
}
