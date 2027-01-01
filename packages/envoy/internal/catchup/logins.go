package catchup

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/singleflight"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

const (
	renewEarliest = 8 * time.Minute
	renewLatest   = 6 * time.Minute
	renewLimit    = 10 * time.Second
	renewAgain    = 5 * time.Second
	overlap       = time.Second

	pingEvery      = 5 * time.Second
	confirmTimeout = 5 * time.Second
	writeLimit     = 5 * time.Second
)

type login struct {
	*nats.Conn
	user       string
	ends       atomic.Int64
	asked      singleflight.Group
	refusedOwn chan error
}

type logins struct {
	answer, store *login
	renewBefore   time.Duration

	changed    chan nats.Status
	lostBeside chan struct{}
	turnsAt    time.Time
	joined     bool
	joinedOn   uint64
	watching   sync.WaitGroup
	ending     sync.WaitGroup
	underWay   sync.WaitGroup
	leaving    chan struct{}

	gate         *bus.HubGate
	askedGate    singleflight.Group
	calls        *nats.Subscription
	callsDropped int

	mu          sync.Mutex
	own, shared *nats.Subscription
	dropped     map[*nats.Subscription]int
}

func (p *logins) both() []*login { return []*login{p.answer, p.store} }

func (p *logins) ends() time.Time {
	return time.UnixMilli(min(p.answer.ends.Load(), p.store.ends.Load()))
}

func (p *logins) close() {
	for _, l := range p.both() {
		if l != nil {
			l.Close()
		}
	}
}

func (p *logins) subscribed(ctx context.Context) error {
	if !p.answer.IsConnected() {
		return errors.New("the answering login has no connection to NATS")
	}
	ctx, cancel := context.WithTimeout(ctx, confirmTimeout)
	defer cancel()
	if err := p.answer.FlushWithContext(ctx); err != nil {
		return fmt.Errorf("the answering connection does not answer: %w", natsconn.ConnectionError(err))
	}
	if err := p.answer.LastError(); refusesHeartbeats(err) {
		return fmt.Errorf("the NATS server refuses the heartbeats: %w", natsconn.ConnectionError(err))
	}
	if !slices.ContainsFunc(p.subscriptions(), (*nats.Subscription).IsValid) {
		return errors.New("the subscription to the heartbeats has ended")
	}
	return nil
}

func (p *logins) serving(ctx context.Context) error {
	answer := p.askedGate.DoChan("", func() (any, error) { return nil, p.gate.Serving(context.Background()) })
	select {
	case found := <-answer:
		return found.Err
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", natsversion.ErrHubUnread, ctx.Err())
	}
}

func unlessEnded[T any](ctx context.Context, call func() (T, error), late func(T)) (T, error) {
	type returned struct {
		value T
		err   error
	}
	result := make(chan returned, 1)
	go func() {
		value, err := call()
		result <- returned{value, err}
	}()
	select {
	case r := <-result:
		return r.value, r.err
	case <-ctx.Done():
		if late != nil {
			go func() {
				if r := <-result; r.err == nil {
					late(r.value)
				}
			}()
		}
		var none T
		return none, ctx.Err()
	}
}

func renewBefore() time.Duration { return renewLatest + rand.N(renewEarliest-renewLatest+1) }

func (s *Service) newLogins(ctx context.Context) (_ *logins, err error) {
	p := &logins{renewBefore: renewBefore(), lostBeside: make(chan struct{}, 1), leaving: make(chan struct{}), dropped: map[*nats.Subscription]int{}}
	defer func() {
		if err != nil {
			p.close()
		}
	}()
	if p.answer, err = s.dial(natsgrant.KindCatchupAnswer); err != nil {
		return nil, err
	}
	if p.store, err = s.dial(natsgrant.KindCatchupStore, bus.WithInboxPrefix(natsgrant.CatchupStoreInbox)); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.logins == nil {
		s.first = p
	}
	s.mu.Unlock()
	for _, l := range p.both() {
		if err := connected(ctx, l.Conn); err != nil {
			return nil, fmt.Errorf("sign %s in to NATS: %w", l.user, errors.Join(err, natsconn.ConnectionError(l.LastError())))
		}
	}
	p.gate = s.newGate(func() *nats.Conn { return p.answer.Conn }, func() *nats.Conn { return p.store.Conn })
	p.changed = p.answer.StatusChanged()
	if err := s.begin(p); err != nil {
		return nil, err
	}
	return p, nil
}

func (s *Service) dial(user string, options ...bus.DialOption) (*login, error) {
	l := &login{user: user, refusedOwn: make(chan error, 1)}
	credential := nats.UserInfoHandler(func() (string, string) {
		token, err := s.token.Read()
		if err != nil {
			s.logger.Error("catch-up signs in with no token", "user", user, "error", err)
		}
		l.ends.Store(s.loginEnd(token).UnixMilli())
		return user, token
	})
	noEnvironment := func(string) (string, bool) { return "", false }
	var err error
	l.Conn, err = bus.Dial("envoy-"+user, s.settings.NATSURLs, noEnvironment, append(options,
		bus.WithCredential(credential, nil), bus.WithRemoteNATSAuthorization(true), bus.WithLogger(s.logger),
		bus.WithConnectInBackground(), bus.WithSilentCutDetection(), bus.WithSilentCutPingInterval(pingEvery), bus.WithPromptReconnect(),
		bus.WithWriteDeadline(writeLimit))...)
	if err != nil {
		return nil, fmt.Errorf("sign %s in to NATS: %w", user, err)
	}
	report := l.ErrorHandler()
	l.SetErrorHandler(func(conn *nats.Conn, sub *nats.Subscription, err error) {
		switch p := s.standing(); {
		case !refusesSubscription(err):
		case refusesList(err):
			s.logger.Error("the NATS server refuses catch-up the calls of list, so no session can change what it follows", "error", natsconn.ConnectionError(err))
			return
		case user == natsgrant.KindCatchupAnswer && !refusesQueue(err):
			select {
			case l.refusedOwn <- err:
			default:
			}
			return
		case p != nil && p.answer == l:
			select {
			case s.refused <- fmt.Errorf("the NATS server refuses %s its subscription: %w", user, natsconn.ConnectionError(err)):
			default:
			}
		}
		if _, refused := bus.RefusedPublishSubject(err); refused && user == natsgrant.KindCatchupAnswer {
			s.answerRefused(err)
			return
		}
		report(conn, sub, err)
	})
	return l, nil
}

