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

func ConnectRoleLane(urls []string, machineID string, handler nats.MsgHandler, options ...ConnectOption) (*Client, string, error) {
	queues := []string{RoleLaneQueue, ListenerQueue(machineID)}
	logger := parseConnectOptions(options).logger
	client, err := openRoleLane(urls, RoleLaneQueue, handler, options, queues)
	if err == nil {
		return client, RoleLaneQueue, nil
	}
	if !errors.Is(err, ErrSubscriptionRefused) {
		return nil, "", err
	}
	queue := ListenerQueue(machineID)
	logger.Warn("envoy role lane: the NATS user may not subscribe in the shared queue group; subscribing in the machine's",
		slog.String("refused_queue", RoleLaneQueue),
		slog.String("queue", queue),
		slog.String("error", err.Error()))
	if client, err = openRoleLane(urls, queue, handler, options, queues); err != nil {
		return nil, "", err
	}
	return client, queue, nil
}

func openRoleLane(urls []string, queue string, handler nats.MsgHandler, options []ConnectOption, queues []string) (*Client, error) {
	client, err := Connect(urls, append([]ConnectOption{WithName("envoy-role-lane")}, options...)...)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	if err := natsversion.ConnectedListenerRefusal(context.Background(), client.Connection()); err != nil {
		client.Close()
		return nil, err
	}
	subject := contracts.RoleTopicPrefix + ">"
	if _, err := client.SubscribeAccepted(context.Background(), client.Connection, subject, func() (*nats.Subscription, error) {
		return client.subscribeCore(recoverableSubscription{
			transport:    coreSubscription,
			subject:      subject,
			queue:        queue,
			handler:      handler,
			queues:       queues,
			pendingMsgs:  RoleLanePendingMsgs,
			pendingBytes: RoleLanePendingBytes,
		})
	}); err != nil {
		client.Close()
		return nil, fmt.Errorf("subscribe the role lane in queue group %q: %w", queue, err)
	}
	return client, nil
}
