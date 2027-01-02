package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/records"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// Config is what an Engine needs of the session. Inbound carries the frames and the replies to them,
// Sink shows each message, and Store keeps the records that make a shown message a repeat after a
// restart. Pictures, Unfollowed and Now are optional.
type Config struct {
	Session    string
	JournalID  string
	Inbound    abi.Inbound
	Sink       abi.Sink
	Store      abi.Store
	Pictures   PictureFetcher
	Unfollowed func(topics []string)
	EveryEvent bool
	Now        func() time.Time
	Log        *slog.Logger
}

// Engine takes the frames of one session's deliver subject in order, gives each message to the Sink
// once, and confirms a frame only when the Sink has shown its message and the Store holds it. One
// delivery worker calls the Sink, in the order in which the engine took the messages, so a slow Sink
// never holds the replies to later frames.
type Engine struct {
	cfg    Config
	ledger *ledger
	names  *names

	store sync.Mutex

	mu         sync.Mutex
	ctx        context.Context
	loaded     bool
	held       []heldFrame
	heldGaps   []heldGap
	epoch      string
	stream     string
	written    *uint64
	open       map[string]*frame
	flights    map[string]*frame
	person     chan struct{}
	gaps       map[string]bool
	shown      map[string]bool
	follows    []string
	confirmed  []listenerwire.GapKey
	sentGap    *listenerwire.GapKey
	recent     []*abi.Message
	unsaved    []*frame
	queue      []func()
	delivering bool
}

type heldFrame struct {
	frame *frame
	gap   *listenerwire.GapKey
	data  []byte
}

type heldGap struct {
	gap   listenerwire.GapKey
	named bool
}

type frame struct {
	key      string
	stream   string
	seq      uint64
	topic    string
	replies  []string
	envelope listenerwire.Envelope
	event    dispatchEvent
	id       identity
	message  abi.Message
	pictures []Picture
	lead     bool
	done     bool
	appended bool
	follow   []*frame
}

// New checks cfg and makes an Engine. Run loads its records and takes its frames.
func New(cfg Config) (*Engine, error) {
	if cfg.Session == "" || cfg.Inbound == nil || cfg.Sink == nil || cfg.Store == nil {
		return nil, errors.New("delivery needs a session, an inbound, a sink and a store")
	}
	if cfg.JournalID == "" {
		cfg.JournalID = strconv.FormatUint(rand.Uint64(), 36)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	e := &Engine{
		cfg: cfg, ledger: newLedger(LedgerKept, LedgerLimit), ctx: context.Background(),
		open: map[string]*frame{}, flights: map[string]*frame{}, person: make(chan struct{}),
		gaps: map[string]bool{}, shown: map[string]bool{},
	}
	e.names = newNames(e.keepNames)
	close(e.person)
	e.Reconnected()
	return e, nil
}

// Run loads the session's records, then takes frames and tells the listener every HoldEvery which
// frames are still open, until ctx ends or the frames end.
func (e *Engine) Run(ctx context.Context) error {
	e.mu.Lock()
	e.ctx = ctx
	e.mu.Unlock()
	e.load(ctx)
	hold := time.NewTicker(HoldEvery)
	defer hold.Stop()
	frames := e.cfg.Inbound.Frames()
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case f, ok := <-frames:
			if !ok {
				return nil
			}
			e.Receive(f)
		case <-hold.C:
			e.holding(ctx)
		}
	}
}

// Receive takes one frame of the session's deliver subject, in the order of the frames.
func (e *Engine) Receive(f abi.Frame) {
	if header(f.Header, HeaderProbe) == "1" {
		e.reply(f.Reply, ReplyDone)
		return
	}
	d, gap, err := readFrame(f)
	if err != nil {
		e.cfg.Log.Error("a frame of the listener cannot be read, and is dropped", "error", err)
		e.reply(f.Reply, ReplyDone)
		return
	}
	e.mu.Lock()
	e.reply(f.Reply, ReplyReceived)
	if !e.loaded {
		e.held = append(e.held, heldFrame{frame: d, gap: gap, data: f.Data})
		e.mu.Unlock()
		return
	}
	work := e.receive(d, gap, f.Data)
	e.mu.Unlock()
	run(work)
}