func (s *Service) loginEnd(token string) time.Time {
	end := s.clock.Now().Add(natsgrant.MailLoginLife)
	if expiry, err := natscred.ExpiryOf(token); err == nil && expiry.Before(end) {
		return expiry
	}
	return end
}

func connected(ctx context.Context, conn *nats.Conn) error {
	changed := conn.StatusChanged(nats.CONNECTED)
	defer conn.RemoveStatusListener(changed)
	if conn.IsConnected() {
		return nil
	}
	select {
	case <-changed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) standing() *logins {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.logins
}

func (s *Service) hold() (p *logins, release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logins.underWay.Add(1)
	return s.logins, s.logins.underWay.Done
}

func (s *Service) goOnWith(ctx context.Context, p *logins) error {
	err := s.attendance.confirm(s.clock.Now, func() error {
		if err := p.subscribed(ctx); err != nil {
			return err
		}
		if err := p.answer.LastError(); p.joined && refusesSubscription(err) && p.answer.Stats().Reconnects != p.joinedOn {
			return fmt.Errorf("the connection was made again, so nobody can tell whether the NATS server also refuses the heartbeats: %w", natsconn.ConnectionError(err))
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.logins = p
		if s.apartUntil.After(p.turnsAt) {
			p.lostBeside <- struct{}{}
		}
		return nil
	})
	if err != nil {
		refused := refusesHeartbeats(p.answer.LastError()) && p.answer.Stats().Reconnects == p.joinedOn
		if p.joined && !refused {
			s.loseBeside(p)
		}
		p.close()
		return err
	}
	p.watching.Go(func() { s.watch(ctx, p) })
	return nil
}

func (s *Service) attend(ctx context.Context) error {
	return s.attendance.confirm(s.clock.Now, func() error { return s.standing().subscribed(ctx) })
}

func (s *Service) watch(ctx context.Context, p *logins) {
	for {
		turn, stop := s.nextTurn(p)
		select {
		case _, open := <-p.changed:
			stop()
			if !open {
				return
			}
			s.lose(ctx, p, p.joined)
		case <-p.lostBeside:
			stop()
			s.lose(ctx, p, true)
		case err := <-p.answer.refusedOwn:
			stop()
			if p.own != nil {
				s.attendance.leave()
				s.goWithoutOwn(p, err)
				_ = s.attend(ctx)
			}
		case <-turn:
			stop()
			s.turn(ctx, p)
		}
	}
}

func (s *Service) renewLogins(ctx context.Context) {
	failing := false
	for {
		old := s.standing()
		wait := old.ends().Add(-old.renewBefore).Sub(s.clock.Now())
		if wait <= 0 {
			wait = renewAgain
			if s.tokenOutlasts(old) {
				err := s.renew(ctx, old)
				if err == nil {
					failing = false
					continue
				}
				if !failing && ctx.Err() == nil {
					s.logger.Warn("catch-up cannot renew its logins, and tries until they end", "error", err, "end", old.ends())
				}
				failing = true
			}
		}
		if !s.sleep(ctx, wait) {
			return
		}
	}
}

func (s *Service) tokenOutlasts(p *logins) bool {
	token, err := s.token.Read()
	return err != nil || s.loginEnd(token).After(p.ends())
}

func (s *Service) renew(ctx context.Context, old *logins) error {
	limited, cancel := clock.WithShownTimeout(s.clock, ctx, renewLimit)
	defer cancel()
	next, err := unlessEnded(ctx, func() (*logins, error) { return s.newLogins(limited) }, (*logins).close)
	if err != nil {
		return err
	}
	if err := s.goOnWith(ctx, next); err != nil {
		return err
	}
	s.beside.Go(func() {
		s.sleep(ctx, overlap)
		if err := s.leave(ctx, old); err != nil {
			s.logger.Warn("catch-up closed a login with heartbeats unanswered", "error", err)
		}
	})
	return nil
}

func (s *Service) leave(ctx context.Context, p *logins) error {
	defer p.close()
	close(p.leaving)
	connection := p.answer.Stats().Reconnects
	p.answer.RemoveStatusListener(p.changed)
	p.watching.Wait()
	select {
	case <-p.lostBeside:
		s.loseBeside(p)
	default:
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), StopLimit)
	defer cancel()
	s.leaveQueue(ctx, p, connection)
	ended := make(chan struct{})
	go func() {
		p.ending.Wait()
		p.underWay.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-ctx.Done():
		return fmt.Errorf("answer the calls that were taken: %w", ctx.Err())
	}
	if err := p.answer.FlushWithContext(ctx); err != nil {
		return fmt.Errorf("send the last answers: %w", err)
	}
	return nil
}
