package sim

import (
	"encoding/json"
	"math"
	"math/bits"
	"math/rand/v2"
	"sort"
	"time"
)

// LoadModel gives deterministic uncached input tokens per issue-minute and the
// rate of a Poisson kill process per issue-hour. The remaining fields describe
// the recorded observations used to fit those rates. Their JSON names are also
// the load section of a fit's models file.
type LoadModel struct {
	Tokens         float64 `json:"tokens"`
	RecordedTokens int64   `json:"recordedTokens"`
	Kills          float64 `json:"kills"`
	RecordedKills  int     `json:"recordedKills"`
	IssueHours     float64 `json:"issueHours"`
	Hours          float64 `json:"hours"`
	// Incomplete retains a fit's missing flight denominator. It cannot become a
	// zero-rate model or a numeric parameter of a required forecast.
	Incomplete []ProjectionGap `json:"incomplete,omitempty"`
}

func (model LoadModel) MarshalJSON() ([]byte, error) {
	type plain LoadModel
	if len(model.Incomplete) == 0 {
		return json.Marshal(plain(model))
	}
	return json.Marshal(struct {
		plain
		Tokens     *float64 `json:"tokens"`
		Kills      *float64 `json:"kills"`
		IssueHours *float64 `json:"issueHours"`
	}{plain: plain(model)})
}

// loadRun integrates the run's piecewise-constant flight count as its clock
// advances. Whole minutes retain integer tokens, while the open minute keeps
// exact issue-nanoseconds until conversion at the shared int64 boundary.
// Kills keep a cumulative exposure threshold, not a new draw at each change
// of flight. Neither process reads coverage: the fit's denominator is all
// issue-hours. Coverage and project limits apply only to signal readings.
type loadRun struct {
	model LoadModel
	from  time.Time
	at    time.Time
	// tokens holds each complete minute from from. issueTime is the exposure
	// already integrated in the minute now under way.
	tokens    []int64
	issueTime int64
	// exposureHi and exposureLo keep cumulative issue-nanoseconds as an
	// unsigned 128-bit integer. Multiplying a time.Duration by an int can
	// exceed int64 even though both the interval and flight count are valid.
	// next is the Poisson threshold in the same units, from Exp(1) draws.
	exposureHi uint64
	exposureLo uint64
	next       float64
	draw       *rand.Rand
	kills      []time.Time
}

func newLoadRun(model LoadModel, from time.Time, recorded []flightAt, draw *rand.Rand) *loadRun {
	l := &loadRun{model: model, from: from.Truncate(time.Minute), at: from, draw: draw}
	// A minute wholly before From keeps its recorded tokens. The minute
	// straddling From instead uses fitted tokens on recorded prefix flight,
	// followed by simulated suffix flight. No held-out token count is prorated.
	if model.Tokens > 0 {
		l.issueTime = prefixIssueTime(recorded, l.from, from)
	}
	if model.Kills > 0 {
		l.next = l.killExposure()
	}
	return l
}

// prefixIssueTime reads only the initial minute's legitimate pre-window state.
// Later advances never scan the flight history.
func prefixIssueTime(recorded []flightAt, from, to time.Time) int64 {
	place := sort.Search(len(recorded), func(i int) bool { return recorded[i].at.After(from) })
	count := 0
	if place > 0 {
		count = recorded[place-1].count
	}
	var exposure int64
	for place < len(recorded) && recorded[place].at.Before(to) {
		each := recorded[place]
		exposure += int64(each.at.Sub(from)) * int64(count)
		from, count = each.at, each.count
		place++
	}
	return exposure + int64(to.Sub(from))*int64(count)
}

func (l *loadRun) killExposure() float64 {
	return l.draw.ExpFloat64() * float64(time.Hour) / l.model.Kills
}

// advance materializes only what happened by to, before the run changes its
// own clock or flight count. A pause or down span holds admission, not exposure.
// Kills make no heap event or pass, just as replayed kills make none.
func (l *loadRun) advance(to time.Time, flying int) {
	if !to.After(l.at) {
		return
	}
	if l.model.Kills > 0 && flying > 0 {
		span := to.Sub(l.at)
		hi, lo := bits.Mul64(uint64(span), uint64(flying))
		lo, carry := bits.Add64(l.exposureLo, lo, 0)
		hi, _ = bits.Add64(l.exposureHi, hi, carry)
		before := issueExposureFloat(l.exposureHi, l.exposureLo)
		end := issueExposureFloat(hi, lo)
		for l.next <= end {
			// Round a continuous moment upward to its first nanosecond. Keep
			// the threshold in exposure units so that rounding a moment does
			// not consume or restart the next kill's remaining hazard.
			delay := time.Duration(math.Ceil((l.next - before) / float64(flying)))
			delay = min(max(delay, 0), span)
			l.kills = append(l.kills, l.at.Add(delay))
			l.next += l.killExposure()
		}
		l.exposureHi, l.exposureLo = hi, lo
	}
	if l.model.Tokens > 0 {
		for at := l.at; at.Before(to); {
			boundary := at.Truncate(time.Minute).Add(time.Minute)
			until := minTime(boundary, to)
			l.issueTime += int64(until.Sub(at)) * int64(flying)
			if until.Equal(boundary) {
				l.tokens = append(l.tokens, l.tokenCount(l.issueTime))
				l.issueTime = 0
			}
			at = until
		}
	}
	l.at = to
}

// issueExposureFloat converts the 128-bit exposure to float64 only where the
// Poisson threshold is compared with it. The integer accumulator keeps every
// issue-nanosecond across advances. An exposure below 2^63 has hi zero, and
// the result equals float64(int64(lo)).
func issueExposureFloat(hi, lo uint64) float64 {
	return math.Ldexp(float64(hi), 64) + float64(lo)
}

func (l *loadRun) tokenCount(issueTime int64) int64 {
	// ProviderAt consumes integer counts. Rounding here prevents arithmetic
	// noise just below an exact limit from turning equality into admission.
	return int64(math.Round(l.model.Tokens * float64(issueTime) / float64(time.Minute)))
}

// tokensAt reads a completed minute or projects one under unchanged flight.
// It never reads future work or caches a speculative provider minute.
func (l *loadRun) tokensAt(start time.Time, flying int) int64 {
	if l.model.Tokens <= 0 {
		return 0
	}
	place := int(start.Sub(l.from) / time.Minute)
	if place < len(l.tokens) {
		return l.tokens[place]
	}
	if place == len(l.tokens) {
		return l.tokenCount(l.issueTime + int64(start.Add(time.Minute).Sub(l.at))*int64(flying))
	}
	return l.tokenCount(int64(time.Minute) * int64(flying))
}

// changeFlight accompanies every successful flight start or finish, including
// entered work and reopen. A slot release alone does not call it. The clock
// has already integrated the preceding interval with its previous count.
func (r *run) changeFlight(delta int) {
	r.flying += delta
	if r.signals != nil && r.signals.load != nil {
		r.signals.providerNext.read = false
	}
}