func (e *Engine) receive(d *frame, gap *listenerwire.GapKey, data []byte) []func() {
	if gap != nil {
		e.tellGap(*gap, gap.StreamID != d.stream || gap.Sequence != d.seq)
	}
	if d.stream != e.stream {
		e.stream, e.written = d.stream, nil
	}
	if first := e.open[d.key]; first != nil {
		first.replies = append(first.replies, d.replies...)
		return nil
	}
	e.open[d.key] = d
	return e.take(d, data)
}

func readFrame(f abi.Frame) (*frame, *listenerwire.GapKey, error) {
	d := &frame{topic: header(f.Header, HeaderSubject), stream: header(f.Header, HeaderStreamID), replies: []string{f.Reply}}
	var err error
	if d.seq, err = strconv.ParseUint(header(f.Header, HeaderStreamSeq), 10, 64); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", HeaderStreamSeq, err)
	}
	if d.topic == "" || d.stream == "" {
		return nil, nil, errors.New("it names no topic or no stream")
	}
	d.key = fmt.Sprint(d.stream, ":", d.seq)
	if header(f.Header, HeaderGap) != "true" {
		return d, nil, nil
	}
	gap := listenerwire.GapKey{StreamID: header(f.Header, HeaderGapStreamID)}
	if gap.Sequence, err = strconv.ParseUint(header(f.Header, HeaderGapStreamSeq), 10, 64); err != nil || gap.StreamID == "" {
		gap = listenerwire.GapKey{StreamID: d.stream, Sequence: d.seq}
	}
	return d, &gap, nil
}

func header(h map[string][]string, name string) string {
	if values := h[name]; len(values) > 0 {
		return values[0]
	}
	for key, values := range h {
		if strings.EqualFold(key, name) && len(values) > 0 {
			return values[0]
		}
	}
	return ""
}

func (e *Engine) take(d *frame, data []byte) []func() {
	if err := json.Unmarshal(data, &d.envelope); err != nil {
		e.put(d, abi.Message{ID: d.key, Text: fmt.Sprintf("Envoy sent a message that cannot be read (%v). It says:\n\n%s", err, data)}, "")
		return nil
	}
	env := d.envelope
	var work []func()
	if env.Source == sourceDispatch {
		d.event = readDispatchEvent(env.Payload)
		if !e.cfg.EveryEvent && d.event.notFor(e.cfg.Session, d.topic) {
			e.close(d)
			return nil
		}
		if d.event.Type == "subscription.removed" && d.event.Payload.SessionID == e.cfg.Session && e.cfg.Unfollowed != nil {
			topics := d.event.Payload.Topics
			work = append(work, func() { e.cfg.Unfollowed(topics) })
		}
		if d.event.personsMessage() {
			e.fromPerson(d)
			return work
		}
	}
	writer := ""
	switch {
	case strings.HasPrefix(env.SourceSession, contracts.LegionDaemonSessionPrefix):
		writer = ActorLegion
	case env.SourceSession != "":
		writer = "agent:" + env.SourceSession
	}
	message := abi.Message{ID: e.names.id(env, firstOf(env.EventID, d.key), e.cfg.Now()), Text: cardText(env, d.topic), Quiet: d.event.Type == "subscription.removed"}
	e.put(d, message, writer)
	return work
}

