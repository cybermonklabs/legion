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

// A task goes to its agent as an Envoy message published to the role the claim holds
// (startSend), never as a prompt on the worker stream, and nothing in the daemon holds it while
// the agent is in a turn: Envoy hands the message to the session as a card, at once to an idle
// session and at the next step of a running one, which reads it in the run it is in. The daemon
// learns the agent took it from the card's message_end on the worker stream, which names the
// event id the publish was answered with (cardTaken), and the task's work is over at the first
// run end after that take that is the last of its turn (turnEnded). The stream carries the take
// and the run ends in the order the agent wrote them, so the end that settles the task is the end
// of the turn that read it, whether the card was steered into a running run, started a run on an
// idle session, was read at the step after a run's last one, or was folded into the session
// between runs ahead of the run that reads it.

// taskKey is the dedupe key a task is published under: its delivery id, which the task keeps
// across every send of it, so a send again to the same holder is a repeat of one message, which
// the listener answers from the message it holds and the holder's session never shows twice. A
// task whose take was undone is published under the key that take-back gave it
// (Delivery.PublishKey): its message was taken and written into the session already, so a repeat
// would reach nobody, and the task must reach the agent as a card of its own.
func taskKey(d Delivery) string {
	if d.PublishKey != "" {
		return d.PublishKey
	}
	return d.ID
}

// renewPublishKey gives a task whose take is undone the key its next publish goes under
// (Delivery.PublishKey): the delivery id and the event id of the message the agent took, which no
// earlier key of the task names. The taken message stands no more, so its event id goes too, and
// the next publish's answer names the message the agent takes next.
func (d *Delivery) renewPublishKey() {
	if d.EventID != "" {
		d.PublishKey = d.ID + "." + d.EventID
	}
	d.EventID, d.Again, d.EarlierEventID, d.EarlierPublishKey, d.EarlierCarried = "", false, "", "", nil
}

// againTask is the sentence a task sent again under a key of its own after a repeat opens with
// (Delivery.Again, message): the agent may have taken and worked the earlier card already. The
// task keeps its id, which the sentence names. Another agent reads it, so it follows ASD-STE100.
func againTask(id string) string {
	return "This is task " + id + " again. Its earlier message possibly did not get to you. " +
		"If you did this task already, do not do it again.\n\n"
}

// taskPayload is a task's Envoy message as its card shows it: the task's whole text, the delivery
// it is, the claim and the launch it went to, and the delivery it takes the place of, where it does
// (Delivery.Replaces). The text is a member of its own because the listener keeps a message's text
// only as its one-line summary where the sender gives a payload (packages/envoy's
// contracts.MessageEnvelope), and a task is many lines. No member is named "delivery": the
// listener reads a payload member of that name as a delivery mode and refuses a send whose value
// is none.
type taskPayload struct {
	Task       string      `json:"task"`
	DeliveryID string      `json:"delivery_id"`
	Claim      claim.Token `json:"claim"`
	Generation uint64      `json:"generation"`
	Replaces   string      `json:"replaces,omitempty"`
}

// replacesTask is the sentence a task that takes the place of a task a turn took opens with
// (Delivery.Replaces, Delivery.message): the agent may read it in the turn that still works the
// task it replaces, so it is told which one to drop. Another agent reads it, so it follows
// ASD-STE100.
func replacesTask(replaced string) string {
	return "This task replaces the earlier task " + replaced + ". Stop work on that earlier task. Do this task.\n\n"
}

// seenCard keeps a card whose event id the machine cannot yet match to the pending task. The
// listener's answer can arrive after the card, or be lost and recovered by a repeat. Keep the
// turn's result so the answer can settle the task as that turn's end would.
type seenCard struct {
	eventID  string
	answered bool
	result   taskTurnResult
}

// Bound memory even when the publish answer is lost and cards keep arriving.
const seenCardsKept = 8

// noteCard keeps an event id a later publish answer may name (Machine.cards).
func (m *Machine) noteCard(eventID string) {
	m.cards = append(m.cards, seenCard{eventID: eventID})
	if len(m.cards) > seenCardsKept {
		m.cards = slices.Delete(m.cards, 0, len(m.cards)-seenCardsKept)
	}
}

// cardNamesIt identifies the current publication or an earlier copy that can still be taken.
func (d *Delivery) cardNamesIt(eventID string) bool {
	return eventID != "" && (eventID == d.EventID || eventID == d.EarlierEventID)
}

// cardOfTask is the first kept card that takes p, in the order the worker stream gave them.
func (m *Machine) cardOfTask(p *Delivery) (seenCard, bool) {
	for _, card := range m.cards {
		if p.cardNamesIt(card.eventID) {
			return card, true
		}
	}
	return seenCard{}, false
}

// textHash is the hash a task's text is known by (Delivery.PublishedHash) and that names the key
// of a copy under its text's own key (startSend): the first 16 hex digits of its SHA-256.
func textHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

// copyTask is the sentence in front of the body of a copy under the task text's own key
// (Delivery.EarlierEventID, startSend): the holder may be shown the earlier copy too. Another
// agent reads it, so it follows ASD-STE100.
func copyTask(id string) string {
	return "This message replaces the earlier copy of task " + id + ". If you see both copies, do this task one time only.\n\n"
}

