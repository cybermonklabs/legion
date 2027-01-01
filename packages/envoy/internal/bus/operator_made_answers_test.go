package bus

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func operatorMadeEnvironment(name string) (string, bool) {
	if name == StreamsOperatorMadeEnvVar {
		return "1", true
	}
	return "", false
}

type lookupAnswers struct {
	nats.JetStreamContext
	answer error
}

func (js lookupAnswers) StreamInfo(string, ...nats.JSOpt) (*nats.StreamInfo, error) {
	return nil, js.answer
}

func (js lookupAnswers) KeyValue(string) (nats.KeyValue, error) {
	if errors.Is(js.answer, nats.ErrStreamNotFound) {
		return nil, nats.ErrBucketNotFound
	}
	return nil, js.answer
}

// With StreamsOperatorMadeEnvVar set, only the server's answer that a store does not exist (10059)
// makes the store missing. A read the grant refuses, one the server never answers, and the answer
// 10008, which a cluster gives while it has no meta leader, end the ensure of the notification
// stream and the open of a bucket with that answer and not with ErrStreamNotMade, and neither
// sends a create or an update. The row of 10059 is the control: both end with ErrStreamNotMade.
// The stream's ensure reads through the client's refusal reads, as every ensure of a client's
// stream does (ensureStreamReported).
func TestAnOperatorMadeOpenTakesOnlyNotFoundAsMissing(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_answered_open"
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	made := *streamCfg
	made.Replicas = 1
	if _, err := adminJS.AddStream(&made); err != nil {
		t.Fatalf("make the notification stream: %v", err)
	}
	client, err := ConnectOwningStream([]string{uri}, WithEnvironment(operatorMadeEnvironment), WithStartHangGuard(2*time.Second))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	writes := testnats.WatchStreamWrites(t, uri)

	for _, row := range []struct {
		name    string
		answer  error
		missing bool
	}{
		{"refused by the grant", fmt.Errorf("%w: nats: Permissions Violation for Publish to %q", ErrPublishDenied, "$JS.API.STREAM.INFO."+Stream), false},
		{"never answered", nats.ErrTimeout, false},
		{"temporarily unavailable", &nats.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}, false},
		{"not found", nats.ErrStreamNotFound, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			js := lookupAnswers{JetStreamContext: client.JS(), answer: row.answer}
			streamErr := client.ensureStream(t.Context(), client.readsOwnRefusals(client.Conn, plainCalls{js}), heldNoConsumer, capsAnUnsetStream, atStart)
			_, bucketErr := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage})
			for _, open := range []struct {
				what string
				err  error
			}{{"the stream's ensure", streamErr}, {"the bucket's open", bucketErr}} {
				if open.err == nil {
					t.Errorf("%s went on after the answer %v", open.what, row.answer)
				} else if missing := errors.Is(open.err, ErrStreamNotMade); missing != row.missing {
					t.Errorf("%s after the answer %v = %v; ErrStreamNotMade %v, want %v", open.what, row.answer, open.err, missing, row.missing)
				}
			}
			if got := writes.Take(t); len(got) != 0 {
				t.Errorf("after the answer %v the client asked for stream writes: %v", row.answer, got)
			}
			if _, err := adminJS.StreamInfo("KV_" + bucket); !errors.Is(err, nats.ErrStreamNotFound) {
				t.Errorf("after the answer %v KV_%s reads %v, want it never made", row.answer, bucket, err)
			}
		})
	}
}