func (e *Engine) fromPerson(d *frame) {
	before, handed := e.person, make(chan struct{})
	e.person = handed
	ctx := e.ctx
	go func() {
		defer close(handed)
		message, writer := abi.Message{ID: d.event.version(), Text: cardText(d.envelope, d.topic)}, ""
		var pictures pictureResult
		if d.event.byPersonFor(e.cfg.Session, handedOver(d.envelope)) {
			writer = "person:" + d.event.Payload.Author.ID
			message.Text = d.event.text()
			pictures = loadPictures(ctx, e.cfg.Pictures, d.event.Payload.Body)
		}
		if _, shows := e.cfg.Sink.(PictureSink); !shows {
			for _, picture := range pictures.pictures {
				pictures.notes = append(pictures.notes, "(A picture is not shown, because this host shows text only: "+picture.Link.String()+")")
			}
			pictures.pictures = nil
		}
		if len(pictures.notes) > 0 {
			message.Text += "\n\n" + strings.Join(pictures.notes, "\n")
		}
		<-before
		e.mu.Lock()
		defer e.mu.Unlock()
		d.pictures = pictures.pictures
		e.put(d, message, writer)
	}()
}

func (e *Engine) put(d *frame, message abi.Message, writer string) {
	if e.open[d.key] != d {
		return
	}
	message.At = time.UnixMilli(d.envelope.IssuedAt).UTC().Format(time.RFC3339)
	message.From = firstOf(writer, d.envelope.Source)
	message.Topic = d.topic
	message.State = "waiting"
	message.Urgency, message.ExpectsReply, message.ReplyWith = d.envelope.Urgency, d.envelope.ExpectsReply, replyWith(d.envelope, d.event)
	d.message = message
	d.id = identityOf(d.envelope)
	if !d.id.empty() && e.ledger.has(d.id, e.cfg.Now()) {
		e.close(d)
		return
	}
	if lead := e.flightOf(d.id); lead != nil {
		lead.follow = append(lead.follow, d)
		return
	}
	e.lead(d, false)
}

func (e *Engine) lead(d *frame, inPlace bool) {
	d.lead = true
	for _, key := range flightKeys(d.id) {
		e.flights[key] = d
	}
	e.received(d.message)
	e.enqueue(func() { e.deliver(d) }, inPlace)
}

func (e *Engine) enqueue(work func(), first bool) {
	if first {
		e.queue = slices.Insert(e.queue, 0, work)
	} else {
		e.queue = append(e.queue, work)
	}
	if !e.delivering {
		e.delivering = true
		go e.drain()
	}
}

func (e *Engine) drain() {
	for {
		e.mu.Lock()
		if len(e.queue) == 0 {
			e.delivering = false
			e.mu.Unlock()
			return
		}
		next := e.queue[0]
		e.queue[0] = nil
		e.queue = e.queue[1:]
		e.mu.Unlock()
		next()
	}
}

func flightKeys(id identity) []string {
	var keys []string
	if id.EventID != "" {
		keys = append(keys, "event:"+id.EventID)
	}
	if id.DedupeKey != "" {
		keys = append(keys, "key:"+id.DedupeKey)
	}
	return keys
}

func (e *Engine) flightOf(id identity) *frame {
	for _, key := range flightKeys(id) {
		if lead := e.flights[key]; lead != nil {
			return lead
		}
	}
	return nil
}

func (e *Engine) land(d *frame) {
	for _, key := range flightKeys(d.id) {
		if e.flights[key] == d {
			delete(e.flights, key)
		}
	}
}

func (e *Engine) deliver(d *frame) {
	e.mu.Lock()
	ctx := e.ctx
	e.mu.Unlock()
	settled := func(evidence abi.Evidence) { e.settled(d, evidence) }
	var err error
	if shows, ok := e.cfg.Sink.(PictureSink); ok && len(d.pictures) > 0 {
		err = shows.DeliverPictures(ctx, d.message, d.pictures, settled)
	} else {
		err = e.cfg.Sink.Deliver(ctx, d.message, settled)
	}
	if err != nil {
		e.failed(d, err)
	}
}

func (e *Engine) failed(d *frame, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if d.done {
		return
	}
	e.cfg.Log.Warn("the host did not take a message; the listener sends it again", "message", d.message.ID, "error", err)
	d.done = true
	e.land(d)
	e.forget(d.message.ID)
	if e.open[d.key] == d {
		delete(e.open, d.key)
	}
	for _, reply := range d.replies {
		e.reply(reply, ReplyNak)
	}
	if len(d.follow) > 0 {
		next := d.follow[0]
		next.follow = append(next.follow, d.follow[1:]...)
		e.lead(next, true)
	}
}

