package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
	"github.com/nats-io/nats.go"
)

const (
	RoleLanePendingMsgs  = 1_000_000
	RoleLanePendingBytes = 1 << 30
)

var errRoleLaneRefused = errors.New("bus: NATS refused the role-lane subscription")

func ConnectRoleLane(urls []string, machineID string, handler nats.MsgHandler, options ...ConnectOption) (*Client, string, error) {
	queues := []string{RoleLaneQueue, ListenerQueue(machineID)}
	logger := parseConnectOptions(options).logger
	client, err := openRoleLane(urls, RoleLaneQueue, handler, options)
	if err == nil {
		client.coreQueues = queues
		return client, RoleLaneQueue, nil
	}
	if !errors.Is(err, errRoleLaneRefused) {
		return nil, "", err
	}
	queue := ListenerQueue(machineID)
	logger.Warn("envoy role lane: the NATS user may not subscribe in the shared queue group; subscribing in the machine's",
		slog.String("refused_queue", RoleLaneQueue),
		slog.String("queue", queue),
		slog.String("error", err.Error()))
	if client, err = openRoleLane(urls, queue, handler, options); err != nil {
		return nil, "", err
	}
	client.coreQueues = queues
	return client, queue, nil
}

func openRoleLane(urls []string, queue string, handler nats.MsgHandler, options []ConnectOption) (*Client, error) {
	client, err := Connect(urls, append([]ConnectOption{WithName("envoy-role-lane")}, options...)...)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	if err := natsversion.ConnectedListenerRefusal(context.Background(), client.Connection()); err != nil {
		client.Close()
		return nil, err
	}
	subject := contracts.RoleTopicPrefix + ">"
	before := client.Conn.LastError()
	if _, err := client.subscribeCore(recoverableSubscription{
		transport:    coreSubscription,
		subject:      subject,
		queue:        queue,
		handler:      handler,
		pendingMsgs:  RoleLanePendingMsgs,
		pendingBytes: RoleLanePendingBytes,
	}); err != nil {
		client.Close()
		return nil, fmt.Errorf("subscribe: %w", err)
	}
	if err := client.flushWithinRequestWait(client.Conn, fmt.Sprintf("the role lane's subscription to %s in queue group %q", subject, queue)); err != nil {
		client.Close()
		return nil, err
	}
	if after := client.Conn.LastError(); !sameError(after, before) {
		client.Close()
		if refusal, ok := readSubscriptionRefusal(after); ok && refusal.subject == subject && refusal.queue == queue {
			return nil, fmt.Errorf("%w in queue group %q: %w", errRoleLaneRefused, queue, after)
		}
		return nil, after
	}
	return client, nil
}
