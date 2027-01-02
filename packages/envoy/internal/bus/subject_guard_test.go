package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const guardWriter = "subject_guard_test"

const guardCalls = 12

func guardBucket(bucket string, replicas int) *nats.KeyValueConfig {
	return &nats.KeyValueConfig{Bucket: bucket, History: 1, MaxBytes: 100_000, Replicas: replicas, Storage: nats.FileStorage}
}

func rollPastFirstBlock(t *testing.T, kv nats.KeyValue) uint64 {
	t.Helper()
	filler := make([]byte, 10_000)
	var last uint64
	for range 4 {
		revision, err := kv.Put("filler", filler)
		if err != nil {
			t.Fatalf("write the filler: %v", err)
		}
		last = revision
	}
	return last
}

func firstBlock(t *testing.T, server *testnats.Server, stream string) string {
	t.Helper()
	messages := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", stream, "msgs")
	if _, err := os.Stat(filepath.Join(messages, "2.blk")); err != nil {
		t.Fatalf("stream %s on %s has not rolled past its first block: %v", stream, server.Name(), err)
	}
	return filepath.Join(messages, "1.blk")
}

func makeUnopenable(t *testing.T, block string) {
	t.Helper()
	if err := os.Chmod(block, 0); err != nil {
		t.Fatalf("take the permissions off %s: %v", block, err)
	}
	t.Cleanup(func() {
		if _, err := os.Stat(block); !errors.Is(err, os.ErrNotExist) {
			restorePermissions(t, block)
		}
	})
	if f, err := os.Open(block); err == nil {
		f.Close()
		t.Fatalf("%s still opens with no permissions: a process that may read any file cannot make the server's open fail so", block)
	}
}

func restorePermissions(t *testing.T, block string) {
	t.Helper()
	if err := os.Chmod(block, 0o640); err != nil {
		t.Errorf("put the permissions back on %s: %v", block, err)
	}
}

func skipAsRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
}

func unreadableCount(t *testing.T, registry *metrics.Registry, stream, writer string) int64 {
	t.Helper()
	const name = "envoy_unreadable_subject_total"
	series := fmt.Sprintf("%s{stream=%q,writer=%q} ", name, stream, writer)
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		if value, ok := strings.CutPrefix(line, series); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return count
		}
	}
	return 0
}

func publishAt(js nats.JetStreamContext, subject, value string, wrote *[]uint64) func(context.Context, uint64) (*nats.PubAck, error) {
	return func(ctx context.Context, expected uint64) (*nats.PubAck, error) {
		*wrote = append(*wrote, expected)
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return js.PublishMsg(&nats.Msg{Subject: subject, Data: []byte(value)}, nats.ExpectLastSequencePerSubject(expected), nats.Context(ctx))
	}
}