func (e *Engine) settled(d *frame, evidence abi.Evidence) {
	e.mu.Lock()
	if d.done {
		e.mu.Unlock()
		return
	}
	switch evidence.Status {
	case abi.Waiting:
		e.mu.Unlock()
		return
	case abi.Applied, abi.AlreadyApplied:
	default:
		e.mu.Unlock()
		e.cfg.Log.Error("the host answered a message with unknown evidence", "message", d.message.ID, "status", evidence.Status)
		return
	}
	e.ledger.record(d.id, e.cfg.Now())
	e.saved(d.message.ID)
	if !slices.Contains(e.unsaved, d) {
		e.unsaved = append(e.unsaved, d)
	}
	ctx := e.ctx
	e.mu.Unlock()
	e.persist(ctx, d)
}

func (e *Engine) persist(ctx context.Context, d *frame) {
	e.store.Lock()
	err := e.write(ctx, d)
	e.store.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if err != nil {
		e.cfg.Log.Error("a shown message is not in the session's records yet; its frame stays open", "message", d.message.ID, "error", err)
		return
	}
	if d.done {
		return
	}
	d.done = true
	e.unsaved = slices.DeleteFunc(e.unsaved, func(each *frame) bool { return each == d })
	e.land(d)
	e.close(d)
	for _, follower := range d.follow {
		follower.done = true
		e.close(follower)
	}
}

func (e *Engine) write(ctx context.Context, d *frame) error {
	if d.id.empty() {
		return nil
	}
	if !d.appended {
		at := e.cfg.Now()
		if err := e.append(ctx, KindDelivered, entry{identity: d.id, At: at.UnixMilli()}, at); err != nil {
			return err
		}
		d.appended = true
	}
	return e.cfg.Store.FlushState(ctx)
}

func (e *Engine) append(ctx context.Context, kind string, payload any, at time.Time) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return e.cfg.Store.Append(ctx, abi.Record{
		Format: records.Format, Required: kind != KindNames, SessionID: e.cfg.Session, JournalID: e.cfg.JournalID,
		ID: strconv.FormatUint(rand.Uint64(), 36) + strconv.FormatUint(rand.Uint64(), 36), RecordedAt: at.UnixMilli(), Kind: kind, Payload: raw,
	})
}

func (e *Engine) keepNames(one named, at time.Time) {
	e.store.Lock()
	defer e.store.Unlock()
	if err := e.append(e.ctx, KindNames, one, at); err != nil {
		e.cfg.Log.Error("the names of a message are not in the records; after a restart a second copy of it can show", "message", one.ID, "error", err)
	}
}

func (e *Engine) close(d *frame) {
	if e.open[d.key] != d {
		return
	}
	delete(e.open, d.key)
	if d.stream == e.stream && (e.written == nil || *e.written < d.seq) {
		e.written = new(d.seq)
	}
	for _, reply := range d.replies {
		e.reply(reply, ReplyDone)
	}
}

func (e *Engine) reply(subject, word string) {
	if subject == "" {
		return
	}
	if err := e.cfg.Inbound.Publish(subject, []byte(word)); err != nil {
		e.cfg.Log.Warn("a reply to the listener was not sent", "word", word, "error", err)
	}
}

func (e *Engine) holding(ctx context.Context) {
	e.mu.Lock()
	for _, d := range e.open {
		for _, reply := range d.replies {
			e.reply(reply, ReplyProgress)
		}
	}
	for _, h := range e.held {
		for _, reply := range h.frame.replies {
			e.reply(reply, ReplyProgress)
		}
	}
	loaded, unsaved := e.loaded, slices.Clone(e.unsaved)
	e.mu.Unlock()
	if !loaded {
		e.load(ctx)
	}
	for _, d := range unsaved {
		e.persist(ctx, d)
	}
}

