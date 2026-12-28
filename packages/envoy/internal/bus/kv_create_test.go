package bus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func createAsTheEnsure(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig) error {
	answer, err := createBucketStream(ctx, conn, js, config)
	return updateInUseBucketStream(ctx, slog.New(slog.DiscardHandler), js, answer.stream, err)
}

// If this test fails because it is brittle, delete it.
func TestABucketStreamIsCreatedAsNatsGoCreatesIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, err := nats.Connect(uri)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	watcher, err := nats.Connect(uri)
	if err != nil {
		t.Fatalf("connect the watcher: %v", err)
	}
	t.Cleanup(watcher.Close)
	start := time.Unix(1_700_000_000, 0)
	for index, row := range []struct {
		name   string
		config func(bucket string) *nats.KeyValueConfig
	}{
		{"the fields a start sets", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, TTL: time.Hour, Storage: nats.MemoryStorage, Replicas: 1}
		}},
		{"every scalar field, a short age among them", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Description: "described", History: 5, TTL: 30 * time.Second, MaxBytes: 1 << 20, MaxValueSize: 1024, Storage: nats.FileStorage, Compression: true}
		}},
		{"a republish", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, RePublish: &nats.RePublish{Source: ">", Destination: "republished." + bucket + ".>"}}
		}},
		{"a mirror", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Mirror: &nats.StreamSource{Name: bucket + "_origin", OptStartTime: &start}}
		}},
		{"sources", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Sources: []*nats.StreamSource{{Name: bucket + "_one"}, {Name: "KV_" + bucket + "_two"}}}
		}},
		{"a placement the server cannot meet", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Placement: &nats.Placement{Cluster: "nowhere"}}
		}},
		{"a history past the most nats.go takes", func(bucket string) *nats.KeyValueConfig {
			return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, History: nats.KeyValueMaxHistory + 1}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			bucket := fmt.Sprintf("envoy_create_as_natsgo_%d", index)
			stream := "KV_" + bucket
			creates, err := watcher.SubscribeSync(jsAPI("STREAM.CREATE", stream))
			if err != nil {
				t.Fatalf("watch the stream's creates: %v", err)
			}
			updates, err := watcher.SubscribeSync(jsAPI("STREAM.UPDATE", stream))
			if err != nil {
				t.Fatalf("watch the stream's updates: %v", err)
			}
			if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the watcher: %v", err)
			}
			t.Cleanup(func() { _ = js.DeleteStream(stream) })

			_, natsFirst := js.CreateKeyValue(row.config(bucket))
			ours := createAsTheEnsure(t.Context(), conn, js, row.config(bucket))
			_, natsSecond := js.CreateKeyValue(row.config(bucket))
			awaitRequestMarker(t, conn, watcher)

			if natsFirst == nil {
				if !sameErrorText(ours, natsSecond) {
					t.Fatalf("the ensure's create over the stream nats.go created = %v, want nats.go's own second create's answer, %v", ours, natsSecond)
				}
				requireSameRequests(t, "create", creates, 3)
				requireSameRequests(t, "update", updates, 0, 2)
				return
			}
			if !sameErrorText(ours, natsFirst) || !sameErrorText(natsSecond, natsFirst) {
				t.Fatalf("the creates nats.go refused answered nats.go %v and %v, the ensure's create %v, want one answer", natsFirst, natsSecond, ours)
			}
			if errors.Is(natsFirst, nats.ErrHistoryToLarge) {
				requireSameRequests(t, "create", creates, 0)
				return
			}
			requireSameRequests(t, "create", creates, 3)
		})
	}

	t.Run("a connection that has not connected is refused ErrNoServerVersion before any send", func(t *testing.T) {
		client, err := Connect([]string{"nats://127.0.0.1:1"}, WithEnvironment(testnats.SeedOnly("")), WithConnectInBackground())
		if err != nil {
			t.Fatalf("connect in the background: %v", err)
		}
		t.Cleanup(client.Close)
		unconnected, err := client.Conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		config := &nats.KeyValueConfig{Bucket: "envoy_create_unconnected"}
		_, natsCreate := unconnected.CreateKeyValue(config)
		_, natsLookup := unconnected.KeyValue(config.Bucket)
		for call, refusal := range map[string]error{"CreateKeyValue": natsCreate, "KeyValue": natsLookup} {
			if refusal == nil {
				t.Fatalf("nats.go's %s did not refuse a connection that has not connected", call)
			}
			if read := noServerVersionRefusal(refusal); !errors.Is(read, ErrNoServerVersion) || !errors.Is(read, refusal) {
				t.Fatalf("nats.go's %s refused a connection that has not connected with %q, which the bus reads as %v, want ErrNoServerVersion keeping nats.go's refusal", call, refusal, read)
			}
		}
		if _, ours := createBucketStream(t.Context(), client.Conn, unconnected, config); !errors.Is(ours, ErrNoServerVersion) {
			t.Fatalf("a create on a connection that has not connected = %v, want ErrNoServerVersion", ours)
		}
	})
}

