package bus

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/clock"
)

// SnapshotTrace belongs to one WatchKeys invocation. Its dedicated JetStream handle forwards
// these callbacks to nats.go's legacy ordered consumer, including every internal reset. Only the
// first create can certify the initial delivery. Completion and reset claim the same mutex.
// A nil trace never certifies, including a watch that delivers no records.
type SnapshotTrace struct {
	mu           sync.Mutex
	life         context.Context
	conn         *nats.Conn
	stopped      bool
	budget       context.Context
	before       StreamState
	sent         time.Time
	observed     bool
	creates      int
	subject      string
	deliver      string
	placement    ConsumerPlacement
	answered     bool
	tainted      bool
	ack          func()
	completed    bool
	disqualified bool
	observe      func() func(StreamState)
	answer       func(StreamState)
}

type ConsumerPlacement struct {
	Name    string
	Deliver string
	Peer    string
}

type snapshotTraceKey struct{}

// TraceSnapshot associates one invocation with its immutable initial create. budget bounds proof
// metadata and creation only; ctx owns the subscription and must outlive optional proof work.
func TraceSnapshot(ctx, budget context.Context) (context.Context, *SnapshotTrace) {
	t := &SnapshotTrace{budget: budget, life: ctx, observe: snapshotObserverOf(ctx)}
	return context.WithValue(ctx, snapshotTraceKey{}, t), t
}

func snapshotTraceOf(ctx context.Context) *SnapshotTrace {
	t, _ := ctx.Value(snapshotTraceKey{}).(*SnapshotTrace)
	return t
}

// DisqualifySnapshot only removes eligibility. Wrappers that cannot preserve the real snapshot's
// contents must call it before forwarding the watch; they cannot supply placement or a certificate.
func DisqualifySnapshot(ctx context.Context) {
	if t := snapshotTraceOf(ctx); t != nil {
		t.mu.Lock()
		t.disqualified = true
		t.mu.Unlock()
	}
}

type snapshotObserverKey struct{}

// WithSnapshotObserver captures an observation at the actual B0 send, not at an earlier setup.
// The answer runs before the consumer is created and outside the trace's completion mutex.
func WithSnapshotObserver(ctx context.Context, capture func() func(StreamState)) context.Context {
	return context.WithValue(ctx, snapshotObserverKey{}, capture)
}

func snapshotObserverOf(ctx context.Context) func() func(StreamState) {
	capture, _ := ctx.Value(snapshotObserverKey{}).(func() func(StreamState))
	return capture
}

