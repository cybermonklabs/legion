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
	// holdEvery is how often the listener hears that an open message is held. It sends the message
	// again after bus.SessionConsumerAckWait of silence.
	holdEvery = bus.SessionConsumerAckWait / 3
	// longestAsk is the longest wait before Dispatch is asked again who wrote a message.
	longestAsk = 10 * time.Second
)

// gapText is the text of the plugins (GAP_MESSAGES, packages/envoy-client/src/consumer-delivery.ts). The
// listener does not say which messages are gone or since when.
const gapText = "The notification stream no longer holds some messages published to this session while it was away: " +
	"messages older than 72 hours may be missing. More messages can be lost in the same way until this session takes its next one " +
	"or starts again after a stop. Look in Dispatch, in GitHub or with the sender for what you wait for."

// MailConfig is what Mail needs of the program.
type MailConfig struct {
	Session string
	// Names is the file in which the names of the messages stay, or empty.
	Names string
	// Put takes a message for the conversation, and calls settled once it has it for good, or with the
	// reason why it never goes in.
	Put func(m Message, settled func(refused string))
	// Refused tells the agent that sent a message why it never goes in. It answers false when the
	// program ends before that.
	Refused func(e listenerwire.Envelope, reason string) bool
	// Reported tells Dispatch that a person's message is in the conversation, or why it never goes in. It
	// answers false when the program ends before that.
	Reported func(message string, attempt int, refused string) bool
	// Run answers a side question or runs a person's command, and tells Dispatch the result. It answers
	// false when the program ends before that.
	Run func(Errand) bool
	// Reply answers a frame of the listener with one of the bus.RelayReply words.
	Reply func(subject, word string)
	// Stored reads a message from Dispatch, and answers nil where Dispatch has none for this agent.
	// An error is no answer, and the message waits.
	Stored func(ctx context.Context, id string) (*StoredMessage, error)
	// Unfollowed ends subscriptions that a person took from the agent.
	Unfollowed func(topics []string)
	AskAgain   time.Duration
	Log        *slog.Logger
}

// Mail takes the messages that Envoy's listener sends to the agent's session, and confirms each one
// only when the conversation has it. It keeps nothing on disk: the session's consumer in Envoy holds
// every message that is not confirmed.
type Mail struct {
	cfg     MailConfig
	wake    chan struct{}
	telling sync.WaitGroup

	mu        sync.Mutex
	finished  bool
	epoch     string
	stream    string
	written   *uint64
	open      map[string]*delivery
	names     *names
	persons   []*delivery
	gaps      map[string]bool
	follows   []string
	confirmed []listenerwire.GapKey
	sentGap   *listenerwire.GapKey
	// recent holds the newest messages first, for the agent's inbox.
	recent []*Received
}

// Received is a message as the agent's inbox shows it.
type Received struct {
	ID    string `json:"id"`
	At    string `json:"at"`
	From  string `json:"from"`
	Topic string `json:"topic"`
	Text  string `json:"text"`
	// State is "waiting", or "saved" once the conversation has it.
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
	m.mu.Lock()
	defer m.mu.Unlock()
	if refused != "" && refused != "taken_back" {
		m.forget(id)
	}
	for _, each := range m.recent {
		if each.ID == id {
			each.State = "saved"
		}
	}
}

// delivery is one message of the listener that is not confirmed. A repeat adds its reply subject.
type delivery struct {
	key      string
	stream   string
	seq      uint64
	topic    string
	replies  []string
	envelope listenerwire.Envelope
	event    dispatchEvent
	// attempt is Dispatch's attempt to send this person's message, or 0.
	attempt int
}

func NewMail(cfg MailConfig) *Mail {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.AskAgain == 0 {
		cfg.AskAgain = time.Second
	}
	m := &Mail{cfg: cfg, wake: make(chan struct{}, 1), open: map[string]*delivery{}, gaps: map[string]bool{}, names: openNames(cfg.Names, cfg.Log)}
	m.Reconnected()
	return m
}

// Run asks Dispatch about persons' messages and tells the listener what is held, until ctx ends.
func (m *Mail) Run(ctx context.Context) {
	var asking sync.WaitGroup
	asking.Go(func() { m.askDispatch(ctx) })
	defer asking.Wait()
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
	e := d.envelope
	if e.Source == sourceDispatch {
		d.event = readDispatchEvent(e.Payload)
		if d.event.notFor(m.cfg.Session, d.topic) {
			m.close(d)
			return
		}
		if d.event.Type == "subscription.removed" {
			m.cfg.Unfollowed(d.event.Payload.Topics)
		}
		if d.event.personsMessage() {
			d.attempt = d.event.Delivery.Attempt
			m.persons = append(m.persons, d)
			select {
			case m.wake <- struct{}{}:
			default:
			}
			return
		}
		if d.event.sideQuestion() {
			m.run(d, d.event.errand())
			return
		}
	}
	message := Message{ID: m.names.id(e, firstOf(e.EventID, d.key)), Blocks: textBlocks(cardText(e, d.topic, "")), Quiet: d.event.Type == "subscription.removed"}
	switch {
	case strings.HasPrefix(e.SourceSession, contracts.LegionDaemonSessionPrefix):
		message.Writer = legionacp.ActorLegion
	case e.SourceSession != "":
		message.Writer = "agent:" + e.SourceSession
	}
	m.put(d, message)
}

