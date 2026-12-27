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
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/fanoutread"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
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
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Durables: durables, Partitions: 2, StoreRoom: fanouttest.ReplicaLossStoreRoom, ProgressReaders: users})
	fanouttest.RequireStoresInMemory(t, rig)
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{Partitions: 2})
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

func TestCopiedThroughAnswersYesOnlyOnceEveryCopyAtOrBelowItIsStored(t *testing.T) {
	t.Run("live copies and blocked second partition", func(t *testing.T) { liveCopies(t, false) })
	barrierRows(t, false)
	t.Run("quiet stream takeover floor checkpoint", func(t *testing.T) { quietTakeoverFloor(t, false) })
}

func TestAppliedThroughAnswersYesOnlyOnceEveryCheckpointPassesIt(t *testing.T) {
	t.Run("live copies and blocked second partition", func(t *testing.T) { liveCopies(t, true) })
	barrierRows(t, true)
	t.Run("held session still applied", func(t *testing.T) { heldSession(t, true) })
	t.Run("quiet stream takeover floor checkpoint", func(t *testing.T) { quietTakeoverFloor(t, true) })
}

func TestCopiedThroughAnswersNotYetWhileASessionIsHeldAtOrBelowIt(t *testing.T) {
	heldSession(t, false)
}

func barrierRows(t *testing.T, applied bool) {
	for _, readOnce := range []bool{false, true} {
		t.Run(fmt.Sprintf("read_once=%t", readOnce), func(t *testing.T) {
			w := startWorld(t, readOnce)
			const seq = uint64(10)
			reset := func(t *testing.T) {
				w.seedReadiness(t, 2, readOnce)
				for p := range uint32(2) {
					w.checkpoint(t, p, seq+1, nil)
				}
				if readOnce {
					w.checkpoint(t, listenerwire.RouterSlot, seq+1, nil)
				}
			}
			t.Run("missing second checkpoint", func(t *testing.T) {
				w.checkpoint(t, 0, seq+1, nil)
				if readOnce {
					w.checkpoint(t, listenerwire.RouterSlot, seq+1, nil)
				}
				requireAnswer(t, read(t, applied, w.reader, seq), false)
			})
			for _, row := range []struct {
				name   string
				change func(*listenerwire.FanoutCheckpoint)
			}{
				{"checkpoint below target", func(c *listenerwire.FanoutCheckpoint) { c.SourceSeq = seq - 1 }},
				{"wrong source identity", func(c *listenerwire.FanoutCheckpoint) { c.SourceStreamID = "replaced-notifications" }},
				{"count mismatch", func(c *listenerwire.FanoutCheckpoint) { count := uint64(3); c.Partitions = &count }},
				{"missing checkpoint count", func(c *listenerwire.FanoutCheckpoint) { c.Partitions = nil }},
			} {
				t.Run(row.name, func(t *testing.T) {
					reset(t)
					w.checkpoint(t, 1, seq+1, row.change)
					requireAnswer(t, read(t, applied, w.reader, seq), false)
				})
			}
			t.Run("readiness smaller count than checkpoints", func(t *testing.T) {
				reset(t)
				w.seedReadiness(t, 1, readOnce)
				requireAnswer(t, read(t, applied, w.reader, seq), false)
			})
			t.Run("missing readiness", func(t *testing.T) {
				reset(t)
				kv, err := w.ops.JetStream(fanouttest.StateStream).KeyValue(testwait.Context(t), fanoutready.Bucket)
				if err != nil {
					t.Fatal(err)
				}
				if err := kv.Delete(testwait.Context(t), fanoutready.Key); err != nil {
					t.Fatal(err)
				}
				legacy, err := w.ops.Conn(fanouttest.StateStream).JetStream()
				if err != nil {
					t.Fatal(err)
				}
				testnats.AwaitSettledStream(t, legacy, fanouttest.StateStream)
				requireAnswer(t, read(t, applied, w.reader, seq), false)
			})
			t.Run("yes", func(t *testing.T) {
				reset(t)
				answer := read(t, applied, w.reader, seq)
				requireAnswer(t, answer, true)
				want := 2
				if readOnce {
					want++
				}
				if answer.Partitions != 2 || len(answer.Checkpoints) != want || answer.NotificationsID != w.identity {
					t.Fatalf("answer %+v, want count 2, %d checkpoints, identity %s", answer, want, w.identity)
				}
			})
			if readOnce {
				for _, row := range []struct {
					name   string
					change func(*listenerwire.FanoutCheckpoint)
				}{
					{"router below target", func(c *listenerwire.FanoutCheckpoint) { c.SourceSeq = seq - 1 }},
					{"router count mismatch", func(c *listenerwire.FanoutCheckpoint) { count := uint64(3); c.Partitions = &count }},
				} {
					t.Run(row.name, func(t *testing.T) {
						reset(t)
						w.checkpoint(t, listenerwire.RouterSlot, seq+1, row.change)
						requireAnswer(t, read(t, applied, w.reader, seq), false)
					})
				}
			}
			for _, row := range []struct {
				name string
				data []byte
			}{
				{"no partition count", []byte(`{"service":"envoy-fanout","status":"healthy"}`)},
				{"undecodable readiness", []byte("not JSON")},
				{"wrong readiness service", []byte(`{"service":"envoy-listener","partitions":2}`)},
			} {
				t.Run(row.name, func(t *testing.T) {
					reset(t)
					w.put(t, readinessSubject, row.data)
					requireAnswer(t, read(t, applied, w.reader, seq), false)
				})
			}
			t.Run("unreadable checkpoint", func(t *testing.T) {
				reset(t)
				w.put(t, checkpointPrefix+"1", []byte("not JSON"))
				requireAnswer(t, read(t, applied, w.reader, seq), false)
			})
			t.Run("refused reads", func(t *testing.T) {
				reset(t)
				for subject, conn := range w.denied {
					t.Run(subject, func(t *testing.T) {
						call := fanoutread.CopiedThrough
						if applied {
							call = fanoutread.AppliedThrough
						}
						answer, err := call(testwait.Context(t), conn, seq)
						if err == nil || !strings.Contains(err.Error(), subject) || answer.Copied {
							t.Fatalf("read without %s = %+v, %v; want an error naming the refused subject", subject, answer, err)
						}
					})
				}
			})
			t.Run("stale readiness", func(t *testing.T) {
				reset(t)
				replaceReadiness(t, w, -fanoutready.Freshness-time.Minute, func() { requireAnswer(t, read(t, applied, w.reader, seq), false) })
			})
			if !applied {
				for _, row := range []struct {
					name     string
					identity string
					held     uint64
					want     bool
				}{
					{"held at target", w.identity, seq, false},
					{"held below target", w.identity, seq - 1, false},
					{"held after target", w.identity, seq + 1, true},
					{"hold in another identity", "other-notifications", seq + 1, false},
				} {
					t.Run(row.name, func(t *testing.T) {
						reset(t)
						w.checkpoint(t, 1, seq+2, func(c *listenerwire.FanoutCheckpoint) {
							c.LowestHeldStreamID, c.LowestHeldSeq = row.identity, &row.held
						})
						requireAnswer(t, read(t, applied, w.reader, seq), row.want)
					})
				}
			}
		})
	}
}

