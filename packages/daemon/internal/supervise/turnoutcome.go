package supervise

import (
	"cmp"
	"context"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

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

type capacityReport struct {
	turn    TurnOutcome
	refusal wakepace.CapacityRefusal
}

func (m *Machine) noteCapacityRefusal(o TurnOutcome, status int) {
	if m.deps.WakePace.Pacer == nil || !o.Refused || !wakepace.RefusesCapacity(status) {
		return
	}
	m.capacityRefusals = append(m.capacityRefusals, capacityReport{
		turn:    TurnOutcome{Generation: o.Generation, Sequence: o.Sequence},
		refusal: wakepace.CapacityRefusal{Claim: string(m.claim.Token), Status: status, At: m.deps.Clock.Now()},
	})
}

func (m *Machine) capacityStored(written []TurnOutcome) {
	if len(m.capacityRefusals) == 0 {
		return
	}
	var waiting []capacityReport
	for _, r := range m.capacityRefusals {
		if _, stored := slices.BinarySearchFunc(written, r.turn, compareTurnOutcomes); stored {
			m.deps.WakePace.Pacer.ReportReceivedCapacityRefusal(r.refusal)
		} else if _, held := slices.BinarySearchFunc(m.claim.TurnOutcomes, r.turn, compareTurnOutcomes); held {
			waiting = append(waiting, r)
		}
	}
	m.capacityRefusals = waiting
}

func (c Claim) RefusedRun() int {
	run := 0
	for i := len(c.TurnOutcomes) - 1; i >= 0 && c.TurnOutcomes[i].Refused; i-- {
		run++
	}
	return run
}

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
	codex := m.claim.RecordedSessionBackend() == runtime.BackendCodex
	unpromptedRefusal := r.Unprompted && r.Refused
	beforeClean := unpromptedRefusal && m.cleanTurnAfter(o)
	back := askBackNone
	if unpromptedRefusal && !beforeClean {
		window := m.claim.TurnOutcomes
		at, seen := slices.BinarySearchFunc(window, o, compareTurnOutcomes)
		if !seen && len(window)-at < m.turnOutcomeWindow() {
			// The live phase read can outlast the window for admitting this outcome.
			back = m.askTakeBack(r)
			if codex && back == askBackRetired {
				stands, err := m.retiredAskStands(ctx, m.askRetired)
				if err != nil {
					return err
				}
				if !stands {
					back = askBackNone
				}
			}
		}
	}
	kept := m.recordTurnOutcome(o)
	if kept {
		m.noteCapacityRefusal(o, r.HTTPStatus)
	}
	m.log.Info("supervise: a turn ended", "generation", r.Generation, "sequence", r.Sequence,
		"refused", r.Refused, "httpStatus", r.HTTPStatus, "code", r.Code, "unprompted", r.Unprompted,
		"refusedRun", m.claim.RefusedRun())
	if !kept || r.Generation != m.claim.Generation {
		return m.persist(ctx)
	}
	if codex && r.Unprompted && r.Carried != "" {
		defer m.settleAskedOutcome(r.Carried)
	}
	switch {
	case !r.Refused:
		if m.newestTurnOutcome(o) {
			m.providerErrorRunOver("supervise: a turn ended with no provider error; the run of provider errors is over",
				"generation", r.Generation, "sequence", r.Sequence, "unprompted", r.Unprompted)
		}
	case r.Unprompted:
		return m.unpromptedTurnEnded(ctx, r, beforeClean, back)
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
