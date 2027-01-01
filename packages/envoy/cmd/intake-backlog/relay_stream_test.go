package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pubsubgrpc "cloud.google.com/go/pubsub/v2/apiv1"
	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"google.golang.org/api/option"
	"google.golang.org/api/pubsub/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type relayStreamBroker struct {
	pubsubpb.UnimplementedSubscriberServer
	request        chan *pubsubpb.StreamingPullRequest
	messages       []*pubsubpb.ReceivedMessage
	beforeResponse <-chan struct{}
	firstError     error
	calls          atomic.Int32
}

func (b *relayStreamBroker) StreamingPull(stream pubsubpb.Subscriber_StreamingPullServer) error {
	request, err := stream.Recv()
	if err != nil {
		return err
	}
	b.request <- request
	if b.firstError != nil && b.calls.Add(1) == 1 {
		return b.firstError
	}
	if b.beforeResponse != nil {
		select {
		case <-b.beforeResponse:
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
	if err := stream.Send(&pubsubpb.StreamingPullResponse{ReceivedMessages: b.messages}); err != nil {
		return err
	}
	<-stream.Context().Done()
	return stream.Context().Err()
}

func (b *relayStreamBroker) start(t *testing.T) *pubsubgrpc.SubscriptionAdminClient {
	t.Helper()
	return startRelayStreamBroker(t, b)
}

func startRelayStreamBroker(t *testing.T, broker pubsubpb.SubscriberServer) *pubsubgrpc.SubscriptionAdminClient {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	pubsubpb.RegisterSubscriberServer(server, broker)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client, err := pubsubgrpc.NewSubscriptionAdminClient(t.Context(), option.WithGRPCConn(conn))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestRawRelayStreamingPullPreservesCustodyAndTransport(t *testing.T) {
	const raw = "projects/example-one/subscriptions/raw-counts"
	const output = "projects/example-one/topics/evaluator-batches"
	published := epoch.Add(3 * time.Second)
	opposite := relayWireBatch(nanos(epoch.Add(4*time.Second)), relayWireMember(relayWireID(1), 1, 1, epoch.Add(time.Second), published))
	for _, mode := range []string{"raw", "wrong transport"} {
		t.Run(mode, func(t *testing.T) {
			second := []byte(`{"malformed":true}`)
			if mode == "wrong transport" {
				second = opposite
			}
			stream := &relayStreamBroker{request: make(chan *pubsubpb.StreamingPullRequest, 1), messages: []*pubsubpb.ReceivedMessage{
				{AckId: "raw-0", Message: &pubsubpb.PubsubMessage{Data: []byte(receiverEntry), PublishTime: timestamppb.New(published)}},
				{AckId: "raw-1", Message: &pubsubpb.PubsubMessage{Data: second, PublishTime: timestamppb.New(published)}},
			}}
			read := stream.start(t)
			broker := &countBroker{t: t, pulls: map[string][]*pubsub.ReceivedMessage{raw: nil}}
			client, _ := broker.start(t)
			relay := countRelay{source: countSubscription{service: client, project: "example-one", name: raw}, topic: output,
				logger: slog.New(slog.NewTextHandler(io.Discard, nil)), health: &serviceHealth{}}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			groups := make(chan relayGroup, 1)
			result := make(chan error, 1)
			go func() { result <- relay.readStream(ctx, read, groups) }()
			select {
			case request := <-stream.request:
				if request.GetSubscription() != raw {
					t.Fatalf("opened stream for %q, want %q", request.GetSubscription(), raw)
				}
			case <-ctx.Done():
				t.Fatal("the relay never opened the raw stream")
			}
			if mode == "wrong transport" {
				select {
				case err := <-result:
					if err == nil || !strings.Contains(err.Error(), "delivered a relay batch") {
						t.Fatalf("wrong raw stream input returned %v", err)
					}
				case <-ctx.Done():
					t.Fatal("the relay did not reject the wrong transport")
				}
				if len(groups) != 0 || broker.publishes.Load() != 0 || broker.acknowledges.Load() != 0 {
					t.Fatal("the relay forwarded or acknowledged part of a wrong-transport frame")
				}
				return
			}
			select {
			case group := <-groups:
				if err := relay.forward(ctx, group, false); err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("the relay did not forward the raw stream frame")
			}
			cancel()
			<-result
			envelopes, ids := broker.written()
			if !slices.Equal(ids, []string{"raw-0", "raw-1"}) || len(envelopes) != 1 || broker.immediatePulls.Load() != 0 {
				t.Fatalf("stream delivery yielded acknowledgments %q, %d envelopes and %d immediate pulls", ids, len(envelopes), broker.immediatePulls.Load())
			}
			batch := readRelayBatch(envelopes[0])
			if batch == nil || len(batch.members) != 2 || batch.members[0].event == nil || batch.members[1].event != nil ||
				!batch.members[0].published.Equal(published) || !batch.members[1].published.Equal(published) {
				t.Fatalf("forwarded stream did not preserve valid and rejected originals: %s", envelopes[0])
			}
		})
	}
}

func TestIdleRelayProgressRequiresAResponseFromTheOpenStream(t *testing.T) {
	const raw = "projects/example-one/subscriptions/raw-counts"
	releaseResponse := make(chan struct{})
	stream := &relayStreamBroker{request: make(chan *pubsubpb.StreamingPullRequest, 1), beforeResponse: releaseResponse}
	reader := stream.start(t)
	broker := &countBroker{t: t, pulls: map[string][]*pubsub.ReceivedMessage{raw: nil}}
	client, _ := broker.start(t)
	relay := countRelay{source: countSubscription{service: client, project: "example-one", name: raw}, topic: "projects/example-one/topics/evaluator-batches",
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)), health: &serviceHealth{}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	readerExit := make(chan error, 1)
	go func() { readerExit <- relay.readStream(ctx, reader, make(chan relayGroup, 1)) }()
	select {
	case <-stream.request:
	case <-ctx.Done():
		t.Fatal("the relay never started the stream")
	}
	probeExit := make(chan error, 1)
	go func() { probeExit <- relay.probeIdle(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-probeExit
		<-readerExit
	})
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	quiet := time.NewTimer(1200 * time.Millisecond)
	defer quiet.Stop()
waiting:
	for {
		select {
		case <-ticker.C:
			if broker.publishes.Load() > 0 || relay.health.last.Load() != 0 {
				t.Fatal("the idle relay reported progress on a stream that never responded")
			}
		case <-quiet.C:
			break waiting
		case <-ctx.Done():
			t.Fatal("the no-response observation ended early")
		}
	}
	close(releaseResponse)
	for {
		select {
		case <-ticker.C:
			if broker.publishes.Load() > 0 && relay.health.last.Load() != 0 {
				return
			}
		case <-ctx.Done():
			t.Fatal("the idle relay did not report progress after the stream responded")
		}
	}
}

func TestRawRelayReopensStreamAfterInternalError(t *testing.T) {
	const raw = "projects/example-one/subscriptions/raw-counts"
	stream := &relayStreamBroker{
		request: make(chan *pubsubpb.StreamingPullRequest, 2), firstError: status.Error(codes.Internal, "transient server failure"),
		messages: []*pubsubpb.ReceivedMessage{
			{AckId: "raw-0", Message: &pubsubpb.PubsubMessage{Data: []byte(receiverEntry), PublishTime: timestamppb.New(epoch)}},
		},
	}
	reader := stream.start(t)
	relay := countRelay{source: countSubscription{project: "example-one", name: raw},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)), health: &serviceHealth{}}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	groups := make(chan relayGroup, 1)
	result := make(chan error, 1)
	go func() { result <- relay.readStream(ctx, reader, groups) }()
	select {
	case err := <-result:
		t.Fatalf("relay stopped on a retryable stream error: %v", err)
	case group := <-groups:
		if len(group.pending) != 1 || group.pending[0].event == nil {
			t.Fatal("reopened streaming pull did not deliver the raw count")
		}
		if got := len(stream.request); got != 2 {
			t.Fatalf("opened %d streams, want an initial stream and one retry", got)
		}
		first, reopened := <-stream.request, <-stream.request
		if first.GetClientId() == "" || reopened.GetClientId() != first.GetClientId() {
			t.Fatalf("expected the same nonempty client ID on retry, got %q then %q", first.GetClientId(), reopened.GetClientId())
		}
		if first.GetSubscription() != raw || reopened.GetSubscription() != raw {
			t.Fatalf("opened stream for %q and reopened for %q, want %q both times", first.GetSubscription(), reopened.GetSubscription(), raw)
		}
		cancel()
		<-result
	case <-ctx.Done():
		t.Fatal("the relay did not reopen the stream after its internal error")
	}
}

