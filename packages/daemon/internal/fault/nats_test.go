package fault_test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func TestTheNATSPolicySortsEachErrorOfTheBus(t *testing.T) {
	t.Parallel()
	check := func(op fault.Op, cause error, class fault.Class, code string) {
		t.Helper()
		got := fault.NATS(op, cause)
		checkFault(t, &got, fault.NATSBoundary, op, class, code, cause)
	}
	_, addr := testnats.StartInProcess(t)
	nc := testnats.Connect(t, addr)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, missingStream := js.Stream(ctx, "MISSING")
	check(fault.NATSStreamGet, missingStream, fault.Gone, "stream_not_found")
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "POLICY", Subjects: []string{"policy.>"}, Storage: jetstream.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	_, missingConsumer := stream.Consumer(ctx, "MISSING")
	check(fault.NATSConsumerGet, missingConsumer, fault.Gone, "consumer_not_found")
	check(fault.NATSConsumerDelete, stream.DeleteConsumer(ctx, "MISSING"), fault.Gone, "consumer_not_found")
	messages, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	_, missingMessage := messages.GetMsg("POLICY", 1, nats.Context(ctx))
	check(fault.NATSMessageGet, missingMessage, fault.Gone, "message_not_found")
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "LIMITED", Subjects: []string{"limited.>"}, Storage: jetstream.MemoryStorage, MaxConsumers: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateConsumer(ctx, "LIMITED", jetstream.ConsumerConfig{Durable: "first"}); err != nil {
		t.Fatal(err)
	}
	_, overLimit := js.CreateConsumer(ctx, "LIMITED", jetstream.ConsumerConfig{Durable: "second"})
	check(fault.NATSConsumerCreate, overLimit, fault.Permanent, "maximum_consumers_limit")
	check(fault.NATSConsumerCreate, fmt.Errorf("create: %w", overLimit), fault.Permanent, "maximum_consumers_limit")
	check(fault.NATSConsumerCreate, missingConsumer, fault.Transient, "unknown")

	if _, err := nc.Subscribe("silent", func(*nats.Msg) {}); err != nil {
		t.Fatal(err)
	}
	if err := nc.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	_, timeout := nc.Request("silent", nil, 60*time.Millisecond)
	if !errors.Is(timeout, nats.ErrTimeout) {
		t.Fatalf("silent NATS request: %v, want request timeout", timeout)
	}
	check(fault.NATSConnect, timeout, fault.Transient, "unknown")
	waiting, stop := context.WithTimeout(ctx, 60*time.Millisecond)
	defer stop()
	_, deadline := nc.RequestWithContext(waiting, "silent", nil)
	check(fault.NATSConsumerDelete, deadline, fault.Transient, "deadline_exceeded")
	check(fault.NATSConnect, deadline, fault.Transient, "unknown")

	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := socket.Addr().String()
	if err := socket.Close(); err != nil {
		t.Fatal(err)
	}
	refused, dialErr := nats.Connect("nats://"+address, nats.Name(t.Name()), nats.Timeout(time.Second))
	if refused != nil {
		refused.Close()
		t.Fatal("connected to the released port")
	}
	if got := fault.NATS(fault.NATSConnect, dialErr); !got.RecognizedTransient() {
		t.Fatalf("refused NATS connection: %v, classified as %+v", dialErr, got)
	}

	network := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("refused")}
	check(fault.NATSConnect, network, fault.Transient, "network_operation")
	check(fault.NATSConnect, nats.ErrNoServers, fault.Transient, "no_servers")
	check(fault.NATSConnect, fmt.Errorf("open ENVOY_NOTIFICATIONS: %w", nats.ErrReconnectBufExceeded), fault.Transient, "reconnect_buffer_exceeded")
	check(fault.NATSConnect, errors.Join(network, nats.ErrPermissionViolation), fault.Permanent, "permission_violation")
	check(fault.NATSConnect, errors.Join(network, nats.ErrAuthorization), fault.Permanent, "authorization_violation")
	check(fault.NATSConnect, errors.Join(network, tls.AlertError(40)), fault.Permanent, "tls_alert")
	check(fault.NATSConnect, &url.Error{Op: "Get", Err: context.DeadlineExceeded}, fault.Transient, "unknown")
	check(fault.NATSConnect, errors.New("invalid seed"), fault.Transient, "unknown")
	check(fault.NATSServiceAuth, fmt.Errorf("wrapped: %w", nats.ErrAuthorization), fault.Transient, "authorization_violation")
	check(fault.NATSServiceAuth, nats.ErrPermissionViolation, fault.Transient, "unknown")
	check(fault.NATSAsync, fmt.Errorf("wrapped: %w", nats.ErrPermissionViolation), fault.Permanent, "permission_violation")
	check(fault.NATSAsync, nats.ErrAuthorization, fault.Transient, "unknown")
	check(fault.NATSAckProgress, jetstream.ErrMsgAlreadyAckd, fault.Gone, "message_already_acknowledged")
	check(fault.NATSAckProgress, jetstream.ErrConsumerNotFound, fault.Transient, "unknown")
	check(fault.NATSAckProgress, nil, 0, "")
}
