package supervise

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

func taskKey(d Delivery) string {
	if d.PublishKey != "" {
		return d.PublishKey
	}
	return d.ID
}

func (c Claim) CompletedPhaseOwns(key string) bool {
	done := c.CompletedPhase
	if !done.Matches(c.Session, done.Generation, done.Phase, done.PlanTask, done.Entry, c.WorkRevision) {
		return false
	}
	id, ok := strings.CutPrefix(c.WorkRevisionOp, fmt.Sprintf("assignment:%d:", done.Generation))
	if !ok || id == "" {
		return false
	}
	if key == id {
		return true
	}
	suffix, ok := strings.CutPrefix(key, id+".")
	if !ok || (len(suffix) != 16 && len(suffix) != 32) {
		return false
	}
	_, err := hex.DecodeString(suffix)
	return err == nil
}

func (d *Delivery) renewPublishKey() {
	if d.EventID != "" {
		d.PublishKey = d.ID + "." + d.EventID
	}
	d.EventID, d.EarlierEventID, d.EarlierPublishKey, d.EarlierCarried = "", "", "", nil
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
	delivery string
	result   taskTurnResult
}

func (m *Machine) noteCard(eventID, delivery string) {
	m.cards = slices.DeleteFunc(m.cards, func(card seenCard) bool { return card.delivery != delivery })
	m.cards = append(m.cards, seenCard{eventID: eventID, delivery: delivery})
}

func (d *Delivery) cardNamesIt(eventID string) bool {
	return eventID != "" && (eventID == d.EventID || eventID == d.EarlierEventID)
}

