package supervise

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

func taskKey(d Delivery) string {
	if d.PublishKey != "" {
		return d.PublishKey
	}
	return d.ID
}

func (d *Delivery) renewPublishKey() {
	if d.EventID != "" {
		d.PublishKey = d.ID + "." + d.EventID
	}
	d.EventID, d.Again, d.EarlierEventID, d.EarlierPublishKey, d.EarlierCarried = "", false, "", "", nil
}

func againTask(id string) string {
	return "This is task " + id + " again. Its earlier message possibly did not get to you. " +
		"If you did this task already, do not do it again.\n\n"
}

type taskPayload struct {
	Task       string      `json:"task"`
	DeliveryID string      `json:"delivery_id"`
	Claim      claim.Token `json:"claim"`
	Generation uint64      `json:"generation"`
	Replaces   string      `json:"replaces,omitempty"`
}

func replacesTask(replaced string) string {
	return "This task replaces the earlier task " + replaced + ". Stop work on that earlier task. Do this task.\n\n"
}

type seenCard struct {
	eventID  string
	answered bool
	result   taskTurnResult
}

const seenCardsKept = 8

func (m *Machine) noteCard(eventID string) {
	m.cards = append(m.cards, seenCard{eventID: eventID})
	if len(m.cards) > seenCardsKept {
		m.cards = slices.Delete(m.cards, 0, len(m.cards)-seenCardsKept)
	}
}

func (d *Delivery) cardNamesIt(eventID string) bool {
	return eventID != "" && (eventID == d.EventID || eventID == d.EarlierEventID)
}

func (m *Machine) cardOfTask(p *Delivery) (seenCard, bool) {
	for _, card := range m.cards {
		if p.cardNamesIt(card.eventID) {
			return card, true
		}
	}
	return seenCard{}, false
}

func textHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

func copyTask(id string) string {
	return "This message replaces the earlier copy of task " + id + ". If you see both copies, do this task one time only.\n\n"
}

type taskTurnResult uint8

const (
	taskTurnOpen taskTurnResult = iota
	taskTurnRetry
	taskTurnAborted
	taskTurnCompleted
)

func classifyTaskTurnEnd(stopReason string, unansweredTake bool) taskTurnResult {
	switch {
	case stopReason == stopReasonError || unansweredTake:
		return taskTurnRetry
	case stopReason == stopReasonAborted:
		return taskTurnAborted
	default:
		return taskTurnCompleted
	}
}

func (m *Machine) cardsEnded() {
	for i := range m.cards {
		card := &m.cards[i]
		if card.result == taskTurnOpen {
			card.result = classifyTaskTurnEnd(m.runStopReason, !card.answered)
		}
	}
}

func (m *Machine) cardsAnswered() {
	for i := range m.cards {
		if m.cards[i].result == taskTurnOpen {
			m.cards[i].answered = true
		}
	}
}

func (m *Machine) publicationStands(p *Delivery) bool {
	stored := p.EventID != "" && p.PublishedGeneration == m.claim.Generation
	return (stored || m.published == p.ID || m.publishOutcomeUnknown(*p)) && m.lapsed != p.ID
}

func (m *Machine) publishOutcomeUnknown(p Delivery) bool {
	return m.unknownPublishKey != "" && m.unknownPublishKey == taskKey(p)
}

type taskPublishRetry struct {
	deliveryID string
	delay      time.Duration
}

func (m *Machine) armPublishRetry(deliveryID string) {
	limit := m.deps.Timeouts.Probe
	delay := min(time.Second, limit)
	if retry := m.publishRetry; retry.deliveryID == deliveryID {
		delay = retry.delay + min(retry.delay, limit-retry.delay)
	}
	m.publishRetry = taskPublishRetry{deliveryID: deliveryID, delay: delay}
	m.arm(TimerPublishRetry, delay, deliveryID)
}

func (m *Machine) resetPublishRetry() {
	if m.publishRetry.deliveryID != "" {
		m.publishRetry = taskPublishRetry{}
		m.disarm(TimerPublishRetry)
	}
}

func publishRetryDue(m *Machine, ctx context.Context, _ Event) error {
	return m.sendPending(ctx)
}

