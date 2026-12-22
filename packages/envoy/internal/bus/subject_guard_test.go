package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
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

// guardWriter is the writer label of the guard's reads in these tests.
const guardWriter = "subject_guard_test"

// guardCalls is how many times the damaged leader's test runs the guarded create. A direct get is
// answered by any copy of the stream, so a guard that read the record through one would pass a
// single call whenever the damaged leader happened to answer it; it passes every call only by
// chance of one in 3^guardCalls.
const guardCalls = 12

// guardBucket is a bucket whose stream rolls to a new message block every 32,000 bytes, the
// smallest block nats-server makes, which it picks for a MaxBytes of 100,000 (filestore.go
// dynBlkSize).
func guardBucket(bucket string, replicas int) *nats.KeyValueConfig {
	return &nats.KeyValueConfig{Bucket: bucket, History: 1, MaxBytes: 100_000, Replicas: replicas, Storage: nats.FileStorage}
}

// rollPastFirstBlock writes a filler key until the bucket's first message block is full, so the
// keys written before it stay in 1.blk while the stream writes on in a later block, and returns
// the stream's last sequence. A server reads its last block as it starts (filestore.go
// recoverFullState, lastChecksum), so only an earlier block stays unread after a restart until a
// read of a message in it opens it.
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

// firstBlock is the path of stream's first message block in server's store, which holds the keys
// written before rollPastFirstBlock; the test fails unless the stream has rolled past it.
func firstBlock(t *testing.T, server *testnats.Server, stream string) string {
	t.Helper()
	messages := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", stream, "msgs")
	if _, err := os.Stat(filepath.Join(messages, "2.blk")); err != nil {
		t.Fatalf("stream %s on %s has not rolled past its first block: %v", stream, server.Name(), err)
	}
	return filepath.Join(messages, "1.blk")
}

// makeUnopenable takes every permission off block, a stopped server's message block, so the
// server's open of it fails with "permission denied", and puts them back when the test ends. The
// server's load returns that error as it is (filestore.go loadBlock, loadMsgsWithLock), and its
// read of a subject's last sequence drops it. A missing block instead makes it rebuild the block's
// state, and a block whose record fails its checksum still opens, so the subject's last sequence
// is found and the write refused. The test fails where this process can still open the block.
func makeUnopenable(t *testing.T, block string) {
	t.Helper()
	if err := os.Chmod(block, 0); err != nil {
		t.Fatalf("take the permissions off %s: %v", block, err)
	}
	t.Cleanup(func() { restorePermissions(t, block) })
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

// skipAsRoot skips a test that makes a block unopenable (makeUnopenable) where this process runs as
// root, which opens a file whatever its permissions.
func skipAsRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
}

// unreadableCount is what registry's envoy_unreadable_subject_total holds for stream and writer, 0
// where it holds no such series.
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

// publishAt is a guarded create's write of value to subject through js, at the expected last
// subject sequence the guard hands it, recording each sequence it was handed in wrote.
func publishAt(js nats.JetStreamContext, subject, value string, wrote *[]uint64) func(context.Context, uint64) (*nats.PubAck, error) {
	return func(ctx context.Context, expected uint64) (*nats.PubAck, error) {
		*wrote = append(*wrote, expected)
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return js.PublishMsg(&nats.Msg{Subject: subject, Data: []byte(value)}, nats.ExpectLastSequencePerSubject(expected), nats.Context(ctx))
	}
}

