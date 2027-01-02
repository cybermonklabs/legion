package beside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	holdEvery  = bus.SessionConsumerAckWait / 3
	longestAsk = 10 * time.Second
)

const gapText = "The notification stream no longer holds some messages published to this session while it was away: " +
	"messages older than 72 hours may be missing. More messages can be lost in the same way until this session takes its next one " +
	"or starts again after a stop. Look in Dispatch, in GitHub or with the sender for what you wait for."

// MailConfig is what Mail needs of the program. Put takes a message for the conversation, and calls settled once
// the conversation has it for good, or with the reason why it never goes in. Refused tells the agent that sent a
// message why it never goes in, and answers false when the program ends before that. Reply answers a frame with one
// of the bus.RelayReply words. Run does what a sender asks beside the conversation, and answers false when the
// program ends before the sender has the result; without it, each message goes into the conversation. Shell reports
// whether the launcher runs a person's command. Names is the file in which the names of the messages stay, or empty.
type MailConfig struct {
	Session        string
	Names          string
	Put            func(m Message, settled func(refused string))
	Refused        func(e listenerwire.Envelope, reason string) bool
	Reply          func(subject, word string)
	Pictures       func(text string) []acp.ContentBlock
	RemovalAsked   func(r removalRequest) error
	EndFollows     func(pull string, topics []string, delivery pullDelivery) error
	ReopenFollows  func(pull string, delivery pullDelivery) error
	CurrentFollows func(registered []string) followSnapshot
	EveryEvent     bool
	Run            func(Errand) bool
	Shell          func() bool
	Log            *slog.Logger
}

// Mail takes the messages that Envoy's listener sends to the agent's session, and confirms each one
// only when the conversation has it. It keeps nothing on disk: the session's consumer in Envoy holds
// every message that is not confirmed.
type Mail struct {
	cfg MailConfig

	mu             sync.Mutex
	epoch          string
	stream         string
	written        *uint64
	open           map[string]*delivery
	names          *names
	person         chan struct{}
	gaps           map[string]bool
	follows        []string
	followsReady   bool
	waitingFollows []*delivery
	confirmed      []listenerwire.GapKey
	sentGap        *listenerwire.GapKey
	recent         []*Received
	pulls          pullRequests
	checksChanged  chan struct{}
	replacedChecks remembered[*delivery]
}

// Received is a message as the agent's inbox shows it.
type Received struct {
	ID    string `json:"id"`
	At    string `json:"at"`
	From  string `json:"from"`
	Topic string `json:"topic"`
	Text  string `json:"text"`
	State string `json:"state"`
}

// Recent answers the newest messages of this process, the newest first.
func (m *Mail) Recent(most int) []Received {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Received{}
	for _, each := range m.recent[:min(most, len(m.recent))] {
		out = append(out, *each)
	}
	return out
}

func (m *Mail) received(d *delivery, message Message) {
	m.forget(message.ID)
	one := &Received{
		ID: message.ID, At: time.UnixMilli(d.envelope.IssuedAt).UTC().Format(time.RFC3339), From: firstOf(message.Writer, d.envelope.Source),
		Topic: d.topic, Text: message.Blocks[0].Text.Text, State: "waiting",
	}
	m.recent = slices.Insert(m.recent, 0, one)
	m.recent = m.recent[:min(recentMost, len(m.recent))]
}

func (m *Mail) forget(id string) {
	m.recent = slices.DeleteFunc(m.recent, func(each *Received) bool { return each.ID == id })
}

func (m *Mail) settled(id, refused string) {
	if refused != "" && refused != "taken_back" {
		m.forget(id)
	}
	for _, each := range m.recent {
		if each.ID == id {
			each.State = "saved"
		}
	}
}

type delivery struct {
	key           string
	stream        string
	seq           uint64
	topic         string
	replies       []string
	envelope      listenerwire.Envelope
	event         dispatchEvent
	pullView      pullRequestView
	endPending    bool
	prepareClose  bool
	reopenPending bool
	checksPending string
	checksConfirm bool
	replacedCheck string
	checksNotice  bool
	removal       *removalRequest
	closing       bool
}