// The zero result means no terminal end has reached the card yet.
type taskTurnResult uint8

const (
	taskTurnOpen taskTurnResult = iota
	taskTurnRetry
	taskTurnAborted
	taskTurnCompleted
)

// A turn that ended before a model answered after the take has not read the task, even if its
// last answer was an abort. Like a provider failure, it leaves the task owed.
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

// cardsEnded keeps the first terminal end after each card so a later run cannot change how
// that card's task settles. A turn without an answer since the card leaves the task unworked.
func (m *Machine) cardsEnded() {
	for i := range m.cards {
		card := &m.cards[i]
		if card.result == taskTurnOpen {
			card.result = classifyTaskTurnEnd(m.runStopReason, !card.answered)
		}
	}
}

// cardsAnswered marks every kept card a turn has not ended as answered by a model (answered).
func (m *Machine) cardsAnswered() {
	for i := range m.cards {
		if m.cards[i].result == taskTurnOpen {
			m.cards[i].answered = true
		}
	}
}

// publicationStands is whether a publication of p stands on its holder's subject, waiting for the
// agent to take it: one this machine was answered for, or one an earlier daemon stored the event
// id of (Delivery.EventID) for the claim's current launch (Delivery.PublishedGeneration), unless
// its bound ran out with no take or the process it was published for was let go (Machine.lapsed).
// A standing publication is not published again: its take, or its bound, decides it
// (sendPending). A send again would be a repeat the listener answers from the message it holds,
// and that holder's session never shows twice.
func (m *Machine) publicationStands(p *Delivery) bool {
	stored := p.EventID != "" && p.PublishedGeneration == m.claim.Generation
	return (stored || m.published == p.ID) && m.lapsed != p.ID
}

// taskPublishRetry keeps the delay after its timer fires so another refusal can double it.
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