// The leader-only damage: a bucket of three copies whose stream leader cannot open the message
// block that holds the key, while both followers can. nats-server v2.15.4's leader takes a write
// that expects the key to hold nothing, its followers apply it and the key's value is replaced,
// while the leader disables JetStream (nats-io/nats-server#9072). The guarded create stores
// nothing, answers ErrUnreadableSubject naming the stream and the subject, and counts each call on
// envoy_unreadable_subject_total. Its controls are guards that read only the filtered STREAM.INFO,
// only STREAM.MSG.GET, or the record with a direct get, each of which fails here.
func TestExpectEmptyGuardRefusesAnUnreadableLeaderBlock(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	const bucket, damaged = "envoy_guard_leader", 2
	stream, subject := "KV_"+bucket, "$KV."+bucket+".k1"
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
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
	api := JetStreamAPI{Requests: conn, Unreadable: RegisterUnreadableSubjects(registry)}
	api.RegisterUnreadableSeries(stream, guardWriter)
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

// lonelyBucket is bucket, of one copy, on a lone server of its own, with the JetStream context and
// the guard's api over one connection to that server.
func lonelyBucket(t *testing.T, bucket string) (nats.JetStreamContext, nats.KeyValue, JetStreamAPI) {
	t.Helper()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := js.CreateKeyValue(guardBucket(bucket, 1))
	if err != nil {
		t.Fatalf("create %s: %v", bucket, err)
	}
	return js, kv, JetStreamAPI{Requests: conn}
}

// requireCreatedAt makes a guarded create of subject in stream and fails the test unless it wrote
// once, at expected, and the subject now holds what it wrote.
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

// A guarded create of a key never written writes once, expecting the key's last sequence to be 0.
func TestExpectEmptyGuardWritesANeverWrittenKeyAtZero(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_guard_never"
	js, _, api := lonelyBucket(t, bucket)
	requireCreatedAt(t, js, api, "KV_"+bucket, "$KV."+bucket+".never", 0)
}

// A guarded create of a key whose last message is a delete or a purge marker writes once, at the
// marker's own sequence, as nats.go's KV Create writes over a marker.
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

// A guarded create of a key that holds a value calls no write and answers ErrSubjectExists, which
// its caller maps to its own key-exists answer; the key keeps its value.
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

// A caller that registers its stream and writer at its start exports their series at 0 before any
// read, so an alert on the series' first increase sees the first unreadable record.
func TestExpectEmptyGuardExportsItsSeriesAtZero(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	api := JetStreamAPI{Unreadable: RegisterUnreadableSubjects(registry)}
	api.RegisterUnreadableSeries("KV_envoy_guard_series", guardWriter)
	want := `envoy_unreadable_subject_total{stream="KV_envoy_guard_series",writer="subject_guard_test"} 0`
	scrape := string(registry.Text("envoy_unreadable_subject_total"))
	if !slices.Contains(strings.Split(scrape, "\n"), want) {
		t.Fatalf("a fresh registry exports\n%s\nwant the line %s", scrape, want)
	}
}

// ReadSubject answers each state a subject can be in: not listed in the leader's index, a value,
// a delete or a purge marker, and a record the leader lists but cannot open, which it alone counts.
// A stream that is not there is the server's own error, uncounted. Every request goes to the
// prefix the api names and is a filtered STREAM.INFO or a STREAM.MSG.GET, never a direct get.
func TestExpectEmptyGuardReadSubjectAnswersEachState(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	const bucket = "envoy_guard_reads"
	stream := "KV_" + bucket
	subject := func(key string) string { return "$KV." + bucket + "." + key }
	server, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream()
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
		{"value", SubjectRead{Listed: true, Seq: value}},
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

// replicatedStream is stream, of three copies on a cluster of its own and with no KV markers,
// holding one message on subject, with a connection to the cluster and that message's sequence.
func replicatedStream(t *testing.T, stream, subject string) (*nats.Conn, nats.JetStreamContext, uint64) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	cluster.CreateStream(t, nats.StreamConfig{Name: stream, Subjects: []string{subject}, Replicas: 3, Storage: nats.FileStorage})
	cluster.AwaitStream(t, stream, subject)
	stored, err := js.Publish(subject, []byte("v1"))
	if err != nil {
		t.Fatalf("publish to %s: %v", subject, err)
	}
	return conn, js, stored.Sequence
}

// A subject whose last message leaves the stream between the guard's index read and its read of
// the message, as one that expires by its age or that a filtered purge removes, leaves the
// leader's index too. The guard reads the index again, finds the subject gone, and the create
// writes at 0, counting nothing. Its control is a guard that counts the read's "no message found"
// at once, which refuses that create as unreadable.
func TestExpectEmptyGuardWritesAtZeroWhenTheLastMessageLeavesBetweenReads(t *testing.T) {
	t.Parallel()
	const stream, subject = "GUARD_LEFT", "guard.left.k1"
	conn, js, stored := replicatedStream(t, stream, subject)
	registry := metrics.New()
	requests := &hookedRequests{conn: conn, after: map[int]func() error{
		1: func() error { return js.DeleteMsg(stream, stored) },
	}}
	api := JetStreamAPI{Requests: requests, Unreadable: RegisterUnreadableSubjects(registry)}
	api.RegisterUnreadableSeries(stream, guardWriter)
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

// A subject whose last message leaves after the guard's index read is written again by a racing
// write that lands after the guard's read of the message and before its third read, the index's
// second, which so lists it. The guard reads the message once more and finds the racing write, so
// the create answers ErrSubjectExists, writes nothing and counts nothing. Its control is a guard
// that counts a subject still listed at the third read at once, which refuses that create as
// unreadable.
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
	api := JetStreamAPI{Requests: requests, Unreadable: RegisterUnreadableSubjects(registry)}
	api.RegisterUnreadableSeries(stream, guardWriter)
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

// hookedRequests sends each request over conn and, once the request numbered n (from 1) is
// answered, runs after[n] before it hands that answer back: a change to the stream that lands
// between two of the guard's reads.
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

// requireSent fails the test unless h was asked exactly the requests of stream's JetStream API
// kinds names, in order, and ran every hook.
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

// When the leader finds no message on a subject its index listed, ReadSubject reads the index once
// more: a subject no longer listed left between the reads and holds nothing. A subject still
// listed is read once more: a message a racing write stored is answered as a value or a marker,
// and no message again is a record the leader cannot read, the one answer counted.
func TestExpectEmptyGuardReadsAgainWhenTheLeaderFindsNoMessage(t *testing.T) {
	t.Parallel()
	const stream, subject = "GUARD_SCRIPTED", "guard.scripted.k1"
	const (
		info = "$JS.API.STREAM.INFO." + stream
		get  = "$JS.API.STREAM.MSG.GET." + stream

		listed    = `{"total":1,"state":{"messages":1,"subjects":{"guard.scripted.k1":1}},"cluster":{"leader":"n1"}}`
		notListed = `{"total":0,"state":{"messages":0},"cluster":{"leader":"n1"}}`
		noMessage = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	)
	message := func(header string) string {
		answer, err := json.Marshal(map[string]any{"message": map[string]any{"subject": subject, "seq": 9, "hdrs": []byte(header)}})
		if err != nil {
			t.Fatalf("encode a message answer: %v", err)
		}
		return string(answer)
	}
	for _, row := range []struct {
		name    string
		answers []string
		sent    []string
		want    SubjectRead
		// unreadable is an answer of ErrUnreadableSubject, counted once.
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

// ReadSubjectMessage answers, beside what ReadSubject answers, the message the get that answered
// returned, its subject, headers, data, sequence and stored time, and the stream's last sequence in
// the filtered STREAM.INFO that decided the answer: the first's where the subject is not listed or
// its message is read at once, the second's where the leader first found no message. Each path
// sends exactly its requests, and only the unreadable one counts.
func TestReadSubjectMessageCarriesTheAnsweringGetsValueAndTheDecidingLastSequence(t *testing.T) {
	t.Parallel()
	const stream, subject = "GUARD_MESSAGE", "guard.message.k1"
	const (
		info = "$JS.API.STREAM.INFO." + stream
		get  = "$JS.API.STREAM.MSG.GET." + stream

		noMessage = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
		deleted   = "NATS/1.0\r\nKV-Operation: DEL\r\n\r\n"
		named     = "NATS/1.0\r\nEnvoy-Origin-Project: INFRA\r\n\r\n"
	)
	stored := time.Date(2026, 12, 21, 1, 2, 3, 4, time.UTC)
	index := func(listed bool, last uint64) string {
		subjects := ""
		if listed {
			subjects = fmt.Sprintf(`,"subjects":{%q:1}`, subject)
		}
		return fmt.Sprintf(`{"total":1,"state":{"messages":1,"last_seq":%d%s},"cluster":{"leader":"n1"}}`, last, subjects)
	}
	message := func(seq uint64, header, data string) string {
		held := map[string]any{"subject": subject, "seq": seq, "hdrs": []byte(header), "time": stored}
		if data != "" {
			// nats-server leaves an empty body out of its answer (StoredMsg's data is omitempty).
			held["data"] = []byte(data)
		}
		answer, err := json.Marshal(map[string]any{"message": held})
		if err != nil {
			t.Fatalf("encode a message answer: %v", err)
		}
		return string(answer)
	}
	for _, row := range []struct {
		name    string
		answers []string
		sent    []string
		want    SubjectMessageRead
		// unreadable is an answer of ErrUnreadableSubject, counted once.
		unreadable bool
	}{
		{"a subject not listed", []string{index(false, 5)}, []string{info},
			SubjectMessageRead{LastSeq: 5}, false},
		{"a value", []string{index(true, 12), message(9, "", "v1")}, []string{info, get},
			SubjectMessageRead{Read: SubjectRead{Listed: true, Seq: 9}, Message: SubjectMessage{Subject: subject, Data: []byte("v1"), Sequence: 9, Time: stored}, LastSeq: 12}, false},
		{"a value with headers", []string{index(true, 12), message(9, named, "v1")}, []string{info, get},
			SubjectMessageRead{Read: SubjectRead{Listed: true, Seq: 9}, Message: SubjectMessage{Subject: subject, Header: map[string][]string{"Envoy-Origin-Project": {"INFRA"}}, Data: []byte("v1"), Sequence: 9, Time: stored}, LastSeq: 12}, false},
		{"a delete marker", []string{index(true, 12), message(9, deleted, "")}, []string{info, get},
			SubjectMessageRead{Read: SubjectRead{Listed: true, Seq: 9, Marker: true}, Message: SubjectMessage{Subject: subject, Header: map[string][]string{"KV-Operation": {"DEL"}}, Sequence: 9, Time: stored}, LastSeq: 12}, false},
		{"a subject no longer listed left between the reads", []string{index(true, 9), noMessage, index(false, 10)}, []string{info, get, info},
			SubjectMessageRead{LastSeq: 10}, false},
		{"a value a racing write stored after the read", []string{index(true, 9), noMessage, index(true, 11), message(11, "", "v2")}, []string{info, get, info, get},
			SubjectMessageRead{Read: SubjectRead{Listed: true, Seq: 11}, Message: SubjectMessage{Subject: subject, Data: []byte("v2"), Sequence: 11, Time: stored}, LastSeq: 11}, false},
		{"a subject still listed whose message is still not found is unreadable", []string{index(true, 9), noMessage, index(true, 9), noMessage}, []string{info, get, info, get},
			SubjectMessageRead{}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			registry := metrics.New()
			requests := &scriptedRequests{answers: row.answers}
			api := JetStreamAPI{Requests: requests, Unreadable: RegisterUnreadableSubjects(registry)}
			got, err := ReadSubjectMessage(testwait.Context(t), api, stream, subject, guardWriter)
			if !slices.Equal(requests.sent, row.sent) {
				t.Fatalf("ReadSubjectMessage sent %v, want %v", requests.sent, row.sent)
			}
			count := unreadableCount(t, registry, stream, guardWriter)
			if row.unreadable {
				if !errors.Is(err, ErrUnreadableSubject) || count != 1 {
					t.Fatalf("ReadSubjectMessage = %+v, %v with %d counted; want ErrUnreadableSubject counted once", got, err, count)
				}
				return
			}
			at := got.Message.Time
			got.Message.Time = row.want.Message.Time
			if err != nil || !reflect.DeepEqual(got, row.want) || !at.Equal(row.want.Message.Time) || count != 0 {
				t.Fatalf("ReadSubjectMessage = %+v stored at %v, %v with %d counted; want %+v, uncounted", got, at, err, count, row.want)
			}
		})
	}
}

// scriptedRequests answers each request with the next of its answers and records each subject it
// was asked.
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

// The guard's script of a subject that its leader does not list, lists with no readable message,
// and lists with a value at sequence 9.
const (
	refusedStream  = "GUARD_REFUSED"
	refusedSubject = "guard.refused.k1"
	refusedInfo    = "$JS.API.STREAM.INFO." + refusedStream
	refusedGet     = "$JS.API.STREAM.MSG.GET." + refusedStream

	refusedListed    = `{"total":1,"state":{"messages":1,"subjects":{"guard.refused.k1":1}},"cluster":{"leader":"n1"}}`
	refusedNotListed = `{"total":0,"state":{"messages":0},"cluster":{"leader":"n1"}}`
	refusedNoMessage = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	refusedValue     = `{"message":{"subject":"guard.refused.k1","seq":9}}`
)

// wrongLastSequence is a refused write's answer as storeOnce makes it: ErrWrongLastSequence beside
// the stream's refusal of code with description.
func wrongLastSequence(code jetstream.ErrorCode, description string) error {
	return fmt.Errorf("bus: write k1: %w: %w", ErrWrongLastSequence, &jetstream.APIError{Code: 400, ErrorCode: code, Description: description})
}

// refusedCreate makes a guarded create of refusedSubject over requests whose write answers refusal,
// and answers the sequences the write was handed, the requests the guard sent after the write, and
// the create's error.
func refusedCreate(t *testing.T, api JetStreamAPI, requests *scriptedRequests, refusal error) ([]uint64, []string, error) {
	t.Helper()
	var wrote []uint64
	before := -1
	_, err := CreateIfAbsent(testwait.Context(t), api, refusedStream, refusedSubject, guardWriter, func(_ context.Context, expected uint64) (struct{}, error) {
		wrote = append(wrote, expected)
		before = len(requests.sent)
		return struct{}{}, refusal
	})
	if before < 0 {
		return wrote, nil, err
	}
	return wrote, requests.sent[before:], err
}

// A write that the stream refuses as wrong last sequence, by 10164 or by a 10071 that names a
// sequence above 0, decides nothing about the subject: another writer's value, this writer's own
// earlier attempt whose answer was lost and a write still in flight are each refused so. The guard
// reads the subject once more before it answers: a value then is ErrSubjectExists naming its
// sequence, a record the leader cannot read is ErrUnreadableSubject, and a subject holding no value
// is the write's own refusal as ErrCreateUnknown, never a write done.
func TestExpectEmptyGuardReadsAgainAfterAWrongLastSequence(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct {
		name string
		err  error
	}{
		{"10164", wrongLastSequence(jetstream.JSErrCodeStreamWrongLastSequenceConstant, "wrong last sequence")},
		{"10071 at 7", wrongLastSequence(jetstream.JSErrCodeStreamWrongLastSequence, "wrong last sequence: 7")},
	} {
		for _, reread := range []struct {
			name    string
			answers []string
			sent    []string
			check   func(t *testing.T, err error, unreadable int64)
		}{
			{"a value", []string{refusedListed, refusedValue}, []string{refusedInfo, refusedGet}, func(t *testing.T, err error, unreadable int64) {
				var exists *SubjectExistsError
				if !errors.Is(err, ErrSubjectExists) || !errors.As(err, &exists) || errors.Is(err, ErrCreateUnknown) || unreadable != 0 {
					t.Fatalf("answered %v with %d counted unreadable, want ErrSubjectExists, uncounted", err, unreadable)
				}
				if exists.Stream != refusedStream || exists.Subject != refusedSubject || exists.Seq != 9 {
					t.Fatalf("ErrSubjectExists names stream %q, subject %q at %d; want %q, %q at 9", exists.Stream, exists.Subject, exists.Seq, refusedStream, refusedSubject)
				}
			}},
			{"an unreadable record", []string{refusedListed, refusedNoMessage, refusedListed, refusedNoMessage}, []string{refusedInfo, refusedGet, refusedInfo, refusedGet}, func(t *testing.T, err error, unreadable int64) {
				var named *UnreadableSubjectError
				if !errors.As(err, &named) || errors.Is(err, ErrSubjectExists) || errors.Is(err, ErrCreateUnknown) || unreadable != 1 {
					t.Fatalf("answered %v with %d counted unreadable, want ErrUnreadableSubject counted once", err, unreadable)
				}
				if named.Stream != refusedStream || named.Subject != refusedSubject {
					t.Fatalf("ErrUnreadableSubject names stream %q and subject %q, want %q and %q", named.Stream, named.Subject, refusedStream, refusedSubject)
				}
			}},
			{"nothing", []string{refusedNotListed}, []string{refusedInfo}, func(t *testing.T, err error, unreadable int64) {
				if !errors.Is(err, ErrCreateUnknown) || !errors.Is(err, ErrWrongLastSequence) || errors.Is(err, ErrSubjectExists) || errors.Is(err, ErrUnreadableSubject) || unreadable != 0 {
					t.Fatalf("answered %v with %d counted unreadable, want the write's refusal as ErrCreateUnknown, uncounted", err, unreadable)
				}
			}},
		} {
			t.Run(refusal.name+", then "+reread.name, func(t *testing.T) {
				registry := metrics.New()
				requests := &scriptedRequests{answers: append([]string{refusedNotListed}, reread.answers...)}
				api := JetStreamAPI{Requests: requests, Unreadable: RegisterUnreadableSubjects(registry)}
				wrote, after, err := refusedCreate(t, api, requests, refusal.err)
				if !slices.Equal(wrote, []uint64{0}) {
					t.Fatalf("wrote at expected sequences %v, want [0]", wrote)
				}
				if !slices.Equal(after, reread.sent) {
					t.Fatalf("after the refused write the guard sent %v, want one read of the subject, %v", after, reread.sent)
				}
				reread.check(t, err, unreadableCount(t, registry, refusedStream, guardWriter))
			})
		}
	}
}

// A write at sequence 0 that the stream refuses with a 10071 naming sequence 0 was refused by a read
// of the subject that failed at the leader, since a stored message names a sequence above 0. The
// guard answers ErrUnreadableSubject naming the stream and the subject, and reads nothing after the
// write.
func TestExpectEmptyGuardAnswersA10071AtSequenceZeroAsUnreadable(t *testing.T) {
	t.Parallel()
	requests := &scriptedRequests{answers: []string{refusedNotListed}}
	wrote, after, err := refusedCreate(t, JetStreamAPI{Requests: requests}, requests, wrongLastSequence(jetstream.JSErrCodeStreamWrongLastSequence, "wrong last sequence: 0"))
	if !slices.Equal(wrote, []uint64{0}) {
		t.Fatalf("wrote at expected sequences %v, want [0]", wrote)
	}
	var unreadable *UnreadableSubjectError
	if !errors.As(err, &unreadable) || errors.Is(err, ErrSubjectExists) || errors.Is(err, ErrCreateUnknown) {
		t.Fatalf("a 10071 at sequence 0 answered %v, want ErrUnreadableSubject", err)
	}
	if unreadable.Stream != refusedStream || unreadable.Subject != refusedSubject {
		t.Fatalf("ErrUnreadableSubject names stream %q and subject %q, want %q and %q", unreadable.Stream, unreadable.Subject, refusedStream, refusedSubject)
	}
	if len(after) > 0 {
		t.Fatalf("after a 10071 at sequence 0 the guard sent %v, want no read", after)
	}
}

// guardPrefix is the JetStream API prefix the read test's api names, which prefixedRequests sends
// to the server's own $JS.API.
const guardPrefix = "$JS.guard.API"

// prefixedRequests is a connection's request-reply for a JetStream API under guardPrefix: it
// records each subject it is asked and sends the request to the same subject under $JS.API.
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

// reconnect sends p's later requests over a new connection to url, since a test connection does
// not reconnect after its server restarts.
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

// put writes key in kv and answers its revision.
func put(t *testing.T, kv nats.KeyValue, key string) uint64 {
	t.Helper()
	revision, err := kv.Put(key, []byte("v1"))
	if err != nil {
		t.Fatalf("write %s: %v", key, err)
	}
	return revision
}

// lastSequence is the sequence of subject's last message in stream, read from the stream's leader.
func lastSequence(t *testing.T, js nats.JetStreamContext, stream, subject string) uint64 {
	t.Helper()
	msg, err := js.GetLastMsg(stream, subject)
	if err != nil {
		t.Fatalf("read %s's last message: %v", subject, err)
	}
	return msg.Sequence
}