func (e *Engine) load(ctx context.Context) {
	e.store.Lock()
	all, err := e.cfg.Store.Load(ctx)
	e.store.Unlock()
	if errors.Is(err, records.ErrAbsent) || errors.Is(err, fs.ErrNotExist) {
		all, err = nil, nil
	}
	now := e.cfg.Now()
	var delivered []entry
	shown := map[string]bool{}
	dropped := map[string]bool{}
	for _, rec := range all {
		if err != nil {
			break
		}
		if rec.SessionID != e.cfg.Session {
			err = fmt.Errorf("the records hold record %q of session %q", rec.ID, rec.SessionID)
			break
		}
		keep := false
		switch rec.Kind {
		case KindDelivered:
			var one entry
			if err = json.Unmarshal(rec.Payload, &one); err == nil && !one.empty() {
				delivered = append(delivered, one)
				keep = time.Duration(now.UnixMilli()-one.At)*time.Millisecond < LedgerKept
			}
		case KindGap:
			var one struct {
				ID string `json:"id"`
			}
			if err = json.Unmarshal(rec.Payload, &one); err == nil && one.ID != "" {
				shown[one.ID] = true
				keep = true
			}
		case KindNames:
			var one named
			if json.Unmarshal(rec.Payload, &one) == nil {
				keep = e.names.restore(one, time.UnixMilli(rec.RecordedAt), now)
			}
		default:
			if rec.Required {
				err = fmt.Errorf("the records hold a required record of kind %q that this delivery does not know", rec.Kind)
			}
			keep = true
		}
		if !keep {
			dropped[rec.ID] = true
		}
	}
	if err != nil {
		e.cfg.Log.Error("the session's records cannot be read; frames wait until they can", "error", err)
		return
	}
	e.mu.Lock()
	e.ledger.restore(delivered, now)
	for id := range shown {
		e.shown[id] = true
	}
	e.loaded = true
	held, gaps := e.held, e.heldGaps
	e.held, e.heldGaps = nil, nil
	var work []func()
	for _, h := range gaps {
		e.tellGap(h.gap, h.named)
	}
	for _, h := range held {
		work = append(work, e.receive(h.frame, h.gap, h.data)...)
	}
	e.mu.Unlock()
	run(work)
	if compacter, ok := e.cfg.Store.(interface {
		Compact(context.Context, func(abi.Record) bool) error
	}); ok && len(dropped) >= compactAfter {
		e.store.Lock()
		if err := compacter.Compact(ctx, func(rec abi.Record) bool { return !dropped[rec.ID] }); err != nil {
			e.cfg.Log.Warn("the old records stay in the file", "error", err)
		}
		e.store.Unlock()
	}
}

const compactAfter = 1_000

func (e *Engine) tellGap(gap listenerwire.GapKey, named bool) {
	if !e.loaded {
		e.heldGaps = append(e.heldGaps, heldGap{gap: gap, named: named})
		return
	}
	id := fmt.Sprint("envoy-gap:", gap.StreamID, ":", gap.Sequence)
	if e.shown[id] {
		if named && !slices.Contains(e.confirmed, gap) {
			e.confirmed = append(e.confirmed, gap)
		}
		return
	}
	if e.gaps[id] {
		return
	}
	e.gaps[id] = true
	text := GapText
	if len(e.follows) > 0 {
		text += " This session follows: " + strings.Join(e.follows, ", ") + "."
	}
	message := abi.Message{ID: id, At: e.cfg.Now().UTC().Format(time.RFC3339), From: "envoy", Text: text, State: "waiting", Quiet: true}
	ctx := e.ctx
	e.enqueue(func() {
		err := e.cfg.Sink.Deliver(ctx, message, func(evidence abi.Evidence) {
			if evidence.Status != abi.Applied && evidence.Status != abi.AlreadyApplied {
				return
			}
			e.store.Lock()
			at := e.cfg.Now()
			err := e.append(ctx, KindGap, map[string]string{"id": id}, at)
			if err == nil {
				err = e.cfg.Store.FlushState(ctx)
			}
			e.store.Unlock()
			if err != nil {
				e.cfg.Log.Error("a shown gap notice is not in the records; after a restart it can show again", "error", err)
			}
			e.mu.Lock()
			defer e.mu.Unlock()
			e.shown[id] = true
			if named && !slices.Contains(e.confirmed, gap) {
				e.confirmed = append(e.confirmed, gap)
			}
		})
		if err != nil {
			e.mu.Lock()
			delete(e.gaps, id)
			e.mu.Unlock()
		}
	}, false)
}

