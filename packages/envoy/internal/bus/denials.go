package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

var publishRefusal = regexp.MustCompile(`Publish to ("(?:[^"\\]|\\.)*")`)

func unloggedPublishRefusals(record func(*nats.Conn, error)) nats.Option {
	return func(o *nats.Options) error {
		logged := o.AsyncErrorCB
		o.AsyncErrorCB = func(nc *nats.Conn, sub *nats.Subscription, err error) {
			if sub == nil && errors.Is(err, nats.ErrPermissionViolation) && publishRefusal.MatchString(err.Error()) {
				record(nc, err)
				return
			}
			if logged != nil {
				logged(nc, sub, err)
			}
		}
		return nil
	}
}

func refusedSubscriptions() nats.Option {
	return func(o *nats.Options) error {
		o.PermissionErrOnSubscribe = true
		logged := o.AsyncErrorCB
		o.AsyncErrorCB = func(nc *nats.Conn, sub *nats.Subscription, err error) {
			if refusal, ok := readSubscriptionRefusal(err); ok {
				if refusal.taken {
					_ = nc.ForceReconnect()
				}
				return
			}
			if logged != nil {
				logged(nc, sub, err)
			}
		}
		return nil
	}
}

func RefusedPublishSubject(err error) (string, bool) {
	match := publishRefusal.FindStringSubmatch(err.Error())
	if match == nil {
		return "", false
	}
	subject, unquoteErr := strconv.Unquote(match[1])
	if unquoteErr != nil {
		return "", false
	}
	return subject, true
}

const publishDenialRetention = time.Minute

const publishDenialDepth = 256

type publishViolation struct {
	violation error
	at        time.Time
}

func (c *Client) recordPublishDenial(nc *nats.Conn, violation error) bool {
	subject, ok := RefusedPublishSubject(violation)
	if !ok {
		return false
	}
	if c.answerSend(nc, subject, violation) {
		return true
	}
	at := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if nc != c.Conn && nc != c.installing {
		return true
	}
	if c.deniedPublishes == nil {
		c.deniedPublishes = make(map[string][]publishViolation)
	}
	for recorded, queue := range c.deniedPublishes {
		spent := 0
		for spent < len(queue) && at.Sub(queue[spent].at) > publishDenialRetention {
			spent++
		}
		switch {
		case spent == len(queue):
			delete(c.deniedPublishes, recorded)
		case spent > 0:
			c.deniedPublishes[recorded] = slices.Delete(queue, 0, spent)
		}
	}
	c.keepDeniedPublishes(subject, append(c.deniedPublishes[subject], publishViolation{violation: violation, at: at}))
	c.signalRefusal()
	return true
}

func (c *Client) keepDeniedPublishes(subject string, queue []publishViolation) {
	if len(queue) > publishDenialDepth {
		queue = slices.Delete(queue, 0, len(queue)-publishDenialDepth)
	}
	c.deniedPublishes[subject] = queue
}

type sendKey struct {
	conn    *nats.Conn
	subject string
}

type sentPublish struct {
	key        sendKey
	reconnects uint64
	call       *publishCall
	refusal    error
	ended      time.Time
	known      bool
}

type publishCall struct {
	owner   *Client
	refused context.Context
	refuse  context.CancelFunc
	refusal error
	sends   []*sentPublish
}

type sendOrder struct {
	mu      sync.Mutex
	holders int
}

type publishCallKey struct{}

func withPublishCall(ctx context.Context, call *publishCall) context.Context {
	return context.WithValue(ctx, publishCallKey{}, call)
}

func publishCallOf(ctx context.Context) *publishCall {
	call, _ := ctx.Value(publishCallKey{}).(*publishCall)
	return call
}

func publishTracker(c *Client, conn *nats.Conn) *Client {
	if c != nil {
		return c
	}
	return clientOwning(conn)
}

func (c *Client) newPublishCall() *publishCall {
	if c == nil {
		return nil
	}
	refused, refuse := context.WithCancel(context.Background())
	return &publishCall{owner: c, refused: refused, refuse: refuse}
}

func (call *publishCall) publish(conn *nats.Conn, subject string, reconnects uint64, write func() error) (*sentPublish, error) {
	if call == nil {
		return nil, write()
	}
	release := call.owner.holdSendOrder(subject)
	defer release()
	sent := call.track(conn, subject, reconnects)
	if err := write(); err != nil {
		sent.forget()
		return nil, err
	}
	return sent, nil
}