func NewMail(cfg MailConfig) *Mail {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	m := &Mail{cfg: cfg, person: make(chan struct{}), open: map[string]*delivery{}, gaps: map[string]bool{}, names: openNames(cfg.Names, cfg.Log)}
	m.pulls.shown = m.names.checks
	close(m.person)
	m.Reconnected()
	return m
}

// Run tells the listener what is held, until ctx ends.
func (m *Mail) Run(ctx context.Context) {
	hold := time.NewTicker(holdEvery)
	defer hold.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-hold.C:
			m.holding()
		}
	}
}

// Receive takes one frame from the session's deliver subject, in the order of the frames.
func (m *Mail) Receive(msg *nats.Msg) {
	if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
		m.reply(msg.Reply, bus.RelayReplyDone)
		return
	}
	d, gap, err := readFrame(msg)
	if err != nil {
		m.cfg.Log.Error("a frame of the listener cannot be read, and is dropped", "error", err)
		m.reply(msg.Reply, bus.RelayReplyDone)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reply(msg.Reply, bus.RelayReplyReceived)
	if gap != nil {
		m.tellGap(*gap, gap.StreamID != d.stream || gap.Sequence != d.seq)
	}
	if d.stream != m.stream {
		m.stream, m.written = d.stream, nil
	}
	if first := m.open[d.key]; first != nil {
		first.replies = append(first.replies, msg.Reply)
		return
	}
	m.open[d.key] = d
	m.take(d, msg.Data)
}

func readFrame(msg *nats.Msg) (*delivery, *listenerwire.GapKey, error) {
	h := msg.Header
	d := &delivery{topic: h.Get(bus.RelayHeaderSubject), stream: h.Get(bus.RelayHeaderStreamID), replies: []string{msg.Reply}}
	var err error
	if d.seq, err = strconv.ParseUint(h.Get(bus.RelayHeaderStreamSeq), 10, 64); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", bus.RelayHeaderStreamSeq, err)
	}
	if d.topic == "" || d.stream == "" {
		return nil, nil, errors.New("it names no topic or no stream")
	}
	d.key = fmt.Sprint(d.stream, ":", d.seq)
	if h.Get(bus.RelayHeaderGap) != "true" {
		return d, nil, nil
	}
	gap := listenerwire.GapKey{StreamID: h.Get(bus.RelayHeaderGapStreamID)}
	if gap.Sequence, err = strconv.ParseUint(h.Get(bus.RelayHeaderGapStreamSeq), 10, 64); err != nil || gap.StreamID == "" {
		gap = listenerwire.GapKey{StreamID: d.stream, Sequence: d.seq}
	}
	return d, &gap, nil
}

func (m *Mail) take(d *delivery, data []byte) {
	if err := json.Unmarshal(data, &d.envelope); err != nil {
		m.put(d, Message{ID: d.key, Blocks: textBlocks(fmt.Sprintf("Envoy sent a message that cannot be read (%v). It says:\n\n%s", err, data))})
		return
	}
	if settlement, topic, notice := settlementNotice(d.envelope); notice {
		d.envelope, d.topic = settlement, topic
		d.checksNotice = true
	}
	e := d.envelope
	if e.Source == sourceDispatch {
		d.event = readDispatchEvent(e.Payload)
		if d.event.removal() && d.event.Payload.SessionID == m.cfg.Session && m.cfg.RemovalAsked != nil {
			d.removal = new(removalOf(e, d.event))
			m.removalSaved(d)
		}
		if d.event.Type == "check_in.changed" || !m.cfg.EveryEvent && d.event.notFor(m.cfg.Session, d.topic) {
			m.close(d)
			return
		}
		if d.event.personsMessage() {
			m.fromPerson(d)
			return
		}
		if m.asksBeside(d) {
			m.run(d, d.event.errand())
			return
		}
	}
	if e.Source == "github" && !m.followsReady {
		if pr, ok := readPullRequestTopic(d.topic); ok && pr.viewed() && (len(pr.rest) != 0 || readPullRequest(e, pr).Action != "") {
			m.waitingFollows = append(m.waitingFollows, d)
			return
		}
	}
	m.show(d)
}

