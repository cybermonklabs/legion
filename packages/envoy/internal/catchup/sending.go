package catchup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/natsversion"
)

const LeaseEventsSeries = "envoy_catchup_lease_events_total"

type sendingLease struct {
	mu          sync.Mutex
	current     *sendingConn
	connections map[*sendingConn]struct{}
	changed     chan struct{}
}

type sendingConn struct {
	s          *Service
	client     *bus.Client
	connection string
	renewAt    time.Time
	serial     chan struct{}
	closed     atomic.Bool
	retired    atomic.Bool
	usable     atomic.Bool
	endMu      sync.Mutex
	end        *time.Timer
	done       chan struct{}
	witness    storedWitness
}

func newLeaseEvents(registry *metrics.Registry) *metrics.Counter {
	counter := registry.NewCounter(LeaseEventsSeries, "Sending lease events, by event.")
	for _, event := range []string{"witness_refused", "witness_mismatch", "store_refused", "expiry_refused", "renewal"} {
		counter.Declare([2]string{"event", event})
	}
	return counter
}

func (s *Service) leaseEvent(event string, c *sendingConn, err error) {
	s.leaseEvents.Inc([2]string{"event", event})
	s.logger.Info("catch-up sending lease event", "event", event, "connection", c.connection, "error", err)
}

func (s *Service) startSending(ctx context.Context) {
	ctx, cancel := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
	s.goTracked(func() {
		defer cancel()
		for ctx.Err() == nil {
			if ready, held := s.causesHold(servingStartWait, servingRecordForm); !ready {
				select {
				case <-ctx.Done():
					return
				case <-held:
				}
				continue
			}
			if !s.checkHub(ctx) {
				if !sendingPause(ctx, storeRetryWait, nil) {
					return
				}
				continue
			}
			s.senders.mu.Lock()
			current, changed := s.senders.current, s.senders.changed
			s.senders.mu.Unlock()
			if current != nil && time.Now().Before(current.renewAt) {
				if !sendingPause(ctx, time.Until(current.renewAt), changed) {
					return
				}
				continue
			}
			next, err := s.dialSending(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				s.logger.Warn("catch-up waits for a sending connection", "error", err)
				if !sendingPause(ctx, storeRetryWait, nil) {
					return
				}
				continue
			}
			if ctx.Err() != nil || !s.recordFormHolds() || !s.causeHolds(servingHubCheck) {
				next.close()
				continue
			}
			s.senders.mu.Lock()
			if next.closed.Load() {
				s.senders.mu.Unlock()
				continue
			}
			old := s.senders.current
			if old != nil {
				old.retired.Store(true)
			}
			s.senders.current = next
			s.sendingChangedLocked()
			s.setServing(servingSendConn, true, "")
			s.senders.mu.Unlock()
			if old != nil {
				s.leaseEvent("renewal", next, nil)
				s.goTracked(func() {
					defer old.close()
					flushCtx, cancel := flushContext(ctx, time.Now().Add(requestWait))
					defer cancel()
					_ = old.flush(flushCtx)
				})
			}
			if hook := s.hooks.sendingInstalled; hook != nil {
				hook(ctx, next.connection)
			}
			next.readClockOffset(ctx)
			if s.hooks.serverExpiryOnly {
				return
			}
		}
	})
}

func sendingPause(ctx context.Context, wait time.Duration, changed <-chan struct{}) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	case <-changed:
		return true
	}
}

