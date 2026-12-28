package supervise

import (
	"bytes"
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type AskedTask struct {
	Task       string
	DeliveryID string
	Head       string
}

type askedTask struct {
	delivery string
	news     []byte
	carried  bool
}

const codexCarriedOutcomeWindow = 30 * time.Second

type retiredAsk struct {
	Delivery
	expires time.Time
}

func (m *Machine) currentRetiredAsk() *retiredAsk {
	r := m.askRetired
	if r != nil && !r.expires.IsZero() && (!m.deps.Clock.Now().Before(r.expires) ||
		r.PhaseAssignment && r.PhaseAssignmentRevision != m.claim.WorkRevision) {
		m.askRetired = nil
	}
	return m.askRetired
}

func (m *Machine) retiredAskStands(ctx context.Context, r *retiredAsk) (bool, error) {
	drop, err := m.pendingDrop(ctx, r.Delivery)
	if err != nil {
		return false, err
	}
	if drop != keepsTask {
		m.askRetired = nil
		return false, nil
	}
	return true, nil
}

const TurnAskBound = time.Minute

type turnAsk struct {
	id string
	at time.Time
}

func (m *Machine) AskTurn(asker Claim, id string) bool {
	m.mu.Lock()
	defer m.unlock()
	m.section = "AskTurn"
	if id == "" || askerMoved(m.claim, asker) {
		m.log.Info("supervise: an ask to start a turn was authenticated against a claim that has moved since, or named no turn; it is held",
			"ask", id, "issue", m.claim.Issue, "asked_generation", asker.Generation, "generation", m.claim.Generation)
		return false
	}
	if err := m.rereadWait(); err != nil {
		m.log.Info("supervise: the claim's own session asked to start a turn by itself while the claim decides nothing; it is held, and asks again",
			"ask", id, "issue", m.claim.Issue, "error", err)
		return false
	}
	if m.podReplacementHolds() {
		m.log.Info("supervise: the claim's own session asked to start a turn by itself while a replacement of its pod holds it; it is held, and asks again",
			"ask", id, "issue", m.claim.Issue, "operation", m.claim.PodReplacement.Operation)
		return false
	}
	now := m.deps.Clock.Now()
	if m.turnAsk.id != id || !now.Before(m.turnAsk.at.Add(TurnAskBound)) {
		m.turnAsk = turnAsk{id: id, at: now}
	}
	m.log.Info("supervise: the claim's own session asked to start a turn by itself; it may, and the claim counts as in a turn until the turn begins, the session forgets the ask, or the bound passes",
		"ask", id, "issue", m.claim.Issue, "bound", TurnAskBound, "since", m.turnAsk.at)
	return true
}

func (m *Machine) ForgetTurn(asker Claim, id string) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "ForgetTurn"
	if id == "" || askerMoved(m.claim, asker) || m.turnAsk.id != id {
		return
	}
	m.turnAsk = turnAsk{}
	m.log.Info("supervise: the claim's own session started no turn for an ask it was allowed; the claim no longer counts as in a turn for it",
		"ask", id, "issue", m.claim.Issue)
}

func (m *Machine) AskTask(ctx context.Context, asker Claim, generation uint64, at phase.Phase, askerGone func() bool) (AskedTask, error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "AskTask"
	if err := m.rereadWait(); err != nil {
		return AskedTask{}, err
	}
	live := m.claim
	if askerMoved(live, asker) {
		m.log.Info("supervise: an ask for the claim's task was authenticated against a claim that has moved since; it is answered nothing",
			"issue", live.Issue, "asked_generation", asker.Generation, "generation", live.Generation)
		return AskedTask{}, nil
	}
	if p := m.claim.Pending; !HoldsTaskOf(p, generation, at) || !p.ConfirmedAt.IsZero() || m.askFirst {
		return AskedTask{}, nil
	}
	var answer AskedTask
	err := m.sendPendingBy(ctx, func(ctx context.Context, _ runtime.Conn) error {
		if err := m.currentWorkingCopy(ctx); err != nil {
			return err
		}
		if askerGone != nil && askerGone() {
			m.log.Info("supervise: the claim's own session gave up its ask for its task before it was answered; it is answered nothing and no mark is left",
				"delivery", m.claim.Pending.ID, "issue", m.claim.Issue)
			return nil
		}
		d := *m.claim.Pending
		answer = AskedTask{Task: m.composePrompt(d), DeliveryID: d.ID, Head: d.StartAt.MergedHead}
		m.asked = askedTask{delivery: d.ID, news: bytes.Clone(d.News)}
		m.turnAsk = turnAsk{id: d.ID, at: m.deps.Clock.Now()}
		m.log.Info("supervise: the claim's own session asked for its task between turns; it is answered the pending task, whose turn its plugin starts, and no prompt of it goes meanwhile",
			"delivery", d.ID, "issue", m.claim.Issue, "phase", d.Phase, "entry", d.Entry)
		return nil
	}, true)
	return answer, err
}