func (m *Mail) currentFollows() followSnapshot {
	if m.cfg.CurrentFollows != nil {
		return m.cfg.CurrentFollows(m.follows)
	}
	return followSnapshot{topics: m.follows}
}

func (m *Mail) closeWasReopened(view pullRequestView, follows followSnapshot) bool {
	reopened, known := follows.reopened[view.Pull]
	return m.pulls.reopenedSince(view.Pull, view.Position, view.Merged) ||
		known && reopenedAfterClose(reopened.At, view.Position.at, view.Merged)
}

func (m *Mail) closeText(d *delivery, follows followSnapshot) string {
	if m.closeWasReopened(d.pullView, follows) {
		return cardText(d.envelope, d.topic)
	}
	return closeCardText(d.envelope, d.topic, d.pullView.Unfollow, follows)
}

func (m *Mail) show(d *delivery) {
	e := d.envelope
	var follows followSnapshot
	if e.Source == "github" {
		follows = m.currentFollows()
		d.pullView = viewPullRequest(&m.pulls, e, d.topic, follows)
		if d.checksNotice {
			d.pullView.Result.issued = 0
		}
		if head := d.pullView.LearnedHead; head != "" {
			defer m.reofferChecks(head)
		}
		if d.pullView.Closed && m.closeWasReopened(d.pullView, follows) {
			d.pullView = pullRequestView{}
		}
		d.reopenPending = d.pullView.Reopened && m.cfg.ReopenFollows != nil
		m.reopenSaved(d)
	}
	if d.pullView.Skip {
		m.close(d)
		return
	}
	id := m.names.id(e, firstOf(e.EventID, d.key))
	if d.pullView.Checks {
		if m.names.settlementShown(id) {
			m.close(d)
			return
		}
		key := m.pulls.settlementKey(d.pullView)
		switch m.pulls.beforeQueue(d.pullView, key) {
		case checksShow:
			m.pulls.queue(d.pullView, key)
		case checksReplaced:
			d.replacedCheck = key
			m.close(d)
			return
		case checksConfirm:
			d.checksConfirm = true
			m.close(d)
			return
		default:
			m.close(d)
			return
		}
	}
	if d.pullView.Closed && m.cfg.EndFollows != nil {
		topics, err := m.names.closeFollows(id, d.pullView.Unfollow)
		d.prepareClose = err != nil
		if err != nil {
			m.cfg.Log.Warn("the follows of a closed pull request could not be saved for delivery", "topic", d.topic, "error", err)
			return
		}
		d.pullView.Unfollow = topics
	}
	d.prepareClose = false
	if len(d.pullView.Unfollow) != 0 {
		d.pullView.Text = m.closeText(d, follows)
	}
	text := d.pullView.Text
	if d.pullView.Checks {
		text = d.pullView.checksText(e, d.topic)
	}
	if text == "" {
		text = cardText(e, d.topic)
	}
	message := Message{ID: id, Blocks: textBlocks(text), Quiet: d.event.removal()}
	if len(d.pullView.Unfollow) != 0 {
		message.textForWrite = func() string {
			m.mu.Lock()
			defer m.mu.Unlock()
			text := m.closeText(d, m.currentFollows())
			return m.refreshText(id, text)
		}
	}
	if d.pullView.Checks {
		message.canWrite = func() (bool, <-chan struct{}) {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.names.settlementShown(id) {
				return false, nil
			}
			d.pullView.followMode(m.currentFollows().namesChecks(d.topic))
			switch m.pulls.beforeWrite(d.pullView, id) {
			case checksShow:
				return true, nil
			case checksReplaced:
				d.replacedCheck = m.pulls.settlementKey(d.pullView)
				return false, nil
			case checksConfirm:
				d.checksConfirm = true
				return false, nil
			case checksWait:
				if m.checksChanged == nil {
					m.checksChanged = make(chan struct{})
				}
				return false, m.checksChanged
			default:
				return false, nil
			}
		}
		message.textForWrite = func() string {
			m.mu.Lock()
			defer m.mu.Unlock()
			return m.refreshText(id, d.pullView.checksText(e, d.topic))
		}
		message.writeFailed = func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.pulls.failedWrite(d.pullView, id) {
				m.wakeChecks()
			}
		}
	}
	switch {
	case strings.HasPrefix(e.SourceSession, contracts.LegionDaemonSessionPrefix):
		message.Writer = legionacp.ActorLegion
	case e.SourceSession != "":
		message.Writer = "agent:" + e.SourceSession
	}
	m.put(d, message)
}

