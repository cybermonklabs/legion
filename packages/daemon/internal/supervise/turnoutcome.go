package supervise

import (
	"cmp"
	"context"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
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
	p := m.claim.Pending
	var pull *TaskPullAnswer
	if p != nil && p.TaskLaunch != nil && r.Unprompted && r.Carried != "" {
		if r.Generation != m.claim.Generation || p.ID != r.Carried {
			return nil
		}
		sessionMatches := r.Session == m.claim.Session || r.ByBoot && r.Session == ""
		if m.claim.Session == "" || !sessionMatches {
			return claim.InvalidSecret
		}
		if m.carriesPending() {
			if err := m.persist(ctx); err != nil {
				return err
			}
		}
		pull = m.uncontestedTaskPull(p)
		if pull == nil {
			return nil
		}
		if pull.Clean {
			return m.persist(ctx)
		}
	}
	o := TurnOutcome{Generation: r.Generation, Sequence: r.Sequence, Refused: r.Refused, Message: r.Message}
	codex := m.claim.RecordedSessionBackend() == runtime.BackendCodex
	unpromptedRefusal := r.Unprompted && r.Refused
	beforeClean := unpromptedRefusal && m.cleanTurnAfter(o)
	back := askBackNone
	if unpromptedRefusal && pull != nil {
		back = askBackNative
	} else if unpromptedRefusal && !beforeClean {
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
	m.log.Info("supervise: a turn ended", "generation", r.Generation, "sequence", r.Sequence,
		"refused", r.Refused, "httpStatus", r.HTTPStatus, "code", r.Code, "unprompted", r.Unprompted,
		"refusedRun", m.claim.RefusedRun())
	if r.Generation != m.claim.Generation || (!kept && pull == nil) {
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
		if pull != nil {
			completed := *pull
			completed.Clean = true
			if p.ConfirmedAt.IsZero() {
				return m.confirmAskedTask(ctx, askedTask{delivery: p.ID, pull: &completed}, nil)
			}
			p.TaskPull = &completed
			m.carryPending = true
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