func (s *Service) dialSending(ctx context.Context) (*sendingConn, error) {
	if !s.recordFormHolds() {
		return nil, errStoresHeld
	}
	dialed := time.Now()
	connection := id.New()
	urls := s.settings.NATSURLs
	if s.hooks.sendingURLs != nil {
		urls = s.hooks.sendingURLs
	}
	client, err := s.connect(urls, ServiceName+"-send-"+connection, IdentityAnswer,
		bus.WithoutReconnect(), bus.WithOneConnectTry(), bus.WithoutStreamSubjects(), bus.WithInboxPrefix(s.replyPrefix), bus.WithDialGate(s.storePermission))
	if err != nil {
		return nil, err
	}
	life := cmp.Or(s.hooks.sendingLife, contracts.CatchupSendingLife)
	c := &sendingConn{
		s: s, client: client, connection: connection,
		renewAt: time.Now().Add(life / 2), serial: make(chan struct{}, 1), done: make(chan struct{}),
	}
	s.senders.mu.Lock()
	s.senders.connections[c] = struct{}{}
	s.senders.mu.Unlock()
	if !s.hooks.serverExpiryOnly {
		// The callout's whole-second iat can precede the dial by almost a second.
		c.endMu.Lock()
		c.end = time.AfterFunc(max(0, time.Until(dialed.Add(life-time.Second-sendingLead(life)))), c.close)
		c.endMu.Unlock()
	}
	if ctx.Err() != nil || s.stopped() {
		c.close()
		return nil, context.Canceled
	}
	gate := s.hubGate(natsversion.ServiceCatchUp, client)
	read := hubConnection{kind: "sending"}
	err = gate.ServingWithBuilds(ctx, func(_ int, build natsversion.HubBuild, err error) {
		read.build, read.err = build, err
	})
	if ctx.Err() == nil {
		s.logHubCheck([]hubConnection{read}, err)
	}
	if err != nil {
		c.close()
		return nil, err
	}
	if !s.hooks.serverExpiryOnly {
		if err := c.readExpiry(ctx, life); err != nil {
			s.leaseEvent("expiry_refused", c, err)
			c.close()
			return nil, err
		}
	}
	if hook := s.hooks.socketDialed; hook != nil {
		hook(connection, time.Now())
	}
	if err := c.witnessed(ctx); err != nil {
		c.close()
		return nil, err
	}
	c.usable.Store(true)
	s.goTracked(func() {
		for !c.closed.Load() {
			changed := client.ConnectionChanged()
			if !client.Connected() {
				c.close()
				return
			}
			select {
			case <-s.stop:
				return
			case <-c.done:
				return
			case <-changed:
			}
		}
	})
	return c, nil
}

func sendingLead(life time.Duration) time.Duration {
	return min(250*time.Millisecond, life/10)
}

func (c *sendingConn) readExpiry(ctx context.Context, life time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, min(requestWait, life))
	defer cancel()
	reply := c.s.replyPrefix + "." + c.connection
	sent, remaining, err := c.client.UserExpiry(ctx, reply)
	if errors.Is(err, bus.ErrReplyRefused) {
		c.s.logger.Error("catch-up's sending connection cannot use its reply prefix", "identity", c.s.settings.Identity, "reply_prefix", reply, "error", err)
	}
	if err != nil {
		return err
	}
	if remaining <= 0 || remaining > life {
		return fmt.Errorf("the sending user's expiry is %s, want above zero and at most %s", remaining, life)
	}
	end := sent.Add(remaining - sendingLead(remaining))
	c.endMu.Lock()
	defer c.endMu.Unlock()
	if c.closed.Load() || !time.Now().Before(end) {
		return bus.ErrConnectionEnded
	}
	c.end.Reset(time.Until(end))
	return nil
}

func (s *Service) sendingChangedLocked() {
	close(s.senders.changed)
	s.senders.changed = make(chan struct{})
}

func (c *sendingConn) close() {
	if !c.closed.CompareAndSwap(false, true) {
		return
	}
	close(c.done)
	c.retired.Store(true)
	c.client.Sever()
	if hook := c.s.hooks.socketClosed; hook != nil {
		hook(c.connection, time.Now())
	}
	c.endMu.Lock()
	if c.end != nil {
		c.end.Stop()
	}
	c.endMu.Unlock()
	c.client.Close()
	s := c.s
	s.senders.mu.Lock()
	delete(s.senders.connections, c)
	if s.senders.current == c {
		s.senders.current = nil
		if !s.stopped() {
			s.setServing(servingSendConn, false, "the last usable sending connection ended")
		}
	}
	s.sendingChangedLocked()
	s.senders.mu.Unlock()
}

func (s *Service) closeSending() {
	for _, c := range s.sendingConnections() {
		c.close()
	}
}

// drainSending flushes each sending connection before it closes it, so the answers and frames sent
// on it, which a send leaves in the client's buffer, reach its server before close severs the
// socket.
func (s *Service) drainSending(ctx context.Context) {
	for _, c := range s.sendingConnections() {
		_ = c.flush(ctx)
		c.close()
	}
}

func (s *Service) sendingConnections() []*sendingConn {
	s.senders.mu.Lock()
	defer s.senders.mu.Unlock()
	connections := make([]*sendingConn, 0, len(s.senders.connections))
	for c := range s.senders.connections {
		connections = append(connections, c)
	}
	return connections
}

func (s *Service) sending() *sendingConn {
	s.senders.mu.Lock()
	defer s.senders.mu.Unlock()
	return s.senders.current
}