func (m *Mail) refreshText(id, text string) string {
	for _, received := range m.recent {
		if received.ID == id {
			received.Text = text
			break
		}
	}
	return text
}

func (m *Mail) asksBeside(d *delivery) bool { return m.cfg.Run != nil && d.event.sideQuestion() }

func (m *Mail) run(d *delivery, errand Errand) {
	go func() {
		if m.cfg.Run(errand) {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.close(d)
		}
	}()
}

func (m *Mail) put(d *delivery, message Message) {
	message.Key, message.Role = d.envelope.DedupeKey, roleOf(d.envelope)
	m.received(d, message)
	m.cfg.Put(message, func(refused string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.settled(message.ID, refused)
		if d.pullView.Checks {
			if refused == "" {
				d.checksPending = message.ID
			} else {
				m.pulls.finished(d.pullView, message.ID)
				m.wakeChecks()
			}
		}
		if e := d.envelope; refused != "" && refused != "taken_back" && refused != checksSuperseded {
			if fromAgent(e) {
				go func() {
					if m.cfg.Refused(e, refused) {
						m.mu.Lock()
						defer m.mu.Unlock()
						m.close(d)
					}
				}()
				return
			}
			m.cfg.Log.Warn("a message is given up, and its sender is no agent that could be told", "message", message.ID, "topic", d.topic, "reason", refused)
		}
		if refused == "" {
			d.endPending = d.pullView.Closed && m.cfg.EndFollows != nil
		}
		if m.finishUnfollow(d) {
			m.close(d)
		}
	})
}

func (m *Mail) wakeChecks() {
	if m.checksChanged != nil {
		close(m.checksChanged)
		m.checksChanged = nil
	}
}

func (m *Mail) checksSaved(d *delivery) bool {
	id := d.checksPending
	var key string
	var state shownChecks
	switch {
	case id != "":
		key, state = m.pulls.displayed(d.pullView, id)
	case d.checksConfirm:
		key = m.pulls.settlementKey(d.pullView)
		shown, known := m.pulls.shown.get(key)
		if !known || shown.last.checkResult != d.pullView.Result.checkResult || d.pullView.Result.issued <= shown.confirmedAt {
			return true
		}
		state = shown
		state.confirmedAt = d.pullView.Result.issued
	default:
		return true
	}
	first, err := m.names.confirmSettlement(id, key, state)
	if err != nil {
		m.cfg.Log.Warn("the check settlement receipt is not on the disk", "topic", d.topic, "error", err)
		return false
	}
	if first && key != "" {
		m.pulls.shown.put(key, state)
	}
	if id != "" {
		m.pulls.finished(d.pullView, id)
	}
	m.wakeChecks()
	d.checksPending, d.checksConfirm = "", false
	return true
}

func (m *Mail) keepReplacedCheck(d *delivery) {
	key := d.replacedCheck
	if earlier, known := m.replacedChecks.get(key); !known || d.pullView.Result.issued >= earlier.pullView.Result.issued {
		m.replacedChecks.put(key, d)
	}
	m.reofferChecks(key)
}