func TestExpectEmptyGuardRefusesAnUnreadableLeaderBlock(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	const bucket, damaged = "envoy_guard_leader", 2
	stream, subject := "KV_"+bucket, "$KV."+bucket+".k1"
	cluster := testnats.StartCluster(t, 3)
	conn, js := guardMember(t, cluster)
	kv := cluster.CreateKeyValue(t, conn, guardBucket(bucket, 3))
	stored, err := kv.Put("k1", []byte("v1"))
	if err != nil {
		t.Fatalf("write k1: %v", err)
	}
	last := rollPastFirstBlock(t, kv)
	cluster.AwaitStreamStored(t, "$G", stream, 3, last)
	block := firstBlock(t, cluster.Servers[damaged], stream)
	cluster.Servers[damaged].Stop(t)
	makeUnopenable(t, block)
	cluster.Servers[damaged].Start(t)
	cluster.AwaitReady(t)
	cluster.AwaitStreamStored(t, "$G", stream, 3, last)
	cluster.MoveStreamLeader(t, stream, damaged)

	registry := metrics.New()
	api := JetStreamAPI{Requests: conn, Unreadable: RegisterUnreadableSubjects(registry, UnreadableSeries{Stream: stream, Writer: guardWriter})}
	for call := int64(1); call <= guardCalls; call++ {
		var wrote []uint64
		_, err := CreateIfAbsent(testwait.Context(t), api, stream, subject, guardWriter, publishAt(js, subject, "v2", &wrote))
		if len(wrote) > 0 {
			t.Fatalf("call %d wrote at expected sequence %v over a record its leader cannot open (answer: %v)", call, wrote, err)
		}
		var unreadable *UnreadableSubjectError
		if !errors.Is(err, ErrUnreadableSubject) || !errors.As(err, &unreadable) {
			t.Fatalf("call %d answered %v, want ErrUnreadableSubject", call, err)
		}
		if unreadable.Stream != stream || unreadable.Subject != subject {
			t.Fatalf("call %d named stream %q and subject %q, want %q and %q", call, unreadable.Stream, unreadable.Subject, stream, subject)
		}
		if got := unreadableCount(t, registry, stream, guardWriter); got != call {
			t.Fatalf("after call %d envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want %d", call, stream, guardWriter, got, call)
		}
	}

	restorePermissions(t, block)
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	if info.State.LastSeq != last {
		t.Errorf("%s's last sequence is %d after the guarded creates, want %d: something was stored", stream, info.State.LastSeq, last)
	}
	held, err := js.GetLastMsg(stream, subject)
	if err != nil {
		t.Fatalf("read k1 from the leader once its block opens again: %v", err)
	}
	if string(held.Data) != "v1" || held.Sequence != stored {
		t.Errorf("k1 holds %q at %d, want v1 at %d", held.Data, held.Sequence, stored)
	}
}

func lonelyBucket(t *testing.T, bucket string) (nats.JetStreamContext, nats.KeyValue, JetStreamAPI) {
	t.Helper()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := js.CreateKeyValue(guardBucket(bucket, 1))
	if err != nil {
		t.Fatalf("create %s: %v", bucket, err)
	}
	return js, kv, JetStreamAPI{Requests: conn}
}

func requireCreatedAt(t *testing.T, js nats.JetStreamContext, api JetStreamAPI, stream, subject string, expected uint64) {
	t.Helper()
	var wrote []uint64
	ack, err := CreateIfAbsent(testwait.Context(t), api, stream, subject, guardWriter, publishAt(js, subject, "created", &wrote))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !slices.Equal(wrote, []uint64{expected}) {
		t.Fatalf("wrote at expected sequences %v, want [%d]", wrote, expected)
	}
	if held, err := js.GetLastMsg(stream, subject); err != nil || string(held.Data) != "created" || held.Sequence != ack.Sequence {
		t.Fatalf("the key holds %v (read error %v), want the create's value at %d", held, err, ack.Sequence)
	}
}

func TestExpectEmptyGuardWritesANeverWrittenKeyAtZero(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_guard_never"
	js, _, api := lonelyBucket(t, bucket)
	requireCreatedAt(t, js, api, "KV_"+bucket, "$KV."+bucket+".never", 0)
}

func TestExpectEmptyGuardWritesADeletedKeyAtItsMarkerRevision(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_guard_removed"
	stream := "KV_" + bucket
	js, kv, api := lonelyBucket(t, bucket)
	for _, row := range []struct {
		name   string
		remove func(key string) error
	}{
		{"deleted", func(key string) error { return kv.Delete(key) }},
		{"purged", func(key string) error { return kv.Purge(key) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			subject := "$KV." + bucket + "." + row.name
			put(t, kv, row.name)
			if err := row.remove(row.name); err != nil {
				t.Fatalf("remove %s: %v", row.name, err)
			}
			requireCreatedAt(t, js, api, stream, subject, lastSequence(t, js, stream, subject))
		})
	}
}