// sendDecided sends msg, or what decide makes of it, on the current sending connection
// (sendingConn.sendDecided). A send whose connection a renewal retired, or that ended, before the
// send was handed to it goes to the connection current then and is decided there again, since a
// send that waits for a connection holds no decision; with no other connection current it is
// bus.ErrConnectionEnded.
func (s *Service) sendDecided(ctx context.Context, msg bus.SubjectWrite, decide func() (bus.SubjectWrite, bool, error)) (bool, error) {
	return s.sendSelected(ctx, msg, decide, nil)
}

func (s *Service) sendSelected(ctx context.Context, msg bus.SubjectWrite, decide func() (bus.SubjectWrite, bool, error), unchanged func() bool) (bool, error) {
	var ended *sendingConn
	for {
		c := s.sending()
		if c == nil || c == ended {
			return false, bus.ErrConnectionEnded
		}
		sent, err := c.sendSelected(ctx, msg, decide, unchanged)
		if !errors.Is(err, bus.ErrConnectionEnded) || !c.retired.Load() {
			return sent, err
		}
		ended = c
	}
}

func (s *Service) sendReadAnswer(ctx context.Context, msg bus.SubjectWrite) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestWait)
	defer cancel()
	_, err := s.sendSelected(ctx, msg, nil, func() bool { return true })
	return err
}

func (c *sendingConn) send(ctx context.Context, msg bus.SubjectWrite) error {
	_, err := c.sendDecided(ctx, msg, nil)
	return err
}

func (c *sendingConn) sendDecided(ctx context.Context, msg bus.SubjectWrite, decide func() (bus.SubjectWrite, bool, error)) (bool, error) {
	return c.sendSelected(ctx, msg, decide, nil)
}

func (c *sendingConn) sendSelected(ctx context.Context, msg bus.SubjectWrite, decide func() (bus.SubjectWrite, bool, error), unchanged func() bool) (bool, error) {
	if c.closed.Load() || c.retired.Load() {
		return false, bus.ErrConnectionEnded
	}
	if hook := c.s.hooks.sendHeld; hook != nil {
		hook(ctx, msg)
	}
	select {
	case c.serial <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	locked := true
	defer func() {
		if locked {
			<-c.serial
		}
	}()
	for {
		if c.closed.Load() || c.retired.Load() {
			return false, bus.ErrConnectionEnded
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if !c.s.recordFormHolds() {
			return false, bus.ErrConnectionEnded
		}
		write := msg
		if decide != nil {
			var send bool
			var err error
			write, send, err = decide()
			if err != nil || !send {
				return false, err
			}
		}
		if hook := c.s.hooks.handoverHeld; hook != nil {
			hook(ctx, write)
		}
		if unchanged != nil {
			<-c.serial
			locked = false
			if err := c.s.holdAnswer(ctx); err != nil {
				return false, err
			}
			select {
			case c.serial <- struct{}{}:
				locked = true
			case <-ctx.Done():
				return false, ctx.Err()
			}
			if !unchanged() {
				continue
			}
		}
		if c.closed.Load() || c.retired.Load() || !c.s.recordFormHolds() {
			return false, bus.ErrConnectionEnded
		}
		if unchanged != nil {
			if err := c.s.storePermission(); err != nil {
				return false, err
			}
		}
		err := c.client.Send(write)
		return err == nil, err
	}
}

func (c *sendingConn) flush(ctx context.Context) error {
	select {
	case c.serial <- struct{}{}:
	case <-ctx.Done():
		c.close()
		return ctx.Err()
	}
	defer func() { <-c.serial }()
	if c.closed.Load() {
		return bus.ErrConnectionEnded
	}
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	if hook := c.s.hooks.flushHeld; hook != nil {
		hook(ctx, c.connection)
	}
	if err := ctx.Err(); err != nil {
		c.close()
		return err
	}
	if err := c.client.Flush(ctx); err != nil {
		c.close()
		return err
	}
	return nil
}

func (s *Service) flushSending(ctx context.Context) error {
	s.senders.mu.Lock()
	connections := make([]*sendingConn, 0, len(s.senders.connections))
	for c := range s.senders.connections {
		if c.usable.Load() {
			connections = append(connections, c)
		}
	}
	s.senders.mu.Unlock()
	var errs []error
	for _, c := range connections {
		if err := c.flush(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// flushContext is the context of a flush made for work that the stop ends, a run's or a replay's
// before its answer and a renewal's of the connection it retires: ctx's values with no
// cancellation of ctx's, ending at deadline. A flush that ends without its PONG ends its connection,
// so a flush the stop ended while it waited for its turn would sever a connection on which a read
// admitted before the stop still sends its answer.
func flushContext(ctx context.Context, deadline time.Time) (context.Context, context.CancelFunc) {
	return context.WithDeadline(context.WithoutCancel(ctx), deadline)
}