func (m *Mail) reofferChecks(key string) {
	saved, known := m.replacedChecks.get(key)
	if !known || m.pulls.replaced(key) || m.open[saved.key] != nil {
		return
	}
	m.replacedChecks.delete(key)
	d := &delivery{key: saved.key, topic: saved.topic, envelope: saved.envelope, checksNotice: saved.checksNotice}
	m.open[d.key] = d
	m.show(d)
}

func (m *Mail) finishUnfollow(d *delivery) bool {
	if !d.endPending {
		return true
	}
	view := d.pullView
	follows := m.currentFollows()
	if m.closeWasReopened(view, follows) {
		return true
	}
	if err := m.cfg.EndFollows(view.Pull, view.Unfollow, d.pullDelivery()); err != nil {
		m.cfg.Log.Warn("a pull request's follows could not be saved as ended", "topic", d.topic, "error", err)
		return false
	}
	m.follows = without(m.follows, follows.removedByClose(view.Unfollow, d.envelope.IssuedAt))
	return true
}

func (d *delivery) pullDelivery() pullDelivery {
	return pullDelivery{At: d.pullView.Position.at, IssuedAt: d.envelope.IssuedAt, Stream: d.stream, Sequence: d.seq, Merged: d.pullView.Merged}
}

func (m *Mail) reopenSaved(d *delivery) bool {
	if !d.reopenPending {
		return true
	}
	if err := m.cfg.ReopenFollows(d.pullView.Pull, d.pullDelivery()); err != nil {
		m.cfg.Log.Warn("a pull request's reopen could not be saved", "topic", d.topic, "error", err)
		return false
	}
	d.reopenPending = false
	return true
}

func roleOf(e listenerwire.Envelope) string {
	role := e.Role
	if topic, ok := strings.CutPrefix(e.Topic, contracts.RoleTopicPrefix); ok {
		role = topic
	}
	if role == "" {
		return ""
	}
	claim, _ := contracts.RoleClaimOf(role)
	return claim.Key
}

func (m *Mail) close(d *delivery) {
	if m.open[d.key] != d {
		return
	}
	if !m.removalSaved(d) || !m.reopenSaved(d) || !m.checksSaved(d) {
		d.closing = true
		return
	}
	delete(m.open, d.key)
	if d.stream == m.stream && (m.written == nil || *m.written < d.seq) {
		m.written = new(d.seq)
	}
	for _, reply := range d.replies {
		m.reply(reply, bus.RelayReplyDone)
	}
	if d.replacedCheck != "" {
		m.keepReplacedCheck(d)
	}
}

func (m *Mail) reply(subject, word string) {
	if subject != "" {
		m.cfg.Reply(subject, word)
	}
}

func (m *Mail) holding() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.open {
		if d.prepareClose {
			m.show(d)
			if !d.prepareClose {
				continue
			}
		}
		if m.removalSaved(d) && m.reopenSaved(d) && (d.closing || d.endPending && m.finishUnfollow(d)) {
			m.close(d)
			continue
		}
		for _, reply := range d.replies {
			m.reply(reply, bus.RelayReplyProgress)
		}
	}
}

func (m *Mail) fromPerson(d *delivery) {
	if m.asksBeside(d) {
		m.run(d, d.event.errand())
		return
	}
	byPerson := d.event.byPersonFor(m.cfg.Session, handedOver(d.envelope))
	if command := commandOf(d.event.Payload.Body); m.cfg.Run != nil && byPerson && command != "" && !d.event.cut() && m.cfg.Shell() {
		errand := d.event.errand()
		errand.Command, errand.ID, errand.Writer = command, d.event.version(), "person:"+d.event.Payload.Author.ID
		m.run(d, errand)
		return
	}
	before, handed := m.person, make(chan struct{})
	m.person = handed
	go func() {
		defer close(handed)
		message := Message{ID: d.event.version(), Blocks: textBlocks(cardText(d.envelope, d.topic))}
		if byPerson {
			message.Writer = "person:" + d.event.Payload.Author.ID
			message.Blocks = append(textBlocks(d.event.text()), m.cfg.Pictures(d.event.Payload.Body)...)
		}
		<-before
		m.mu.Lock()
		defer m.mu.Unlock()
		m.put(d, message)
	}()
}