func (m *Machine) ForgetAsk(asker Claim, id string) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "ForgetAsk"
	if askerMoved(m.claim, asker) {
		m.log.Info("supervise: a forget of an answered ask was authenticated against a claim that has moved since; no mark is ended",
			"delivery", id, "issue", m.claim.Issue, "asked_generation", asker.Generation, "generation", m.claim.Generation)
		return
	}
	if id != "" && m.asked.delivery == id {
		m.asked = askedTask{}
		m.log.Info("supervise: an answered ask of the claim's own session did not reach its agent; its mark is ended, and the task stays pending",
			"delivery", id, "issue", m.claim.Issue)
	}
	if id != "" && m.turnAsk.id == id {
		m.turnAsk = turnAsk{}
	}
}

func (m *Machine) AskCarried(ctx context.Context, asker Claim, id string) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "AskCarried"
	if askerMoved(m.claim, asker) {
		m.log.Info("supervise: a turn's carried word was authenticated against a claim that has moved since; nothing is confirmed",
			"delivery", id, "issue", m.claim.Issue, "asked_generation", asker.Generation, "generation", m.claim.Generation)
		return nil
	}
	p := m.claim.Pending
	if id == "" || m.asked.delivery != id || p == nil || p.ID != id || !p.ConfirmedAt.IsZero() {
		m.log.Info("supervise: the claim's own session says a turn carries a task no standing ask of it answered; nothing is confirmed",
			"delivery", id, "issue", m.claim.Issue)
		return nil
	}
	if m.claim.State != StateWorking {
		m.asked.carried = true
		return nil
	}
	news := bytes.Clone(m.asked.news)
	m.asked = askedTask{}
	m.forgetOutstanding()
	m.unansweredPrompt = unansweredSend{}
	m.askConfirmed = id
	m.log.Info("supervise: the claim's own session says its turn carries the task its ask was answered; the task is confirmed by that turn",
		"delivery", id, "issue", m.claim.Issue)
	return m.durableWrite(ctx, StateWorking, func(ctx context.Context) error { return m.confirmCarrying(ctx, news) })
}

func (m *Machine) settleAskedOutcome(id string) {
	if m.askConfirmed == id {
		m.askConfirmed = ""
	}
	if m.askRetired != nil && m.askRetired.ID == id {
		m.askRetired = nil
	}
}

func (m *Machine) askTakeBack(r RequestTurnOutcome) askBack {
	if r.Generation != m.claim.Generation || r.Carried == "" {
		return askBackNone
	}
	if p := m.claim.Pending; p != nil {
		if p.ID == r.Carried && p.ID == m.askConfirmed && !p.ConfirmedAt.IsZero() {
			return askBackPending
		}
		return askBackNone
	}
	if retired := m.currentRetiredAsk(); retired != nil && retired.ID == r.Carried {
		return askBackRetired
	}
	return askBackNone
}

type askBack int

const (
	askBackNone askBack = iota
	askBackPending
	askBackRetired
)

func (m *Machine) takeBackAsked(ctx context.Context, back askBack) error {
	switch back {
	case askBackPending:
		m.askConfirmed = ""
		return m.takeBackPending(ctx, taskRead)
	case askBackRetired:
		restored := m.askRetired.Delivery
		m.askRetired = nil
		if m.owedWrite != nil && m.owedWrite.retire == restored.ID {
			m.owedWrite.retire, m.owedWrite.completion = "", PhaseCompletion{}
		}
		restored.ConfirmedAt = time.Time{}
		restored.Ran = false
		m.claim.Pending = &restored
		if m.claim.RecordedSessionBackend() == runtime.BackendCodex {
			m.carryPending = true
			return nil
		}
		return m.saved(m.writeFailed("PutClaimAndDelivery", m.putClaimAndPending(ctx)))
	}
	return nil
}

func askerMoved(live, asker Claim) bool {
	return live.Generation != asker.Generation || (live.Session != "" && !live.HoldsSession(string(asker.Session))) ||
		!bytes.Equal(live.CapabilityHash, asker.CapabilityHash)
}