func TestAnOperatorMadeHandleOpenNamesAMissingBucketsMaker(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	client, err := Connect([]string{uri}, WithEnvironment(operatorMadeEnvironment))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	for _, bucket := range []string{"envoy_handle_gap", SessionBucket} {
		for _, ensure := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ensure=%t", bucket, ensure), func(t *testing.T) {
				if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
					t.Fatal(err)
				}
				writes := testnats.WatchStreamWrites(t, uri)
				deleted := make(chan error, 1)
				remove := func() { deleted <- js.DeleteKeyValue(bucket) }
				var openErr error
				if ensure {
					_, openErr = EnsureKeyValue(testwait.Context(t), client.Conn,
						armedStreamInfo{JetStreamContext: client.JS(), arm: remove},
						&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
				} else {
					_, openErr = OpenKeyValue(testwait.Context(t), client.Conn,
						armedLookup{JetStreamContext: client.JS(), arm: remove}, bucket)
				}
				if err := testwait.Receive(t, "the bucket to disappear between its two lookups", deleted); err != nil {
					t.Fatal(err)
				}
				if !errors.Is(openErr, jetstream.ErrBucketNotFound) {
					t.Fatalf("typed lookup's cause = %v, want bucket not found", openErr)
				}
				if bucket == SessionBucket {
					if !errors.Is(openErr, ErrBucketMissing) || !strings.Contains(openErr.Error(), "envoy-infra buckets create") {
						t.Fatalf("copied bucket's second lookup = %v, want its operator repair", openErr)
					}
				} else {
					var missing *StoreNotMadeError
					if !errors.As(openErr, &missing) || missing.Stream != "KV_"+bucket || missing.ProcessMakesIt != ensure || missing.Repair() != RepairSessionListener {
						t.Fatalf("second lookup = %v, want maker-naming missing-store error with creates=%t", openErr, ensure)
					}
				}
				got := writes.Take(t)
				if len(got) != 1 || got[0] != "$JS.API.STREAM.DELETE.KV_"+bucket {
					t.Fatalf("stream writes = %v, want only the fixture's deletion", got)
				}
			})
		}
	}
}

func TestAnOperatorMadeReadOfALostBucketNamesItsMaker(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, bucket string
		options      []ConnectOption
		repair       Repair
		makes        bool
	}{
		{"a bucket of a row", MergeStateBucket, []ConnectOption{WithEnvironment(operatorMadeEnvironment)}, RepairTopologyJob, false},
		{"the last-seen bucket, which no listener makes", LastSeenBucket, []ConnectOption{WithEnvironment(operatorMadeEnvironment)}, RepairTopologyJob, false},
		{"a bucket of the session listener's start", LegionAgentBucket, []ConnectOption{WithEnvironment(operatorMadeEnvironment)}, RepairSessionListener, false},
		{"a bucket of that start in a process that makes it too", LegionAgentBucket, []ConnectOption{WithEnvironment(operatorMadeEnvironment), WithKeptBuckets(LegionAgentBucket)}, RepairSessionListener, true},
		{"a copied bucket", SessionBucket, []ConnectOption{WithEnvironment(operatorMadeEnvironment)}, 0, false},
		{"a bucket of a row, with the variable unset", MergeStateBucket, nil, 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, err := Connect([]string{uri}, row.options...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: row.bucket, Storage: nats.MemoryStorage}); err != nil {
				t.Fatal(err)
			}
			kv, err := OpenKeyValue(testwait.Context(t), client.Conn, client.JS(), row.bucket)
			if err != nil {
				t.Fatal(err)
			}
			if err := js.DeleteKeyValue(row.bucket); err != nil {
				t.Fatal(err)
			}
			_, err = kv.ReadStreamState(testwait.Context(t))
			if !errors.Is(err, nats.ErrStreamNotFound) || !errors.Is(err, jetstream.ErrStreamNotFound) {
				t.Fatalf("the read of a lost bucket = %v, want both clients' stream not found", err)
			}
			var missing *StoreNotMadeError
			if named := errors.As(err, &missing); named != (row.repair != 0) || named && (missing.Stream != "KV_"+row.bucket || missing.Repair() != row.repair || missing.ProcessMakesIt != row.makes) {
				t.Fatalf("the read of a lost bucket = %v, want an error that names its maker: %t, and that the process makes it: %t", err, row.repair != 0, row.makes)
			}
			if errors.Is(err, ErrBucketMissing) {
				t.Fatalf("the read of a lost bucket = %v, which reads as an open's ErrBucketMissing", err)
			}
		})
	}
}