// Reconnected makes the next registration ask the listener for every open message at once, and not
// only after its silence.
func (e *Engine) Reconnected() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.epoch = strconv.FormatUint(rand.Uint64(), 36)
}

// Registration is what the next registration of the session says of its messages. The resume point
// matters only where the session's consumer is gone.
func (e *Engine) Registration() *listenerwire.SubscribeDelivery {
	e.mu.Lock()
	defer e.mu.Unlock()
	asked := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: e.epoch, ConfirmsGap: true}
	at := e.written
	waiting := slices.Collect(maps.Values(e.open))
	for _, h := range e.held {
		waiting = append(waiting, h.frame)
	}
	for _, d := range waiting {
		if d.stream == e.stream && (at == nil || d.seq <= *at) {
			if d.seq == 0 {
				at = nil
				break
			}
			at = new(d.seq - 1)
		}
	}
	if at != nil {
		asked.Resume = &listenerwire.SubscribeResume{StreamID: e.stream, Seq: at}
	}
	e.sentGap = nil
	if len(e.confirmed) > 0 {
		e.sentGap = new(e.confirmed[0])
		asked.ConfirmedGap = e.sentGap
	}
	return asked
}

// Registered takes the listener's answer to the registration that Registration described.
func (e *Engine) Registered(answer abi.Answer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.follows = slices.DeleteFunc(slices.Clone(answer.Interest.Topics), func(topic string) bool { return strings.HasPrefix(topic, "notifications.agent.") })
	delivery := answer.Delivery
	if delivery == nil {
		return
	}
	if sent := e.sentGap; sent != nil && (delivery.GapKey == nil || *delivery.GapKey != *sent) {
		e.confirmed = slices.DeleteFunc(e.confirmed, func(gap listenerwire.GapKey) bool { return gap == *sent })
		delete(e.gaps, fmt.Sprint("envoy-gap:", sent.StreamID, ":", sent.Sequence))
	}
	e.sentGap = nil
	if delivery.StreamID != "" && delivery.StreamID != e.stream {
		e.stream, e.written = delivery.StreamID, nil
	}
	gap := delivery.Gap != nil && *delivery.Gap
	if start := delivery.ConsumerStart; start > 0 && (gap || e.written == nil || *e.written < start-1) {
		e.written = new(start - 1)
	}
	switch {
	case delivery.GapKey != nil:
		e.tellGap(*delivery.GapKey, true)
	case gap:
		e.tellGap(listenerwire.GapKey{StreamID: delivery.StreamID, Sequence: delivery.ConsumerStart}, false)
	}
}

// Recent is the inbox: the newest messages of this process, the newest first, at most limit and at
// most RecentMost. A message is waiting until its host proves it shown, and then saved.
func (e *Engine) Recent(limit int) []abi.Message {
	if limit <= 0 || limit > RecentMost {
		limit = RecentMost
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	out := []abi.Message{}
	for _, each := range e.recent[:min(limit, len(e.recent))] {
		out = append(out, *each)
	}
	return out
}

func (e *Engine) received(message abi.Message) {
	e.forget(message.ID)
	one := message
	e.recent = slices.Insert(e.recent, 0, &one)
	e.recent = e.recent[:min(RecentMost, len(e.recent))]
}

func (e *Engine) forget(id string) {
	e.recent = slices.DeleteFunc(e.recent, func(each *abi.Message) bool { return each.ID == id })
}

func (e *Engine) saved(id string) {
	for _, each := range e.recent {
		if each.ID == id {
			each.State = "saved"
		}
	}
}

func run(work []func()) {
	for _, each := range work {
		each()
	}
}

func firstOf(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