func TestExpectEmptyGuardAnswersKeyExistsForAStoredKey(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_guard_stored"
	stream, subject := "KV_"+bucket, "$KV."+bucket+".held"
	js, kv, api := lonelyBucket(t, bucket)
	held := put(t, kv, "held")
	var wrote []uint64
	_, err := CreateIfAbsent(testwait.Context(t), api, stream, subject, guardWriter, publishAt(js, subject, "created", &wrote))
	if !errors.Is(err, ErrSubjectExists) || len(wrote) > 0 {
		t.Fatalf("answered %v having written at %v, want ErrSubjectExists and no write", err, wrote)
	}
	if got := lastSequence(t, js, stream, subject); got != held {
		t.Fatalf("the key's last sequence is %d, want %d, its value", got, held)
	}
}

func TestExpectEmptyGuardExportsItsSeriesAtZero(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	api := JetStreamAPI{Unreadable: RegisterUnreadableSubjects(registry, UnreadableSeries{Stream: "KV_envoy_guard_series", Writer: guardWriter})}
	requireExported := func(when string, want ...string) {
		t.Helper()
		scrape := strings.Split(string(registry.Text("envoy_unreadable_subject_total")), "\n")
		for _, line := range want {
			if !slices.Contains(scrape, line) {
				t.Fatalf("%s the registry exports\n%s\nwant the line %s", when, strings.Join(scrape, "\n"), line)
			}
		}
	}
	registered := `envoy_unreadable_subject_total{stream="KV_envoy_guard_series",writer="subject_guard_test"} 0`
	requireExported("given the series at its registration,", registered)
	api.RegisterUnreadableSeries(UnreadableSeries{Stream: "KV_envoy_guard_opened", Writer: guardWriter})
	requireExported("after a writer's open names another series,", registered, `envoy_unreadable_subject_total{stream="KV_envoy_guard_opened",writer="subject_guard_test"} 0`)
}

func servedSeries(t *testing.T, registry *metrics.Registry, name string) map[string]float64 {
	t.Helper()
	series := map[string]float64{}
	for _, line := range strings.Split(string(registry.Text(name)), "\n") {
		labels, ok := strings.CutPrefix(line, name+"{")
		if !ok {
			continue
		}
		labels, value, _ := strings.Cut(labels, "} ")
		v, err := strconv.ParseFloat(value, 64)
		if err != nil {
			t.Fatalf("read %s: %q: %v", name, line, err)
		}
		series[labels] = v
	}
	return series
}

func requireGaugeOfCounter(t *testing.T, when string, registry *metrics.Registry, gaugeName, counterName string) {
	t.Helper()
	gauge, counter := servedSeries(t, registry, gaugeName), servedSeries(t, registry, counterName)
	for labels, count := range counter {
		if value, served := gauge[labels]; !served || value != count {
			t.Fatalf("%s %s{%s} reads %g, served %t; want it served at the counter's %g", when, gaugeName, labels, value, served, count)
		}
	}
	for labels := range gauge {
		if _, held := counter[labels]; !held {
			t.Fatalf("%s %s serves {%s}, a series %s does not hold", when, gaugeName, labels, counterName)
		}
	}
}