func (call *publishCall) track(conn *nats.Conn, subject string, reconnects uint64) *sentPublish {
	if call == nil {
		return nil
	}
	c := call.owner
	key := sendKey{conn: conn, subject: subject}
	sent := &sentPublish{key: key, reconnects: reconnects, call: call}
	c.sendsMu.Lock()
	defer c.sendsMu.Unlock()
	if c.sends == nil {
		c.sends = make(map[sendKey][]*sentPublish)
	}
	now := time.Now()
	c.sweepSendsLocked(now)
	c.sends[key] = append(c.liveSendsLocked(key, now), sent)
	call.sends = append(call.sends, sent)
	return sent
}

func (call *publishCall) end() {
	if call == nil {
		return
	}
	c := call.owner
	c.sendsMu.Lock()
	defer c.sendsMu.Unlock()
	now := time.Now()
	for _, sent := range call.sends {
		if sent.ended.IsZero() {
			sent.ended = now
		}
	}
	call.sends = nil
}

func (call *publishCall) refusalSoFar() error {
	if call == nil {
		return nil
	}
	call.owner.sendsMu.Lock()
	defer call.owner.sendsMu.Unlock()
	return call.refusal
}

func (call *publishCall) refusedSignal() <-chan struct{} {
	if call == nil {
		return nil
	}
	return call.refused.Done()
}

func (c *Client) holdSendOrder(subject string) (release func()) {
	c.sendsMu.Lock()
	if c.sendOrders == nil {
		c.sendOrders = make(map[string]*sendOrder)
	}
	order := c.sendOrders[subject]
	if order == nil {
		order = &sendOrder{}
		c.sendOrders[subject] = order
	}
	order.holders++
	c.sendsMu.Unlock()
	order.mu.Lock()
	return func() {
		order.mu.Unlock()
		c.sendsMu.Lock()
		defer c.sendsMu.Unlock()
		if order.holders--; order.holders == 0 {
			delete(c.sendOrders, subject)
		}
	}
}

func (sent *sentPublish) forget() {
	if sent == nil {
		return
	}
	c := sent.call.owner
	c.sendsMu.Lock()
	defer c.sendsMu.Unlock()
	c.keepSendsLocked(sent.key, slices.DeleteFunc(c.sends[sent.key], func(queued *sentPublish) bool { return queued == sent }))
}

func (sent *sentPublish) ownRefusal() error {
	if sent == nil {
		return nil
	}
	sent.call.owner.sendsMu.Lock()
	defer sent.call.owner.sendsMu.Unlock()
	if sent.refusal == nil {
		return nil
	}
	return deniedPublishError(sent.key.subject, sent.refusal)
}

func (sent *sentPublish) reported(err error) error {
	sent.call.owner.sendsMu.Lock()
	defer sent.call.owner.sendsMu.Unlock()
	if sent.refusal != nil {
		return deniedPublishError(sent.key.subject, sent.refusal)
	}
	if sent.ended.IsZero() {
		sent.ended = time.Now()
	}
	sent.known = true
	return err
}

func (sent *sentPublish) settle(err error) error {
	var denied *publishDenied
	switch {
	case sent == nil:
		return err
	case err == nil:
		sent.forget()
		return nil
	case errors.As(err, &denied):
		return sent.reported(err)
	}
	if own := sent.ownRefusal(); own != nil {
		return own
	}
	return err
}

func (c *Client) answerSend(nc *nats.Conn, subject string, violation error) bool {
	c.sendsMu.Lock()
	defer c.sendsMu.Unlock()
	now := time.Now()
	c.sweepSendsLocked(now)
	key := sendKey{conn: nc, subject: subject}
	queue := c.liveSendsLocked(key, now)
	if len(queue) == 0 {
		c.keepSendsLocked(key, queue)
		return false
	}
	sent := queue[0]
	c.keepSendsLocked(key, slices.Delete(queue, 0, 1))
	sent.refusal = violation
	switch {
	case sent.known:
		return true
	case !sent.ended.IsZero():
		return false
	}
	if call := sent.call; call.refusal == nil {
		call.refusal = deniedPublishError(subject, violation)
		call.refuse()
	}
	return true
}

func (c *Client) dropSendsBefore(nc *nats.Conn, reconnects uint64) {
	c.sendsMu.Lock()
	defer c.sendsMu.Unlock()
	for key, queue := range c.sends {
		if key.conn == nc {
			c.keepSendsLocked(key, slices.DeleteFunc(queue, func(sent *sentPublish) bool { return sent.reconnects < reconnects }))
		}
	}
}

func (c *Client) sweepSendsLocked(now time.Time) {
	if now.Sub(c.sendsSwept) <= publishDenialRetention {
		return
	}
	for key := range c.sends {
		c.keepSendsLocked(key, c.liveSendsLocked(key, now))
	}
	c.sendsSwept = now
}