func TestABucketStreamDiscardsNewOnlyFromServersThatTakeIt(t *testing.T) {
	t.Parallel()
	for version, want := range map[string]nats.DiscardPolicy{
		"2.15.1": nats.DiscardNew,
		"2.7.2":  nats.DiscardNew,
		"2.7.1":  nats.DiscardOld,
		"":       nats.DiscardOld,
	} {
		stream, err := bucketStreamConfig(&nats.KeyValueConfig{Bucket: "envoy_discard"}, version)
		if err != nil {
			t.Fatalf("the stream configuration on a server reporting %q: %v", version, err)
		}
		if stream.Discard != want {
			t.Errorf("the stream configuration on a server reporting %q discards %v, want %v", version, stream.Discard, want)
		}
	}
}

type conflictedCreate struct {
	nats.JetStreamContext
	mu      sync.Mutex
	creates int
	held    *nats.StreamConfig
}

func (j *conflictedCreate) AddStream(cfg *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.creates++
	held := *cfg
	j.held = &held
	return nil, nats.ErrStreamNameAlreadyInUse
}

func (j *conflictedCreate) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	j.mu.Lock()
	held := j.held
	j.mu.Unlock()
	if held == nil || held.Name != stream {
		return j.JetStreamContext.StreamInfo(stream, opts...)
	}
	older := *held
	older.Discard = nats.DiscardOld
	return &nats.StreamInfo{Config: older}, nil
}

func (j *conflictedCreate) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := j.JetStreamContext.AddStream(cfg, opts...)
	if err == nil {
		j.mu.Lock()
		j.held = nil
		j.mu.Unlock()
	}
	return info, err
}

func (j *conflictedCreate) createsSent() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.creates
}

func TestABucketCreateAnsweredInUseWhoseUpdateNATSRefusedSendsTheUpdateAgainAndNotTheCreate(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_conflicted_create"
	logs := captureLogs()
	conn := sharedServerClient(t, WithLogger(logs.logger)).Connection()
	handed, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open a JetStream context of the test's own: %v", err)
	}
	t.Cleanup(func() { _ = handed.DeleteKeyValue(bucket) })
	creates := &conflictedCreate{JetStreamContext: handed}
	record := &streamUpdateRefusals{refuse: 1}
	if _, err := EnsureKeyValue(testwait.Context(t), conn, refusedStreamUpdates{JetStreamContext: creates, conn: conn, record: record}, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("the ensure whose create the server answered in use, and whose update nats.go refused once, = %v, want the bucket open", err)
	}
	if sent, updates := creates.createsSent(), record.sends(); sent != 1 || updates != 2 {
		t.Fatalf("the ensure sent %d creates and %d updates, want 1 and 2: the server answered the create, so only the update nats.go refused is sent again", sent, updates)
	}
	if refusals := logs.recordsWithMsg(t, refusedAgainLine); len(refusals) != 1 || refusals[0]["request"] != "KV_"+bucket+" STREAM.UPDATE" {
		t.Fatalf("the ensure logged %v, want one %q line naming the update KV_%s STREAM.UPDATE: the create was sent and answered", refusals, refusedAgainLine, bucket)
	}
}

type inUseStream struct {
	nats.JetStreamContext
	read   func() (*nats.StreamInfo, error)
	update func(cfg *nats.StreamConfig) (*nats.StreamInfo, error)
}

func (j inUseStream) StreamInfo(string, ...nats.JSOpt) (*nats.StreamInfo, error) { return j.read() }

func (j inUseStream) UpdateStream(cfg *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	return j.update(cfg)
}

func inUseBucketStream(t *testing.T, bucket string) *nats.StreamConfig {
	t.Helper()
	stream, err := bucketStreamConfig(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}, "2.15.4")
	if err != nil {
		t.Fatalf("the bucket's stream configuration: %v", err)
	}
	return stream
}

func TestAnInUseUpdateSentAgainReadsTheStreamAgainAndStopsWhenItChanged(t *testing.T) {
	t.Parallel()
	stream := inUseBucketStream(t, "envoy_in_use_changed")
	var mu sync.Mutex
	current := *stream
	current.Discard = nats.DiscardOld
	var sent []nats.StreamConfig
	js := inUseStream{
		read: func() (*nats.StreamInfo, error) {
			mu.Lock()
			defer mu.Unlock()
			return &nats.StreamInfo{Config: current}, nil
		},
		update: func(cfg *nats.StreamConfig) (*nats.StreamInfo, error) {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, *cfg)
			if len(sent) == 1 {
				current.Replicas = 3
				return nil, reconnectingSend{refusal: nats.ErrConnectionReconnecting}
			}
			current = *cfg
			return &nats.StreamInfo{Config: current}, nil
		},
	}
	err := updateInUseBucketStream(testwait.Context(t), slog.New(slog.DiscardHandler), js, stream, nats.ErrStreamNameAlreadyInUse)
	mu.Lock()
	defer mu.Unlock()
	if !errors.Is(err, nats.ErrStreamNameAlreadyInUse) || len(sent) != 1 || current.Replicas != 3 {
		t.Fatalf("an in-use update whose first send nats.go refused, while another member raised the stream to 3 copies, = %v after %d updates, leaving %d copies; want the stream left in use after the one update: the read before the second send found the stream changed", err, len(sent), current.Replicas)
	}
}