// A client with StreamsOperatorMadeEnvVar set whose stream is deleted while it runs makes no
// stream when it reconnects: its reconnect hook reads the stream and fails naming it, its maker,
// the session listener, and the variable's removal, since the client owns the stream, followed by
// the server's answer; the hub still holds no stream. The wait ends at the first failed hook or at
// a stream the hub holds, so a reconnect that makes the stream fails the test at once.
func TestAnOperatorMadeReconnectMakesNoStream(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	adminJS, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	made := *streamCfg
	made.Replicas = 1
	if _, err := adminJS.AddStream(&made); err != nil {
		t.Fatalf("make the notification stream: %v", err)
	}
	logs := captureLogs()
	client, err := ConnectOwningStream([]string{uri}, WithEnvironment(operatorMadeEnvironment), WithLogger(logs.logger))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	if err := adminJS.DeleteStream(Stream); err != nil {
		t.Fatalf("delete the stream: %v", err)
	}
	admin.Close()

	srv.Stop(t)
	srv.Start(t)

	checker := testnats.Connect(t, uri)
	t.Cleanup(checker.Close)
	checkerJS, err := checker.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const failed = "envoy nats reconnect hook failed; it is retried"
	testwait.UntilPolling(t, 100*time.Millisecond, "the client's reconnect hook to fail or the hub to hold the stream (the last read is the stream read's error)", func() (string, bool) {
		_, err := checkerJS.StreamInfo(Stream)
		return fmt.Sprint(err), err == nil || len(logs.recordsWithMsg(t, failed)) != 0
	})
	if _, err := checkerJS.StreamInfo(Stream); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("after the reconnect %s reads %v, want it still missing", Stream, err)
	}
	logged := fmt.Sprint(logs.recordsWithMsg(t, failed)[0]["error"])
	const want = "ENVOY_NOTIFICATIONS is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: restart the hub's session listener (envoy-nats-listener), whose start makes it, or remove ENVOY_STREAMS_OPERATOR_MADE from this process (nats: stream not found)"
	if !strings.HasSuffix(logged, want) {
		t.Fatalf("the failed reconnect hook logged %q, want it to end with %q", logged, want)
	}
}

// A read of a dedicated CI stream the hub lacks names the topology Job, its maker, followed by the
// server's answer: with StreamsOperatorMadeEnvVar set as a missing-store error that reads as
// ErrStreamNotMade, and with it unset in the same words less the variable.
func TestTheCIStreamReadNamesAMissingTableStoresMaker(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	for _, row := range []struct {
		name        string
		environment func(string) (string, bool)
	}{
		{"variable set", operatorMadeEnvironment},
		{"variable unset", func(string) (string, bool) { return "", false }},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, err := Connect([]string{uri}, WithEnvironment(row.environment))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			_, err = client.CIStreamInfo(testwait.Context(t), "ENVOY_CI_COPIES")
			want := "ENVOY_CI_COPIES is missing"
			if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), fmt.Sprint(RepairTopologyJob)) || !strings.Contains(err.Error(), "stream not found") {
				t.Fatalf("the read of a missing ENVOY_CI_COPIES = %v, want %q naming %q and the server's answer", err, want, RepairTopologyJob)
			}
			if made := errors.Is(err, ErrStreamNotMade); made != client.StreamsOperatorMade() {
				t.Fatalf("the read's error reads as ErrStreamNotMade = %t, want %t", made, client.StreamsOperatorMade())
			}
		})
	}
}

// With StreamsOperatorMadeEnvVar set, the read that the retention steps decide on names a stream
// deleted while the client runs and the step that makes it, as the client's StreamInfo does.
func TestAnOperatorMadeRetentionStepNamesAMissingStreamsMaker(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	made := *streamCfg
	made.Replicas = 1
	if _, err := adminJS.AddStream(&made); err != nil {
		t.Fatalf("make the notification stream: %v", err)
	}
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithEnvironment(operatorMadeEnvironment))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	client.retention.enabled.Store(true)
	step := func() error { return client.switchRetention(answeredStart(t), client.servedJS(), false) }
	if err := step(); err != nil {
		t.Fatalf("the retention step while the hub holds the stream: %v", err)
	}
	if err := adminJS.DeleteStream(Stream); err != nil {
		t.Fatalf("delete the stream: %v", err)
	}
	err = step()
	var missing *StoreNotMadeError
	if !errors.As(err, &missing) || missing.Stream != Stream || !missing.ProcessMakesIt || !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("the retention step on a deleted stream = %v, want %s named as missing with its maker, over the server's answer", err, Stream)
	}
}

type armedStreamInfo struct {
	nats.JetStreamContext
	before bool
	arm    func()
}

func (j armedStreamInfo) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if j.before {
		j.arm()
	}
	info, err := j.JetStreamContext.StreamInfo(stream, opts...)
	if !j.before {
		j.arm()
	}
	return info, err
}

type armedLookup struct {
	nats.JetStreamContext
	arm func()
}

func (j armedLookup) KeyValue(bucket string) (nats.KeyValue, error) {
	kv, err := j.JetStreamContext.KeyValue(bucket)
	j.arm()
	return kv, err
}