func (c *Client) liveSendsLocked(key sendKey, now time.Time) []*sentPublish {
	queue := c.sends[key]
	spent := 0
	for spent < len(queue) && !queue[spent].ended.IsZero() && now.Sub(queue[spent].ended) > publishDenialRetention {
		spent++
	}
	return slices.Delete(queue, 0, spent)
}

func (c *Client) keepSendsLocked(key sendKey, queue []*sentPublish) {
	if len(queue) == 0 {
		delete(c.sends, key)
		return
	}
	c.sends[key] = queue
}

func (c *Client) deniedPublish(subject string, sentAt time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deniedPublishLocked(subject, sentAt)
}

func (c *Client) deniedPublishLocked(subject string, sentAt time.Time) error {
	if taken, ok := c.takeDeniedPublishLocked(subject, sentAt); ok {
		return taken.err()
	}
	return nil
}

func (c *Client) takeDeniedPublishLocked(subject string, sentAt time.Time) (takenDenial, bool) {
	queue := c.deniedPublishes[subject]
	for index, denial := range queue {
		if denial.at.Before(sentAt) {
			continue
		}
		if len(queue) == 1 {
			delete(c.deniedPublishes, subject)
		} else {
			c.deniedPublishes[subject] = slices.Delete(queue, index, index+1)
		}
		return takenDenial{subject: subject, publishViolation: denial}, true
	}
	return takenDenial{}, false
}

type takenDenial struct {
	subject string
	publishViolation
}

func (taken takenDenial) err() error {
	return deniedPublishError(taken.subject, taken.violation)
}

func (c *Client) takeDeniedPublishOf(subjects []string, sentAt time.Time) (takenDenial, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, subject := range subjects {
		if taken, ok := c.takeDeniedPublishLocked(subject, sentAt); ok {
			return taken, true
		}
	}
	return takenDenial{}, false
}

func (c *Client) putBackDeniedPublish(taken takenDenial) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.deniedPublishes == nil {
		c.deniedPublishes = make(map[string][]publishViolation)
	}
	queue := c.deniedPublishes[taken.subject]
	index, _ := slices.BinarySearchFunc(queue, taken.at, func(recorded publishViolation, at time.Time) int {
		return recorded.at.Compare(at)
	})
	c.keepDeniedPublishes(taken.subject, slices.Insert(queue, index, taken.publishViolation))
	c.signalRefusal()
}

func (c *Client) deniedPublishOf(subjects []string, sentAt time.Time) error {
	if taken, ok := c.takeDeniedPublishOf(subjects, sentAt); ok {
		return taken.err()
	}
	return nil
}

func (c *Client) deniedPublishMatching(matches func(subject string) bool, sentAt time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for subject := range c.deniedPublishes {
		if !matches(subject) {
			continue
		}
		if denial := c.deniedPublishLocked(subject, sentAt); denial != nil {
			return denial
		}
	}
	return nil
}

func (c *Client) refusalSignal() <-chan struct{} {
	return c.refusalContext().Done()
}

func (c *Client) refusalContext() context.Context {
	for {
		if wake := c.refusal.Load(); wake != nil {
			return wake.ctx
		}
		fresh := newRefusalWake()
		if c.refusal.CompareAndSwap(nil, fresh) {
			return fresh.ctx
		}
		fresh.cancel()
	}
}

type refusalWake struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func newRefusalWake() *refusalWake {
	ctx, cancel := context.WithCancel(context.Background())
	return &refusalWake{ctx: ctx, cancel: cancel}
}

func (c *Client) signalRefusal() {
	if old := c.refusal.Swap(newRefusalWake()); old != nil {
		old.cancel()
	}
}

func (c *Client) clearPublishDenials() {
	clear(c.deniedPublishes)
}

type publishDenied struct {
	subject   string
	violation error
}

func (e *publishDenied) Error() string {
	return fmt.Sprintf("bus: %v to %q: %v", ErrPublishDenied, e.subject, e.violation)
}

func (e *publishDenied) Unwrap() []error { return []error{ErrPublishDenied, e.violation} }

func deniedPublishError(subject string, violation error) error {
	return &publishDenied{subject: subject, violation: violation}
}

var (
	liveClientsMu sync.Mutex
	liveClients   = map[*Client]struct{}{}
)

func registerClient(c *Client) {
	liveClientsMu.Lock()
	defer liveClientsMu.Unlock()
	liveClients[c] = struct{}{}
}

func forgetClient(c *Client) {
	liveClientsMu.Lock()
	defer liveClientsMu.Unlock()
	delete(liveClients, c)
}

func clientOwning(conn *nats.Conn) *Client {
	if conn == nil {
		return nil
	}
	liveClientsMu.Lock()
	defer liveClientsMu.Unlock()
	for client := range liveClients {
		if owned := client.severable.Load(); owned != nil && owned.conn == conn {
			return client
		}
	}
	return nil
}

