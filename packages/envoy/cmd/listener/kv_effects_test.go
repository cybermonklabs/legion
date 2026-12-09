package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// These are limits of the original stream-position oracle, not exclusions from its assertions.
const kvEffectLimits = "does not measure transient consumer create/delete or a pure purge without sequence movement; an exact canonical marker from an incorrect handler is indistinguishable from watcher protocol traffic (application KeyValue calls refuse the reserved key); a server-originated write without a witnessed publication fails unknown"

type kvEffectPublication struct {
	Subject, Reply, Stream, Operation, ExpectedStream string
	Empty, MarkerHeaders                              bool
}

type kvEffectReply struct {
	Kind     string // unique, duplicate, refused, or other; only unique supplies sequence credit.
	Stream   string
	Sequence uint64
}

// classifyKVEffectReply accepts the pinned server's publish-ack shape, not a general JetStream
// API response. In particular an explicit refusal may include stream and seq:0; it stores nothing.
// Only an exact-reply join with a witnessed KV publication can turn this metadata into credit.
func classifyKVEffectReply(msg *natsgo.Msg) kvEffectReply {
	other := kvEffectReply{Kind: "other"}
	if len(msg.Header) != 0 || len(msg.Data) > 4096 {
		return other
	}
	var ack struct {
		Stream    string          `json:"stream"`
		Sequence  uint64          `json:"seq"`
		Domain    string          `json:"domain,omitempty"`
		Duplicate bool            `json:"duplicate,omitempty"`
		Error     json.RawMessage `json:"error,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(msg.Data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&ack); err != nil {
		return other
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return other
	}
	if len(ack.Error) != 0 && string(ack.Error) != "null" {
		var refusal struct {
			Code int `json:"code"`
		}
		if json.Unmarshal(ack.Error, &refusal) == nil && refusal.Code != 0 {
			return kvEffectReply{Kind: "refused"}
		}
		return other
	}
	if ack.Stream == "" || ack.Sequence == 0 {
		return other
	}
	kind := "unique"
	if ack.Duplicate {
		kind = "duplicate"
	}
	return kvEffectReply{Kind: kind, Stream: ack.Stream, Sequence: ack.Sequence}
}

type kvEffectPublisher struct {
	name       string
	conn       *natsgo.Conn
	prefix     string
	reconnects uint64
	current    func() *natsgo.Conn
	episode    <-chan struct{}
}

// kvEffectObserver retains publication identity and minimal reply metadata, including overwritten
// and purged records. It never retains arbitrary inbox payloads. Its callbacks only record and
// signal under mu; they do not wait for a publisher, acknowledgement, or watcher callback.
//
// Make the observer and add every publisher before opening any registry/CI store. A new publisher
// must be added before it writes. A reconnect control needs a new observer in the valid episode,
// with its genuine reconnect read held until that episode's window begins.
type kvEffectObserver struct {
	conn       *natsgo.Conn
	js         jetstream.JetStream
	subs       []*natsgo.Subscription
	publishers []kvEffectPublisher
	writable   map[string]bool

	mu           sync.Mutex
	publications []kvEffectPublication
	replies      map[string]kvEffectReply
	changed      chan struct{}
	loss         []string
}

func newKVEffectObserver(t *testing.T, uri string, writableBuckets ...string) *kvEffectObserver {
	t.Helper()
	o := &kvEffectObserver{
		conn: testnats.Connect(t, uri), writable: make(map[string]bool),
		replies: make(map[string]kvEffectReply), changed: make(chan struct{}),
	}
	t.Cleanup(o.conn.Close)
	for _, bucket := range writableBuckets {
		o.writable["KV_"+bucket] = true
	}
	o.conn.SetErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		o.lose("observer async error: " + err.Error())
	})
	o.conn.SetDisconnectErrHandler(func(_ *natsgo.Conn, err error) { o.lose(fmt.Sprintf("observer disconnected: %v", err)) })
	o.conn.SetReconnectHandler(func(_ *natsgo.Conn) { o.lose("observer reconnected") })
	o.conn.SetClosedHandler(func(_ *natsgo.Conn) { o.lose("observer closed") })
	var err error
	o.js, err = jetstream.New(o.conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the KV effect observer's JetStream: %v", err)
	}
	o.subscribe(t, "$KV.>", o.recordPublication)
	if err := o.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the KV publication subscription: %v", err)
	}
	return o
}

func (o *kvEffectObserver) subscribe(t *testing.T, subject string, callback natsgo.MsgHandler) {
	t.Helper()
	sub, err := o.conn.Subscribe(subject, callback)
	if err != nil {
		t.Fatalf("observe %s: %v", subject, err)
	}
	// Large accepted request frames can produce large KV values/API responses. These explicit
	// limits allow a burst while callbacks record only metadata; any overflow invalidates the rig.
	if err := sub.SetPendingLimits(65536, 256<<20); err != nil {
		t.Fatalf("set pending limits of %s: %v", subject, err)
	}
	o.subs = append(o.subs, sub)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
}

// addPublisher fences the actual bus client, including replacement of its underlying connection.
// It changes no publisher connection option or callback.
func (o *kvEffectObserver) addPublisher(t *testing.T, name string, client *bus.Client) {
	t.Helper()
	episode := client.ConnectionChanged()
	o.addConnection(t, name, client.Connection())
	p := &o.publishers[len(o.publishers)-1]
	p.current, p.episode = client.Connection, episode
}

// addConnection is addPublisher for a native connection with no bus wrapper (the O0 watcher).
func (o *kvEffectObserver) addConnection(t *testing.T, name string, conn *natsgo.Conn) {
	t.Helper()
	prefix := jetStreamInboxPrefix(t, conn)
	for _, publisher := range o.publishers {
		if publisher.conn == conn {
			t.Fatalf("publisher %s is already fenced as %s", name, publisher.name)
		}
	}
	o.publishers = append(o.publishers, kvEffectPublisher{
		name: name, conn: conn, prefix: prefix, reconnects: conn.Stats().Reconnects,
	})
	// nats.go's initNewResp uses exactly one token below this private prefix. Its ordered KV
	// watchers use a different Conn.NewInbox delivery subject, also after an ordered reset.
	subject := prefix + "*"
	o.subscribe(t, subject, o.recordReply)
	if err := o.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush %s's reply-prefix subscription: %v", name, err)
	}
}

func (o *kvEffectObserver) signalLocked() {
	close(o.changed)
	o.changed = make(chan struct{})
}

func (o *kvEffectObserver) lose(reason string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.loss) == 0 {
		o.loss = append(o.loss, reason)
	}
	o.signalLocked()
}

func (o *kvEffectObserver) recordPublication(msg *natsgo.Msg) {
	bucket, key, found := strings.Cut(strings.TrimPrefix(msg.Subject, "$KV."), ".")
	if !found || bucket == "" || key == "" {
		o.lose("unrecognized KV publication subject: " + msg.Subject)
		return
	}
	publication := kvEffectPublication{
		Subject: msg.Subject, Reply: msg.Reply, Stream: "KV_" + bucket,
		Operation: msg.Header.Get("KV-Operation"), ExpectedStream: msg.Header.Get(natsgo.ExpectedStreamHdr),
		Empty:         len(msg.Data) == 0,
		MarkerHeaders: len(msg.Header.Values("KV-Operation")) == 1 && len(msg.Header.Values(natsgo.ExpectedStreamHdr)) == 1,
	}
	o.mu.Lock()
	o.publications = append(o.publications, publication)
	o.signalLocked()
	o.mu.Unlock()
}

func (o *kvEffectObserver) recordReply(msg *natsgo.Msg) {
	reply := classifyKVEffectReply(msg)
	o.mu.Lock()
	o.replies[msg.Subject] = reply
	o.signalLocked()
	o.mu.Unlock()
}

func (o *kvEffectObserver) supportedReply(reply string) bool {
	for _, publisher := range o.publishers {
		if token, found := strings.CutPrefix(reply, publisher.prefix); found && token != "" && !strings.Contains(token, ".") {
			return true
		}
	}
	return false
}

func (o *kvEffectObserver) validity() []string {
	o.mu.Lock()
	unknown := slices.Clone(o.loss)
	o.mu.Unlock()
	if !o.conn.IsConnected() || o.conn.Stats().Reconnects != 0 || o.conn.LastError() != nil {
		unknown = append(unknown, fmt.Sprintf("observer connection is not a valid uninterrupted episode: %s, last error %v", o.conn.Status(), o.conn.LastError()))
	}
	for _, sub := range o.subs {
		dropped, err := sub.Dropped()
		if !sub.IsValid() || err != nil || dropped != 0 {
			unknown = append(unknown, fmt.Sprintf("observer subscription %s: valid=%t dropped=%d error=%v", sub.Subject, sub.IsValid(), dropped, err))
		}
	}
	for _, publisher := range o.publishers {
		changed := false
		select {
		case <-publisher.episode:
			changed = true
		default:
		}
		if changed || publisher.current != nil && publisher.current() != publisher.conn ||
			!publisher.conn.IsConnected() || publisher.conn.Stats().Reconnects != publisher.reconnects || publisher.conn.LastError() != nil {
			unknown = append(unknown, "publisher "+publisher.name+" changed or lost its connection episode")
		}
	}
	return unknown
}

func (o *kvEffectObserver) flushPublishers(ctx context.Context) error {
	for _, publisher := range o.publishers {
		if err := publisher.conn.FlushWithContext(ctx); err != nil {
			return fmt.Errorf("flush publisher %s: %w", publisher.name, err)
		}
	}
	return nil
}

// mark combines the observer's server-facing flush with its local callback-completion barrier.
// It does not wait on deliberately held watcher callbacks on any publisher connection.
func (o *kvEffectObserver) mark(ctx context.Context) (int, error) {
	if err := o.conn.FlushWithContext(ctx); err != nil {
		return 0, fmt.Errorf("flush observer: %w", err)
	}
	marked := make(chan int, 1)
	if err := o.conn.Barrier(func() {
		o.mu.Lock()
		marked <- len(o.publications)
		o.mu.Unlock()
	}); err != nil {
		return 0, fmt.Errorf("observer callback barrier: %w", err)
	}
	select {
	case mark := <-marked:
		return mark, nil
	case <-ctx.Done():
		return 0, fmt.Errorf("wait for observer callback barrier: %w", ctx.Err())
	}
}

func (o *kvEffectObserver) resolve(ctx context.Context, begin, end int) error {
	for {
		if unknown := o.validity(); len(unknown) != 0 {
			return fmt.Errorf("invalid observation while resolving replies: %v", unknown)
		}
		o.mu.Lock()
		pending := ""
		for _, publication := range o.publications[begin:end] {
			if publication.Reply != "" && o.supportedReply(publication.Reply) {
				if _, found := o.replies[publication.Reply]; !found {
					pending = publication.Subject + " on " + publication.Reply
					break
				}
			}
		}
		changed := o.changed
		o.mu.Unlock()
		if pending == "" {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return fmt.Errorf("missing terminal reply for %s: %w", pending, ctx.Err())
		}
	}
}

// snapshot preserves the original oracle: the exact stream-name set, every LastSeq, and the
// notification consumer count. The lister's error is checked, so a partial listing is not empty.
func (o *kvEffectObserver) snapshot(ctx context.Context) (map[string]uint64, error) {
	state := make(map[string]uint64)
	lister := o.js.ListStreams(ctx)
	for info := range lister.Info() {
		state[info.Config.Name] = info.State.LastSeq
		if info.Config.Name == bus.Stream {
			state[bus.Stream+" consumers"] = uint64(info.State.Consumers)
		}
	}
	if err := lister.Err(); err != nil {
		return nil, fmt.Errorf("list the observed account's streams: %w", err)
	}
	if len(state) == 0 {
		return nil, errors.New("the observed account holds no stream")
	}
	return state, nil
}

type kvEffectWrite struct {
	Subject, Operation string
	Sequence           uint64
}

// kvEffects is one fully fenced window. Before/After are the original raw snapshots. Writes
// contains only unique committed non-marker KV publications in (Before,After]; Markers contains
// only unique acknowledged canonical markers in that interval. NoReply is application traffic
// witnessed between the callback marks, even if a later full-subject purge erased its bytes.
// Unknown must fail every behavioral assertion; it never means the window was empty.
type kvEffects struct {
	Before, After map[string]uint64
	Writes        map[string][]kvEffectWrite
	Markers       map[string][]uint64
	NoReply       []string
	Unknown       []string
}

// window begins after the caller's setup writes, not at rig construction. Its ordering matters:
// publisher flushes; observer flush/barrier/start mark; resolve pre-start replies; raw before;
// action; raw after L; publisher flushes; observer flush/barrier/end mark; resolve finite window
// replies; classify every committed sequence through L. Pre-start evidence is never discarded.
func (o *kvEffectObserver) window(t *testing.T, action func()) (result kvEffects) {
	t.Helper()
	defer func() { result.log(t) }()
	ctx := testnats.Context(t)
	fail := func(err error) kvEffects {
		result.Unknown = append(result.Unknown, err.Error())
		return result
	}
	result.Unknown = o.validity()
	if len(result.Unknown) != 0 {
		return result
	}
	if err := o.flushPublishers(ctx); err != nil {
		return fail(err)
	}
	start, err := o.mark(ctx)
	if err != nil {
		return fail(err)
	}
	if err := o.resolve(ctx, 0, start); err != nil {
		return fail(err)
	}
	if result.Before, err = o.snapshot(ctx); err != nil {
		return fail(err)
	}
	action()
	if result.After, err = o.snapshot(ctx); err != nil {
		return fail(err)
	}
	if err := o.flushPublishers(ctx); err != nil {
		return fail(err)
	}
	end, err := o.mark(ctx)
	if err != nil {
		return fail(err)
	}
	if !slices.Equal(slices.Sorted(maps.Keys(result.Before)), slices.Sorted(maps.Keys(result.After))) {
		return fail(fmt.Errorf("stream-name set changed: before=%v after=%v", slices.Sorted(maps.Keys(result.Before)), slices.Sorted(maps.Keys(result.After))))
	}
	// A removed stream cannot answer a stored acknowledgement. Report its exact set change above
	// instead of waiting for an impossible reply.
	if err := o.resolve(ctx, start, end); err != nil {
		return fail(err)
	}
	o.mu.Lock()
	o.account(&result, start, end)
	o.mu.Unlock()
	result.Unknown = append(result.Unknown, o.validity()...)
	return result
}

// account holds mu. The maps join exact reply subjects in either callback arrival order; no
// stored-message reread is used, so History 1 and full-subject purge cannot erase the evidence.
func (o *kvEffectObserver) account(result *kvEffects, start, end int) {
	result.Writes, result.Markers = make(map[string][]kvEffectWrite), make(map[string][]uint64)
	type position struct {
		stream string
		seq    uint64
	}
	committed := make(map[position]kvEffectPublication)
	for i, publication := range o.publications[:end] {
		if publication.Reply == "" {
			if i >= start {
				result.NoReply = append(result.NoReply, publication.Subject)
			}
			continue
		}
		if !o.supportedReply(publication.Reply) {
			if i >= start {
				result.Unknown = append(result.Unknown, "unfenced publisher or unsupported reply namespace: "+publication.Reply)
			}
			continue
		}
		reply, found := o.replies[publication.Reply]
		if !found || reply.Kind == "other" {
			result.Unknown = append(result.Unknown, "missing, malformed or unrelated terminal response for "+publication.Subject+" on "+publication.Reply)
			continue
		}
		if reply.Kind != "unique" {
			continue
		}
		if reply.Stream != publication.Stream {
			result.Unknown = append(result.Unknown, "acknowledgement names the wrong stream for "+publication.Subject)
			continue
		}
		if reply.Sequence <= result.Before[reply.Stream] || reply.Sequence > result.After[reply.Stream] {
			continue
		}
		key := position{reply.Stream, reply.Sequence}
		if previous, exists := committed[key]; exists {
			// A second acknowledgement of one position is not another committed write.
			// Reply identity matters to the join above, not to sequence deduplication.
			previous.Reply = publication.Reply
			if previous != publication {
				result.Unknown = append(result.Unknown, fmt.Sprintf("conflicting publications for %s sequence %d", key.stream, key.seq))
			}
			continue
		}
		committed[key] = publication
	}
	for _, stream := range slices.Sorted(maps.Keys(result.Before)) {
		if !strings.HasPrefix(stream, "KV_") {
			continue
		}
		before, last := result.Before[stream], result.After[stream]
		if last < before {
			result.Unknown = append(result.Unknown, "KV sequence moved backwards: "+stream)
			continue
		}
		for seq := before; seq < last; {
			seq++
			publication, found := committed[position{stream, seq}]
			if !found {
				result.Unknown = append(result.Unknown, fmt.Sprintf("unexplained committed sequence %s/%d in (%d,%d]", stream, seq, before, last))
				continue
			}
			bucket := strings.TrimPrefix(stream, "KV_")
			if o.writable[stream] && publication.Subject == "$KV."+bucket+"."+bus.BarrierKey &&
				publication.Operation == "DEL" && publication.Empty && publication.MarkerHeaders && publication.ExpectedStream == stream {
				result.Markers[stream] = append(result.Markers[stream], seq)
			} else {
				result.Writes[stream] = append(result.Writes[stream], kvEffectWrite{publication.Subject, publication.Operation, seq})
			}
		}
	}
}

func (result kvEffects) log(t *testing.T) {
	t.Helper()
	t.Logf("KV effects: before=%v after=%v ordinary=%v acknowledged canonical markers=%v no-reply application publications=%v unknown=%v; limits: %s",
		result.Before, result.After, result.Writes, result.Markers, result.NoReply, result.Unknown, kvEffectLimits)
}

func (result kvEffects) requireKnown(t *testing.T) {
	t.Helper()
	if len(result.Unknown) != 0 {
		t.Fatalf("KV effect observation is unknown, never an empty interval: %v", result.Unknown)
	}
}

func (result kvEffects) requireStableNonKV(t *testing.T) {
	t.Helper()
	result.requireKnown(t)
	for _, stream := range slices.Sorted(maps.Keys(result.Before)) {
		if !strings.HasPrefix(stream, "KV_") && result.Before[stream] != result.After[stream] {
			t.Fatalf("stored side effect: %s moved from %d to %d", stream, result.Before[stream], result.After[stream])
		}
	}
}

func (result kvEffects) requireNoApplicationEffects(t *testing.T) {
	t.Helper()
	if len(result.NoReply) != 0 {
		t.Fatalf("stored side effect: no-reply KV application publications: %v", result.NoReply)
	}
	result.requireStableNonKV(t)
	for _, stream := range slices.Sorted(maps.Keys(result.Writes)) {
		if len(result.Writes[stream]) != 0 {
			t.Fatalf("stored side effect: ordinary KV writes in %s: %+v", stream, result.Writes[stream])
		}
	}
}

func TestKVEffectObserverDoesNotKeepAWatcherDeliveryInterested(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	ctx := testwait.Context(t)
	const bucket = "observer_delivery_interest"
	observer := newKVEffectObserver(t, uri, bucket)
	watcherConn := testnats.Connect(t, uri)
	t.Cleanup(watcherConn.Close)
	observer.addConnection(t, "real KV watcher", watcherConn)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the independent watcher's consumer reader: %v", err)
	}
	if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket, Replicas: 1, History: 1}); err != nil {
		t.Fatalf("create the watcher's real KV bucket: %v", err)
	}
	watchJS, err := jetstream.New(watcherConn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the watcher's JetStream: %v", err)
	}
	kv, err := watchJS.KeyValue(ctx, bucket)
	if err != nil {
		t.Fatalf("open the watcher's bucket: %v", err)
	}
	watch, err := kv.WatchAll(ctx)
	if err != nil {
		t.Fatalf("open a real KV watch: %v", err)
	}
	// Stop only during cleanup, after closing its connection below. Stopping it first would
	// delete the consumer and would prove nothing about delivery interest held by the recorder.
	t.Cleanup(func() { _ = watch.Stop() })
	if entry := testwait.Receive(t, "the real empty KV watch's initial completion", watch.Updates()); entry != nil {
		t.Fatalf("initial empty watch delivered %v, want its nil completion", entry)
	}
	infos := streamConsumerInfos(t, observer.js, "KV_"+bucket)
	if len(infos) != 1 {
		t.Fatalf("the real KV watch has %d consumers, want exactly one: %+v", len(infos), infos)
	}
	consumer := infos[0]
	if consumer.Config.DeliverSubject == "" || !consumer.PushBound {
		t.Fatalf("the real KV watch's consumer %s has no initial delivery interest: %+v", consumer.Name, consumer)
	}
	t.Logf("real watcher consumer=%s delivery subject=%s initial push_bound=%t", consumer.Name, consumer.Config.DeliverSubject, consumer.PushBound)
	watcherConn.Close()
	// ConsumerInfo is a server event read, retried only until the test's deadline. There is no
	// idle/quiet interval. The observer remains connected and subscribed throughout this wait.
	testwait.Until(t, "the closed KV watcher's consumer to lose push binding or be deleted while the observer remains active", func() (string, bool) {
		info, err := js.ConsumerInfo("KV_"+bucket, consumer.Name, natsgo.Context(ctx))
		if errors.Is(err, natsgo.ErrConsumerNotFound) {
			return "consumer deleted", true
		}
		if err != nil {
			t.Fatalf("read the real watcher's consumer after its connection closed: %v", err)
		}
		return fmt.Sprintf("consumer=%s delivery=%s push_bound=%t", info.Name, info.Config.DeliverSubject, info.PushBound), !info.PushBound
	})
	if !observer.conn.IsConnected() {
		t.Fatal("the recorder stopped before the watcher's delivery-interest assertion")
	}
	for _, sub := range observer.subs {
		if !sub.IsValid() {
			t.Fatalf("recorder subscription %s stopped before the lifecycle assertion", sub.Subject)
		}
	}
}
