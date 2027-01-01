package bus

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/nats-io/nats.go"
)

type unansweredJetStream struct {
	nats.JetStreamContext
	mu               sync.Mutex
	unansweredReads  int
	unansweredCreate int
	refuseCreate     error
	reads            int
	creates          int
}

func (js *unansweredJetStream) send(unanswered, sent *int) bool {
	js.mu.Lock()
	defer js.mu.Unlock()
	*sent++
	if *unanswered > 0 {
		*unanswered--
		return false
	}
	return true
}

func (js *unansweredJetStream) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if !js.send(&js.unansweredReads, &js.reads) {
		return nil, context.DeadlineExceeded
	}
	return js.JetStreamContext.StreamInfo(stream, opts...)
}

func (js *unansweredJetStream) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if !js.send(&js.unansweredCreate, &js.creates) {
		return nil, context.DeadlineExceeded
	}
	if refusal := js.refusal(); refusal != nil {
		return nil, refusal
	}
	return js.JetStreamContext.AddStream(cfg, opts...)
}

func (js *unansweredJetStream) refusal() error {
	js.mu.Lock()
	defer js.mu.Unlock()
	return js.refuseCreate
}

func (js *unansweredJetStream) sent() (reads, creates int) {
	js.mu.Lock()
	defer js.mu.Unlock()
	return js.reads, js.creates
}

func TestAStreamReadTheServerLeavesUnansweredIsSentAgainAndTheStartGoesOn(t *testing.T) {
	t.Parallel()
	js, pages := streamTestJetStream(t)
	losing := &unansweredJetStream{JetStreamContext: js, unansweredReads: 1}
	cfg := parseConnectOptions([]ConnectOption(nil)).streamConfig()

	if _, err := ensureStreamWithConfig(countedReads(t.Context()), slog.Default(), plainCalls{losing}, pages, &cfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("a start whose first stream read drew no answer = %v, want it to go on", err)
	}

	if subjects := deployedStream(t, js).Config.Subjects; !slices.Equal(subjects, cfg.Subjects) {
		t.Fatalf("stream subjects = %v, want %v", subjects, cfg.Subjects)
	}
	if reads, _ := losing.sent(); reads != 2 {
		t.Fatalf("stream reads sent = %d, want 2: the lost one and the one that answered", reads)
	}
}

func TestACreateTheServerLeavesUnansweredIsSentAgainAndTheStartGoesOn(t *testing.T) {
	t.Parallel()
	js, pages := streamTestJetStream(t)
	losing := &unansweredJetStream{JetStreamContext: js, unansweredCreate: 1}
	cfg := parseConnectOptions([]ConnectOption(nil)).streamConfig()

	if _, err := ensureStreamWithConfig(t.Context(), slog.Default(), plainCalls{losing}, pages, &cfg, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("a start whose first create drew no answer = %v, want it to go on", err)
	}

	info := deployedStream(t, js)
	if !slices.Equal(info.Config.Subjects, cfg.Subjects) {
		t.Fatalf("stream subjects = %v, want %v", info.Config.Subjects, cfg.Subjects)
	}
	if id := info.Config.Metadata[StreamIDMetadataKey]; id == "" {
		t.Fatalf("stream metadata = %v, want the %s the create writes", info.Config.Metadata, StreamIDMetadataKey)
	}
	if _, creates := losing.sent(); creates != 2 {
		t.Fatalf("creates sent = %d, want 2: the lost one and the one that made the stream", creates)
	}
}

func TestARefusedCreateIsSentOnce(t *testing.T) {
	t.Parallel()
	js, pages := streamTestJetStream(t)
	refusal := &nats.APIError{Code: 400, ErrorCode: 10052, Description: "insufficient resources"}
	refused := &unansweredJetStream{JetStreamContext: js, refuseCreate: refusal}
	cfg := parseConnectOptions([]ConnectOption(nil)).streamConfig()

	_, err := ensureStreamWithConfig(t.Context(), slog.Default(), plainCalls{refused}, pages, &cfg, capsAnUnsetStream, atStart)
	var apiErr *nats.APIError
	if err == nil || !errors.As(err, &apiErr) || apiErr.ErrorCode != refusal.ErrorCode {
		t.Fatalf("a start whose create the server refused = %v, want that refusal back", err)
	}
	if _, creates := refused.sent(); creates != 1 {
		t.Fatalf("creates sent = %d, want 1: a refusal is the server's answer and is not sent again", creates)
	}
}

func TestAStreamReadTheServerNeverAnswersIsGivenUpOn(t *testing.T) {
	t.Parallel()
	js, pages := streamTestJetStream(t)
	lost := &unansweredJetStream{JetStreamContext: js, unansweredReads: 1 << 30}
	cfg := parseConnectOptions([]ConnectOption(nil)).streamConfig()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	_, err := ensureStreamWithConfig(ctx, slog.Default(), plainCalls{lost}, pages, &cfg, capsAnUnsetStream, atStart)
	if !unanswered(err) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a start whose stream read is never answered = %v, want the deadline back: a start that goes on sending writes no fatal line of its own", err)
	}
	if want := Stream + " STREAM.INFO"; !strings.Contains(err.Error(), want) {
		t.Fatalf("a start whose stream read is never answered = %v, want it to name %q", err, want)
	}
	if reads, _ := lost.sent(); reads < 2 {
		t.Fatalf("stream reads sent = %d, want the read sent again while the start's wait lasted", reads)
	}
}

func TestAStartThatFindsItsBucketSendsTheStreamReadAgain(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	config := &nats.KeyValueConfig{Bucket: "envoy_found_read_test", Storage: nats.FileStorage, Replicas: 3}
	if _, err := EnsureKeyValue(t.Context(), conn, js, config); err != nil {
		t.Fatalf("create the three-copy bucket: %v", err)
	}
	lost := &unansweredJetStream{JetStreamContext: js, unansweredReads: 1}
	if _, err := EnsureKeyValue(t.Context(), conn, lost, config); err != nil {
		t.Fatalf("a start whose first read of its bucket's stream drew no answer = %v, want it to go on", err)
	}
	if reads, _ := lost.sent(); reads < 2 {
		t.Fatalf("stream reads sent = %d, want the lost one and the one sent again", reads)
	}
}

func TestTheMaxAgeReadTheServerLeavesUnansweredIsSentAgain(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const bucket = "envoy_max_age_unanswered"
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, TTL: time.Minute}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	lost := &unansweredJetStream{JetStreamContext: js, unansweredReads: 1}
	age, err := SetKeyValueMaxAge(t.Context(), conn, lost, bucket, time.Hour)
	if err != nil || age != time.Hour {
		t.Fatalf("set the maximum age with the first read lost = %s, %v; want 1h0m0s and no error", age, err)
	}
	if reads, _ := lost.sent(); reads < 2 {
		t.Fatalf("stream reads sent = %d, want the lost one and the one sent again", reads)
	}
}
