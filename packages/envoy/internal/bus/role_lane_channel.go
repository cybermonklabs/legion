package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock"
)

const roleChannelCapacity = 64

// RoleLaneDrain separates the locally final untaken count from native cleanup.
// Untaken is immutable after CountReady. CleanupDone can remain open while a
// native lock, credential callback or socket write prevents native cleanup.
// Copies of a listener's lane share this handle and its report-once ownership.
type RoleLaneDrain struct {
	CountReady  chan struct{}
	CleanupDone chan struct{}
	mu          sync.Mutex
	untaken     int
	measured    bool
	err         error
	reported    atomic.Bool
}

// Untaken returns the final count and whether this client owns a role queue.
// The caller waits for CountReady first. Unmetered is distinct from measured zero.
func (d *RoleLaneDrain) Untaken() (int, bool) {
	<-d.CountReady
	return d.untaken, d.measured
}

// ReportOnce reserves reporting for this logical drain, not for a copied lane.
func (d *RoleLaneDrain) ReportOnce() bool { return d.reported.CompareAndSwap(false, true) }

// Err preserves every observed drain cause, including errors.Is classification.
// A native error can be added until CleanupDone closes.
func (d *RoleLaneDrain) Err() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.err
}

func (d *RoleLaneDrain) addError(err error) {
	if err == nil {
		return
	}
	d.mu.Lock()
	d.err = errors.Join(d.err, err)
	d.mu.Unlock()
}

type roleQueueSettings struct {
	messages, bytes int
	enter, leave    func()
	refused         func(*nats.Msg, string)
	// These scheduling seams are nil in production and never run under mu.
	afterReceive, beforeTake, beforeLeave, beforeNativeBind func()
	afterDrainDecision                                      func(sourcesDone bool)
}

// WithRoleLaneCallbacks transfers pending ownership around the entire callback,
// including decode errors and non-role early returns. The refusal callback runs
// only for a rejected message, after its exact counter and intake handoff settle.
func WithRoleLaneCallbacks(enter, leave func(), refused func(*nats.Msg, string)) ConnectOption {
	return clientOption(func(opts *connectOpts) {
		opts.roleQueue.enter, opts.roleQueue.leave, opts.roleQueue.refused = enter, leave, refused
	})
}

// roleDelivery owns one receive channel across every native attempt. The FIFO's
// charged budget includes the running callback until its outer deferred leave.
// Only the leaf mutex governs admission, reservations and terminal accounting;
// no path holding it calls a handler, logger or native subscription operation.
type roleDelivery struct {
	client                                                  *Client
	clock                                                   clock.Clock
	settings                                                roleQueueSettings
	incoming                                                chan *nats.Msg
	ready, changed                                          chan struct{}
	stop, intakeStop, intakeStopped, intakeDone, workerDone chan struct{}
	handle                                                  *RoleLaneDrain
	received, refusals                                      atomic.Uint64

	mu                                                      sync.Mutex
	queue                                                   []*nats.Msg
	first, count, chargedMessages, chargedBytes             int
	running, receiving, frozen, intakeEnding, intakeRetired bool
	started, nativeFinished, cleanupFinished                bool
	bindings                                                int
	sources                                                 map[*nats.Subscription]struct{}
	cutOnce                                                 sync.Once
}

func newRoleDelivery(client *Client, handler nats.MsgHandler, settings roleQueueSettings) *roleDelivery {
	if settings.messages <= 0 {
		settings.messages = RoleLanePendingMsgs
	}
	if settings.bytes <= 0 {
		settings.bytes = RoleLanePendingBytes
	}
	q := &roleDelivery{
		client: client, clock: client.ownClock(), settings: settings,
		incoming: make(chan *nats.Msg, roleChannelCapacity),
		ready:    make(chan struct{}, 1), changed: make(chan struct{}, 1),
		stop: make(chan struct{}), intakeStop: make(chan struct{}), intakeStopped: make(chan struct{}), intakeDone: make(chan struct{}), workerDone: make(chan struct{}),
		queue: make([]*nats.Msg, settings.messages), sources: make(map[*nats.Subscription]struct{}),
		handle: &RoleLaneDrain{CountReady: make(chan struct{}), CleanupDone: make(chan struct{}), measured: true},
	}
	go q.intake()
	go q.work(handler)
	return q
}

func (q *roleDelivery) notify() {
	select {
	case q.changed <- struct{}{}:
	default:
	}
}

