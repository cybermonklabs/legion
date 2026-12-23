package supervise

import (
	"cmp"
	"context"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// TurnOutcome is one turn of a claim's agent as the backend's producer reported it when that turn
// ended: the launch generation it ran at, the producer's own sequence within that generation,
// whether the provider refused the turn, and what the provider said about a refusal.
//
// The producer is the one counter. Oh My Pi's turns are reported by pi-legion's agent_end hook and
// Claude Code's by the Claude bridge, each over POST /legion/v1/claims/turn-outcome; the turn's end
// on the worker stream (StreamTurnEnd) and every turn ordinal the daemon keeps take no part in
// this, so no two counters can drift. A turn no report arrived for — the process died before it
// could send one — is a key the window never holds, which counts neither way.
//
// The tags are the shape the store keeps the window in (the claims table's turn_outcomes), which
// is the one place a report is written.
type TurnOutcome struct {
	Generation uint64 `json:"generation"`
	Sequence   uint64 `json:"sequence"`
	Refused    bool   `json:"refused"`
	Message    string `json:"message,omitempty"`
}

func compareTurnOutcomes(a, b TurnOutcome) int {
	if by := cmp.Compare(a.Generation, b.Generation); by != 0 {
		return by
	}
	return cmp.Compare(a.Sequence, b.Sequence)
}

const maxRefusalMessage = 500

func (m *Machine) turnOutcomeWindow() int { return m.deps.Limits.LaunchFailures }

func (m *Machine) recordTurnOutcome(o TurnOutcome) bool {
	o.Message = redact.Runes(storetext.FarSideText(o.Message), maxRefusalMessage)
	at, found := slices.BinarySearchFunc(m.claim.TurnOutcomes, o, compareTurnOutcomes)
	kept := !found
	if found {
		m.claim.TurnOutcomes[at] = o
	} else {
		m.claim.TurnOutcomes = slices.Insert(m.claim.TurnOutcomes, at, o)
	}
	if extra := len(m.claim.TurnOutcomes) - m.turnOutcomeWindow(); extra > 0 {
		m.claim.TurnOutcomes = slices.Delete(m.claim.TurnOutcomes, 0, extra)
		kept = kept && at >= extra
	}
	return kept
}

// RefusedRun is the run of refused turns the claim's reports end with, in the order the turns ran,
// counted up to the window's bound (turnOutcomeWindow). It is derived on every read and stored
// nowhere, so no count is ever mutated and a report that arrives late lands in its place and is
// counted there. It is what the daemon answers each report with (claim.TurnOutcomeResponse's
// RefusedRun, api's turnOutcome), which the producer logs, and the retry that leaves a session
// behind logs it too (retry); it decides nothing. The run carries across generations, as a resumed
// session's turns follow the ones before them, and a new session starts a fresh run (forgetStored).
func (c Claim) RefusedRun() int {
	run := 0
	for i := len(c.TurnOutcomes) - 1; i >= 0 && c.TurnOutcomes[i].Refused; i-- {
		run++
	}
	return run
}

// LastRefusal is what the provider said about the newest refused turn the claim keeps, and "" when
// it keeps none or the provider said nothing. The retry that leaves a refused session behind logs
// it (retry). The words are stored for more than that line: a turn that ran no prompt of the
// daemon's, a phase reminder among them, has no prompt result, so its report is the daemon's one
// record of what the provider answered that turn. The report's status, never these words, is what
// judges such a turn (turnOutcome).
func (c Claim) LastRefusal() string {
	for i := len(c.TurnOutcomes) - 1; i >= 0; i-- {
		if c.TurnOutcomes[i].Refused {
			return c.TurnOutcomes[i].Message
		}
	}
	return ""
}

func turnOutcome(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(RequestTurnOutcome)
	m.turnOutcomeFailed = false
	o := TurnOutcome{Generation: r.Generation, Sequence: r.Sequence, Refused: r.Refused, Message: r.Message}
	kept := m.recordTurnOutcome(o)
	m.log.Info("supervise: a turn ended", "generation", r.Generation, "sequence", r.Sequence,
		"refused", r.Refused, "httpStatus", r.HTTPStatus, "code", r.Code, "unprompted", r.Unprompted,
		"refusedRun", m.claim.RefusedRun())
	switch {
	case !kept || r.Generation != m.claim.Generation:
	case !r.Refused:
		if m.newestTurnOutcome(o) {
			m.providerErrorRunOver("supervise: a turn ended with no provider error; the run of provider errors is over",
				"generation", r.Generation, "sequence", r.Sequence, "unprompted", r.Unprompted)
		}
	case r.Unprompted:
		return m.unpromptedTurnEnded(ctx, r)
	}
	return m.persist(ctx)
}

func (m *Machine) newestTurnOutcome(o TurnOutcome) bool {
	window := m.claim.TurnOutcomes
	return len(window) > 0 && compareTurnOutcomes(window[len(window)-1], o) == 0
}

func (m *Machine) cleanTurnAfter(o TurnOutcome) bool {
	window := m.claim.TurnOutcomes
	for i := len(window) - 1; i >= 0 && compareTurnOutcomes(window[i], o) > 0; i-- {
		if !window[i].Refused {
			return true
		}
	}
	return false
}

func (m *Machine) refusedTurnAfter(sequence uint64) bool {
	window := m.claim.TurnOutcomes
	if sequence == 0 || len(window) == 0 {
		return false
	}
	newest := window[len(window)-1]
	return newest.Refused && compareTurnOutcomes(newest, TurnOutcome{Generation: m.claim.Generation, Sequence: sequence}) > 0
}

func freshSession(ev Event) (bool, string) {
	asked := false
	switch ev := ev.(type) {
	case RequestRetry:
		asked = ev.FreshSession
	case RequestAskedRetry:
		asked = ev.FreshSession
	}
	if asked {
		return true, "the retry asked for a new session"
	}
	return false, ""
}
