//go:build natslive

package fanoutread_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/fanoutread"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const readinessSubject = "$KV.envoy_fanout.readiness"
const checkpointPrefix = "$KV.envoy_fanout.checkpoint."
const infoSubject = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
const directPrefix = "$JS.API.DIRECT.GET.KV_envoy_fanout."
const readerInbox = "_INBOX_envoy._fanout_progress_test"

var exactReads = []string{directPrefix + readinessSubject, directPrefix + checkpointPrefix + "0", directPrefix + checkpointPrefix + "1", infoSubject}

type world struct {
	rig       *fanouttest.Rig
	ops       fanouttest.Operators
	reader    *natsgo.Conn
	denied    map[string]*natsgo.Conn
	identity  string
	mailboxes string
	heads     *fanouttest.Heads
	writer    jetstream.JetStream
	config    scan.Config
}

type account string

func (a account) Read() (string, error) { return string(a), nil }

type visibility struct{}

func (visibility) Visibility(context.Context, string) (protocol.ProjectVisibility, error) {
	return protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate}, nil
}

func startWorld(t *testing.T, readOnce bool) *world {
	t.Helper()
	return startWorldOf(t, readOnce, "")
}

func startWorldOf(t *testing.T, readOnce bool, fileStore fanouttest.FileStoreClaim) *world {
	t.Helper()
	reads := slices.Clone(exactReads)
	if readOnce {
		reads = append(reads, directPrefix+checkpointPrefix+"router")
	}
	var users []nativeaccounts.ProgressReader
	var credentials []testnats.CatchupUser
	for i := -1; i < len(reads); i++ {
		seed, public := testnats.User(t)
		allowed := slices.Clone(reads)
		if i >= 0 {
			allowed = slices.Delete(allowed, i, i+1)
		}
		users = append(users, nativeaccounts.ProgressReader{NKey: public, InboxPrefix: readerInbox, Publish: allowed})
		credentials = append(credentials, testnats.CatchupUser{Seed: seed, Public: public, InboxPrefix: readerInbox})
	}
	durables := []string{scan.Durable(0), scan.Durable(1)}
	if readOnce {
		durables = []string{router.Durable()}
	}
	options := fanouttest.Options{Partitions: 2, StoreRoom: fanouttest.ReplicaLossStoreRoom, FileStore: fileStore}
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Durables: durables, Partitions: 2, StoreRoom: options.RigStoreRoom(), ProgressReaders: users})
	if fileStore == "" {
		fanouttest.RequireStoresInMemory(t, rig)
	}
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, options)
	w := &world{rig: rig, ops: ops, denied: map[string]*natsgo.Conn{}}
	w.heads = fanouttest.ContextHeads(t, ops)
	var err error
	w.writer, err = jetstream.New(rig.Connect(t, 1, rig.Writer))
	if err != nil {
		t.Fatal(err)
	}
	w.reader = rig.Connect(t, 1, credentials[0], natsgo.ErrorHandler(func(*natsgo.Conn, *natsgo.Subscription, error) {}))
	for i, subject := range reads {
		w.denied[subject] = rig.Connect(t, 1, credentials[i+1], natsgo.ErrorHandler(func(*natsgo.Conn, *natsgo.Subscription, error) {}))
	}
	for _, stream := range []string{bus.Stream, native.MailboxStream} {
		status, err := ops.Leader(stream).StreamStatus(testwait.Context(t), stream, "")
		if err != nil {
			t.Fatal(err)
		}
		if stream == bus.Stream {
			w.identity = status.ID
		} else {
			w.mailboxes = status.ID
		}
	}
	if readOnce {
		_, err = ops.JetStream(bus.Stream).CreateConsumer(testwait.Context(t), bus.Stream, router.ConsumerConfig())
		if err != nil {
			t.Fatal(err)
		}
	} else {
		for p := range uint32(2) {
			_, err = ops.JetStream(bus.Stream).CreateConsumer(testwait.Context(t), bus.Stream, scan.ConsumerConfig(p))
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	cipher := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(out, `{"project":%q,"repositories":[]}`, r.URL.Query().Get("project"))
	}))
	t.Cleanup(cipher.Close)
	w.config = scan.Config{Partitions: 2, Holder: "progress-reader-test", ContextCap: 8, Batch: 16, ScopePermits: native.ScopePermits, CheckpointEvery: 20 * time.Millisecond, RetryEvery: 10 * time.Millisecond,
		Authority: store.AuthorityConfig{Projects: []string{"INFRA"}, CipherURL: cipher.URL, CipherAccount: account("test"), Visibility: visibility{}, PassEvery: time.Hour}}
	w.seedReadiness(t, 2, readOnce)
	return w
}