func (q *roleDelivery) wakeWorker() {
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

func roleMessageWeight(msg *nats.Msg) int {
	return msg.Size() - len(msg.Subject) - len(msg.Reply)
}

func (q *roleDelivery) retireIntakeLocked() {
	if !q.intakeRetired {
		q.intakeRetired = true
		close(q.intakeStopped)
	}
}

func (q *roleDelivery) intake() {
	defer close(q.intakeDone)
	for {
		// Check the terminal state before every receive, even under continuous load.
		q.mu.Lock()
		if q.intakeEnding {
			q.retireIntakeLocked()
			q.mu.Unlock()
			return
		}
		q.receiving = true
		q.mu.Unlock()
		var msg *nats.Msg
		select {
		case <-q.intakeStop:
			q.mu.Lock()
			q.receiving = false
			q.retireIntakeLocked()
			q.mu.Unlock()
			q.notify()
			return
		case msg = <-q.incoming:
		}
		if hook := q.settings.afterReceive; hook != nil {
			hook()
		}
		weight := roleMessageWeight(msg)
		limit := ""
		q.mu.Lock()
		switch {
		case q.chargedMessages >= q.settings.messages:
			limit = "messages"
		case weight > q.settings.bytes-q.chargedBytes:
			limit = "bytes"
		default:
			q.queue[(q.first+q.count)%len(q.queue)] = msg
			q.count++
			q.chargedMessages++
			q.chargedBytes += weight
		}
		if limit != "" {
			q.refusals.Add(1)
		}
		q.received.Add(1)
		q.receiving = false
		if q.intakeEnding {
			q.retireIntakeLocked()
		}
		q.mu.Unlock()
		q.notify()
		q.wakeWorker()
		// Once intakeStopped is closed this goroutine can never receive again.
		// An already-settled refusal's logger may still be running: it owns no
		// handoff and cannot delay the cut or alter its count.
		if limit != "" && q.settings.refused != nil {
			q.settings.refused(msg, limit)
		}
	}
}

func (q *roleDelivery) work(handler nats.MsgHandler) {
	defer close(q.workerDone)
	for {
		select {
		case <-q.stop:
			return
		case <-q.ready:
		}
		for {
			if hook := q.settings.beforeTake; hook != nil {
				hook()
			}
			q.mu.Lock()
			if q.frozen || q.count == 0 {
				frozen := q.frozen
				q.mu.Unlock()
				if frozen {
					return
				}
				break
			}
			msg := q.queue[q.first]
			q.queue[q.first] = nil
			q.first = (q.first + 1) % len(q.queue)
			q.count--
			q.running = true
			if q.settings.enter != nil {
				q.settings.enter()
			}
			q.mu.Unlock()
			q.notify()
			func() {
				defer q.leave(msg)
				handler(msg)
				if hook := q.settings.beforeLeave; hook != nil {
					hook()
				}
			}()
		}
	}
}

func (q *roleDelivery) leave(msg *nats.Msg) {
	q.mu.Lock()
	q.chargedMessages--
	q.chargedBytes -= roleMessageWeight(msg)
	q.running = false
	if q.settings.leave != nil {
		q.settings.leave()
	}
	q.mu.Unlock()
	q.notify()
}

func (q *roleDelivery) reserveBind() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.frozen {
		return false
	}
	q.bindings++
	return true
}

func (q *roleDelivery) endBind() {
	q.mu.Lock()
	q.bindings--
	if q.bindings < 0 {
		panic("role lane bind ownership underflow")
	}
	q.mu.Unlock()
	q.notify()
	q.finishCleanup()
}

func (q *roleDelivery) bind(conn *nats.Conn, subject, queue string) (*nats.Subscription, error) {
	q.mu.Lock()
	frozen := q.frozen
	q.mu.Unlock()
	if frozen {
		return nil, errStopped
	}
	if hook := q.settings.beforeNativeBind; hook != nil {
		hook()
	}
	sub, err := conn.ChanQueueSubscribe(subject, queue, q.incoming)
	if err != nil {
		return nil, err
	}
	q.mu.Lock()
	q.sources[sub] = struct{}{}
	frozen = q.frozen
	q.mu.Unlock()
	go q.watchSource(sub)
	q.notify()
	if frozen {
		go func() { _ = sub.Unsubscribe() }()
		return sub, errStopped
	}
	return sub, nil
}

func (q *roleDelivery) watchSource(sub *nats.Subscription) {
	pace := time.NewTicker(drainPace)
	defer pace.Stop()
	for sub.IsValid() {
		<-pace.C
	}
	q.mu.Lock()
	delete(q.sources, sub)
	q.mu.Unlock()
	q.notify()
	q.finishCleanup()
}

