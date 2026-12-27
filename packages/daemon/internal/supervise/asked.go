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
	if p := m.claim.Pending; !HoldsTaskOf(p, generation, at) || !p.ConfirmedAt.IsZero() || m.claim.State == StateWorking {
		return AskedTask{}, nil
	}
	var answer AskedTask
	err := m.sendPendingBy(ctx, func(ctx context.Context) error {
		if err := m.currentWorkingCopy(ctx); err != nil {
			return err
		}
		if askerGone != nil && askerGone() {
			m.log.Info("supervise: the claim's own session gave up its ask for its task before it was answered; it is answered nothing and no mark is left",
				"delivery", m.claim.Pending.ID, "issue", m.claim.Issue)
			return nil
		}
		d := *m.claim.Pending
		answer = AskedTask{Task: m.composeAskedTask(d), DeliveryID: d.ID, Head: d.StartAt.MergedHead}
		m.asked = askedTask{delivery: d.ID, news: bytes.Clone(d.News)}
		m.log.Info("supervise: the claim's own session asked for its task between turns; it is answered the pending task, whose turn its plugin starts, and no prompt of it goes meanwhile",
			"delivery", d.ID, "issue", m.claim.Issue, "phase", d.Phase, "entry", d.Entry)
		return nil
	}, true)
	return answer, err
}

func (m *Machine) ForgetAsk(ctx context.Context, asker Claim, id string) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "ForgetAsk"
	if askerMoved(m.claim, asker) {
		m.log.Info("supervise: a forget of an answered ask was authenticated against a claim that has moved since; no mark is ended",
			"delivery", id, "issue", m.claim.Issue, "asked_generation", asker.Generation, "generation", m.claim.Generation)
		return nil
	}
	p := m.claim.Pending
	if id == "" || m.asked.delivery != id || p == nil || p.ID != id || !p.ConfirmedAt.IsZero() {
		return nil
	}
	m.asked = askedTask{}
	m.reopenAskedDelivery(p)
	m.log.Info("supervise: an answered ask of the claim's own session did not reach its agent; the task is pending for another Envoy send",
		"delivery", id, "issue", m.claim.Issue)
	if err := m.putPending(ctx); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

func (m *Machine) reopenAskedDelivery(p *Delivery) {
	p.renewPublishKey()
	m.lapsed, m.recoverable = p.ID, ""
	m.cards = nil
	m.resetPublishRetry()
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
	m.turnsDelivery = id
	return m.durableWrite(ctx, StateWorking, m.confirmAsked)
}

func (m *Machine) confirmAsked(ctx context.Context) error {
	if len(m.taskRefusals) != 0 {
		return m.commitTurnOutcomes(ctx, false, m.recordConfirmedAsk)
	}
	return m.recordConfirmedAsk(ctx)
}

func (m *Machine) recordConfirmedAsk(ctx context.Context) error {
	p := m.claim.Pending
	if applied, err := m.applyTaskRefusal(ctx, p, p.ID, ""); applied {
		return err
	}
	m.discardTaskRefusals(ctx, nil)
	news := m.asked.news
	m.asked = askedTask{}
	m.askConfirmed = p.ID
	m.resetPublishRetry()
	m.log.Info("supervise: the claim's own session says its turn carries the task its ask was answered; the task is confirmed by that turn",
		"delivery", p.ID, "issue", m.claim.Issue)
	return m.confirmCarrying(ctx, news)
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
		if takenTaskNames(*p, m.askConfirmed, r.Carried) && !p.ConfirmedAt.IsZero() &&
			(p.ID == m.askConfirmed || p.ID == m.turnsDelivery) && !m.cleanTaskTurnAfter(*p, r) {
			return askBackPending
		}
		return askBackNone
	}
	if retired := m.currentRetiredAsk(); retired != nil && retired.ID == r.Carried {
		return askBackRetired
	}
	return askBackNone
}

func carriesTask(d Delivery, carried string) bool {
	return carried != "" && (carried == d.ID || carried == taskKey(d) || carried == d.EarlierPublishKey ||
		carried == d.EventID || carried == d.EarlierEventID)
}

func takenTaskNames(d Delivery, asked, carried string) bool {
	if carried == "" {
		return false
	}
	if d.ID == asked {
		return carried == d.ID
	}
	return carried == taskKey(d) || carried == d.EventID
}

type askBack int

const (
	askBackNone askBack = iota
	askBackPending
	askBackRetired
)

func (m *Machine) takeBackAsked(ctx context.Context, back askBack, cause string) error {
	switch back {
	case askBackPending:
		m.askConfirmed = ""
		m.reopenAskedDelivery(m.claim.Pending)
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
