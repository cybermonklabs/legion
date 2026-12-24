package supervise

import (
	"bytes"
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// AskedTask is what an ask of a claim's own session for its task is answered (AskTask): Task, the
// text of the pending task as the daemon's next send of it would carry it; DeliveryID, that
// task's delivery id; and Head, the head the delivery records it names, the merged head the
// `legion working-copy` line its text opens with starts the role's copy from (Delivery.StartAt,
// workingCopyLine), "" for every task that starts nothing, since no other delivery records a head.
// The zero value is no task to start.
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

// asker is the claim as the route authenticated the request against it, a snapshot taken before
// the route read the record, and the live claim may have moved since: a relaunch, a session the
// claim now records in its place, or a re-registration that rotated the secret (register,
// reregister). Then the asking process is not the one whose next turn the mark would bind, so it
// is answered nothing and no mark is left, in the same locked section that would set it: an ask
// of an earlier launch's generation, of a session other than the one the live claim records where
// it records one, or of a capability hash other than the live claim's. This is
// fenceClaimRequest's rule for a claim route's own requests, with the capability hash added.
//
// askerGone, where given, says whether the asking request has ended (api's claimTask passes its
// request context's end; the decision itself runs on past it, api's server.decision). It is read
// in this locked section right before the mark would be left: an ask whose asker is gone is
// answered nothing and leaves no mark, so no turn is taken for the task by an answer nobody read,
// and the daemon's own sends of it go on. nil is an asker that cannot go.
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
		m.disarm(TimerTurn)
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
	m.disarm(TimerTurn)
	m.resetPublishRetry()
}

// asker is the claim as the route authenticated the word against it, fenced as AskTask fences an
// ask, in this locked section: a word of an earlier launch, of a session the live claim does not
// hold, or of a rotated capability (askerMoved) confirms nothing and leaves the mark as it stands.
// It is a locked section of its own.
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
	p := m.claim.Pending
	news := m.asked.news
	m.asked = askedTask{}
	m.askConfirmed = p.ID
	m.resetPublishRetry()
	m.log.Info("supervise: the claim's own session says its turn carries the task its ask was answered; the task is confirmed by that turn",
		"delivery", p.ID, "issue", m.claim.Issue)
	return m.confirmCarrying(ctx, news)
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
	if m.askRetired != nil && m.askRetired.ID == r.Carried {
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
		m.reopenAskedDelivery(m.claim.Pending)
		return m.takeBackPending(ctx, taskRead)
	case askBackRetired:
		restored := *m.askRetired
		m.askRetired = nil
		if m.owedWrite != nil && m.owedWrite.retire == restored.ID {
			m.owedWrite.retire, m.owedWrite.completion = "", PhaseCompletion{}
		}
		restored.ConfirmedAt = time.Time{}
		restored.Ran = false
		m.reopenAskedDelivery(&restored)
		m.claim.Pending = &restored
		return m.saved(m.writeFailed("PutClaimAndDelivery", m.putClaimAndPending(ctx)))
	}
	return nil
}

func askerMoved(live, asker Claim) bool {
	return live.Generation != asker.Generation || (live.Session != "" && !live.HoldsSession(string(asker.Session))) ||
		!bytes.Equal(live.CapabilityHash, asker.CapabilityHash)
}