// put hands a message over. The caller holds m.mu.
func (m *Mail) put(d *delivery, message Message) {
	m.received(d, message)
	m.cfg.Put(message, func(refused string) {
		m.settled(message.ID, refused)
		m.mu.Lock()
		defer m.mu.Unlock()
		// A message that a person took back was in the conversation.
		switch e := d.envelope; {
		case d.attempt > 0:
			m.tell(d, func() bool { return m.cfg.Reported(d.event.Payload.ID, d.attempt, refused) })
		case refused != "" && refused != "taken_back" && fromAgent(e):
			m.tell(d, func() bool { return m.cfg.Refused(e, refused) })
		default:
			m.close(d)
		}
	})
}

// run hands over what does not go into the conversation. The caller holds m.mu.
func (m *Mail) run(d *delivery, errand Errand) {
	m.tell(d, func() bool { return m.cfg.Run(errand) })
}

// tell confirms a message once somebody has heard of it. The caller holds m.mu.
func (m *Mail) tell(d *delivery, told func() bool) {
	if m.finished {
		return
	}
	m.telling.Go(func() {
		if told() {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.close(d)
		}
	})
}

// Finish waits for all that is being told, and begins nothing more.
func (m *Mail) Finish() {
	m.mu.Lock()
	m.finished = true
	m.mu.Unlock()
	m.telling.Wait()
}

// close confirms a message to the listener. The caller holds m.mu.
func (m *Mail) close(d *delivery) {
	if m.open[d.key] != d {
		return
	}
	delete(m.open, d.key)
	if d.stream == m.stream && (m.written == nil || *m.written < d.seq) {
		m.written = new(d.seq)
	}
	for _, reply := range d.replies {
		m.reply(reply, bus.RelayReplyDone)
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
		for _, reply := range d.replies {
			m.reply(reply, bus.RelayReplyProgress)
		}
	}
}

// askDispatch puts persons' messages in, one after the other, when Dispatch has said who wrote them.
func (m *Mail) askDispatch(ctx context.Context) {
	wait := m.cfg.AskAgain
	for {
		m.mu.Lock()
		var d *delivery
		if len(m.persons) > 0 {
			d = m.persons[0]
		}
		m.mu.Unlock()
		if d == nil {
			select {
			case <-ctx.Done():
				return
			case <-m.wake:
			}
			continue
		}
		stored, err := m.cfg.Stored(ctx, d.event.Payload.ID)
		if err != nil {
			m.cfg.Log.Warn("Dispatch does not say who wrote a message; it waits", "message", d.event.Payload.ID, "error", err, "again_after", wait)
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait = min(2*wait, longestAsk)
			continue
		}
		wait = m.cfg.AskAgain
		m.mu.Lock()
		m.persons = m.persons[1:]
		m.person(d, stored)
		m.mu.Unlock()
	}
}

func (m *Mail) person(d *delivery, stored *StoredMessage) {
	message := Message{ID: firstOf(stored.version(), d.event.Payload.ID)}
	errand := d.event.errand()
	byPerson := stored.byPersonFor(m.cfg.Session)
	if stored != nil {
		errand.Text = stored.Body
	}
	if byPerson {
		errand.Writer = "person:" + stored.Author.ID
	}
	switch {
	case stored.gone():
		m.close(d)
		return
	case d.event.sideQuestion():
		m.run(d, errand)
		return
	case byPerson && commandOf(stored.Body) != "":
		errand.Command, errand.ID = commandOf(stored.Body), message.ID
		m.run(d, errand)
		return
	case byPerson:
		message.Writer, message.Blocks = "person:"+stored.Author.ID, append(textBlocks(stored.Body), stored.Pictures...)
	default:
		message.Blocks = textBlocks(cardText(d.envelope, d.topic, notConfirmed))
	}
	m.put(d, message)
}

// tellGap says once in the conversation that messages were lost, and starts no turn for it. The
// listener names a gap in each answer until it hears that the conversation has it.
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

// Registered takes the listener's answer to the registration that Registration described.
func (m *Mail) Registered(answer *listenerwire.DeliveryAnswer, topics []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.follows = slices.DeleteFunc(slices.Clone(topics), func(topic string) bool { return strings.HasPrefix(topic, "notifications.agent.") })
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