// envoy_unreadable_subjects serves each series of envoy_unreadable_subject_total, and no other, at
// the counter's value: at 0 from the registration that names the series, and equal to the counter
// after counts. Managed Prometheus keeps the first sample it scrapes of a gauge series, where it
// drops a counter's.
func TestExpectEmptyGuardServesItsCountsAsAGauge(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	guarded, handover := UnreadableSeries{Stream: "KV_envoy_guard_gauge", Writer: guardWriter}, UnreadableSeries{Stream: Stream, Writer: handoverRecordWriter}
	api := JetStreamAPI{Unreadable: RegisterUnreadableSubjects(registry, guarded, handover)}
	requireGauge := func(when string, want map[UnreadableSeries]int64) {
		t.Helper()
		counter := servedSeries(t, registry, "envoy_unreadable_subject_total")
		for series, count := range want {
			labels := fmt.Sprintf("stream=%q,writer=%q", series.Stream, series.Writer)
			if counted, held := counter[labels]; !held || counted != float64(count) {
				t.Fatalf("%s envoy_unreadable_subject_total{%s} reads %g, held %t; want %d", when, labels, counted, held, count)
			}
		}
		requireGaugeOfCounter(t, when, registry, "envoy_unreadable_subjects", "envoy_unreadable_subject_total")
	}
	requireGauge("at its registration,", map[UnreadableSeries]int64{guarded: 0, handover: 0})
	for range 3 {
		api.Unreadable.Inc(unreadableLabels(guarded.Stream, guarded.Writer)...)
	}
	api.Unreadable.Inc(unreadableLabels(handover.Stream, handover.Writer)...)
	requireGauge("after counts,", map[UnreadableSeries]int64{guarded: 3, handover: 1})
	opened := UnreadableSeries{Stream: "KV_envoy_guard_opened", Writer: guardWriter}
	api.RegisterUnreadableSeries(opened)
	requireGauge("after a writer's open names another series,", map[UnreadableSeries]int64{guarded: 3, handover: 1, opened: 0})
}

func TestExpectEmptyGuardReadSubjectAnswersEachState(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	const bucket = "envoy_guard_reads"
	stream := "KV_" + bucket
	subject := func(key string) string { return "$KV." + bucket + "." + key }
	server, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := js.CreateKeyValue(guardBucket(bucket, 1))
	if err != nil {
		t.Fatalf("create %s: %v", bucket, err)
	}
	value := put(t, kv, "value")
	put(t, kv, "deleted")
	if err := kv.Delete("deleted"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	deleted := lastSequence(t, js, stream, subject("deleted"))
	put(t, kv, "purged")
	if err := kv.Purge("purged"); err != nil {
		t.Fatalf("purge: %v", err)
	}
	purged := lastSequence(t, js, stream, subject("purged"))
	rollPastFirstBlock(t, kv)

	registry := metrics.New()
	recorder := &prefixedRequests{conn: conn}
	api := JetStreamAPI{Requests: recorder, Prefix: guardPrefix, Unreadable: RegisterUnreadableSubjects(registry)}
	for _, row := range []struct {
		key  string
		want SubjectRead
	}{
		{"never", SubjectRead{}},
		{"value", SubjectRead{Listed: true, Seq: value, Value: "v1"}},
		{"deleted", SubjectRead{Listed: true, Seq: deleted, Marker: true}},
		{"purged", SubjectRead{Listed: true, Seq: purged, Marker: true}},
	} {
		got, err := ReadSubject(testwait.Context(t), api, stream, subject(row.key), guardWriter)
		if err != nil || got != row.want {
			t.Errorf("ReadSubject(%s) = %+v, %v; want %+v", row.key, got, err, row.want)
		}
	}
	if _, err := ReadSubject(testwait.Context(t), api, "KV_absent", subject("value"), guardWriter); !errors.Is(err, nats.ErrStreamNotFound) || errors.Is(err, ErrUnreadableSubject) {
		t.Errorf("ReadSubject of a stream that is not there answered %v, want nats.ErrStreamNotFound", err)
	}
	if got := unreadableCount(t, registry, "KV_absent", guardWriter) + unreadableCount(t, registry, stream, guardWriter); got != 0 {
		t.Errorf("reads of readable subjects counted %d unreadable, want 0", got)
	}

	block := firstBlock(t, server, stream)
	server.Stop(t)
	makeUnopenable(t, block)
	server.Start(t)
	recorder.reconnect(t, url)
	_, err = ReadSubject(testwait.Context(t), api, stream, subject("value"), guardWriter)
	var unreadable *UnreadableSubjectError
	if !errors.Is(err, ErrUnreadableSubject) || !errors.As(err, &unreadable) || unreadable.Stream != stream || unreadable.Subject != subject("value") {
		t.Errorf("ReadSubject of a record its server cannot open answered %v, want ErrUnreadableSubject naming %s and %s", err, stream, subject("value"))
	}
	if got := unreadableCount(t, registry, stream, guardWriter); got != 1 {
		t.Errorf("envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want 1", stream, guardWriter, got)
	}

	for _, sent := range recorder.sent() {
		kind, ok := strings.CutPrefix(sent, guardPrefix+".")
		if !ok || !strings.HasPrefix(kind, "STREAM.INFO.") && !strings.HasPrefix(kind, "STREAM.MSG.GET.") {
			t.Errorf("ReadSubject sent %s, want only %s.STREAM.INFO.<stream> and %s.STREAM.MSG.GET.<stream>", sent, guardPrefix, guardPrefix)
		}
	}
}

func guardMember(t *testing.T, cluster *testnats.Cluster) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on member %s: %v", cluster.Name(0), err)
	}
	return conn, js
}