func taskPublished(m *Machine, ctx context.Context, ev Event) error {
	pub := ev.(TaskPublished)
	m.helloDuringSend = false
	m.resetPublishRetry()
	p := m.claim.Pending
	if pub.Key != taskKey(*p) {
		m.log.Info("supervise: a publish of the task under a key it no longer goes under was answered; it stands for nothing",
			"delivery", p.ID, "key", pub.Key, "now", taskKey(*p))
		return nil
	}
	m.published, m.lapsed = p.ID, ""
	m.unknownPublishKey = ""
	p.DeliveredAt, p.Prompted, p.PublishedGeneration = m.deps.Clock.Now(), true, pub.Generation
	m.repeatEventID = ""
	switch {
	case !pub.Stored.Duplicate:
		m.recoverable = ""
		p.PublishedHash = pub.Hash
		if p.ConfirmedAt.IsZero() {
			p.EventID = pub.Stored.EventID
			p.credit(pub.News)
		}
	default:
		m.repeatEventID = pub.Stored.EventID
		if p.EventID == "" && p.ConfirmedAt.IsZero() {
			p.EventID = pub.Stored.EventID
		}
	}
	m.log.Info("supervise: the task was published to the claim's role", "delivery", p.ID, "key", pub.Key,
		"eventID", p.EventID, "holder", pub.Stored.Holder, "repeat", pub.Stored.Duplicate)
	recorded, err := m.recordSessionAgent(ctx, p)
	if err != nil {
		return err
	}
	if p.ConfirmedAt.IsZero() {
		if card, seen := m.cardOfTask(p); seen {
			return m.takeTask(ctx, card)
		}
		if !m.processGone && m.claim.State != StateWorking {
			m.arm(TimerTurn, m.deps.Timeouts.RPC, p.ID)
		}
	}
	if recorded {
		return nil
	}
	return m.putPending(ctx)
}

func cardTaken(m *Machine, ctx context.Context, ev Event) error {
	c := ev.(StreamCardTaken)
	p := m.claim.Pending
	switch {
	case p == nil || !p.ConfirmedAt.IsZero():
	case m.asked.delivery == p.ID && m.asked.carried:
		return nil
	case p.cardNamesIt(c.EventID):
		return m.takeTask(ctx, seenCard{eventID: c.EventID})
	case p.Prompted && p.EventID == "", m.send != nil && m.send.id == p.ID:
		m.noteCard(c.EventID)
		return nil
	}
	m.log.Info("supervise: the agent took an Envoy card that names no task this claim waits on", "eventID", c.EventID, "delivery", pendingID(p))
	return nil
}

func (m *Machine) takeTask(ctx context.Context, card seenCard) error {
	ctx = context.WithoutCancel(ctx)
	p := m.claim.Pending
	m.recordTaskTaken(ctx, p, card.eventID)
	m.disarm(TimerTurn)
	m.resetPublishRetry()
	m.cards = nil
	m.log.Info("supervise: the agent took the task from its Envoy card", "delivery", p.ID, "eventID", card.eventID, "state", string(m.claim.State))
	confirm := func(ctx context.Context) error {
		news := p.Carried
		if card.eventID == p.EarlierEventID {
			news = p.EarlierCarried
		}
		p.EventID, p.EarlierEventID, p.EarlierPublishKey, p.EarlierCarried = card.eventID, "", "", nil
		return m.confirmCarrying(ctx, news)
	}
	switch {
	case card.result != taskTurnOpen:
		if err := confirm(ctx); err != nil {
			return err
		}
		return m.endTaskTurn(ctx, card.result)
	case m.claim.State == StateWorking:
		m.turnsDelivery, m.answeredSinceTake = p.ID, card.answered
		return confirm(ctx)
	}
	m.answeredSinceTake = card.answered
	m.claim.State = StateWorking
	m.startTurn(p.ID)
	m.turnStartRead = false
	if err := m.durableWrite(ctx, StateWorking, confirm); err != nil {
		return err
	}
	stepCtx, cancel := m.bounded(ctx)
	defer cancel()
	return m.putStep(stepCtx, StepRecord{TurnStartedAt: m.deps.Clock.Now()})
}

func (m *Machine) endTaskTurn(ctx context.Context, result taskTurnResult) error {
	p := m.claim.Pending
	if p == nil || p.ConfirmedAt.IsZero() || result == taskTurnOpen {
		return nil
	}
	if result == taskTurnRetry {
		return m.taskErrored(ctx)
	}
	p.Ran = true
	if result == taskTurnAborted {
		m.log.Info("supervise: an abort ended the turn that took the task; it retires with no completion", "delivery", p.ID)
	} else {
		m.completedTask = p.ID
	}
	return m.markDeliveryRan(ctx)
}

