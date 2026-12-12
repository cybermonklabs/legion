package main

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cievidence/kvask"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Dispatch's CI writer opens the CI evidence bucket by name and never makes it (ciEvidenceBucket).
// While the bucket is absent, each writer a pass binds holds none, so it lists no read request of
// the contract, however many wait, and the reason is logged once at WARN, not at every pass. A bind
// within ciEvidenceRetry of that lookup looks no further. Once the bucket is made, the first bind a
// minute after that lookup takes it: its writer lists the waiting request, writes the head's
// evidence record from the read's answer and deletes the request it answered, and the bucket found
// ready is logged at INFO. The minute is the bind's own time, which the test hands it.
func TestDispatchsCIWriterTakesTheEvidenceBucketOnceItIsMade(t *testing.T) {
	t.Parallel()
	_, natsURL := testnats.Start(t)
	t.Cleanup(makeCIStateBucket(t, natsURL).StopWatch)
	client, err := bus.Connect([]string{natsURL}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect Dispatch's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	conn, js := client.Connection(), client.JS()
	ctx := testwait.Context(t)

	streams, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	state, err := streams.KeyValue(ctx, bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	head := cievidence.Head{Owner: "acme", Repo: "widgets", SHA: strings.Repeat("e", 40)}
	if asked, err := kvask.Ask(ctx, state, cievidence.ReadRequest{Head: head, Reason: "backfill of an old head", AskedAt: time.Unix(1_800_000_000, 0).UTC()}); err != nil || !asked {
		t.Fatalf("put the contract's read request: %v, %v", asked, err)
	}
	logs := &logtest.Buffer{}
	evidence := &ciEvidenceBucket{client: dispatchEvidenceClient(t, natsURL), log: slog.New(slog.NewJSONHandler(logs, nil))}
	requests := cistore.NewVerifyWatch(logging.New("ci-reconcile-test"))
	t.Cleanup(func() { requests.End(testwait.Context(t)) })
	writerAt := func(now time.Time) *cistore.Writer {
		t.Helper()
		var options []cistore.WriterOption
		if kv := evidence.bind(now); kv.Opened() {
			options = append(options, cistore.WithWriterEvidenceBucket(kv))
		}
		writer, err := cistore.OpenWriter(conn, js, logging.New("ci-reconcile-test"), requests, options...)
		if err != nil {
			t.Fatalf("bind the CI writer: %v", err)
		}
		return writer
	}
	asks := func(writer *cistore.Writer) []cistore.AskedRead {
		t.Helper()
		listed, err := writer.Asks(ctx)
		if err != nil {
			t.Fatalf("list the read requests of the contract: %v", err)
		}
		return listed
	}
	const notReady = "dispatch: CI evidence bucket not ready"

	start := time.Unix(1_800_000_000, 0)
	for _, at := range []time.Duration{0, time.Second, ciEvidenceRetry - time.Second} {
		if listed := asks(writerAt(start.Add(at))); len(listed) != 0 {
			t.Fatalf("a writer bound %s after the first lookup over an absent bucket listed %v, want no read request of the contract", at, listed)
		}
	}
	if lines := logs.Lines(notReady); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, "envoy_ci_evidence does not exist") || !strings.Contains(lines, `"level":"WARN"`) {
		t.Fatalf("over an absent bucket the binds logged %q, want one WARN naming the absent bucket:\n%s", lines, logs.String())
	}

	config := cistore.EvidenceBucketConfig()
	config.Replicas, config.MaxBytes = 1, 64<<20
	if _, err := streams.CreateKeyValue(ctx, config); err != nil {
		t.Fatalf("make the CI evidence bucket: %v", err)
	}
	if listed := asks(writerAt(start.Add(ciEvidenceRetry - time.Millisecond))); len(listed) != 0 {
		t.Fatalf("a writer bound within a minute of the lookup that found no bucket listed %v: the bind looked again before its wait", listed)
	}
	writer := writerAt(start.Add(ciEvidenceRetry))
	listed := asks(writer)
	if len(listed) != 1 || listed[0].Head != head {
		t.Fatalf("the writer bound a minute after the bucket's lookup listed %v, want the read request of %s", listed, head)
	}
	if !strings.Contains(logs.Lines("dispatch: CI evidence bucket ready"), `"level":"INFO"`) {
		t.Fatalf("the bind that took the bucket logged no INFO that it is ready:\n%s", logs.String())
	}
	boundary, err := writer.EvidenceSeq(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	seq, _, err := writer.RecordAnswer(ctx, cistore.ReadAnswerOf(head, cievidence.ReadPoint{Boundary: boundary, ReadAt: start.Add(ciEvidenceRetry).UTC()}, nil, nil))
	if err != nil || seq == 0 {
		t.Fatalf("the writer's answer of the read request committed %d, %v, want the head's evidence record", seq, err)
	}
	if err := writer.DoneAsking(ctx, head, listed[0].Revision); err != nil {
		t.Fatal(err)
	}
	if listed := asks(writer); len(listed) != 0 {
		t.Fatalf("after its answer the writer lists %v, want the answered request gone", listed)
	}
}

func TestDispatchLogsItsFirstCleanEvidenceBucketBindOnce(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client := dispatchEvidenceClient(t, uri)
	streams, err := jetstream.New(client.Conn)
	if err != nil {
		t.Fatal(err)
	}
	config := cistore.EvidenceBucketConfig()
	config.Replicas, config.MaxBytes = 1, 64<<20
	if _, err := streams.CreateKeyValue(testwait.Context(t), config); err != nil {
		t.Fatal(err)
	}
	logs := &logtest.Buffer{}
	evidence := &ciEvidenceBucket{client: client, log: slog.New(slog.NewJSONHandler(logs, nil))}
	for range 2 {
		if !evidence.bind(time.Now()).Opened() {
			t.Fatal("the clean evidence bucket did not bind")
		}
	}
	lines := logs.Lines("dispatch: CI evidence bucket ready")
	if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, `"msg":"dispatch: CI evidence bucket ready"`) || !strings.Contains(lines, `"level":"INFO"`) {
		t.Fatalf("two clean binds logged %q, want exactly one INFO startup line", lines)
	}
}

func TestDispatchsEvidenceConnectionUsesItsPrivateReplyPrefix(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := bus.Connect([]string{uri}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	streams, err := jetstream.New(client.Conn)
	if err != nil {
		t.Fatal(err)
	}
	config := cistore.EvidenceBucketConfig()
	config.Replicas, config.MaxBytes = 1, 64<<20
	kv, err := streams.CreateKeyValue(testwait.Context(t), config)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "dispatch-evidence-payload"
	if _, err := kv.Put(testwait.Context(t), "isolation", []byte(secret)); err != nil {
		t.Fatal(err)
	}
	observer := testnats.Connect(t, uri)
	defaultReplies, err := observer.SubscribeSync("_INBOX.>")
	if err != nil {
		t.Fatal(err)
	}
	privateReplies, err := observer.SubscribeSync("_INBOX_envoy._dispatch_ci_evidence.>")
	if err != nil {
		t.Fatal(err)
	}
	if err := observer.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	evidence := &ciEvidenceBucket{client: dispatchEvidenceClient(t, uri)}
	bound := evidence.bind(time.Now())
	if !bound.Opened() {
		t.Fatal("the evidence bucket did not bind")
	}
	entry, err := bound.GetFromLeader(testwait.Context(t), "isolation")
	if err != nil || string(entry.Value()) != secret {
		t.Fatalf("the evidence leader read: %v, %v", entry, err)
	}
	watch, err := bound.WatchHandle().WatchAll(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = watch.Stop(); bus.DrainWatcher(watch) })
	update := testwait.Receive(t, "the evidence watch's initial value", watch.Updates())
	if update == nil || string(update.Value()) != secret {
		t.Fatalf("the evidence watch delivered %v", update)
	}
	if err := observer.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	for {
		pending, _, err := defaultReplies.Pending()
		if err != nil {
			t.Fatal(err)
		}
		if pending == 0 {
			break
		}
		msg, err := defaultReplies.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		var response struct {
			Message struct {
				Data []byte `json:"data"`
			} `json:"message"`
		}
		_ = json.Unmarshal(msg.Data, &response)
		if string(msg.Data) == secret || string(response.Message.Data) == secret {
			t.Fatalf("_INBOX.> received an evidence payload: %q", msg.Data)
		}
	}
	leaderSeen, watchSeen := false, false
	for {
		msg, err := privateReplies.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		var response struct {
			Message struct {
				Data []byte `json:"data"`
			} `json:"message"`
		}
		_ = json.Unmarshal(msg.Data, &response)
		leaderSeen = leaderSeen || string(response.Message.Data) == secret
		watchSeen = watchSeen || string(msg.Data) == secret
		if leaderSeen && watchSeen {
			break
		}
	}
}

func dispatchEvidenceClient(t *testing.T, uri string) *bus.Client {
	t.Helper()
	client, err := connectCIEvidence([]string{uri}, bus.WithName(t.Name()+" ci-evidence"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	return client
}
