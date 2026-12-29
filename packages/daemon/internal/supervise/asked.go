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

const taskTurnStartBound = time.Minute

type askedTask struct {
	delivery string
	expires  time.Time
	news     []byte
	carried  bool
	pull     *TaskPullAnswer
}

// TaskPullAnswer records an offer and its acceptance by the process that received it.
type TaskPullAnswer struct {
	Generation    uint64    `json:"generation"`
	Session       string    `json:"session"`
	Incarnation   string    `json:"incarnation"`
	Expires       time.Time `json:"expires"`
	EndAt         time.Time `json:"end_at,omitzero"`
	EndGeneration uint64    `json:"end_generation,omitempty"`
	Carried       bool      `json:"carried,omitempty"`
	SawTurnEnd    bool      `json:"saw_turn_end,omitempty"`
	Clean         bool      `json:"clean,omitempty"`
}

func (a TaskPullAnswer) carriesEnd(ended EndedWork) bool {
	return !a.EndAt.IsZero() && a.EndAt.Equal(ended.At) && a.EndGeneration == ended.Generation
}

func (m *Machine) taskPull(p *Delivery) *TaskPullAnswer {
	if p == nil || p.TaskLaunch == nil || p.TaskPullClosed {
		return nil
	}
	a, loc := p.TaskPull, m.claim.Locator
	if a == nil || loc == nil || a.Generation != m.claim.Generation ||
		a.Session != m.claim.Session || a.Incarnation != loc.Incarnation {
		return nil
	}
	return a
}

func (m *Machine) taskPushIssued(p *Delivery) bool {
	if !p.DeliveredAt.IsZero() || m.send != nil || m.awaitsResult() {
		return true
	}
	for _, sent := range m.issued {
		if sent.delivery == p.ID && sent.Generation == m.claim.Generation {
			return true
		}
	}
	return false
}

func (m *Machine) uncontestedTaskPull(p *Delivery) *TaskPullAnswer {
	pull := m.taskPull(p)
	if pull == nil || !pull.Carried && m.taskPushIssued(p) {
		return nil
	}
	return pull
}

func (m *Machine) standingAsk() askedTask {
	p := m.claim.Pending
	if p == nil || p.TaskLaunch == nil {
		return m.asked
	}
	a := m.taskPull(p)
	if a == nil || !p.ConfirmedAt.IsZero() || (!a.Carried && !m.deps.Clock.Now().Before(a.Expires)) {
		return askedTask{}
	}
	return askedTask{delivery: p.ID, expires: a.Expires, carried: a.Carried, pull: a}
}

func (m *Machine) confirmAskedTask(ctx context.Context, answer askedTask, news []byte) error {
	pull := answer.pull
	if pull != nil {
		carried := *pull
		carried.Carried = true
		pull = &carried
		m.carried.ended = pull.carriesEnd(m.claim.EndedWork)
	}
	m.asked = askedTask{}
	m.forgetOutstanding()
	m.unansweredPrompt = unansweredSend{}
	if pull == nil {
		m.askConfirmed = answer.delivery
	}
	return m.confirmDelivery(ctx, news, pull)
}

func (m *Machine) askTakesUnnamedTurn(answer askedTask) bool {
	return answer.carried && (answer.pull == nil || (m.asked.delivery == answer.delivery && m.asked.carried))
}

type taskPullGuard func(context.Context, Claim, Delivery, bool, func(context.Context) error) (bool, error)

func (m *Machine) guardTaskPull(ctx context.Context, answer *TaskPullAnswer, fresh bool, guard taskPullGuard) (bool, error) {
	if fresh && m.carriesPending() {
		if err := m.persist(ctx); err != nil {
			return false, err
		}
	}
	d := *m.claim.Pending
	var save func(context.Context) error
	var settleEvents func()
	if fresh {
		d.TaskPull, d.TaskPullClosed = answer, false
		d = m.forStore(d)
		write := func(ctx context.Context) error { return m.deps.Store.PutDelivery(ctx, m.claim.Token, d) }
		save = write
		m.dropAgedOwedEvents()
		if events := m.decidedOwedEvents(); len(events) != 0 && m.deps.WorkerEventsWith != nil {
			save = func(ctx context.Context) error { return m.deps.WorkerEventsWith(ctx, events, write) }
			settleEvents = func() {
				for _, event := range events {
					m.forgetOwedEvent(event)
					m.log.Info(owedWorkerEventLine, workerEventAttrs(event)...)
				}
			}
		}
	}
	var allowed bool
	decide := func(ctx context.Context) (err error) {
		allowed, err = guard(ctx, m.claim, d, settleEvents != nil, save)
		return err
	}
	if err := m.writeDelivery(ctx, decide); err != nil {
		if fresh {
			err = m.writeFailed("PutDelivery", err)
		}
		return false, err
	}
	if allowed && fresh {
		m.keepTaskPull(d)
		if settleEvents != nil {
			settleEvents()
		}
	}
	return allowed, nil
}