func TestAnInUseUpdateEndsOnItsReadByName(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_in_use_read"
	noUpdate := func(t *testing.T) func(*nats.StreamConfig) (*nats.StreamInfo, error) {
		return func(*nats.StreamConfig) (*nats.StreamInfo, error) {
			t.Error("the in-use update sent an update its read never answered")
			return nil, nil
		}
	}
	t.Run("a read the server refused", func(t *testing.T) {
		t.Parallel()
		answer := &nats.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}
		js := inUseStream{read: func() (*nats.StreamInfo, error) { return nil, answer }, update: noUpdate(t)}
		err := updateInUseBucketStream(testwait.Context(t), slog.New(slog.DiscardHandler), js, inUseBucketStream(t, bucket), nats.ErrStreamNameAlreadyInUse)
		if prefix := "KV_" + bucket + " STREAM.INFO: "; err == nil || !strings.HasPrefix(err.Error(), prefix) || !errors.Is(err, answer) || errors.Is(err, nats.ErrStreamNameAlreadyInUse) {
			t.Fatalf("an in-use update whose read the server refused with %v = %v, want that answer named %q, not the create's in-use answer", answer, err, prefix)
		}
	})
	t.Run("a read held when the wait ends", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		reached, release := make(chan struct{}), make(chan struct{})
		t.Cleanup(func() { close(release) })
		js := inUseStream{read: func() (*nats.StreamInfo, error) {
			close(reached)
			<-release
			return nil, nats.ErrTimeout
		}, update: noUpdate(t)}
		ended := runCall(func() (struct{}, error) {
			return struct{}{}, updateInUseBucketStream(ctx, slog.New(slog.DiscardHandler), js, inUseBucketStream(t, bucket), nats.ErrStreamNameAlreadyInUse)
		})
		testwait.Receive(t, "the in-use update's read to reach the server's stand-in", reached)
		cancel()
		_, err := ended.await(t, "the in-use update to end with its wait while its read is held")
		if prefix := "KV_" + bucket + " STREAM.INFO: "; err == nil || !strings.HasPrefix(err.Error(), prefix) || !errors.Is(err, context.Canceled) || errors.Is(err, nats.ErrStreamNameAlreadyInUse) {
			t.Fatalf("an in-use update whose read was held when its wait ended = %v, want it named %q, ending with the wait, not the create's in-use answer", err, prefix)
		}
	})
}

type answeredAccountRead struct {
	nats.JetStreamContext
	answer error
}

func (j answeredAccountRead) AccountInfo(...nats.JSOpt) (*nats.AccountInfo, error) {
	return nil, j.answer
}

func TestABucketCreateWhoseAccountReadTheServerRefusedNamesNoSetting(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_account_read_refused"
	conn := sharedServerClient(t).Connection()
	handed, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open a JetStream context of the test's own: %v", err)
	}
	answer := &nats.APIError{Code: 500, ErrorCode: 10074, Description: "replicas > 1 not supported in non-clustered mode"}
	_, err = EnsureKeyValue(testwait.Context(t), conn, answeredAccountRead{JetStreamContext: handed, answer: answer}, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Replicas: 3})
	if prefix := "KV_" + bucket + " create: "; err == nil || !strings.HasPrefix(err.Error(), prefix) || !errors.Is(err, answer) || strings.Contains(err.Error(), ReplicasEnvVar) {
		t.Fatalf("a create whose account read the server answered %v = %v, want it named %q, holding that answer and naming no setting: the create's own write was never sent", answer, err, prefix)
	}
}

func sameErrorText(a, b error) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Error() == b.Error()
}

func requireSameRequests(t *testing.T, kind string, requests *nats.Subscription, counts ...int) {
	t.Helper()
	pending, _, err := requests.Pending()
	if err != nil {
		t.Fatalf("count the %s requests before the marker: %v", kind, err)
	}
	ctx := testwait.Context(t)
	sent := make([][]byte, 0, pending)
	for range pending {
		message, err := requests.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("read the %s requests: %v", kind, err)
		}
		sent = append(sent, message.Data)
	}
	if !slices.Contains(counts, len(sent)) {
		t.Fatalf("%d %s requests were sent, want one of %v", len(sent), kind, counts)
	}
	for index := 1; index < len(sent); index++ {
		if !bytes.Equal(sent[index], sent[0]) {
			t.Fatalf("%s request %d sent\n%s\nwhere request 1 sent\n%s", kind, index+1, sent[index], sent[0])
		}
	}
}
