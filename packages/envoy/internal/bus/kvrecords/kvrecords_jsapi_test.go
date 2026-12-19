package kvrecords_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

// bankSamples is every count of the bank's request and operation counters that r serves, by its
// series text.
func bankSamples(t *testing.T, r *metrics.Registry) map[string]uint64 {
	t.Helper()
	samples := map[string]uint64{}
	text := r.Text(bus.JetStreamAPIAttemptsMetric, bus.JetStreamAPIAnswersMetric, bus.JetStreamAPIRawRefusalsMetric, bus.JetStreamOperationOutcomesMetric)
	for line := range strings.Lines(string(text)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		series, value, _ := strings.Cut(line, " ")
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			t.Fatalf("the sample %q holds no count: %v", line, err)
		}
		samples[series] = n
	}
	return samples
}

// The rows of the inventory of TestEveryLibraryMethodThatSendsAnAPIRequestIsCounted that
// internal/bus's own test cannot hold, since this package imports bus: a copy's requests are raw
// requests of the caller kv, counted where each is sent and answered in the bank of the client
// that owns the copy's connection, each with its one operation: two reads of the stream's info,
// the walk's first and its read again once its pass ends, and one STREAM.MSG.GET for each
// sequence, the one a later write of its key removed answered 10037. No package of this module
// takes a copy, so these rows are the path's proof (docs/architecture.md, "JetStream API families
// and callers").
func TestEveryLibraryMethodThatSendsAnAPIRequestIsCounted(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	writer := testnats.Connect(t, url)
	writerJS, err := writer.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const bucket = "records"
	kv, err := writerJS.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	for _, key := range []string{"a", "b", "b"} {
		if _, err := kv.PutString(key, key); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}

	bank := bus.NewJetStreamAPIBank(metrics.NewProcessIdentity())
	registry := metrics.New()
	bank.Register(registry)
	client, err := bus.Connect([]string{url}, bus.WithName(t.Name()), bus.WithJetStreamAPIBank(bank), bus.WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect the client that takes the copy: %v", err)
	}
	t.Cleanup(client.Close)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("make a signing key: %v", err)
	}

	before := bankSamples(t, registry)
	manifest, err := kvrecords.Write(testnats.Context(t), client.Conn, bucket, filepath.Join(t.TempDir(), "copy"), key)
	if err != nil {
		t.Fatalf("take the copy: %v", err)
	}
	if manifest.Records != 2 {
		t.Fatalf("the copy holds %d records, want 2: a, and b's newest", manifest.Records)
	}
	moved := map[string]uint64{}
	for series, n := range bankSamples(t, registry) {
		if d := n - before[series]; d != 0 {
			moved[series] = d
		}
	}
	want := map[string]uint64{
		`envoy_jetstream_api_attempts_total{family="STREAM.INFO",origin="raw",caller="kv"}`:                   2,
		`envoy_jetstream_api_answers_total{family="STREAM.INFO",origin="raw",caller="kv",code="none"}`:        2,
		`envoy_jetstream_api_attempts_total{family="STREAM.MSG.GET",origin="raw",caller="kv"}`:                3,
		`envoy_jetstream_api_answers_total{family="STREAM.MSG.GET",origin="raw",caller="kv",code="none"}`:     2,
		`envoy_jetstream_api_answers_total{family="STREAM.MSG.GET",origin="raw",caller="kv",code="10037"}`:    1,
		`envoy_jetstream_operation_outcomes_total{caller="kv",kind="api",outcome="success",code="none"}`:      4,
		`envoy_jetstream_operation_outcomes_total{caller="kv",kind="api",outcome="coded_error",code="10037"}`: 1,
	}
	if !maps.Equal(moved, want) {
		var got, wanted strings.Builder
		for _, series := range slices.Sorted(maps.Keys(moved)) {
			fmt.Fprintf(&got, "  %s %d\n", series, moved[series])
		}
		for _, series := range slices.Sorted(maps.Keys(want)) {
			fmt.Fprintf(&wanted, "  %s %d\n", series, want[series])
		}
		t.Fatalf("the copy counted\n%swant\n%s", got.String(), wanted.String())
	}
}