func (m *Machine) writeTaskPull(ctx context.Context, answer *TaskPullAnswer) error {
	if m.carriesPending() {
		if err := m.persist(ctx); err != nil {
			return err
		}
	}
	d := *m.claim.Pending
	d.TaskPull, d.TaskPullClosed = answer, answer == nil
	if err := m.writeFailed("PutDelivery", m.putDelivery(ctx, d)); err != nil {
		return err
	}
	m.keepTaskPull(d)
	return nil
}

func (m *Machine) keepTaskPull(d Delivery) {
	m.claim.Pending.TaskPull, m.claim.Pending.TaskPullClosed = d.TaskPull, d.TaskPullClosed
	m.disarm(TimerTaskPull)
	if answer := d.TaskPull; answer != nil && !answer.Carried {
		m.armAt(TimerTaskPull, answer.Expires, d.ID)
	}
}

func (m *Machine) recordTaskPullTurnEnd() bool {
	p := m.claim.Pending
	pull := m.taskPull(p)
	if pull == nil || pull.SawTurnEnd || !p.ConfirmedAt.IsZero() {
		return false
	}
	ended := *pull
	ended.SawTurnEnd = true
	m.asked = askedTask{}
	p.TaskPull = &ended
	m.carryPending = true
	return true
}

func taskPullExpired(m *Machine, ctx context.Context, _ Event) error {
	return m.sendPending(ctx)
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
	if p := m.claim.Pending; p != nil && p.ID == id && p.TaskPullClosed && m.carriesPending() {
		return m.persist(ctx)
	}
	asked := m.standingAsk()
	if id == "" || asked.delivery != id || (asked.pull != nil && asked.carried) {
		return nil
	}
	if asked.pull != nil {
		if err := m.writeTaskPull(ctx, nil); err != nil {
			return err
		}
		m.armAt(TimerTaskPull, asked.pull.Expires, id)
	} else {
		m.asked = askedTask{}
	}
	m.log.Info("supervise: an answered ask of the claim's own session did not reach its agent; its mark is ended, and the task stays pending",
		"delivery", id, "issue", m.claim.Issue)
	return nil
}

func (m *Machine) AskCarried(ctx context.Context, asker Claim, id string) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "AskCarried"
	if err := m.rereadWait(); err != nil {
		return err
	}
	if askerMoved(m.claim, asker) {
		m.log.Info("supervise: a turn's carried word was authenticated against a claim that has moved since; nothing is confirmed",
			"delivery", id, "issue", m.claim.Issue, "asked_generation", asker.Generation, "generation", m.claim.Generation)
		return nil
	}
	p := m.claim.Pending
	if p != nil && p.ID == id && p.TaskPullClosed && m.carriesPending() {
		return m.persist(ctx)
	}
	if id != "" && p != nil && p.ID == id && !p.ConfirmedAt.IsZero() {
		if pull := m.taskPull(p); pull != nil && pull.Carried && m.unsaved {
			return m.writeConfirmation(ctx)
		}
		return nil
	}
	asked := m.standingAsk()
	if id != "" && p != nil && p.ID == id && p.TaskLaunch != nil {
		asked = askedTask{}
		if pull := m.uncontestedTaskPull(p); pull != nil {
			asked = askedTask{delivery: id, carried: pull.Carried, pull: pull}
		}
	}
	if id == "" || asked.delivery != id || p == nil || p.ID != id {
		m.log.Info("supervise: the claim's own session says a turn carries a task no standing ask of it answered; nothing is confirmed",
			"delivery", id, "issue", m.claim.Issue)
		return nil
	}
	if asked.pull != nil {
		if asked.carried {
			return nil
		}
		interveningEnd := asked.pull.SawTurnEnd || !m.deps.Clock.Now().Before(asked.pull.Expires)
		_, open := m.claim.OpenTurn()
		if m.claim.State != StateWorking || !open || interveningEnd {
			answer := *asked.pull
			answer.Carried = true
			if err := m.writeTaskPull(ctx, &answer); err != nil {
				return err
			}
			if !interveningEnd && (m.claim.State == StateReady || m.claim.State == StateIdle) {
				m.asked = askedTask{delivery: id, carried: true}
			}
			return nil
		}
	} else if m.claim.State != StateWorking {
		m.asked.carried = true
		return nil
	}
	m.log.Info("supervise: the claim's own session says its turn carries the task its ask was answered; the task is confirmed by that turn",
		"delivery", id, "issue", m.claim.Issue)
	return m.durableWrite(ctx, StateWorking, func(ctx context.Context) error {
		return m.confirmAskedTask(ctx, asked, bytes.Clone(asked.news))
	})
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
		if p.TaskLaunch == nil && p.ID == r.Carried && p.ID == m.askConfirmed && !p.ConfirmedAt.IsZero() {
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
	askBackNative
)

func (m *Machine) takeBackAsked(ctx context.Context, back askBack) error {
	switch back {
	case askBackNative:
		p := m.claim.Pending
		m.disarm(TimerTurn)
		m.disarm(TimerTaskPull)
		m.answeredBusy = ""
		m.asked = askedTask{}
		m.takeBackConfirmation(p)
		m.untellBy(p.ID)
		m.carryPending = true
		return nil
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
