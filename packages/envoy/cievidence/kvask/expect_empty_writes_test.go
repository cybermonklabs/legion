package kvask_test

import (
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

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cievidence/kvask"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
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
	answers := &guardAnswers{asked: map[string]int{}}
	for kind, answer := range map[string]string{info: guardLeaderInfo(t, stream, subject), get: guardNoMessage} {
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
	t.Run("A11", func(t *testing.T) {
		head := cievidence.Head{Owner: "cybermonklabs", Repo: "legion", SHA: "5e1d000000000000000000000000000000000073"}
		stream, subject := "KV_"+cievidence.BucketName, "$KV."+cievidence.BucketName+"."+cievidence.AskKey(head)
		url, answers := unreadableLeaderServer(t, stream, subject)
		conn := testnats.Connect(t, url)
		js, err := jetstream.New(conn, testnats.RequestTimeout(t))
		if err != nil {
			t.Fatal(err)
		}
		ctx := testnats.Context(t)
		kv, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: cievidence.BucketName, History: 1, Storage: jetstream.FileStorage})
		if err != nil {
			t.Fatal(err)
		}

		registry := metrics.New()
		counter := bus.RegisterUnreadableSubjects(registry)
		if count, _ := guardSeries(t, registry, stream, "ci_read_request"); count != 0 {
			t.Fatalf("before the ask the series of writer ci_read_request reads %d, want 0", count)
		}

		request := cievidence.ReadRequest{Head: head, Reason: "backfill", AskedAt: time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)}
		put, err := kvask.Ask(ctx, conn, kv, request, kvask.WithUnreadableSubjects(counter))
		if put || !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Fatalf("an ask over a subject the leader lists and cannot read answered put %t, %v; want the store unavailable (bus.ErrUnreadableSubject), not an ask already waiting", put, err)
		}
		if _, err := kv.Get(ctx, cievidence.AskKey(head)); !errors.Is(err, jetstream.ErrKeyNotFound) {
			t.Fatalf("reading the ask after the refused write answered %v, want no ask: the write was sent over an unreadable subject", err)
		}
		if infos, gets := answers.askedFor("guard.info"), answers.askedFor("guard.get"); infos != 2 || gets != 2 {
			t.Fatalf("the guard asked the leader's filtered info %d times and its last message %d times, want 2 and 2", infos, gets)
		}
		if count, exported := guardSeries(t, registry, stream, "ci_read_request"); !exported || count != 1 {
			t.Fatalf("the series of writer ci_read_request reads %d, exported %t; want 1", count, exported)
		}
	})
}