func (m *Machine) taskErrored(ctx context.Context) error {
	p := m.claim.Pending
	m.log.Warn("supervise: the turn that took the task ended in a provider error or with no answer of a model; the task is kept and published again after the ladder's wait",
		"delivery", p.ID, "attempt", p.ProviderErrorRetries+1)
	p.renewPublishKey()
	m.lapsed = p.ID
	err := m.takeBackPending(ctx, taskRead)
	if err != nil && m.refusal != nil {
		return err
	}
	return errors.Join(err, m.providerErrorClears(ctx, classifyProviderError(0, "").cause))
}

func noTake(m *Machine, ctx context.Context, _ Event) error {
	p := m.claim.Pending
	if m.asked.delivery == p.ID {
		return nil
	}
	if m.publishOutcomeUnknown(*p) {
		m.lapsed = p.ID
		return m.sendPending(ctx)
	}
	if conn, ok := m.deps.Conns.Conn(m.claim.Token); ok {
		if state, answered := m.readAgentState(ctx, conn); answered {
			switch {
			case state.IsStreaming:
				return turnStarted(m, ctx, nil)
			case state.StartupHold:
				m.arm(TimerTurn, m.deps.Timeouts.RPC, p.ID)
				return nil
			}
		}
	}
	m.recoverable = p.ID
	delay, err := m.taskAskDelay(ctx, p)
	if err != nil {
		m.arm(TimerTurn, m.deps.Timeouts.RPC, p.ID)
		return err
	}
	if delay > 0 {
		m.waitedAskEvent = p.EventID
		m.arm(TimerTurn, delay, p.ID)
		return nil
	}
	m.log.Warn("supervise: the agent took no card of the published task within the wait; it is charged as a missed turn and published again",
		"wait", m.deps.Timeouts.RPC, "delivery", p.ID, "eventID", p.EventID)
	m.lapsed = p.ID
	if m.repeatEventID != "" {
		if p.EventID != "" {
			p.EarlierEventID, p.EarlierCarried = p.EventID, p.Carried
			p.EarlierPublishKey = taskKey(*p)
		}
		p.PublishKey, p.EventID, p.Again = p.ID+".again."+m.repeatEventID, "", true
		m.repeatEventID, m.unsaved = "", true
	}
	if err := m.chargePrompt(ctx, runtime.OutcomeNoTurnStarted); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

func (m *Machine) taskAskDelay(ctx context.Context, p *Delivery) (time.Duration, error) {
	if !HoldsTask(p) || p.Generation == 0 || p.Phase == "" || !claim.IsRole(m.claim.Role) ||
		p.EventID == "" || p.EventID == m.waitedAskEvent {
		return 0, nil
	}
	reading, cancel := m.bounded(ctx)
	defer cancel()
	stored, found, err := m.deps.Store.ReadClaim(reading, m.claim.Token)
	if err != nil {
		return 0, err
	}
	if !found || stored.Generation != m.claim.Generation || stored.Session != m.claim.Session ||
		stored.ActivityAt.IsZero() || stored.ActivityNextReminderAt.IsZero() {
		return 0, nil
	}
	deadline := stored.ActivityNextReminderAt.Add(m.deps.Timeouts.RPC)
	if !deadline.After(m.deps.Clock.Now()) {
		return 0, nil
	}
	if holds, err := m.stepStands(reading, *p); err != nil || !holds {
		return 0, err
	}
	return max(0, deadline.Sub(m.deps.Clock.Now())), nil
}

func publishTask(ctx context.Context, tasks notify.TaskPublisher, session, key string, payload taskPayload) (notify.Stored, error) {
	if tasks == nil {
		return notify.Stored{}, errNoTaskPublisher
	}
	stored, err := tasks.PublishStored(ctx, notify.RoleTopicPrefix+string(payload.Claim), payload.Task, payload, key)
	if err != nil {
		return notify.Stored{}, err
	}
	if storetext.Text(stored.Holder) != session {
		return notify.Stored{}, errOtherHolder{holder: stored.Holder, session: session}
	}
	return stored, nil
}

var errNoTaskPublisher = fmt.Errorf("the daemon has no Envoy publisher to send the task with")

type errOtherHolder struct{ holder, session string }

func (e errOtherHolder) Error() string {
	return fmt.Sprintf("the listener stored the task for session %q, not the claim's session %q", e.holder, e.session)
}

func cardBeforeReady(m *Machine, _ context.Context, ev Event) error {
	m.noteCard(ev.(StreamCardTaken).EventID)
	return nil
}

func runBeforeReady(m *Machine, _ context.Context, _ Event) error {
	m.runStopReason = ""
	return nil
}

func runEndedBeforeReady(m *Machine, _ context.Context, ev Event) error {
	if ev.(StreamTurnEnd).Continues {
		return nil
	}
	m.cardsEnded()
	m.runStopReason = ""
	return nil
}
