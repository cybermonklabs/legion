package bustest

import (
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func ProvisionStream(t testing.TB, urls []string, s testnatsstream.Settings) natsgo.StreamConfig {
	t.Helper()
	if s.RequestWait == 0 {
		s.RequestWait = AnsweredWait(t)
	}
	if s.Logger == nil {
		s.Logger = Logger(t)
	}
	if s.GiveUp.IsZero() {
		s.GiveUp, _ = testwait.GiveUpAt(t)
	}
	type provisioned struct {
		config natsgo.StreamConfig
		err    error
	}
	done := make(chan provisioned, 1)
	go func() {
		config, err := testnatsstream.Provision(urls, s)
		done <- provisioned{config: config, err: err}
	}()
	got := testwait.Receive(t, "the notifications stream to be provisioned", done)
	if got.err != nil {
		t.Fatal(got.err)
	}
	return got.config
}

func SetStreamSubjects(t testing.TB, js natsgo.JetStreamContext, subjects []string) natsgo.StreamConfig {
	t.Helper()
	return changeStream(t, js, "subjects", func(config *natsgo.StreamConfig) {
		config.Subjects = subjects
	})
}

// CarryPrivateRecords adds the lane of private Legion records to the notifications stream, unless a
// subject of the stream already takes them: NATS refuses a stream whose subjects overlap.
func CarryPrivateRecords(t testing.TB, js natsgo.JetStreamContext) {
	t.Helper()
	const lane = contracts.PrivatePrefix + "*." + contracts.DispatchRecordTopicPrefix + ">"
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s before it carries %s: %v", bus.Stream, lane, err)
	}
	if !slices.ContainsFunc(info.Config.Subjects, func(subject string) bool { return bus.SubjectContains(subject, lane) }) {
		SetStreamSubjects(t, js, append(slices.Clone(info.Config.Subjects), lane))
	}
}

func SetStreamDuplicateWindow(t testing.TB, js natsgo.JetStreamContext, window time.Duration) natsgo.StreamConfig {
	t.Helper()
	return changeStream(t, js, "duplicate window", func(config *natsgo.StreamConfig) {
		config.Duplicates = window
	})
}

func changeStream(t testing.TB, js natsgo.JetStreamContext, what string, change func(*natsgo.StreamConfig)) natsgo.StreamConfig {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s before changing its %s: %v", bus.Stream, what, err)
	}
	before := info.Config
	after := before
	change(&after)
	testnats.UpdateStream(t, js, after)
	return before
}

func SetStreamMaxMsgSize(t testing.TB, conn *natsgo.Conn, size int32) {
	t.Helper()
	changeServedStream(t, conn, "max message size", func(config *jetstream.StreamConfig) {
		config.MaxMsgSize = size
	})
}

func SetStreamMaxMsgs(t testing.TB, conn *natsgo.Conn, messages int64) {
	t.Helper()
	changeServedStream(t, conn, "max messages", func(config *jetstream.StreamConfig) {
		config.MaxMsgs = messages
	})
}

func SetStreamAllowsBatches(t testing.TB, conn *natsgo.Conn, allowed bool) {
	t.Helper()
	changeServedStream(t, conn, "allow_batched", func(config *jetstream.StreamConfig) {
		config.AllowBatchPublish = allowed
	})
}

// changeServedStream updates the stream through nats.go's jetstream package, which keeps
// allow_batched where changeStream's legacy configuration drops it.
func changeServedStream(t testing.TB, conn *natsgo.Conn, what string, change func(*jetstream.StreamConfig)) {
	t.Helper()
	ctx := testnats.Context(t)
	config, err := bus.ServedStreamConfig(ctx, conn, bus.Stream)
	if err != nil {
		t.Fatalf("read %s before changing its %s: %v", bus.Stream, what, err)
	}
	change(&config)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatalf("change %s's %s: %v", bus.Stream, what, err)
	}
}

func RemoveStream(t testing.TB, js natsgo.JetStreamContext) {
	t.Helper()
	RemoveStreamNamed(t, js, bus.Stream)
}

func RemoveStreamNamed(t testing.TB, js natsgo.JetStreamContext, name string) {
	t.Helper()
	if err := js.DeleteStream(name); err != nil {
		t.Fatalf("remove stream %s: %v", name, err)
	}
}

func OpenTestBucket(t testing.TB, client *bus.Client, config natsgo.KeyValueConfig) bus.KeyValue {
	t.Helper()
	bucket, err := bus.EnsureKeyValue(testnats.Context(t), Fixture(client.Connection()), client.JS(), &config)
	if err != nil {
		t.Fatalf("open test bucket %s: %v", config.Bucket, err)
	}
	return bucket
}

func RemoveBucket(t testing.TB, js natsgo.JetStreamContext, name string) {
	t.Helper()
	if err := js.DeleteKeyValue(name); err != nil {
		t.Fatalf("remove test bucket %s: %v", name, err)
	}
}

func TakeSubjectsInto(t testing.TB, conn *natsgo.Conn, name string, subjects []string) {
	t.Helper()
	testnats.CreateStreamOn(t, conn, natsgo.StreamConfig{Name: name, Subjects: subjects})
}