func replicatedStream(t *testing.T, stream, subject string) (*nats.Conn, nats.JetStreamContext, uint64) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	conn, js := guardMember(t, cluster)
	cluster.CreateStream(t, nats.StreamConfig{Name: stream, Subjects: []string{subject}, Replicas: 3, Storage: nats.FileStorage})
	cluster.AwaitStream(t, stream, subject)
	stored, err := js.Publish(subject, []byte("v1"))
	if err != nil {
		t.Fatalf("publish to %s: %v", subject, err)
	}
	return conn, js, stored.Sequence
}

func TestExpectEmptyGuardWritesAtZeroWhenTheLastMessageLeavesBetweenReads(t *testing.T) {
	t.Parallel()
	const stream, subject = "GUARD_LEFT", "guard.left.k1"
	conn, js, stored := replicatedStream(t, stream, subject)
	registry := metrics.New()
	requests := &hookedRequests{conn: conn, after: map[int]func() error{
		1: func() error { return js.DeleteMsg(stream, stored) },
	}}
	api := JetStreamAPI{Requests: requests, Unreadable: RegisterUnreadableSubjects(registry, UnreadableSeries{Stream: stream, Writer: guardWriter})}
	var wrote []uint64
	created, err := CreateIfAbsent(testwait.Context(t), api, stream, subject, guardWriter, publishAt(js, subject, "v2", &wrote))
	if err != nil {
		t.Fatalf("create over a subject that left between the guard's reads: %v", err)
	}
	if !slices.Equal(wrote, []uint64{0}) {
		t.Fatalf("wrote at expected sequences %v, want [0]", wrote)
	}
	if got := unreadableCount(t, registry, stream, guardWriter); got != 0 {
		t.Fatalf("envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want 0", stream, guardWriter, got)
	}
	if held, err := js.GetLastMsg(stream, subject); err != nil || string(held.Data) != "v2" || held.Sequence != created.Sequence {
		t.Fatalf("the subject holds %v (read error %v), want the create's v2 at %d", held, err, created.Sequence)
	}
	requests.requireSent(t, stream, "STREAM.INFO", "STREAM.MSG.GET", "STREAM.INFO")
}

func TestExpectEmptyGuardAnswersKeyExistsWhenAWriteRacesTheThirdRead(t *testing.T) {
	t.Parallel()
	const stream, subject = "GUARD_RACED", "guard.raced.k1"
	conn, js, stored := replicatedStream(t, stream, subject)
	registry := metrics.New()
	var raced uint64
	requests := &hookedRequests{conn: conn, after: map[int]func() error{
		1: func() error { return js.DeleteMsg(stream, stored) },
		2: func() error {
			ack, err := js.Publish(subject, []byte("racing"))
			if err == nil {
				raced = ack.Sequence
			}
			return err
		},
	}}
	api := JetStreamAPI{Requests: requests, Unreadable: RegisterUnreadableSubjects(registry, UnreadableSeries{Stream: stream, Writer: guardWriter})}
	var wrote []uint64
	_, err := CreateIfAbsent(testwait.Context(t), api, stream, subject, guardWriter, publishAt(js, subject, "v2", &wrote))
	if !errors.Is(err, ErrSubjectExists) || len(wrote) > 0 {
		t.Fatalf("answered %v having written at %v, want ErrSubjectExists and no write", err, wrote)
	}
	if got := unreadableCount(t, registry, stream, guardWriter); got != 0 {
		t.Fatalf("envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want 0", stream, guardWriter, got)
	}
	if got := lastSequence(t, js, stream, subject); got != raced {
		t.Fatalf("the subject's last sequence is %d, want %d, the racing write's", got, raced)
	}
	requests.requireSent(t, stream, "STREAM.INFO", "STREAM.MSG.GET", "STREAM.INFO", "STREAM.MSG.GET")
}

