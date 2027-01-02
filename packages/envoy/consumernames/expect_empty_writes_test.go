package consumernames_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const guardNoMessage = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`

type guardAnswers struct {
	mu    sync.Mutex
	asked map[string]int
}

func (g *guardAnswers) askedFor(kind string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked[kind]
}

func unreadableLeaderServer(t *testing.T, stream, subject string) (string, *guardAnswers) {
	t.Helper()
	const info, get = "guard.info", "guard.get"
	config := fmt.Sprintf("mappings: {%q: %q, %q: %q}\n", "$JS.API.STREAM.INFO."+stream, info, "$JS.API.STREAM.MSG.GET."+stream, get)
	_, url := testnats.StartConfig(t, config, []string{"-js"}, true)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	answers := &guardAnswers{asked: map[string]int{}}
	listed := guardLeaderInfo(t, stream, subject)
	for kind, answer := range map[string]string{info: listed, get: guardNoMessage} {
		if _, err := conn.Subscribe(kind, func(msg *natsgo.Msg) {
			answers.mu.Lock()
			answers.asked[kind]++
			answers.mu.Unlock()
			_ = msg.Respond([]byte(answer))
		}); err != nil {
			t.Fatalf("answer %s: %v", kind, err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("answer the guard's reads: %v", err)
	}
	return url, answers
}

func guardLeaderInfo(t *testing.T, stream, subject string) string {
	t.Helper()
	peer := func(name string) map[string]any {
		return map[string]any{"name": name, "current": true, "active": 1_000_000, "lag": 0}
	}
	answer, err := json.Marshal(map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_info_response",
		"total":   1,
		"offset":  0,
		"limit":   100_000,
		"config":  map[string]any{"name": stream, "num_replicas": 3, "storage": "file"},
		"created": "2026-12-24T00:00:00Z",
		"state": map[string]any{
			"messages": 4, "bytes": 812, "first_seq": 3, "first_ts": "2026-12-24T00:00:00Z",
			"last_seq": 6, "last_ts": "2026-12-24T00:00:05Z", "num_subjects": 4, "consumer_count": 0,
			"subjects": map[string]uint64{subject: 1},
		},
		"cluster": map[string]any{
			"name":         "hub",
			"leader":       "hub-1",
			"leader_since": "2026-12-24T00:00:01Z",
			"replicas":     []map[string]any{peer("hub-0"), peer("hub-2")},
		},
		"ts": "2026-12-24T00:00:06Z",
	})
	if err != nil {
		t.Fatalf("encode the leader's filtered stream info: %v", err)
	}
	return string(answer)
}

func guardSeries(t *testing.T, registry *metrics.Registry, stream, writer string) (int64, bool) {
	t.Helper()
	const name = "envoy_unreadable_subject_total"
	series := fmt.Sprintf("%s{stream=%q,writer=%q} ", name, stream, writer)
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		if value, ok := strings.CutPrefix(line, series); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return count, true
		}
	}
	return 0, false
}

func TestExpectEmptyWritesUseTheGuard(t *testing.T) {
	t.Run("A14", func(t *testing.T) {
		const logical = "ses-guarded"
		stream, subject := "KV_"+consumernames.SessionBucket, "$KV."+consumernames.SessionBucket+"."+logical
		url, answers := unreadableLeaderServer(t, stream, subject)
		admin := testnats.Connect(t, url)
		t.Cleanup(admin.Close)
		js, err := jetstream.New(admin, testnats.RequestTimeout(t))
		if err != nil {
			t.Fatal(err)
		}
		kv, err := js.CreateKeyValue(testnats.Context(t), consumernames.SessionBucketConfig(1))
		if err != nil {
			t.Fatalf("create %s: %v", consumernames.SessionBucket, err)
		}
		registry := metrics.New()
		client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry), "listener"))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)

		_, err = client.SelectionStore().Write(testwait.Context(t), logical, consumernames.Record{Current: "session~AAAAAAAAAAAAAAAAAAAAAA", Start: 1}, 0)
		if !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, consumernames.ErrConflict) {
			t.Fatalf("the first record over a subject the leader lists and cannot read answered %v, want bus.ErrUnreadableSubject and no conflict", err)
		}
		if _, err := kv.Get(testnats.Context(t), logical); !errors.Is(err, jetstream.ErrKeyNotFound) {
			t.Fatalf("reading %s after the refused write answered %v, want no record: the write was sent over an unreadable subject", logical, err)
		}
		if infos, gets := answers.askedFor("guard.info"), answers.askedFor("guard.get"); infos != 2 || gets != 2 {
			t.Fatalf("the guard asked the leader's filtered info %d times and its last message %d times, want 2 and 2", infos, gets)
		}
		if count, _ := guardSeries(t, registry, stream, consumernames.RecordWriter); count != 1 {
			t.Fatalf("the series of the consumer-name writer reads %d, want 1", count)
		}
	})
}

type overtakenRequester struct {
	bus.ConnRequester
	subject        string
	store, removed func()
	refusal        string
}

func (r *overtakenRequester) Request(ctx context.Context, msg *natsgo.Msg) (*natsgo.Msg, error) {
	if msg.Subject != r.subject || r.refusal != "" {
		return r.ConnRequester.Request(ctx, msg)
	}
	r.store()
	reply, err := r.ConnRequester.Request(ctx, msg)
	if err != nil {
		return nil, err
	}
	r.removed()
	r.refusal = string(reply.Data)
	return reply, nil
}

type noConsumers struct{}

func (noConsumers) Info(_ context.Context, name string) (*jetstream.ConsumerInfo, error) {
	return nil, fmt.Errorf("%w: %s", consumernames.ErrNotFound, name)
}

func (noConsumers) Delete(context.Context, string) (bool, error) { return false, nil }

func TestAFirstRecordRefusedOverAnotherWritersCreateAndDeleteIsReservedAgain(t *testing.T) {
	t.Parallel()
	const logical = "ses-overtaken"
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	ctx := testwait.Context(t)
	if _, err := consumernames.CreateSessionBucket(ctx, conn, bus.ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create %s: %v", consumernames.SessionBucket, err)
	}
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := js.Stream(ctx, "KV_"+consumernames.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	subject := "$KV." + consumernames.SessionBucket + "." + logical
	raced := &overtakenRequester{ConnRequester: bus.ConnRequester{Conn: conn}, subject: subject,
		store: func() {
			if _, err := js.Publish(ctx, subject, []byte(`{"key":"ses-overtaken","start":1}`)); err != nil {
				t.Errorf("another writer stores %s: %v", subject, err)
			}
		},
		removed: func() {
			if err := bucket.Purge(ctx, jetstream.WithPurgeSubject(subject)); err != nil {
				t.Errorf("another writer deletes %s: %v", subject, err)
			}
		}}
	store := consumernames.NewKVStore(raced)
	names := consumernames.New(consumernames.Config{
		Store:       store,
		Server:      noConsumers{},
		Prefix:      func(string) string { return "session" },
		Fixed:       func(string) string { return "session" },
		CreateBound: time.Minute,
	})
	var created []string
	sel, made, err := names.Ensure(ctx, logical, consumernames.CreateRequest{
		Create: func(_ context.Context, name string, start consumernames.Start) (*jetstream.ConsumerInfo, error) {
			created = append(created, name)
			return &jetstream.ConsumerInfo{Name: name, Config: jetstream.ConsumerConfig{DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: start.Seq}}, nil
		},
		First: func(context.Context) (consumernames.Start, error) { return consumernames.Start{Seq: 1}, nil },
	})
	if !strings.Contains(raced.refusal, `"err_code":10071`) {
		t.Fatalf("the record's first write answered %q, want the server's wrong last sequence over another writer's record", raced.refusal)
	}
	if err != nil || !made {
		t.Fatalf("Ensure after the refused write answered %+v, created %t, %v; want the consumer created", sel, made, err)
	}
	record, _, err := store.Read(ctx, logical)
	if err != nil {
		t.Fatalf("read the record of %s: %v", logical, err)
	}
	if len(created) != 1 || record.Current != created[0] || record.Op != nil || record.Start != 1 {
		t.Fatalf("the consumers created are %v and the record is %+v, want one consumer, the record's current, from sequence 1", created, record)
	}
}
