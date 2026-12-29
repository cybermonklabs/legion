package bustest

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func ProvisionStream(t testing.TB, urls []string, s testnatsstream.Settings) natsgo.StreamConfig {
	t.Helper()
	if s.RequestWait == 0 {
		s.RequestWait = AnsweredWait(t)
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