func TestExpectEmptyGuardAnswersAnotherNotFoundAsItIs(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_guard_stream_left"
	stream, subject := "KV_"+bucket, "$KV."+bucket+".k1"
	js, kv, api := lonelyBucket(t, bucket)
	put(t, kv, "k1")
	registry := metrics.New()
	requests := &hookedRequests{conn: api.Requests.(*nats.Conn), after: map[int]func() error{
		1: func() error { return js.DeleteStream(stream) },
	}}
	api = JetStreamAPI{Requests: requests, Unreadable: RegisterUnreadableSubjects(registry)}
	_, err := ReadSubject(testwait.Context(t), api, stream, subject, guardWriter)
	if !errors.Is(err, jetstream.ErrStreamNotFound) || errors.Is(err, ErrUnreadableSubject) {
		t.Errorf("ReadSubject of a stream that left before its message was read = %v, want jetstream.ErrStreamNotFound", err)
	}
	if got := unreadableCount(t, registry, stream, guardWriter); got != 0 {
		t.Errorf("envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want 0", stream, guardWriter, got)
	}
	requests.requireSent(t, stream, "STREAM.INFO", "STREAM.MSG.GET")
}

type hookedRequests struct {
	conn  *nats.Conn
	after map[int]func() error
	sent  []string
}

func (h *hookedRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	h.sent = append(h.sent, subject)
	answer, err := h.conn.RequestWithContext(ctx, subject, data)
	hook, ok := h.after[len(h.sent)]
	if err != nil || !ok {
		return answer, err
	}
	delete(h.after, len(h.sent))
	if err := hook(); err != nil {
		return nil, fmt.Errorf("change the stream after request %d, to %s: %w", len(h.sent), subject, err)
	}
	return answer, nil
}

func (h *hookedRequests) requireSent(t *testing.T, stream string, kinds ...string) {
	t.Helper()
	want := make([]string, len(kinds))
	for i, kind := range kinds {
		want[i] = "$JS.API." + kind + "." + stream
	}
	if !slices.Equal(h.sent, want) || len(h.after) > 0 {
		t.Fatalf("the guard sent %v, leaving the hooks after requests %v unrun; want %v", h.sent, slices.Sorted(maps.Keys(h.after)), want)
	}
}

