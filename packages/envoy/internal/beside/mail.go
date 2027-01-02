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
// message why it never goes in, and answers false when the program ends before that. Reported tells Dispatch the
// same of a person's message, or that the conversation has it, and answers false when the program ends before that;
// without it, Dispatch hears neither. Reply answers a frame with one of the bus.RelayReply words. Run does what a
// sender asks beside the conversation, and answers false when the program ends before the sender has the result;
// without it, each message goes into the conversation. Shell reports whether the launcher runs a person's command.
// Names is the file in which the names of the messages stay, or empty.
type MailConfig struct {
	Session    string
	Names      string
	Put        func(m Message, settled func(refused string))
	Refused    func(e listenerwire.Envelope, reason string) bool
	Reported   func(errand Errand, refused string) bool
	Reply      func(subject, word string)
	Pictures   func(text string) []acp.ContentBlock
	Unfollowed func(topics []string)
	EveryEvent bool
	Run        func(Errand) bool
	Shell      func() bool
	Log        *slog.Logger
	handled    *handled
}

// Mail takes the messages that Envoy's listener sends to the agent's session, and confirms each one
// only when the conversation has it. It keeps nothing on disk: the session's consumer in Envoy holds
// every message that is not confirmed.
type Mail struct {
	cfg MailConfig

	mu        sync.Mutex
	epoch     string
	stream    string
	written   *uint64
	open      map[string]*delivery
	names     *names
	person    chan struct{}
	gaps      map[string]bool
	follows   []string
	confirmed []listenerwire.GapKey
	sentGap   *listenerwire.GapKey
	recent    []*Received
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

type delivery struct {
	key      string
	stream   string
	seq      uint64
	topic    string
	replies  []string
	envelope listenerwire.Envelope
	event    dispatchEvent
	role     string
	inherits bool
	done     func(error)
}

func NewMail(cfg MailConfig) *Mail {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	m := &Mail{cfg: cfg, person: make(chan struct{}), open: map[string]*delivery{}, gaps: map[string]bool{}, names: openNames(cfg.Names, cfg.Log)}
	m.names.durable = cfg.handled != nil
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
	if !m.wants(d) {
		m.close(d)
		return
	}
	id, _ := m.idOf(d)
	if m.cfg.handled != nil {
		if _, is := m.cfg.handled.answer(id); is {
			m.close(d)
			return
		}
	}
	m.unfollows(d)
	if errand, is := m.errandOf(d); is {
		m.run(d, id, errand)
		return
	}
	if d.event.personsMessage() {
		m.fromPerson(d)
		return
	}
	m.put(d, m.message(d, id))
}

func (m *Mail) wants(d *delivery) bool {
	if d.envelope.Source != sourceDispatch {
		return true
	}
	d.event = readDispatchEvent(d.envelope.Payload)
	return d.event.Type != "check_in.changed" && (m.cfg.EveryEvent || !d.event.notFor(m.cfg.Session, d.topic))
}

// errandOf is what the sender asks beside the conversation, if anything.
func (m *Mail) errandOf(d *delivery) (Errand, bool) {
	if m.cfg.Run == nil {
		return Errand{}, false
	}
	if d.event.sideQuestion() {
		return d.event.errand(), true
	}
	command := commandOf(d.event.Payload.Body)
	if command == "" || !m.byPerson(d) || d.event.cut() || !m.cfg.Shell() {
		return Errand{}, false
	}
	errand := d.event.errand()
	errand.Command, errand.ID, errand.Writer = command, d.event.version(), "person:"+d.event.Payload.Author.ID
	return errand, true
}

func (m *Mail) byPerson(d *delivery) bool {
	return d.event.personsMessage() && d.event.byPersonFor(m.cfg.Session, d.inherits || handedOver(d.envelope))
}

func (m *Mail) run(d *delivery, id string, errand Errand) {
	go func() {
		if m.cfg.Run(errand) {
			m.finish(d, id)
		}
	}()
}

func (m *Mail) unfollows(d *delivery) {
	if d.event.Type == "subscription.removed" && d.event.Payload.SessionID == m.cfg.Session {
		m.cfg.Unfollowed(d.event.Payload.Topics)
	}
}

func (m *Mail) idOf(d *delivery) (string, error) {
	if d.event.personsMessage() {
		return d.event.version(), nil
	}
	return m.names.id(d.envelope, firstOf(d.envelope.EventID, d.key))
}

func (m *Mail) message(d *delivery, id string) Message {
	e := d.envelope
	message := Message{ID: id, Blocks: textBlocks(cardText(e, d.topic)), Quiet: d.event.Type == "subscription.removed"}
	switch {
	case d.event.personsMessage():
		if m.byPerson(d) {
			message.Writer = "person:" + d.event.Payload.Author.ID
			message.Blocks = append(textBlocks(d.event.text()), m.cfg.Pictures(d.event.Payload.Body)...)
		}
	case strings.HasPrefix(e.SourceSession, contracts.LegionDaemonSessionPrefix):
		message.Writer = legionacp.ActorLegion
	case e.SourceSession != "":
		message.Writer = "agent:" + e.SourceSession
	}
	return message
}

func (m *Mail) put(d *delivery, message Message) {
	message.Key, message.Role = d.envelope.DedupeKey, firstOf(d.role, roleOf(d.envelope))
	m.received(d, message)
	m.cfg.Put(message, func(refused string) {
		m.settled(message.ID, refused)
		failed := refused != "" && refused != "taken_back"
		var tell func() bool
		switch e := d.envelope; {
		case m.cfg.Reported != nil && (failed && d.event.personsMessage() || m.byPerson(d)):
			errand := d.event.errand()
			tell = func() bool { return m.cfg.Reported(errand, refused) }
		case failed && fromAgent(e):
			tell = func() bool { return m.cfg.Refused(e, refused) }
		case failed:
			m.cfg.Log.Warn("a message is given up, and its sender is no agent that could be told", "message", message.ID, "topic", d.topic, "reason", refused)
		}
		switch {
		case tell != nil:
			go func() {
				if tell() {
					m.finish(d, message.ID)
				}
			}()
		case m.cfg.handled != nil:
			go m.finish(d, message.ID)
		default:
			m.finish(d, message.ID)
		}
	})
}

func (m *Mail) finish(d *delivery, id string) {
	var err error
	if m.cfg.handled != nil {
		if err = m.cfg.handled.add(id, false); err != nil {
			m.cfg.Log.Error("that the conversation has a message is not on the disk", "message", id, "error", err)
		}
	}
	if d.done != nil {
		d.done(err)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.close(d)
}

func (m *Mail) withdrawn(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.forget(id)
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

func (m *Mail) fromPerson(d *delivery) {
	before, handed := m.person, make(chan struct{})
	m.person = handed
	go func() {
		defer close(handed)
		message := m.message(d, d.event.version())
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
