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

// RefusedSubscriptionSubject returns the subject of the subscription that the NATS server refuses with err.
func RefusedSubscriptionSubject(err error) (string, bool) {
	refusal, refused := readSubscriptionRefusal(err)
	return refusal.subject, refused
}

const publishDenialRetention = time.Minute

const publishDenialDepth = 256

type publishViolation struct {
	violation error
	at        time.Time
}

func (c *Client) recordPublishDenial(nc *nats.Conn, violation error, at time.Time) bool {
	subject, ok := RefusedPublishSubject(violation)
	if !ok {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if nc != c.Conn && nc != c.installing {
		return true
	}
	for recorded, queue := range c.deniedPublishes {
		if kept := recentDenials(queue, at); len(kept) == 0 {
			delete(c.deniedPublishes, recorded)
		} else {
			c.deniedPublishes[recorded] = kept
		}
	}
	if read := indexOfDenial(c.readDenials, violation); read >= 0 {
		if noted := c.readDenials[read].at; noted.Before(at) {
			at = noted
		}
		c.readDenials = slices.Delete(c.readDenials, read, read+1)
	}
	c.insertDeniedPublish(subject, publishViolation{violation: violation, at: at})
	return true
}

func (c *Client) noteDenialReadBeforeItsReport(denied *publishDenied) {
	if c == nil {
		return
	}
	at := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if indexOfDenial(c.deniedPublishes[denied.subject], denied.violation) >= 0 || indexOfDenial(c.readDenials, denied.violation) >= 0 {
		return
	}
	c.readDenials = newestDenials(append(recentDenials(c.readDenials, at), publishViolation{violation: denied.violation, at: at}))
}

func indexOfDenial(denials []publishViolation, violation error) int {
	return slices.IndexFunc(denials, func(denial publishViolation) bool { return SameError(denial.violation, violation) })
}

func recentDenials(denials []publishViolation, now time.Time) []publishViolation {
	spent := 0
	for spent < len(denials) && now.Sub(denials[spent].at) > publishDenialRetention {
		spent++
	}
	return slices.Delete(denials, 0, spent)
}

func newestDenials(denials []publishViolation) []publishViolation {
	return slices.Delete(denials, 0, max(0, len(denials)-publishDenialDepth))
}

func (c *Client) insertDeniedPublish(subject string, denial publishViolation) {
	if c.deniedPublishes == nil {
		c.deniedPublishes = make(map[string][]publishViolation)
	}
	queue := c.deniedPublishes[subject]
	index, _ := slices.BinarySearchFunc(queue, denial.at, func(recorded publishViolation, at time.Time) int {
		return recorded.at.Compare(at)
	})
	c.deniedPublishes[subject] = newestDenials(slices.Insert(queue, index, denial))
	c.signalRefusal()
}

func (c *Client) deniedPublish(subject string, sentAt time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deniedPublishLocked(subject, sentAt)
}

func (c *Client) deniedSend(subject string, sent *errorWatch) error {
	if sent == nil {
		return nil
	}
	if from, known := sent.refusalsFrom(); known {
		return c.deniedPublish(subject, from)
	}
	return nil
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
	c.insertDeniedPublish(taken.subject, taken.publishViolation)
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
	c.readDenials = nil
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

func refusedBy[T any](ctx context.Context, owner *Client, conn *nats.Conn, subjects []string, send func() (T, error)) (T, error) {
	return refusedWithin(ctx, owner, conn, subjects, func(context.Context) (T, error) { return send() })
}

func refusedWithin[T any](ctx context.Context, owner *Client, conn *nats.Conn, subjects []string, send func(context.Context) (T, error)) (T, error) {
	if owner == nil {
		return send(context.Background())
	}
	return refusedByRecord(ctx, owner, conn, func(sentAt time.Time) error { return owner.deniedPublishOf(subjects, sentAt) }, send, nil, subjects...)
}

func refusedByRecord[T any](ctx context.Context, owner *Client, conn *nats.Conn, denied func(sentAt time.Time) error, send func(context.Context) (T, error), release func(context.Context, T), subjects ...string) (T, error) {
	signal := owner.refusalSignal()
	sentAt := time.Now()
	type answer struct {
		value T
		err   error
	}
	answered := make(chan answer, 1)
	sending := retainRequest(ctx, conn)
	if sending.refused {
		var zero T
		return zero, nats.ErrConnectionClosed
	}
	go func() {
		defer sending.returned()
		value, err := send(sending.context(context.Background()))
		answered <- answer{value: value, err: err}
	}()
	settle := func(got answer) (T, error) {
		if unanswered(got.err) {
			if denial := denied(sentAt); denial != nil {
				owner.backOffBucketRefusal(denial)
				return got.value, denial
			}
		} else if len(subjects) != 0 && (got.err == nil || serverAnswered(got.err) || errors.Is(got.err, nats.ErrBucketNotFound)) {
			owner.clearBucketRefusals(subjects)
		}
		return got.value, got.err
	}
	retire := func() {
		if release == nil {
			return
		}
		retiring := retainRequest(sending.context(ctx), conn)
		if retiring.refused {
			return
		}
		go func() {
			defer retiring.returned()
			if got := <-answered; got.err == nil {
				release(retiring.context(context.Background()), got.value)
			}
		}()
	}
	var ended <-chan struct{}
	if ctx != nil {
		ended = ctx.Done()
	}
	for {
		select {
		case got := <-answered:
			return settle(got)
		case <-signal:
			signal = owner.refusalSignal()
			denial := denied(sentAt)
			owner.signalledRecordReadForTest(denial)
			if denial != nil {
				owner.backOffBucketRefusal(denial)
				retire()
				var none T
				return none, denial
			}
		case <-ended:
			select {
			case got := <-answered:
				return settle(got)
			default:
			}
			retire()
			var none T
			return none, namedOn(ctx, conn, ctx.Err())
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