func loggerOwning(conn *nats.Conn) *slog.Logger {
	return clientOwning(conn).log()
}

func clockOwning(conn *nats.Conn) clock.Clock {
	return clientOwning(conn).ownClock()
}

func refusedBy[T any](owner *Client, subjects []string, send func() (T, error)) (T, error) {
	if owner == nil {
		return send()
	}
	return refusedByRecord(owner, func(sentAt time.Time) error { return owner.deniedPublishOf(subjects, sentAt) }, send, nil, subjects...)
}

func refusedByRecord[T any](owner *Client, denied func(sentAt time.Time) error, send func() (T, error), release func(T), subjects ...string) (T, error) {
	signal := owner.refusalSignal()
	sentAt := time.Now()
	type answer struct {
		value T
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		value, err := send()
		answered <- answer{value: value, err: err}
	}()
	for {
		select {
		case got := <-answered:
			if unanswered(got.err) {
				if denial := denied(sentAt); denial != nil {
					owner.backOffBucketRefusal(denial)
					return got.value, denial
				}
			} else if len(subjects) != 0 && (got.err == nil || serverAnswered(got.err) || errors.Is(got.err, nats.ErrBucketNotFound)) {
				owner.clearBucketRefusals(subjects)
			}
			return got.value, got.err
		case <-signal:
			signal = owner.refusalSignal()
			denial := denied(sentAt)
			owner.signalledRecordReadForTest(denial)
			if denial != nil {
				owner.backOffBucketRefusal(denial)
				if release != nil {
					go func() {
						if got := <-answered; got.err == nil {
							release(got.value)
						}
					}()
				}
				var none T
				return none, denial
			}
		}
	}
}

func refusedAfter[T any](owner *Client, subjects func() []string, send func() (T, error)) (T, error) {
	if owner == nil {
		return send()
	}
	sentAt := time.Now()
	value, err := send()
	return value, owner.sentAnswer(subjects, sentAt, err)
}

func refusedByContext[T any](owner *Client, ctx context.Context, subjects func() []string, send func(ctx context.Context) (T, error)) (T, error) {
	if owner == nil {
		return send(ctx)
	}
	sentAt := time.Now()
	sendCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	watch := &refusalWatch{owner: owner, subjects: subjects, sentAt: sentAt, cancel: cancel}
	watch.arm()
	value, err := send(sendCtx)
	if taken, ok := watch.stop(); ok {
		if err != nil && !serverAnswered(err) {
			return value, taken.err()
		}
		owner.putBackDeniedPublish(taken)
	}
	return value, owner.sentAnswer(subjects, sentAt, err)
}

func refusedByOwnSends[T any](owner *Client, ctx context.Context, subjects func() []string, send func(ctx context.Context) (T, error)) (T, error) {
	if owner == nil {
		return send(ctx)
	}
	sendCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	call := owner.newPublishCall()
	stopWatch := context.AfterFunc(call.refused, cancel)
	value, err := send(withPublishCall(sendCtx, call))
	stopWatch()
	call.end()
	if refusal := call.refusalSoFar(); refusal != nil && err != nil && !serverAnswered(err) {
		return value, refusal
	}
	if owner.hasBucketRefusalLog.Load() && (err == nil || serverAnswered(err) || errors.Is(err, nats.ErrKeyNotFound)) {
		owner.clearBucketRefusals(subjects())
	}
	return value, err
}

type refusalWatch struct {
	owner    *Client
	subjects func() []string
	sentAt   time.Time
	cancel   context.CancelFunc
	mu       sync.Mutex
	stopped  bool
	stopWake func() bool
	taken    takenDenial
	took     bool
}

func (w *refusalWatch) arm() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopWake = context.AfterFunc(w.owner.refusalContext(), w.wake)
}

func (w *refusalWatch) wake() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	w.stopWake = context.AfterFunc(w.owner.refusalContext(), w.wake)
	if taken, ok := w.owner.takeDeniedPublishOf(w.subjects(), w.sentAt); ok {
		w.stopWake()
		w.stopped = true
		w.taken, w.took = taken, true
		w.cancel()
	}
}

func (w *refusalWatch) stop() (takenDenial, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	w.stopWake()
	return w.taken, w.took
}

func (c *Client) sentAnswer(subjects func() []string, sentAt time.Time, err error) error {
	if unanswered(err) {
		if denial := c.deniedPublishOf(subjects(), sentAt); denial != nil {
			return denial
		}
	} else if c.hasBucketRefusalLog.Load() && (err == nil || serverAnswered(err) || errors.Is(err, nats.ErrKeyNotFound)) {
		c.clearBucketRefusals(subjects())
	}
	return err
}