func (m *Machine) cardOfTask(p *Delivery) (seenCard, bool) {
	for _, card := range m.cards {
		if card.delivery == p.ID && p.cardNamesIt(card.eventID) {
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

func (m *Machine) ReadRestoredRole(ctx context.Context) {
	if m.claim.Pending != nil {
		m.holderEpoch = m.readRoleEpoch(ctx)
	}
}

func (m *Machine) readRoleEpoch(ctx context.Context) uint64 {
	if m.deps.CurrentRoleGrant == nil || m.claim.Session == "" {
		return 0
	}
	asking, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	defer cancel()
	holder, epoch, err := m.deps.CurrentRoleGrant(asking, string(m.claim.Token))
	if err != nil {
		m.log.Warn("supervise: the listener did not answer which session holds the task's role", "error", err)
		return 0
	}
	if holder != m.claim.Session {
		return 0
	}
	return epoch
}

func roleGranted(m *Machine, ctx context.Context, ev Event) error {
	grant := ev.(RoleGranted)
	if grant.Session != m.claim.Session || grant.Epoch <= m.holderEpoch {
		return nil
	}
	epoch := m.readRoleEpoch(ctx)
	if epoch < grant.Epoch {
		return nil
	}
	m.holderEpoch = epoch
	return m.sendPending(ctx)
}

func (m *Machine) checkTaskState(p Delivery) {
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		return
	}
	checker, ok := conn.(interface {
		ReadTaskState(context.Context, string, string) error
	})
	if !ok {
		return
	}
	id, key := p.ID, taskKey(p)
	m.goroutines++
	go func() {
		defer m.finishGoroutine()
		ctx, cancel := context.WithTimeout(m.worker(), m.deps.Timeouts.RPC)
		defer cancel()
		if err := checker.ReadTaskState(ctx, id, key); err != nil {
			m.log.Warn("supervise: the worker did not answer the state read for a pending task", "delivery", id, "error", err)
		}
	}()
}

func legacyPrompt(m *Machine, ctx context.Context, ev Event) error {
	read := ev.(StreamLegacyPrompt)
	p := m.claim.Pending
	if p == nil || p.ID != read.Delivery || !m.ackedPromptStands(p) || read.Generation != m.claim.Generation {
		return nil
	}
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok || conn.Sequence() != read.ConnSequence {
		return nil
	}
	if p.AckedPromptSend != p.ID && read.Send != p.AckedPromptSend {
		return nil
	}
	if read.Worked {
		if err := m.confirmCarrying(ctx, p.Carried); err != nil {
			return err
		}
		if err := m.endTaskTurn(ctx, taskTurnCompleted); err != nil {
			return err
		}
		return m.retirePendingWithCompletion(ctx, !m.claim.answeredOpenRound(), true, true)
	}
	return m.reofferLegacyPrompt(ctx, p)
}

func (m *Machine) reofferLegacyPrompt(ctx context.Context, p *Delivery) error {
	key := p.AckedPromptSend
	p.AckedPromptGeneration, p.AckedPromptSend = 0, ""
	p.DeliveredAt, p.Replaces = time.Time{}, p.ID
	if err := m.putPending(ctx); err != nil {
		return err
	}
	m.log.Warn("supervise: re-offering a legacy task without a successful keyed result",
		"claim", m.claim.Token, "delivery", p.ID, "key", key)
	return m.sendPending(ctx)
}

func (m *Machine) readRestoredTask(p *Delivery) bool {
	if !p.ConfirmedAt.IsZero() || p.EventID == "" || p.PublishedGeneration != m.claim.Generation ||
		m.lapsed == p.ID || m.asked.delivery == p.ID || m.send != nil {
		return false
	}
	if m.lastSend != nil && (m.lastSend.id != p.ID || m.lastSend.duplicateKey != taskKey(*p)) {
		return false
	}
	matches := func(carried string, generation, sequence uint64) bool {
		return generation == m.claim.Generation && (carried == taskKey(*p) || carried == p.EventID) &&
			!m.cleanTaskTurnAfter(*p, RequestTurnOutcome{Generation: generation, Sequence: sequence})
	}
	for _, refusal := range m.taskRefusals {
		report := refusal.report
		if refusal.delivery == p.ID && matches(report.Carried, report.Generation, report.Sequence) {
			return true
		}
	}
	return slices.ContainsFunc(m.claim.TurnOutcomes, func(outcome TurnOutcome) bool {
		return outcome.Refused && matches(outcome.Carried, outcome.Generation, outcome.Sequence)
	})
}

func (m *Machine) recoverableThroughAsk(p Delivery) bool {
	if m.recoverable == p.ID {
		return true
	}
	if m.lastSend != nil || p.EventID == "" || p.PublishedGeneration != m.claim.Generation {
		return false
	}
	return slices.ContainsFunc(m.claim.TurnOutcomes, func(outcome TurnOutcome) bool {
		return outcome.Generation == m.claim.Generation && outcome.Refused && outcome.Carried == ""
	})
}

func taskIdle(m *Machine, ctx context.Context, ev Event) error {
	read := ev.(StreamTaskIdle)
	p := m.claim.Pending
	if p == nil || p.ID != read.Delivery || taskKey(*p) != read.Key || read.Generation != m.claim.Generation ||
		m.claim.State == StateWorking || !p.ConfirmedAt.IsZero() {
		return nil
	}
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok || conn.Sequence() != read.ConnSequence {
		return nil
	}
	if m.ackedPromptStands(p) {
		return m.reofferLegacyPrompt(ctx, p)
	}
	if !m.readRestoredTask(p) {
		return nil
	}
	p.Replaces = p.ID
	if applied, err := m.applyTaskRefusal(ctx, p, read.Key, p.EventID); applied {
		if err == nil {
			m.log.Info("supervise: re-offering the task whose refusal reached the restarted daemon",
				"claim", m.claim.Token, "delivery", p.ID, "key", read.Key)
		}
		return err
	}
	p.renewPublishKey()
	p.DeliveredAt = time.Time{}
	m.lapsed = p.ID
	if err := m.putPending(ctx); err != nil {
		return err
	}
	m.log.Warn("supervise: re-offering an unconfirmed task after restarting without its receipt",
		"claim", m.claim.Token, "delivery", p.ID, "key", read.Key)
	return m.sendPending(ctx)
}

type taskTurnResult uint8

const (
	taskTurnOpen taskTurnResult = iota
	taskTurnRetry
	taskTurnAborted
	taskTurnCompleted
)

func classifyTaskTurnEnd(stopReason string) taskTurnResult {
	switch {
	case stopReason == stopReasonError:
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
			card.result = classifyTaskTurnEnd(m.runStopReason)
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
	if p := m.claim.Pending; p != nil && m.publishOutcomeUnknown(*p) {
		m.lapsed = p.ID
	}
	return m.sendPending(ctx)
}

func taskPublished(m *Machine, ctx context.Context, ev Event) error {
	pub := ev.(TaskPublished)
	if len(m.taskRefusals) != 0 {
		return m.commitTurnOutcomes(ctx, false, func(ctx context.Context) error {
			return m.recordPublishedTask(ctx, pub)
		})
	}
	return m.recordPublishedTask(ctx, pub)
}

func (m *Machine) recordPublishedTask(ctx context.Context, pub TaskPublished) error {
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
	switch {
	case !pub.Stored.Duplicate:
		m.recoverable = ""
		p.PublishedHash = pub.Hash
		if p.ConfirmedAt.IsZero() {
			if p.EventID != "" && p.EventID != pub.Stored.EventID {
				p.EarlierEventID, p.EarlierPublishKey, p.EarlierCarried = p.EventID, pub.Key, p.Carried
			}
			p.EventID = pub.Stored.EventID
			p.credit(pub.News)
		}
	default:
		if p.EventID == "" && p.ConfirmedAt.IsZero() {
			p.EventID = pub.Stored.EventID
		}
		if pub.send != nil && pub.send.first {
			pub.send.duplicateKey = pub.Key
		}
	}
	m.discardTaskRefusals(ctx, p)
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
	}
	if m.readRestoredTask(p) {
		m.checkTaskState(*p)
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
		m.noteCard(c.EventID, p.ID)
		return nil
	}
	m.log.Info("supervise: the agent took an Envoy card that names no task this claim waits on", "eventID", c.EventID, "delivery", pendingID(p))
	return nil
}

func (m *Machine) takeTask(ctx context.Context, card seenCard) error {
	ctx = context.WithoutCancel(ctx)
	if len(m.taskRefusals) != 0 {
		return m.commitTurnOutcomes(ctx, false, func(ctx context.Context) error {
			return m.recordTakenTask(ctx, card)
		})
	}
	return m.recordTakenTask(ctx, card)
}

func (m *Machine) recordTakenTask(ctx context.Context, card seenCard) error {
	p := m.claim.Pending
	if send := m.send; send != nil && send.id == p.ID && p.cardNamesIt(card.eventID) {
		send.superseded = true
		m.send = nil
		send.stopPublish()
	}
	m.recordTaskTaken(ctx, p, card.eventID)
	m.resetPublishRetry()
	m.cards = nil
	m.log.Info("supervise: the agent took the task from its Envoy card", "delivery", p.ID, "eventID", card.eventID, "state", string(m.claim.State))
	news := p.Carried
	if card.eventID == p.EarlierEventID {
		news = p.EarlierCarried
		p.PublishKey = p.EarlierPublishKey
		if p.PublishKey == p.ID {
			p.PublishKey = ""
		}
	}
	p.EventID, p.EarlierEventID, p.EarlierPublishKey, p.EarlierCarried = card.eventID, "", "", nil
	if applied, err := m.applyTaskRefusal(ctx, p, taskKey(*p), card.eventID); applied {
		return err
	}
	m.discardTaskRefusals(ctx, nil)
	confirm := func(ctx context.Context) error { return m.confirmCarrying(ctx, news) }
	switch {
	case card.result != taskTurnOpen:
		if err := confirm(ctx); err != nil {
			return err
		}
		return m.endTaskTurn(ctx, card.result)
	case m.claim.State == StateWorking:
		m.turnsDelivery = p.ID
		return confirm(ctx)
	}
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
	m.log.Warn("supervise: the turn that took the task ended in a provider error; the task is kept and published again after the ladder's wait",
		"delivery", p.ID, "attempt", p.ProviderErrorRetries+1)
	p.renewPublishKey()
	m.lapsed = p.ID
	err := m.takeBackPending(ctx, taskRead)
	if err != nil && m.refusal != nil {
		return err
	}
	return errors.Join(err, m.providerErrorClears(ctx, classifyProviderError(0, "").cause, false))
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
	m.noteCard(ev.(StreamCardTaken).EventID, pendingID(m.claim.Pending))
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
