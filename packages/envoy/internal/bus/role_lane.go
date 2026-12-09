package bus

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The role FIFO charges payload and encoded headers, including a running
// callback, up to either limit. A separate 64-slot native channel and one intake
// handoff add at most 65*M payload bytes, where M is the largest server-wide
// max_payload reachable across initial connections, reconnects and replacements.
// Addresses, message objects and parser buffers are additional heap use.
const (
	RoleLanePendingMsgs  = 1_000_000
	RoleLanePendingBytes = 1 << 30
)

var errRoleLaneRefused = errors.New("bus: NATS refused the role-lane subscription")

// ConnectRoleLane creates one logical role registration, owned channel and FIFO
// before its first native subscribe. Initial shared/machine fallback, retries,
// native reconnects and replacement connections all retain that queue. Native
// channel-full incidents, exact FIFO refusals and final untaken messages are
// separate populations. Neither finite buffer promises lossless overload.
// Ordinary SubscribeCore and session consumers retain native callback APIs.
func ConnectRoleLane(urls []string, machineID string, handler nats.MsgHandler, options ...ConnectOption) (*Client, string, error) {
	settings := parseConnectOptions(options)
	client, err := Connect(urls, append([]ConnectOption{WithName("envoy-role-lane")}, options...)...)
	if err != nil {
		return nil, "", fmt.Errorf("connect: %w", err)
	}
	q := newRoleDelivery(client, handler, settings.roleQueue)
	client.roleQueue.Store(q)
	client.coreQueues = []string{RoleLaneQueue, ListenerQueue(machineID)}
	for _, queue := range client.coreQueues {
		err = client.openRoleLane(queue, handler, q)
		if err == nil {
			return client, queue, nil
		}
		if !errors.Is(err, errRoleLaneRefused) {
			client.Close()
			return nil, "", err
		}
		if queue == RoleLaneQueue {
			client.log().Warn("envoy role lane: the NATS user may not subscribe in the shared queue group; subscribing in the machine's",
				slog.String("refused_queue", queue), slog.String("queue", ListenerQueue(machineID)), slog.String("error", err.Error()))
		}
	}
	client.Close()
	return nil, "", err
}

func (c *Client) openRoleLane(queue string, handler nats.MsgHandler, q *roleDelivery) error {
	conn := c.Connection()
	c.mu.Lock()
	js := c.js
	c.mu.Unlock()
	registration := recoverableSubscription{transport: coreSubscription, subject: contracts.RoleTopicPrefix + ">", queue: queue, handler: handler, roleQueue: q}
	c.subscriptionsMu.Lock()
	slot := &c.subscriptions[coreSubscription]
	if !q.reserveBind() {
		c.subscriptionsMu.Unlock()
		return errStopped
	}
	*slot = registration
	slot.binding = make(chan struct{})
	slot.sentOn, slot.sentReconnects = conn, reconnectsOf(conn)
	c.subscriptionsMu.Unlock()
	sub, accepted, err := c.sendCore(registration, conn, js, reconnectsOf(conn))
	if err == nil && !accepted {
		_ = sub.Unsubscribe()
		err = fmt.Errorf("%w in queue group %q: %w", errRoleLaneRefused, queue, conn.LastError())
	}
	if err := c.endBind(slot, sub, err, true); err != nil {
		return err
	}
	c.subscriptionsMu.Lock()
	slot.refused = false
	c.subscriptionsMu.Unlock()
	return nil
}

// RoleLaneQueueRefusals is the exact number of owned-FIFO refusals, independent
// of native slow-consumer episodes and the memoized terminal untaken count.
func (c *Client) RoleLaneQueueRefusals() uint64 {
	if q := c.roleQueue.Load(); q != nil {
		return q.refusals.Load()
	}
	return 0
}

// RoleLaneQueueReceived is the number of role messages intake has settled
// (either appended to the FIFO or refused beyond a limit).
func (c *Client) RoleLaneQueueReceived() uint64 {
	if q := c.roleQueue.Load(); q != nil {
		return q.received.Load()
	}
	return 0
}
