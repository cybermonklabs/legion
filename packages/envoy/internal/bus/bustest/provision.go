package bustest

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// ProvisionStream stands in for the provisioning step in a Go test. It calls the same
// testnatsstream.Provision that natsd uses, fails the test on a refusal and returns the deployed
// configuration. It leaves no client connected to repair a change the test makes later.
// The fixture lives outside cmd/dispatch and internal/dispatch so neither tree writes a stream.
// Its connect and its requests wait for the server until the test's give-up (testwait.GiveUpAt,
// Settings.GiveUp) unless s names a give-up of its own, and keep the bus's waits under -timeout 0.
func ProvisionStream(t testing.TB, urls []string, s testnatsstream.Settings) natsgo.StreamConfig {
	t.Helper()
	if end, bounded := testwait.GiveUpAt(t); bounded && s.GiveUp.IsZero() {
		s.GiveUp = end
	}
	config, err := testnatsstream.Provision(urls, s)
	if err != nil {
		t.Fatal(err)
	}
	return config
}

// SetStreamSubjects replaces the notification stream's subjects and returns the previous
// configuration so the test can restore it. The fixture puts the subject change outside
// Dispatch's trees, so a test can change the bus without making Dispatch a stream writer.
func SetStreamSubjects(t testing.TB, js natsgo.JetStreamContext, subjects []string) natsgo.StreamConfig {
	t.Helper()
	return changeStream(t, js, "subjects", func(config *natsgo.StreamConfig) {
		config.Subjects = subjects
	})
}

// SetStreamDuplicateWindow plants a duplicate-window drift an owner would repair and returns
// the previous configuration. A test can plant the drift through the fixture and prove the
// Dispatch process leaves it alone.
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

// RemoveStream deletes the notification stream to simulate a loss after a test's provisioning
// step. The test can then observe what Dispatch reports without having Dispatch touch the stream.
func RemoveStream(t testing.TB, js natsgo.JetStreamContext) {
	t.Helper()
	RemoveStreamNamed(t, js, bus.Stream)
}

// RemoveStreamNamed deletes a test stream by name, so the fixture can also remove a stand-in
// stream the test created under a name other than bus.Stream.
func RemoveStreamNamed(t testing.TB, js natsgo.JetStreamContext, name string) {
	t.Helper()
	if err := js.DeleteStream(name); err != nil {
		t.Fatalf("remove stream %s: %v", name, err)
	}
}

// OpenTestBucket opens a bucket with the given configuration, creating it if needed, a bucket a
// listener copies too, since it marks client's connection as a fixture's (Fixture).
// Tests that need a bucket for setup can create it here rather than write its backing stream
// from either of Dispatch's trees.
func OpenTestBucket(t testing.TB, client *bus.Client, config natsgo.KeyValueConfig) bus.KeyValue {
	t.Helper()
	bucket, err := bus.EnsureKeyValue(testnats.Context(t), Fixture(client.Connection()), client.JS(), &config)
	if err != nil {
		t.Fatalf("open test bucket %s: %v", config.Bucket, err)
	}
	return bucket
}

// RemoveBucket deletes the bucket and its backing stream from outside Dispatch's trees.
// A test uses it to make the bucket unavailable to the process under test.
func RemoveBucket(t testing.TB, js natsgo.JetStreamContext, name string) {
	t.Helper()
	if err := js.DeleteKeyValue(name); err != nil {
		t.Fatalf("remove test bucket %s: %v", name, err)
	}
}

// TakeSubjectsInto creates a stream of another name that will store messages on subjects.
// The test must first remove those subjects from any stream that captures them. This stands in
// for an operator moving subjects, so a test can check that Dispatch does not settle a send on
// an acknowledgement from the other stream.
func TakeSubjectsInto(t testing.TB, conn *natsgo.Conn, name string, subjects []string) {
	t.Helper()
	testnats.CreateStreamOn(t, conn, natsgo.StreamConfig{Name: name, Subjects: subjects})
}