// Alive reports the subscription lifetime, independently of the optional proof budget.
func (t *SnapshotTrace) Alive() bool {
	if t == nil {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.stopped && t.life.Err() == nil && (t.conn == nil || !t.conn.IsClosed())
}

func (t *SnapshotTrace) Before() (StreamState, time.Time, bool) {
	if t == nil {
		return StreamState{}, time.Time{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.before, t.sent, t.observed
}

func (t *SnapshotTrace) Placement() (ConsumerPlacement, bool) {
	if t == nil {
		return ConsumerPlacement{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.placement
	return p, t.answered && !t.tainted && !t.disqualified
}

// Hold serializes the nil decision with the reset trace. The caller makes no NATS operation until
// Settle releases the claim, and keeps the claim through cache completion and proof publication.
func (t *SnapshotTrace) Hold() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	return t.answered && !t.tainted && !t.disqualified && !t.completed
}

func (t *SnapshotTrace) Settle(completed bool) {
	if t == nil {
		return
	}
	t.completed = t.completed || completed
	t.mu.Unlock()
}

func (t *SnapshotTrace) sentRequest(now func() time.Time, subject string, payload []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if strings.Contains(subject, ".STREAM.INFO.") && !t.observed && t.creates == 0 {
		t.sent = now()
		if t.observe != nil {
			t.answer = t.observe()
		}
		return
	}
	if _, ok := createdStream(subject); !ok {
		return
	}
	t.creates++
	if t.creates > 1 {
		if !t.completed {
			t.tainted = true
		}
		return
	}
	var request struct {
		Config struct {
			Deliver string `json:"deliver_subject"`
		} `json:"config"`
	}
	if json.Unmarshal(payload, &request) != nil {
		t.tainted = true
		return
	}
	t.subject, t.deliver = subject, request.Config.Deliver
}

func (t *SnapshotTrace) received(subject string, payload []byte, _ nats.Header) {
	t.mu.Lock()
	defer func() {
		answer, state := t.answer, t.before
		t.answer = nil
		t.mu.Unlock()
		if answer != nil && !state.Created.IsZero() {
			answer(state)
		}
	}()
	if strings.Contains(subject, ".STREAM.INFO.") && !t.observed && t.creates == 0 {
		var info jetstream.StreamInfo
		if json.Unmarshal(payload, &info) == nil && info.Config.Name != "" {
			t.before, t.observed = kvStreamStateOf(&info), true
		}
		return
	}
	if t.answered || subject != t.subject {
		return
	}
	p, ok := placementOf(payload)
	if ok && p.Deliver == t.deliver && p.Deliver != "" {
		t.placement, t.answered = p, true
		if t.ack != nil {
			t.ack()
		}
	}
}

// snapshotWatch keeps the existing watch seam: fixtures can wrap this handle and forward ctx and
// options unchanged. The innermost real Watch opens one isolated traced handle, whose open INFO
// is B0. An untraced call follows the ordinary handle and acquires no certificate.
type snapshotWatch struct {
	jetstream.KeyValue
	conn   *nats.Conn
	owner  *Client
	bucket string
}

func (k snapshotWatch) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return k.WatchFiltered(ctx, []string{keys}, opts...)
}

func (k snapshotWatch) WatchAll(ctx context.Context, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return k.Watch(ctx, jetstream.AllKeys, opts...)
}

func (k snapshotWatch) WatchFiltered(ctx context.Context, keys []string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	t := snapshotTraceOf(ctx)
	if t == nil {
		return k.KeyValue.WatchFiltered(ctx, keys, opts...)
	}
	t.mu.Lock()
	t.conn = k.conn
	t.mu.Unlock()
	js, err := jetstream.New(k.conn, jetstream.WithClientTrace(&jetstream.ClientTrace{
		RequestSent:      func(subject string, payload []byte) { t.sentRequest(k.owner.ownClock().Now, subject, payload) },
		ResponseReceived: t.received,
	}))
	if err != nil {
		return nil, err
	}
	lookup, cancelLookup := context.WithCancel(t.budget)
	stopLookup := context.AfterFunc(ctx, cancelLookup)
	defer cancelLookup()
	defer stopLookup()
	shownLookup, _ := clock.WithShownDeadline(lookup)
	handle, err := refusedBy(k.owner, []string{jsAPI("STREAM.INFO", "KV_"+k.bucket)}, func() (jetstream.KeyValue, error) {
		return js.KeyValue(shownLookup, k.bucket)
	})
	if err != nil {
		return nil, err
	}
	watcher, err := handle.WatchFiltered(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	return &snapshotWatcher{KeyWatcher: watcher, trace: t}, nil
}

type snapshotWatcher struct {
	jetstream.KeyWatcher
	trace *SnapshotTrace
}

func (w *snapshotWatcher) Stop() error {
	w.trace.mu.Lock()
	w.trace.stopped = true
	w.trace.mu.Unlock()
	return w.KeyWatcher.Stop()
}

func createdStream(subject string) (string, bool) {
	for _, marker := range [...]string{".CONSUMER.CREATE.", ".CONSUMER.DURABLE.CREATE."} {
		if at := strings.Index(subject, marker); at >= 0 {
			stream, _, _ := strings.Cut(subject[at+len(marker):], ".")
			return stream, stream != ""
		}
	}
	return "", false
}

func placementOf(payload []byte) (ConsumerPlacement, bool) {
	var answer struct {
		Error  *json.RawMessage `json:"error"`
		Name   string           `json:"name"`
		Config struct {
			Deliver string `json:"deliver_subject"`
		} `json:"config"`
		Cluster *struct {
			Leader string `json:"leader"`
		} `json:"cluster"`
	}
	if json.Unmarshal(payload, &answer) != nil || answer.Error != nil || answer.Name == "" {
		return ConsumerPlacement{}, false
	}
	p := ConsumerPlacement{Name: answer.Name, Deliver: answer.Config.Deliver}
	if answer.Cluster != nil {
		p.Peer = answer.Cluster.Leader
	}
	return p, true
}

// Certificate covers B0's sequence at B0's send. B1 witnesses continuity; it never increases the
// certified range or makes the timestamp later.
type Certificate struct {
	LastSeq   uint64
	Sent      time.Time
	Created   time.Time
	RaftGroup string
}

func (c Certificate) Covers(s StreamState) bool {
	return !c.Created.IsZero() && c.Created.Equal(s.Created) && c.RaftGroup == s.RaftGroup && c.LastSeq >= s.LastSeq
}

type Bracket struct {
	Setup            StreamState
	Before           StreamState
	BeforeSent       time.Time
	After            StreamState
	Placement        ConsumerPlacement
	Placed           bool
	ConnectedCluster string
}

const (
	NoTracedCreate       = "no eligible traced initial create"
	OtherStream          = "the bracket names another stream"
	SequenceWentBack     = "the bracket sequence went back"
	StreamMigrating      = "the stream has a pending peer-set change"
	LeaderUnsettled      = "the bracket has no stable leader tenure or the consumer is on another peer"
	PlacementUnsettled   = "the bracket has no settled single-store placement"
	ReplicasChangedAside = "the bracket replica count changed"
)

func (b Bracket) Certify() (Certificate, string) {
	a, z := b.Before, b.After
	switch {
	case !b.Placed || b.BeforeSent.IsZero():
		return Certificate{}, NoTracedCreate
	case !sameStream(b.Setup, a) || !sameStream(a, z):
		return Certificate{}, OtherStream
	case a.LastSeq < b.Setup.LastSeq || z.LastSeq < a.LastSeq:
		return Certificate{}, SequenceWentBack
	case a.Migrating || z.Migrating:
		return Certificate{}, StreamMigrating
	case a.Replicas != z.Replicas:
		return Certificate{}, ReplicasChangedAside
	}
	switch {
	case a.Replicas > 1:
		if a.Leader == "" || a.LeaderSince.IsZero() || z.Leader != a.Leader || !z.LeaderSince.Equal(a.LeaderSince) || b.Placement.Peer != a.Leader {
			return Certificate{}, LeaderUnsettled
		}
	case a.Replicas != 1:
		return Certificate{}, PlacementUnsettled
	case a.ClusterName != "" || z.ClusterName != "":
		if a.ClusterName == "" || a.ClusterName != z.ClusterName || a.Leader == "" || a.Leader != z.Leader || a.RaftGroup != "" || a.Peers != 0 || z.Peers != 0 || b.Placement.Peer != a.Leader {
			return Certificate{}, PlacementUnsettled
		}
	default:
		if b.ConnectedCluster != "" || a.RaftGroup != "" || a.Peers != 0 || z.Peers != 0 || b.Placement.Peer != "" {
			return Certificate{}, PlacementUnsettled
		}
	}
	return Certificate{LastSeq: a.LastSeq, Sent: b.BeforeSent, Created: a.Created, RaftGroup: a.RaftGroup}, ""
}

func sameStream(a, b StreamState) bool {
	return !a.Created.IsZero() && a.Created.Equal(b.Created) && a.RaftGroup == b.RaftGroup
}

func (s StreamState) Authoritative() bool {
	switch {
	case s.Migrating:
		return false
	case s.Replicas > 1:
		return s.Leader != "" && !s.LeaderSince.IsZero()
	case s.Replicas != 1:
		return false
	case s.ClusterName != "":
		return s.Leader != "" && s.RaftGroup == "" && s.Peers == 0
	default:
		return s.RaftGroup == "" && s.Peers == 0
	}
}

func (kv KeyValue) ConnectedCluster() string {
	if conn := kv.Conn(); conn != nil {
		return conn.ConnectedClusterName()
	}
	return ""
}

// CertificationBudget uses the owning client's clock, even when RequestWait is zero.
func (kv KeyValue) CertificationBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	return clock.WithShownTimeout(kv.owner.ownClock(), ctx, RequestTimeout)
}
