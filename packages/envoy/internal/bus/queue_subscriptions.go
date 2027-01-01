package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"
)

// DispatchEndpointsQueue is the queue group in which the listeners of one Dispatch identity share
// the requests to the endpoints that they serve for that Dispatch.
const DispatchEndpointsQueue = "envoy-dispatch-endpoints"

var errQueueEnded = errors.New("bus: the queue subscriptions have ended")

// QueueSubscriptions are plain queue subscriptions of one queue group on a Client's connection. They
// stand beside the core subscriptions that the Client recovers itself, one for each subject
// (SubscribeCore), and their owner renews them: after a refusal, and once the Client has replaced its connection
// (ConnectionChanged). Across a plain reconnect nats.go keeps them.
type QueueSubscriptions struct {
	client   *Client
	queue    string
	subjects []string
	handler  nats.MsgHandler

	renewing sync.Mutex

	mu     sync.Mutex
	ended  bool
	conn   *nats.Conn
	active map[string]*nats.Subscription
}

// QueueSubscriptions subscribes nothing before the first Renew.
func (c *Client) QueueSubscriptions(queue string, subjects []string, handler nats.MsgHandler) *QueueSubscriptions {
	q := &QueueSubscriptions{client: c, queue: queue, subjects: subjects, handler: handler, active: map[string]*nats.Subscription{}}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queueSubscriptions = append(c.queueSubscriptions, q)
	return q
}

// Stand reports whether the server holds a subscription to every subject.
func (q *QueueSubscriptions) Stand() bool {
	conn := q.client.Connection()
	q.mu.Lock()
	defer q.mu.Unlock()
	return conn != nil && conn == q.conn && conn.IsConnected() && len(q.active) == len(q.subjects)
}

// Renew subscribes each subject that has no standing subscription, and answers why any still has
// none. The subscriptions of a replaced connection end first, so that no request is taken twice.
func (q *QueueSubscriptions) Renew() error {
	q.renewing.Lock()
	defer q.renewing.Unlock()
	conn := q.client.Connection()
	q.mu.Lock()
	if q.ended || conn == nil {
		q.mu.Unlock()
		return nil
	}
	if q.conn != conn {
		for _, replaced := range q.active {
			_ = replaced.Unsubscribe()
		}
		clear(q.active)
		q.conn = conn
	}
	missing := slices.DeleteFunc(slices.Clone(q.subjects), func(subject string) bool { return q.active[subject] != nil })
	q.mu.Unlock()
	var failed []error
	for _, subject := range missing {
		err := q.subscribe(conn, subject)
		if errors.Is(err, errQueueEnded) {
			break
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("subscribe to %s: %w", describeSubscription(subject, q.queue), err))
		}
	}
	return errors.Join(failed...)
}

func (q *QueueSubscriptions) keep(subject string, sub *nats.Subscription) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.ended {
		q.active[subject] = sub
	}
	return !q.ended
}

func (q *QueueSubscriptions) subscribe(conn *nats.Conn, subject string) error {
	sent := recoverableSubscription{transport: coreSubscription, subject: subject, queue: q.queue, handler: q.handler}
	heard := q.client.heard.watch(conn)
	defer heard.stop()
	sub, refusal, err := q.client.sendCore(sent, heard, nil, reconnectsOf(conn))
	switch {
	case err != nil:
		return err
	case errors.Is(refusal, context.DeadlineExceeded):
		q.client.releaseAttempt(conn, sub)
		return fmt.Errorf("the server's answer was not clear within %s: %w", coreSendAnswerWait, refusal)
	case refusal != nil:
		q.client.releaseAttempt(conn, sub)
		return refusal
	case !q.keep(subject, sub):
		_ = sub.Drain()
		return errQueueEnded
	}
	if late, _ := heard.find(conn, refusesSubscription(sent.refusedBy)); late != nil {
		q.drop(subject)
		return late
	}
	return nil
}

func (q *QueueSubscriptions) refused(refusal subscriptionRefusalText) {
	if refusal.revoked || refusal.queue == q.queue {
		q.drop(refusal.subject)
	}
}

func (q *QueueSubscriptions) drop(subject string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if sub := q.active[subject]; sub != nil {
		_ = sub.Unsubscribe()
		delete(q.active, subject)
	}
}

// End takes no further request, and returns once the handler has each request that was delivered,
// or done closes. Every subscription ends, also where done is closed already, and a Renew that still
// runs keeps none that it makes.
func (q *QueueSubscriptions) End(done <-chan struct{}) {
	q.mu.Lock()
	q.ended = true
	active := q.active
	q.active = map[string]*nats.Subscription{}
	q.mu.Unlock()
	var draining []<-chan struct{}
	for _, sub := range active {
		handled := make(chan struct{})
		sub.SetClosedHandler(func(string) { close(handled) })
		if sub.Drain() == nil {
			draining = append(draining, handled)
		}
	}
	for _, handled := range draining {
		select {
		case <-handled:
		case <-done:
			return
		}
	}
}
