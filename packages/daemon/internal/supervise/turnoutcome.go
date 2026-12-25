package supervise

import (
	"cmp"
	"context"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

type TurnOutcome struct {
	Generation uint64 `json:"generation"`
	Sequence   uint64 `json:"sequence"`
	Refused    bool   `json:"refused"`
	Message    string `json:"message,omitempty"`
	Carried    string `json:"carried,omitempty"`
	RefusedRun int    `json:"refusedRun,omitempty"`
}

type taskRefusal struct {
	delivery string
	report   RequestTurnOutcome
	done     chan struct{}
	answer   TurnOutcomeAnswer
	err      error
}

func (m *Machine) forgetTaskRefusals() {
	for _, refusal := range m.taskRefusals {
		m.finishUnusedTaskRefusal(refusal)
	}
	m.taskRefusals = nil
}

func (m *Machine) finishUnusedTaskRefusal(refusal *taskRefusal) {
	r := refusal.report
	outcome := TurnOutcome{Generation: r.Generation, Sequence: r.Sequence, Refused: r.Refused, Message: r.Message, Carried: r.Carried}
	if _, recorded := slices.BinarySearchFunc(m.claim.TurnOutcomes, outcome, compareTurnOutcomes); !recorded {
		m.recordTurnOutcome(outcome)
	}
	refusal.answer.RefusedRun = m.claim.refusalAnswerCount(r)
	close(refusal.done)
}

func (m *Machine) keepTaskRefusal(r RequestTurnOutcome) bool {
	p := m.claim.Pending
	if !r.Refused || !r.Unprompted || r.Carried == "" || r.Generation != m.claim.Generation ||
		p == nil || !p.ConfirmedAt.IsZero() {
		return false
	}
	if m.send == nil && (!carriesTask(*p, r.Carried) || (!m.publicationStands(p) && m.asked.delivery != p.ID)) {
		return false
	}
	if m.taskRefusals == nil {
		m.taskRefusals = make(map[string]*taskRefusal)
	}
	refusal := m.taskRefusals[r.Carried]
	if refusal == nil || refusal.delivery != p.ID {
		if refusal != nil {
			m.finishUnusedTaskRefusal(refusal)
		}
		report := r
		report.waiting = nil
		refusal = &taskRefusal{delivery: p.ID, report: report, done: make(chan struct{})}
		m.taskRefusals[r.Carried] = refusal
	}
	if r.waiting != nil {
		*r.waiting = refusal
	}
	if m.readRestoredTask(p) {
		m.checkTaskState(*p)
	}
	return true
}

func (m *Machine) applyTaskRefusal(ctx context.Context, p *Delivery, key, eventID string) (bool, error) {
	var matched *taskRefusal
	for carried, refusal := range m.taskRefusals {
		if refusal.delivery == p.ID && (carried == key || carried == eventID) && !m.cleanTaskTurnAfter(*p, refusal.report) &&
			(matched == nil || refusal.report.Sequence < matched.report.Sequence) {
			matched = refusal
		}
	}
	if matched == nil {
		return false, nil
	}
	delete(m.taskRefusals, matched.report.Carried)
	m.asked = askedTask{}
	r := matched.report
	m.recordTurnOutcome(TurnOutcome{Generation: r.Generation, Sequence: r.Sequence, Refused: true, Message: r.Message, Carried: r.Carried})
	matched.err = m.applyUnpromptedTurnOutcome(ctx, r, askBackPending)
	matched.answer = TurnOutcomeAnswer{RefusedRun: m.claim.refusalAnswerCount(r), Failed: m.turnOutcomeFailed}
	m.turnOutcomeFailed = false
	close(matched.done)
	m.forgetTaskRefusals()
	return true, matched.err
}

func (m *Machine) discardUnmatchedTaskRefusals(p *Delivery) {
	for carried, refusal := range m.taskRefusals {
		if refusal.delivery != p.ID || !carriesTask(*p, carried) {
			m.finishUnusedTaskRefusal(refusal)
			delete(m.taskRefusals, carried)
		}
	}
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
		at -= extra
	}
	if kept && o.Refused && o.Carried != "" {
		m.claim.TurnOutcomes[at].RefusedRun = m.claim.RefusedRun()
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

func (c Claim) refusalAnswerCount(r RequestTurnOutcome) int {
	if r.Refused && r.Unprompted && r.Carried != "" {
		turn := TurnOutcome{Generation: r.Generation, Sequence: r.Sequence}
		if at, found := slices.BinarySearchFunc(c.TurnOutcomes, turn, compareTurnOutcomes); found {
			if recorded := c.TurnOutcomes[at]; recorded.Refused && recorded.Carried != "" {
				return recorded.RefusedRun
			}
		}
	}
	return c.RefusedRun()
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
	o := TurnOutcome{Generation: r.Generation, Sequence: r.Sequence, Refused: r.Refused, Message: r.Message, Carried: r.Carried}
	if r.Refused && r.Unprompted && r.Carried != "" {
		if _, recorded := slices.BinarySearchFunc(m.claim.TurnOutcomes, o, compareTurnOutcomes); recorded {
			return nil
		}
	}
	if m.keepTaskRefusal(r) {
		return nil
	}
	if r.Refused && r.Unprompted && m.askTakeBack(r) == askBackRetired {
		previous, run := slices.Clone(m.claim.TurnOutcomes), m.claim.ProviderErrorRun
		retired := m.retiredTask
		m.recordTurnOutcome(o)
		err := m.applyUnpromptedTurnOutcome(ctx, r, askBackRetired)
		if err != nil && m.retiredTask == retired {
			m.claim.TurnOutcomes, m.claim.ProviderErrorRun = previous, run
		}
		return err
	}
	restarted := r.Refused && r.Unprompted && r.Carried != "" && r.Generation == m.claim.Generation &&
		m.retiredTask == nil && m.claim.Pending == nil && m.lastSend == nil
	var previous []TurnOutcome
	if restarted {
		previous = slices.Clone(m.claim.TurnOutcomes)
	}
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
		if restarted {
			switch {
			case m.claim.CompletedPhaseOwns(r.Carried) && m.deps.ReofferCompletedTask != nil:
				if err := m.deps.ReofferCompletedTask(ctx, m.claim, r.Carried); err != nil {
					m.claim.TurnOutcomes = previous
					return err
				}
			default:
				m.log.Error("supervise: cannot reconstruct the retired task refused after daemon restart",
					"claim", m.claim.Token, "key", r.Carried)
			}
		}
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

func (m *Machine) cleanTaskTurnAfter(task Delivery, refusal RequestTurnOutcome) bool {
	refused := TurnOutcome{Generation: refusal.Generation, Sequence: refusal.Sequence}
	window := m.claim.TurnOutcomes
	for i := len(window) - 1; i >= 0 && compareTurnOutcomes(window[i], refused) > 0; i-- {
		if !window[i].Refused && carriesTask(task, window[i].Carried) {
			return true
		}
	}
	return false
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