func (m *Mail) tellGap(gap listenerwire.GapKey, named bool) {
	id := fmt.Sprint("envoy-gap:", gap.StreamID, ":", gap.Sequence)
	if m.gaps[id] {
		return
	}
	m.gaps[id] = true
	text := gapText
	if len(m.follows) > 0 {
		text += " This session follows: " + strings.Join(m.follows, ", ") + "."
	}
	m.cfg.Put(Message{ID: id, Blocks: textBlocks(text), Quiet: true}, func(refused string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch {
		case refused != "" && refused != "taken_back":
			delete(m.gaps, id)
		case named:
			m.confirmed = append(m.confirmed, gap)
		}
	})
}

// Reconnected makes the next registration ask the listener for every open message at once, and not
// only after its silence.
func (m *Mail) Reconnected() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.epoch = strconv.FormatUint(rand.Uint64(), 36)
}

// Registration is what the next registration of the session says of its messages. The resume point
// matters only where the session's consumer is gone.
func (m *Mail) Registration() *listenerwire.SubscribeDelivery {
	m.mu.Lock()
	defer m.mu.Unlock()
	asked := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: m.epoch, ConfirmsGap: true}
	at := m.written
	for _, d := range m.open {
		if d.stream == m.stream && (at == nil || d.seq <= *at) {
			at = new(d.seq - 1)
		}
	}
	if at != nil {
		asked.Resume = &listenerwire.SubscribeResume{StreamID: m.stream, Seq: at}
	}
	m.sentGap = nil
	if len(m.confirmed) > 0 {
		m.sentGap = new(m.confirmed[0])
		asked.ConfirmedGap = m.sentGap
	}
	return asked
}

func (m *Mail) knowsFollows() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.followsReady
}

func (m *Mail) setFollows(topics []string) {
	m.follows = slices.DeleteFunc(slices.Clone(topics), func(topic string) bool { return strings.HasPrefix(topic, "notifications.agent.") })
}

func (m *Mail) takeWaitingFollows() {
	m.followsReady = true
	for _, d := range m.waitingFollows {
		m.show(d)
	}
	m.waitingFollows = nil
}

// Registered takes the listener's answer to the registration that Registration described.
func (m *Mail) Registered(answer *listenerwire.DeliveryAnswer, topics []string) {
	m.registered(answer, topics, true)
}

func (m *Mail) registered(answer *listenerwire.DeliveryAnswer, topics []string, complete bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if complete || !m.followsReady {
		m.setFollows(topics)
	}
	if sent := m.sentGap; sent != nil && (answer.GapKey == nil || *answer.GapKey != *sent) {
		m.confirmed = m.confirmed[1:]
		delete(m.gaps, fmt.Sprint("envoy-gap:", sent.StreamID, ":", sent.Sequence))
	}
	m.sentGap = nil
	if answer.StreamID != "" && answer.StreamID != m.stream {
		m.stream, m.written = answer.StreamID, nil
	}
	gap := answer.Gap != nil && *answer.Gap
	if start := answer.ConsumerStart; start > 0 && (gap || m.written == nil || *m.written < start-1) {
		m.written = new(start - 1)
	}
	switch {
	case answer.GapKey != nil:
		m.tellGap(*answer.GapKey, true)
	case gap:
		m.tellGap(listenerwire.GapKey{StreamID: answer.StreamID, Sequence: answer.ConsumerStart}, false)
	}
	if complete {
		m.takeWaitingFollows()
	}
}

func textBlocks(text string) []acp.ContentBlock { return []acp.ContentBlock{acp.TextBlock(text)} }

func firstOf(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
