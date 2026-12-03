package bustest

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

// ProvisionStream provisions the notification stream without leaving a client connected.
func ProvisionStream(t testing.TB, urls []string, s testnatsstream.Settings) natsgo.StreamConfig {
	t.Helper()
	config, err := testnatsstream.Provision(urls, s)
	if err != nil {
		t.Fatal(err)
	}
	return config
}

// SetStreamSubjects replaces the notification stream's subjects and returns the previous
// configuration so the test can restore them.
func SetStreamSubjects(t testing.TB, js natsgo.JetStreamContext, subjects []string) natsgo.StreamConfig {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s before changing its subjects: %v", bus.Stream, err)
	}
	before := info.Config
	after := before
	after.Subjects = subjects
	testnats.UpdateStream(t, js, after)
	return before
}

// SetStreamDuplicateWindow plants a duplicate-window drift an owner would repair and returns
// the previous configuration.
func SetStreamDuplicateWindow(t testing.TB, js natsgo.JetStreamContext, window time.Duration) natsgo.StreamConfig {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s before changing its duplicate window: %v", bus.Stream, err)
	}
	before := info.Config
	after := before
	after.Duplicates = window
	testnats.UpdateStream(t, js, after)
	return before
}

// RemoveStream deletes the notification stream to simulate a lost stream.
func RemoveStream(t testing.TB, js natsgo.JetStreamContext) {
	t.Helper()
	RemoveStreamNamed(t, js, bus.Stream)
}

// RemoveStreamNamed removes the test stream identified by name.
func RemoveStreamNamed(t testing.TB, js natsgo.JetStreamContext, name string) {
	t.Helper()
	if err := js.DeleteStream(name); err != nil {
		t.Fatalf("remove stream %s: %v", name, err)
	}
}

// OpenTestBucket opens a bucket with the given configuration, creating it if needed.
func OpenTestBucket(t testing.TB, client *bus.Client, config natsgo.KeyValueConfig) bus.KeyValue {
	t.Helper()
	bucket, err := bus.EnsureKeyValue(testnats.Context(t), client.Connection(), client.JS(), &config)
	if err != nil {
		t.Fatalf("open test bucket %s: %v", config.Bucket, err)
	}
	return bucket
}

// RemoveBucket deletes the bucket and its backing stream.
func RemoveBucket(t testing.TB, js natsgo.JetStreamContext, name string) {
	t.Helper()
	if err := js.DeleteKeyValue(name); err != nil {
		t.Fatalf("remove test bucket %s: %v", name, err)
	}
}

// TakeSubjectsInto creates a stream of another name that will store messages on subjects.
// The test must first remove those subjects from any stream that captures them.
func TakeSubjectsInto(t testing.TB, js natsgo.JetStreamContext, name string, subjects []string) {
	t.Helper()
	testnats.MakeStreamWith(t, js, natsgo.StreamConfig{Name: name, Subjects: subjects})
}