type disconnectDuringIdleBroker struct {
	pubsubpb.UnimplementedSubscriberServer
	streams                         atomic.Int32
	disconnect, replacementAccepted chan struct{}
}

func (b *disconnectDuringIdleBroker) StreamingPull(stream pubsubpb.Subscriber_StreamingPullServer) error {
	if _, err := stream.Recv(); err != nil {
		return err
	}
	if b.streams.Add(1) != 1 {
		close(b.replacementAccepted)
		<-stream.Context().Done()
		return stream.Context().Err()
	}
	if err := stream.Send(&pubsubpb.StreamingPullResponse{}); err != nil {
		return err
	}
	select {
	case <-b.disconnect:
		return status.Error(codes.Unavailable, "controlled disconnect")
	case <-stream.Context().Done():
		return stream.Context().Err()
	}
}

func TestIdleRelayCannotReportAfterItsStreamDisconnects(t *testing.T) {
	stream := &disconnectDuringIdleBroker{disconnect: make(chan struct{}), replacementAccepted: make(chan struct{})}
	reader := startRelayStreamBroker(t, stream)

	publishing, releasePublish, publishReturned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, ":pull") {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		if !strings.HasSuffix(r.URL.Path, ":publish") {
			t.Errorf("unexpected native operation %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		close(publishing)
		defer close(publishReturned)
		select {
		case <-releasePublish:
			_, _ = io.WriteString(w, `{"messageIds":["idle-1"]}`)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(httpServer.Close)
	client, err := pubsub.NewService(t.Context(), option.WithEndpoint(httpServer.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	relay := countRelay{source: countSubscription{service: client, project: "example-one", name: "projects/example-one/subscriptions/raw-counts"},
		topic: "projects/example-one/topics/evaluator-batches", logger: slog.New(slog.NewTextHandler(io.Discard, nil)), health: &serviceHealth{}}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	streamExit, probeExit := make(chan error, 1), make(chan error, 1)
	go func() { streamExit <- relay.readStream(ctx, reader, make(chan relayGroup, 1)) }()
	go func() { probeExit <- relay.probeIdle(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-probeExit
		<-streamExit
	})
	await := func(signal <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-signal:
		case <-ctx.Done():
			t.Fatalf("did not observe %s", what)
		}
	}
	await(publishing, "idle publish from the first responding stream")
	close(stream.disconnect)
	await(stream.replacementAccepted, "replacement stream without a response")
	close(releasePublish)
	await(publishReturned, "held publish's return")
	select {
	case <-time.After(250 * time.Millisecond):
		if relay.health.last.Load() != 0 {
			t.Fatal("idle publish refreshed relay readiness after its stream disconnected")
		}
	case <-ctx.Done():
		t.Fatal("observation ended too early")
	}
}