func TestExpectEmptyGuardReadsAgainWhenTheLeaderFindsNoMessage(t *testing.T) {
	t.Parallel()
	const stream, subject = "GUARD_SCRIPTED", "guard.scripted.k1"
	const (
		info = "$JS.API.STREAM.INFO." + stream
		get  = "$JS.API.STREAM.MSG.GET." + stream

		noMessage = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	)
	listed := InfoOf(stream, `"total":1,"state":{"messages":1,"subjects":{"guard.scripted.k1":1}},"cluster":{"leader":"n1"}`)
	notListed := InfoOf(stream, `"total":0,"state":{"messages":0},"cluster":{"leader":"n1"}`)
	message := func(header string) string {
		answer, err := json.Marshal(map[string]any{"message": map[string]any{"subject": subject, "seq": 9, "hdrs": []byte(header)}})
		if err != nil {
			t.Fatalf("encode a message answer: %v", err)
		}
		return string(answer)
	}
	other := InfoOf("OTHER", `"total":0,"state":{"messages":0},"cluster":{"leader":"n1"}`)
	for _, row := range []struct {
		name       string
		answers    []string
		sent       []string
		want       SubjectRead
		unreadable bool
	}{
		{"a subject no longer listed left between the reads",
			[]string{listed, noMessage, notListed}, []string{info, get, info}, SubjectRead{}, false},
		{"a value a racing write stored after the read",
			[]string{listed, noMessage, listed, message("")}, []string{info, get, info, get}, SubjectRead{Listed: true, Seq: 9}, false},
		{"a delete marker a racing write stored after the read",
			[]string{listed, noMessage, listed, message("NATS/1.0\r\nKV-Operation: DEL\r\n\r\n")}, []string{info, get, info, get}, SubjectRead{Listed: true, Seq: 9, Marker: true}, false},
		{"a subject still listed whose message is still not found is unreadable",
			[]string{listed, noMessage, listed, noMessage}, []string{info, get, info, get}, SubjectRead{}, true},
		{"a value behind the answer about another stream",
			[]string{other, listed, message("")}, []string{info, info, get}, SubjectRead{Listed: true, Seq: 9}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			registry := metrics.New()
			requests := &scriptedRequests{answers: row.answers}
			api := JetStreamAPI{Requests: requests, Unreadable: RegisterUnreadableSubjects(registry)}
			got, err := ReadSubject(testwait.Context(t), api, stream, subject, guardWriter)
			if !slices.Equal(requests.sent, row.sent) {
				t.Fatalf("ReadSubject sent %v, want %v", requests.sent, row.sent)
			}
			count := unreadableCount(t, registry, stream, guardWriter)
			if row.unreadable {
				if !errors.Is(err, ErrUnreadableSubject) || count != 1 {
					t.Fatalf("ReadSubject = %+v, %v with %d counted; want ErrUnreadableSubject counted once", got, err, count)
				}
				return
			}
			if err != nil || got != row.want || count != 0 {
				t.Fatalf("ReadSubject = %+v, %v with %d counted; want %+v, uncounted", got, err, count, row.want)
			}
		})
	}
}

type scriptedRequests struct {
	answers []string
	sent    []string
}

func (s *scriptedRequests) RequestWithContext(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
	s.sent = append(s.sent, subject)
	if len(s.answers) == 0 {
		return nil, fmt.Errorf("no answer scripted for request %d, to %s", len(s.sent), subject)
	}
	answer := s.answers[0]
	s.answers = s.answers[1:]
	return &nats.Msg{Subject: subject, Data: []byte(answer)}, nil
}

const guardPrefix = "$JS.guard.API"

type prefixedRequests struct {
	mu       sync.Mutex
	conn     *nats.Conn
	subjects []string
}

func (p *prefixedRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	p.mu.Lock()
	p.subjects = append(p.subjects, subject)
	conn := p.conn
	p.mu.Unlock()
	if rest, ok := strings.CutPrefix(subject, guardPrefix); ok {
		subject = "$JS.API" + rest
	}
	return conn.RequestWithContext(ctx, subject, data)
}

func (p *prefixedRequests) reconnect(t *testing.T, url string) {
	t.Helper()
	conn := testnats.Connect(t, url)
	p.mu.Lock()
	p.conn = conn
	p.mu.Unlock()
}

func (p *prefixedRequests) sent() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.subjects)
}

func put(t *testing.T, kv nats.KeyValue, key string) uint64 {
	t.Helper()
	revision, err := kv.Put(key, []byte("v1"))
	if err != nil {
		t.Fatalf("write %s: %v", key, err)
	}
	return revision
}

func lastSequence(t *testing.T, js nats.JetStreamContext, stream, subject string) uint64 {
	t.Helper()
	msg, err := js.GetLastMsg(stream, subject)
	if err != nil {
		t.Fatalf("read %s's last message: %v", subject, err)
	}
	return msg.Sequence
}