func replaceReadiness(t *testing.T, w *world, age time.Duration, check func()) {
	t.Helper()
	js := w.ops.JetStream(fanouttest.StateStream)
	stream, err := js.Stream(testwait.Context(t), fanouttest.StateStream)
	if err != nil {
		t.Fatal(err)
	}
	config := stream.CachedInfo().Config
	config.AllowDirect = false
	if _, err = js.UpdateStream(testwait.Context(t), config); err != nil {
		t.Fatal(err)
	}
	w.rig.AwaitStreamApplied(t, nativeaccounts.StoreAccount, fanouttest.StateStream)
	conn := w.ops.Conn(fanouttest.StateStream)
	sub, err := conn.Subscribe(directPrefix+readinessSubject, func(msg *natsgo.Msg) {
		reply := natsgo.NewMsg(msg.Reply)
		reply.Header.Set(natsgo.JSStream, fanouttest.StateStream)
		reply.Header.Set(natsgo.JSSubject, readinessSubject)
		reply.Header.Set(natsgo.JSSequence, "1")
		reply.Header.Set(natsgo.JSTimeStamp, time.Now().Add(age).UTC().Format(time.RFC3339Nano))
		reply.Data = []byte(`{"service":"envoy-fanout","partitions":2}`)
		_ = msg.RespondMsg(reply)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	w.rig.AwaitAccountInterest(t, nativeaccounts.StoreAccount, directPrefix+readinessSubject)
	check()
	if err := sub.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	config.AllowDirect = true
	if _, err = js.UpdateStream(testwait.Context(t), config); err != nil {
		t.Fatal(err)
	}
	w.rig.AwaitStreamApplied(t, nativeaccounts.StoreAccount, fanouttest.StateStream)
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

func liveCopies(t *testing.T, applied bool) {
	w := startWorld(t, false)
	var sessions [2]string
	var contexts [2]*fanouttest.HeadContext
	for p := range uint32(2) {
		sessions[p] = sessionIn(t, p)
		contexts[p] = w.heads.Context(sessions[p], native.ProjectScopePerson, false, "INFRA")
		contexts[p].Register()
	}
	w.activate(t, 0, nil, true)
	p1, proxy := w.activate(t, 1, nil, false)
	mailbox, err := native.SessionMailboxSubject(sessions[1], contexts[1].Ctx)
	if err != nil {
		t.Fatal(err)
	}
	held := proxy.Withhold(mailbox, `{"test":"progress"}`)
	first := w.publish(t, sessions[0])
	last := w.publish(t, sessions[1])
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p1.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "second partition run", done); err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	testwait.Receive(t, "second partition copy withheld", held.Held())
	requireAnswer(t, read(t, applied, w.reader, last), false)
	if w.copied(t, sessions[1], contexts[1].Ctx, last) {
		t.Fatal("withheld copy is already stored")
	}
	held.Release()
	testwait.Until(t, "barrier through both copies", func() (fanoutread.Answer, bool) {
		answer := read(t, applied, w.reader, last)
		if answer.Copied {
			if !w.copied(t, sessions[0], contexts[0].Ctx, first) || !w.copied(t, sessions[1], contexts[1].Ctx, last) {
				t.Fatal("barrier answered yes before every copy was stored")
			}
		}
		return answer, answer.Copied
	})
}

func heldSession(t *testing.T, applied bool) {
	w := startWorld(t, false)
	sid := sessionIn(t, 1)
	context := w.heads.Context(sid, native.ProjectScopePerson, false, "INFRA")
	context.Register()
	w.activate(t, 0, nil, true)
	p, _ := w.activate(t, 1, nil, false)
	for p.Seen() < context.Landed() {
		if err := p.CopyStep(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.CommitStep(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	seq := w.publish(t, sid)
	p.HoldSession(sid, protocol.HoldUnavailable, context.Ctx, protocol.Position{StreamID: w.identity, Seq: seq}, time.Now())
	after := w.publish(t, "ses_progress_unregistered")
	for p.Seen() < after {
		if err := p.CopyStep(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.CommitStep(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	checkpoint := fanouttest.LeaderCheckpoint(t, w.ops, 1)
	if checkpoint.SourceSeq <= seq || checkpoint.LowestHeldSeq == nil || *checkpoint.LowestHeldSeq > seq {
		t.Fatalf("held checkpoint %+v does not cover the held source %d", checkpoint, seq)
	}
	testwait.Until(t, "partition zero to pass the held source", func() (uint64, bool) {
		c := fanouttest.LeaderCheckpoint(t, w.ops, 0)
		return c.SourceSeq, c.SourceSeq >= seq
	})
	requireAnswer(t, read(t, applied, w.reader, seq), applied)
	if w.copied(t, sid, context.Ctx, seq) {
		t.Fatal("held session already has its copy")
	}
}

func quietTakeoverFloor(t *testing.T, applied bool) {
	w := startWorld(t, false)
	for p := range uint32(2) {
		conn, _ := w.rig.ConnectFanout(t, 0)
		owner, err := store.Acquire(testwait.Context(t), conn, store.Config{
			Partition: p, Partitions: 2, Holder: fmt.Sprintf("quiet-floor-%d", p),
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(owner.Release)
	}
	testwait.Until(t, "barrier on quiet floor checkpoints", func() (fanoutread.Answer, bool) {
		answer := read(t, applied, w.reader, 0)
		return answer, answer.Copied
	})
}