// taskPublished is the listener's 200 for a publish of the pending task, stored for the claim's
// own session (the send's goroutine refuses any other holder: startSend). The agent may read it
// from now on, so the task is marked read (Delivery.DeliveredAt). Only a ready or idle claim
// starts the bound here: a working claim can read its cards only at its next step.
//
// First and repeat answers both name the stored message's event id. A repeat can recover an id
// the machine never learned, but credits no design news from the retry: only a first publish
// stored that attempt's text. A card read before the answer is matched here (Machine.cards),
// along with any terminal end that followed it.
func taskPublished(m *Machine, ctx context.Context, ev Event) error {
	pub := ev.(TaskPublished)
	m.helloDuringSend = false
	m.resetPublishRetry()
	p := m.claim.Pending
	// A take undone while this publish was in flight gave the task a key of its own
	// (renewPublishKey): the message this publish stored is the old key's, which the session that
	// took it will not show again, so it stands for nothing, and the next send goes under the new
	// key.
	if pub.Key != taskKey(*p) {
		m.log.Info("supervise: a publish of the task under a key it no longer goes under was answered; it stands for nothing",
			"delivery", p.ID, "key", pub.Key, "now", taskKey(*p))
		return nil
	}
	m.published, m.lapsed = p.ID, ""
	p.DeliveredAt, p.Prompted, p.PublishedGeneration = m.deps.Clock.Now(), true, pub.Generation
	m.repeatEventID = ""
	switch {
	case !pub.Stored.Duplicate:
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
	// The publication reached the claim's own session, so a running claim that records no agent
	// takes it now, before a take this answer settles writes the claim (recordSessionAgent).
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

// cardTaken confirms the task whose copy the agent took. If a send is in flight or a publish was
// attempted but its stored event id is unknown, a card may belong to that attempt. Keep it until
// an answer names the stored copy; other cards settle nothing.
func cardTaken(m *Machine, ctx context.Context, ev Event) error {
	c := ev.(StreamCardTaken)
	p := m.claim.Pending
	switch {
	case p == nil || !p.ConfirmedAt.IsZero():
	case p.cardNamesIt(c.EventID):
		return m.takeTask(ctx, seenCard{eventID: c.EventID})
	case p.Prompted && p.EventID == "", m.send != nil && m.send.id == p.ID:
		m.noteCard(c.EventID)
		return nil
	}
	m.log.Info("supervise: the agent took an Envoy card that names no task this claim waits on", "eventID", c.EventID, "delivery", pendingID(p))
	return nil
}

// takeTask is the agent's take of the pending task: its bound is disarmed and the task confirmed
// (confirmCarrying), crediting what the exact copy named by the card said of the approved design.
// Where the claim is working, the take is in the turn that reads the task, and that turn's end is
// named by it. Where it is ready or idle, the card came between runs, folded in ahead of the run
// that reads it, so the take opens the task's turn (startTurn), as an agent_start does, and that
// run's start is a run of it (turnStartedWhileBusy). A take matched once the turn that read it
// has ended is settled by the result recorded at that end (cardsEnded).
func (m *Machine) takeTask(ctx context.Context, card seenCard) error {
	// The shim does not replay a card it already forwarded. Finish the matched
	// take during shutdown, with each store write still bounded.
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
		// Keep the id of the card taken so a take-back gives the retry a new key.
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
	// The run that reads the card has not started: its agent_start is this turn's first run, not
	// a run after one whose end was lost (turnStartedWhileBusy), so it keeps the task the take
	// named and writes no second start line.
	m.turnStartRead = false
	if err := m.durableWrite(ctx, StateWorking, confirm); err != nil {
		return err
	}
	stepCtx, cancel := m.bounded(ctx)
	defer cancel()
	return m.putStep(stepCtx, StepRecord{TurnStartedAt: m.deps.Clock.Now()})
}

// endTaskTurn settles the confirmed task. An unworked task is kept and sent again after the
// ladder's wait (taskErrored). An abort retires the task without completing its phase assignment:
// the agent read it, so the credit of its news is final, but the agent did not finish the work.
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

// taskErrored keeps the task whose turn left it unworked (classifyTaskTurnEnd): the last run's
// assistant message stopped on "error", or no model answered after the take.
// The confirmation goes back (takeBackPending), the task counts one more attempt and carries the
// sentence that says why it comes again (providerErrorClears), and the ladder's wait holds it
// before its next publish, under the key the take-back gives it (renewPublishKey): the message the
// turn took is written into the session already, so a repeat of it would reach nobody. The
// take-back's write carries the key, and the taken message's event id goes, so no publication of
// the task stands, after a restart too. Whether the error fails the claim, and the claim's run of
// such turns, are the turn's report's to decide (unpromptedTurnEnded), as for any turn: the
// stream says which task the turn read, not what the provider answered.
func (m *Machine) taskErrored(ctx context.Context) error {
	p := m.claim.Pending
	m.log.Warn("supervise: the turn that took the task ended in a provider error or with no answer of a model; the task is kept and published again after the ladder's wait",
		"delivery", p.ID, "attempt", p.ProviderErrorRetries+1)
	p.renewPublishKey()
	m.lapsed = p.ID
	// A take-back write the rule owes leaves the delivery unsaved for the settle to write, and the
	// ladder goes on in memory; one the rule refuses ends the decision (settleRefusal).
	err := m.takeBackPending(ctx, taskRead)
	if err != nil && m.refusal != nil {
		return err
	}
	return errors.Join(err, m.providerErrorClears(ctx, classifyProviderError(0, "").cause))
}

// noTake checks whether the agent is in a turn or holding deliveries during startup. An open
// turn can delay the card until its next step, so the turn's end arms a fresh bound (sendPending).
// Startup can end without a turn, so re-arm here. Otherwise the missed take is charged and the
// task goes again. The task stays marked read because its card may still arrive. A bound that
// runs out after a repeat gives the task a key of its own (Machine.repeatEventID, Delivery.Again).
func noTake(m *Machine, ctx context.Context, _ Event) error {
	p := m.claim.Pending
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
	m.log.Warn("supervise: the agent took no card of the published task within the wait; it is charged as a missed turn and published again",
		"wait", m.deps.Timeouts.RPC, "delivery", p.ID, "eventID", p.EventID)
	m.lapsed = p.ID
	// Repeating the key does not create a card, so send a new copy if the take bound expires
	// after a repeat. Keep the previous copy matchable: its take can still arrive.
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

// publishTask compares holders only when the publisher gives a usable answer. An error may
// mean the answer was lost after storage; it is not evidence of another holder.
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

// errNoTaskPublisher is the send of a daemon built with no Envoy listener to publish to
// (Deps.Tasks): no task can reach any agent, so each send is refused, charged nothing.
var errNoTaskPublisher = fmt.Errorf("the daemon has no Envoy publisher to send the task with")

// errOtherHolder is a publish the listener stored for another session than the claim's own
// (publishTask).
type errOtherHolder struct{ holder, session string }

func (e errOtherHolder) Error() string {
	return fmt.Sprintf("the listener stored the task for session %q, not the claim's session %q", e.holder, e.session)
}

// cardBeforeReady is a card the agent took before it said ready: a resumed session's stream
// relays a card its earlier process never answered as soon as the session registers with Envoy,
// which can be before the ready. It is kept (Machine.cards), and the ready's send takes the
// pending task where the card names its publication (sendPending) rather than publish it again.
func cardBeforeReady(m *Machine, _ context.Context, ev Event) error {
	m.noteCard(ev.(StreamCardTaken).EventID)
	return nil
}

// runBeforeReady is a run's start before the agent said ready: what the last run's answers said
// goes (Machine.runStopReason), as at any run's start.
func runBeforeReady(m *Machine, _ context.Context, _ Event) error {
	m.runStopReason = ""
	return nil
}

// runEndedBeforeReady is a run's end before the agent said ready: where it is the last of its
// turn, the cards kept for the ready were read by a turn that has ended (cardsEnded), so the
// ready's take of the task settles it as that end would have.
func runEndedBeforeReady(m *Machine, _ context.Context, ev Event) error {
	if ev.(StreamTurnEnd).Continues {
		return nil
	}
	m.cardsEnded()
	m.runStopReason = ""
	return nil
}