// BeginRoleLaneDrain starts only metadata and a timer before returning. In
// particular, it never takes a client/native lock or reads connection status.
func (c *Client) BeginRoleLaneDrain(timeout time.Duration) *RoleLaneDrain {
	q := c.roleQueue.Load()
	if q == nil {
		d := &RoleLaneDrain{CountReady: make(chan struct{}), CleanupDone: make(chan struct{})}
		close(d.CountReady)
		close(d.CleanupDone)
		return d
	}
	q.mu.Lock()
	if q.started {
		q.mu.Unlock()
		return q.handle
	}
	q.started = true
	share := timeout - min(drainHookReserve, timeout*3/10)
	timer := q.clock.NewTimer(share)
	q.mu.Unlock()
	go q.awaitCut(timer)
	go func() { err := c.drainNative(timeout); q.nativeEnded(err) }()
	return q.handle
}

func (q *roleDelivery) awaitCut(timer clock.Timer) {
	defer timer.Stop()
	for {
		q.mu.Lock()
		sourcesDone := q.nativeFinished && q.bindings == 0 && len(q.sources) == 0
		if sourcesDone && len(q.incoming) == 0 && !q.intakeEnding {
			q.intakeEnding = true
			close(q.intakeStop)
			if !q.receiving {
				q.retireIntakeLocked()
			}
		}
		done := sourcesDone && q.intakeRetired && q.count == 0 && !q.running && len(q.incoming) == 0
		q.mu.Unlock()
		if done {
			q.cut(nil)
		}
		if hook := q.settings.afterDrainDecision; hook != nil {
			hook(sourcesDone)
		}
		if done {
			return
		}
		select {
		case <-timer.C():
			q.cut(&UndrainedError{err: fmt.Errorf("drain NATS: %w", context.DeadlineExceeded)})
			return
		case <-q.handle.CountReady:
			return
		case <-q.changed:
		}
	}
}

func (q *roleDelivery) cut(cause error) {
	q.cutOnce.Do(func() {
		q.mu.Lock()
		q.frozen = true
		close(q.stop)
		if !q.intakeEnding {
			q.intakeEnding = true
			close(q.intakeStop)
		}
		if !q.receiving {
			q.retireIntakeLocked()
		}
		q.mu.Unlock()
		<-q.intakeStopped
		// No receiver remains. A racing native send is either retained in a
		// real slot or refused after this finite channel becomes permanently full.
		markers := 0
	fill:
		for markers < cap(q.incoming) {
			select {
			case q.incoming <- nil:
				markers++
			default:
				break fill
			}
		}
		q.mu.Lock()
		q.handle.untaken = q.count + cap(q.incoming) - markers
		q.mu.Unlock()
		q.handle.addError(cause)
		close(q.handle.CountReady)
		// Native cleanup begins after the local count is published. It may block
		// without delaying held-message keeps on the listener's other connection.
		go q.stopSources()
	})
}

func (q *roleDelivery) stopSources() {
	q.mu.Lock()
	sources := make([]*nats.Subscription, 0, len(q.sources))
	for sub := range q.sources {
		sources = append(sources, sub)
	}
	q.mu.Unlock()
	for _, sub := range sources {
		_ = sub.Unsubscribe()
	}
	q.finishCleanup()
}

func (q *roleDelivery) nativeEnded(err error) {
	q.handle.addError(err)
	q.mu.Lock()
	q.nativeFinished = true
	q.mu.Unlock()
	q.notify()
	q.finishCleanup()
}

func (q *roleDelivery) close() {
	q.mu.Lock()
	q.started = true
	q.mu.Unlock()
	go q.cut(nil)
}

func (q *roleDelivery) finishCleanup() {
	q.mu.Lock()
	ready := q.frozen && q.nativeFinished && q.bindings == 0 && len(q.sources) == 0 && !q.cleanupFinished
	if ready {
		q.cleanupFinished = true
	}
	q.mu.Unlock()
	if !ready {
		return
	}
	<-q.handle.CountReady
	q.mu.Lock()
	q.queue = nil
	q.mu.Unlock()
	// Every possible native sender has ended. Only now may the private markers
	// and retained channel references be released. The channel is never closed.
	for {
		select {
		case <-q.incoming:
		default:
			close(q.handle.CleanupDone)
			return
		}
	}
}

func (q *roleDelivery) slowConsumer(count *atomic.Uint64) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.frozen {
		return false
	}
	count.Add(1)
	return true
}
