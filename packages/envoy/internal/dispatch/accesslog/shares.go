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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

// ShareMessage is the message of the line Run logs, once a minute, for each caller that held more
// than a tenth of the database time the process charged in the minute that ended.
const ShareMessage = "dispatch: caller share"

// CallerDatabaseSeconds is the counter of the database time charged to the callers of a server's
// requests, one series for each caller kind (caller_kind) and none for a caller's key.
const CallerDatabaseSeconds = "envoy_dispatch_caller_database_seconds_total"

const callerDatabaseSecondsHelp = "Database time of the server's requests, each request's db_ms, charged to its caller's kind: person, session, token or address"

// chargeKind is the kind of caller a request's database time is charged to, the counter's
// caller_kind and the share line's.
type chargeKind uint8

const (
	// chargePerson is a signed-in person, keyed by the login the line names.
	chargePerson chargeKind = iota
	// chargeSession is an agent session, keyed by the session id the line names.
	chargeSession
	// chargeToken is a token keyed by its own id, or a GitHub Actions token keyed by its run's
	// check run.
	chargeToken
	// chargeAddress is a request whose credential names no caller this ledger can key, keyed by
	// the address the line names (auth.ForwardedAddress).
	chargeAddress
	chargeKinds
)

var chargeKindNames = [chargeKinds]string{"person", "session", "token", "address"}

func (k chargeKind) String() string { return chargeKindNames[k] }

// chargeKey is the kind and key the request's database time is charged to, in order: a signed-in
// person by the login the line names; else a session by the id the line names,
// whether named in the request's actor or proved by a broker token; else a personal token or
// Kubernetes service-account token by its own id (agent_tokens.id or agent_read_tokens.id, or
// verified jti else bound pod uid), never its owner or subject, and a CI job's GitHub Actions token
// by the run's check run the line names (ci-run:<repository>#<check run>); else the address the
// line names (address, auth.ForwardedAddress, never peer), which takes the shared token with no
// session, no credential, a broker token that proved no session, and a token whose id is empty.
// The key is the line's own cut of the text (Clip).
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
	case KindActionsToken:
		if c.id != "" {
			return chargeToken, Clip(c.id)
		}
		return chargeAddress, Clip(address)
	default:
		return chargeAddress, Clip(address)
	}
}

// Shares is one server's ledger of the database time its requests spend, charged to each request's
// caller when its access line is written (recorder.write): the time is the line's own db_ms, added
// to the counter of the caller's kind (CallerDatabaseSeconds) and to the caller's time in the UTC
// minute the line is written in, on the ledger's clock. Once a minute Run logs a line for each
// caller that held more than a tenth of the minute that ended. It shows a caller's share and
// refuses no request for it, and a charge sends no statement.
//
// It holds the current minute and the one before, no more, and a minute's map from caller to time
// only until Run reports the minute, so its size is at most the callers of two minutes, at most
// one entry for each request, and it needs no cap of its own. A charge allocates nothing for a
// caller already charged in its minute. Each server builds its own (cmd/dispatch, on the
// process's registry and clock.Real()), so the tests of a package whose servers run beside each
// other keep their own. A nil *Shares charges nothing and runs no loop, for a server a test
// builds that reads no charge.
type Shares struct {
	clock clock.Clock
	// seconds is the counter's series of each kind, bound once.
	seconds [chargeKinds]*metrics.SecondsSeries
	// observed is whether observe is set, read without the lock, so a charge of 0 ms takes the
	// lock only for a test that observes it.
	observed atomic.Bool

	mu sync.Mutex
	// minutes are the minutes held, oldest first: at most two.
	minutes []*heldMinute
	// observe is OnChargeForTest's function, nil outside a test.
	observe func(kind, key string, milliseconds int64)
}

// chargedCaller is a caller a minute holds time for.
type chargedCaller struct {
	kind chargeKind
	key  string
}

// heldMinute is the time charged in one UTC minute: each caller's and their total, and whether Run
// has logged the minute's lines. Run takes callers from the minute when it reports it, which
// leaves it nil.
type heldMinute struct {
	start    time.Time
	callers  map[chargedCaller]int64
	total    int64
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

// OnChargeForTest hands observe each charge the ledger makes from now on, a charge of 0 ms
// included, with its kind, key and time, for a test that holds every line a server writes to its
// charge where the line's db_ms alone, often 0, cannot show it. observe runs under the ledger's
// lock, so it must not call the ledger.
func (s *Shares) OnChargeForTest(observe func(kind, key string, milliseconds int64)) {
	s.mu.Lock()
	s.observe = observe
	s.observed.Store(observe != nil)
	s.mu.Unlock()
}

// charge adds milliseconds, a request's db_ms, to the counter of kind and to the caller's time in
// the minute the ledger's clock reads, read under the ledger's lock so the charge lands on one side
// of Run's report of that minute. A request that spent no time in the database adds nothing to a
// minute, and takes the lock only when a test observes the ledger (OnChargeForTest). A charge
// into a minute Run has reported, which only a clock that stepped back reaches, adds nothing to
// it either.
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

// minuteLocked is the held minute that starts at start, begun when none is held. The ledger holds
// two minutes, so beginning a third drops the oldest: a minute Run has reported, unless Run fell a
// whole minute behind, which only a process that could not run for that long does.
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

// Run logs the share lines of each minute once it has ended, until ctx ends. It arms its clock for
// each UTC minute boundary rather than on a ticker's grid, which starts where the ticker first read
// the clock. At a boundary it logs, at INFO, one line for each caller whose time is more than a
// tenth of the minute that ended, strictly, largest first, then drops every minute but the current
// one and the one before. A minute with no charge logs nothing. A boundary that passed while the
// process could not run (a clock that jumped several minutes) logs each held minute that has
// ended, oldest first, once, and then drops it. Once ctx ends it logs nothing more: the counter
// holds the time of the minute it did not report.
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

// callerShare is one line Run logs: the caller's time in a minute that ended, and that minute's
// total.
type callerShare struct {
	minute       time.Time
	caller       chargedCaller
	milliseconds int64
	total        int64
}

// report logs the share lines of each held minute that has ended and not been reported, oldest
// first, drops every minute but the current one and the one before, and returns the next minute
// boundary, all on one reading of the clock. Under the lock it marks each such minute reported
// and takes its callers from it; it picks, sorts and logs the lines once it has let the lock go,
// so no charge waits on that work or on the log's write.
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
			// More than a tenth, in whole milliseconds: a caller at exactly a tenth is not logged.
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

// minuteOf is the start of the UTC minute that holds at.
func minuteOf(at time.Time) time.Time {
	return at.UTC().Truncate(time.Minute)
}