func (w *world) seedReadiness(t *testing.T, partitions int, readOnce bool) {
	t.Helper()
	body := listenerwire.Health{Service: listenerwire.FanoutReadinessService, Partitions: partitions, Status: listenerwire.HealthHealthy}
	if readOnce {
		body.OwnerPhases = []listenerwire.FanoutOwnerPhase{{Slot: "router", Phase: "damaged"}}
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	w.put(t, readinessSubject, data)
}

func (w *world) put(t *testing.T, subject string, data []byte) {
	t.Helper()
	_, err := w.ops.JetStream(fanouttest.StateStream).Publish(testwait.Context(t), subject, data)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := w.ops.Conn(fanouttest.StateStream).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	testnats.AwaitSettledStream(t, legacy, fanouttest.StateStream)
}

func (w *world) checkpoint(t *testing.T, slot uint32, seq uint64, change func(*listenerwire.FanoutCheckpoint)) {
	t.Helper()
	count := uint64(2)
	checkpoint := listenerwire.FanoutCheckpoint{SourceStreamID: w.identity, SourceSeq: seq, MailboxStreamID: w.mailboxes, Partitions: &count}
	if change != nil {
		change(&checkpoint)
	}
	data, err := listenerwire.EncodeFanout(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	w.put(t, "$KV.envoy_fanout."+listenerwire.CheckpointKey(slot), data)
}

func read(t *testing.T, applied bool, conn *natsgo.Conn, seq uint64) fanoutread.Answer {
	t.Helper()
	call := fanoutread.CopiedThrough
	if applied {
		call = fanoutread.AppliedThrough
	}
	answer, err := call(testwait.Context(t), conn, seq)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func requireAnswer(t *testing.T, answer fanoutread.Answer, copied bool) {
	t.Helper()
	if answer.Copied != copied || answer.ReadAt.IsZero() {
		t.Fatalf("answer %+v, want copied=%t and a read time", answer, copied)
	}
	if !copied && answer.Reason == "" {
		t.Fatalf("not yet answer has no reason: %+v", answer)
	}
}

func sessionIn(t *testing.T, partition uint32) string {
	t.Helper()
	for i := range 10000 {
		sid := fmt.Sprintf("ses_progress_%d_%d", partition, i)
		if native.FanoutPartition(sid, 2) == partition {
			return sid
		}
	}
	t.Fatal("no session in requested partition")
	return ""
}

func (w *world) activate(t *testing.T, partition uint32, adjust func(*scan.Config), run bool) (*scan.Partition, *testnats.Proxy) {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, 0)
	cfg := w.config
	cfg.Pinned = w.rig.KeepPinned(t, proxy.URL())
	if adjust != nil {
		adjust(&cfg)
	}
	p, err := fanouttest.Activate(testwait.Context(t), func(ctx context.Context) (*scan.Partition, error) {
		return scan.Activate(ctx, conn, cfg, partition)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	if run {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- p.Run(ctx) }()
		t.Cleanup(func() {
			cancel()
			if err := testwait.Receive(t, "partition run", done); err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		})
	}
	return p, proxy
}

func (w *world) publish(t *testing.T, sid string) uint64 {
	t.Helper()
	ack, err := w.writer.Publish(testwait.Context(t), contracts.AgentSubject("INFRA", sid), []byte(`{"test":"progress"}`))
	if err != nil {
		t.Fatal(err)
	}
	return ack.Sequence
}

func (w *world) copied(t *testing.T, sid, cid string, source uint64) bool {
	t.Helper()
	mailbox, err := native.SessionMailboxSubject(sid, cid)
	if err != nil {
		t.Fatal(err)
	}
	for next := uint64(0); ; {
		msg, err := w.ops.Leader(native.MailboxStream).NextBySubject(testwait.Context(t), native.MailboxStream, mailbox, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		if natsgo.Header(msg.Header).Get(native.HeaderSourceSeq) == strconv.FormatUint(source, 10) && natsgo.Header(msg.Header).Get(native.HeaderMarker) == "" {
			return true
		}
		next = msg.Sequence + 1
	}
}

func progressPointClock(t *testing.T) *clocktest.Fake {
	t.Helper()
	fake := clocktest.Held()
	stop, stopped := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
	go func() {
		defer close(stopped)
		ticks := time.NewTicker(5 * time.Millisecond)
		defer ticks.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticks.C:
				fake.Advance(0)
			}
		}
	}()
	return fake
}
