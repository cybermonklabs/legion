package catchup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"
)

const (
	renewEarliest = 8 * time.Minute
	renewLatest   = 6 * time.Minute
	renewLimit    = 10 * time.Second
	renewAgain    = 5 * time.Second
	overlap       = time.Second
	leaveLimit    = readLimit + cleanUpOnly + 2*time.Second

	pingEvery      = 5 * time.Second
	confirmTimeout = 5 * time.Second
	writeLimit     = 5 * time.Second
	endLimit       = 2 * time.Second

	clocksApart = 10 * time.Second

	nativeStoreName  = natsgrant.KindCatchupStore + "-native"
	daemonAnswerName = natsgrant.KindCatchupAnswer + "-log"
)

type login struct {
	*nats.Conn
	name       string
	ends       atomic.Int64
	asked      singleflight.Group
	refusedOwn chan error

	endKnown   atomic.Uint64
	endRefused atomic.Uint64
	askedEnd   singleflight.Group
	refusedEnd chan error

	refusedHandOn atomic.Uint64
}

type logins struct {
	answer, store, nativeStore *login
	daemons                    *login
	renewBefore                time.Duration
	unfollow                   func()

	changed    chan nats.Status
	lostBeside chan struct{}
	turnsAt    time.Time
	joined     bool
	joinedOn   uint64
	watching   sync.WaitGroup
	ending     sync.WaitGroup
	underWay   sync.WaitGroup
	leaving    chan struct{}

	gate      *bus.HubGate
	askedGate singleflight.Group
	calls     []*nats.Subscription

	mu          sync.Mutex
	own, shared *nats.Subscription
	dropped     map[*nats.Subscription]int
}

func (p *logins) all() []*login {
	if p.nativeStore == p.store {
		return []*login{p.answer, p.store}
	}
	return []*login{p.answer, p.store, p.nativeStore}
}

func (p *logins) conns() stores.Conns {
	return stores.Conns{Log: p.store.Conn, Native: p.nativeStore.Conn}
}

func (p *logins) ends() time.Time {
	earliest := int64(math.MaxInt64)
	for _, l := range p.all() {
		earliest = min(earliest, l.ends.Load())
	}
	return time.UnixMilli(earliest)
}

func (p *logins) close() {
	if p.unfollow != nil {
		p.unfollow()
	}
	for _, l := range append(p.all(), p.daemons) {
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
	servers, native := s.settings.NATSURLs, s.settings.NativeNATSURLs
	oneSet := len(native) == 0
	if oneSet {
		native = servers
	}
	if p.answer, err = s.dial(natsgrant.KindCatchupAnswer, natsgrant.KindCatchupAnswer, native, natsgrant.CatchupAnswerInbox); err != nil {
		return nil, err
	}
	if p.store, err = s.dial(natsgrant.KindCatchupStore, natsgrant.KindCatchupStore, servers, natsgrant.CatchupStoreInbox); err != nil {
		return nil, err
	}
	if p.nativeStore = p.store; !oneSet {
		if p.nativeStore, err = s.dial(nativeStoreName, natsgrant.KindCatchupStore, native, natsgrant.CatchupStoreInbox); err != nil {
			return nil, err
		}
	}
	if p.daemons = p.answer; !oneSet {
		if p.daemons, err = s.dial(daemonAnswerName, natsgrant.KindCatchupAnswer, servers, natsgrant.CatchupAnswerInbox); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	if s.logins == nil {
		s.first = p
	}
	s.mu.Unlock()
	var connections []func() *nats.Conn
	for _, l := range p.all() {
		if err := connected(ctx, l.Conn); err != nil {
			return nil, fmt.Errorf("sign %s in to NATS: %w", l.name, errors.Join(err, natsconn.ConnectionError(l.LastError())))
		}
		connections = append(connections, func() *nats.Conn { return l.Conn })
	}
	p.gate = s.newGate(connections...)
	s.knowsEnd(ctx, p.answer, p.answer.connection())
	p.changed = p.answer.StatusChanged()
	p.unfollow = s.private.Follow(p.conns(), s.listClock)
	if err := s.begin(p); err != nil {
		return nil, err
	}
	return p, nil
}

func (s *Service) dial(name, user string, servers []string, inbox string) (*login, error) {
	l := &login{name: name, refusedOwn: make(chan error, 1), refusedEnd: make(chan error, 1)}
	credential := nats.UserInfoHandler(func() (string, string) {
		token, err := s.token.Read()
		if err != nil {
			s.logger.Error("catch-up signs in with no token", "user", name, "error", err)
		}
		l.ends.Store(s.loginEnd(token).UnixMilli())
		return user, token
	})
	noEnvironment := func(string) (string, bool) { return "", false }
	var err error
	l.Conn, err = bus.Dial("envoy-"+name, servers, noEnvironment, bus.WithInboxPrefix(inbox),
		bus.WithCredential(credential, nil), bus.WithRemoteNATSAuthorization(true), bus.WithLogger(s.logger),
		bus.WithConnectInBackground(), bus.WithSilentCutDetection(), bus.WithSilentCutPingInterval(pingEvery), bus.WithPromptReconnect(),
		bus.WithWriteDeadline(writeLimit))
	if err != nil {
		return nil, fmt.Errorf("sign %s in to NATS: %w", name, err)
	}
	report := l.ErrorHandler()
	l.SetErrorHandler(func(conn *nats.Conn, sub *nats.Subscription, err error) {
		if refusesEnd(err) {
			select {
			case l.refusedEnd <- err:
			default:
			}
			return
		}
		if refusesHandOn(err) {
			l.refusedHandOn.Store(l.connection())
			s.sayAtTimes("hand_on", "the NATS server refuses catch-up the questions for old mail between its replicas", "error", natsconn.ConnectionError(err))
			return
		}
		verb := refusedCall(err)
		switch p := s.standing(); {
		case !refusesSubscription(err):
		case verb != "":
			caller := "session"
			if verb == native.DaemonSessionReadVerb || verb == native.DaemonSessionStopVerb {
				caller = "daemon"
			}
			s.logger.Error("the NATS server refuses catch-up the calls of "+verb+", so no "+caller+" gets an answer to one", "error", natsconn.ConnectionError(err))
			return
		case user == natsgrant.KindCatchupAnswer && !refusesQueue(err):
			select {
			case l.refusedOwn <- err:
			default:
			}
			return
		case p != nil && p.answer == l:
			select {
			case s.refused <- fmt.Errorf("the NATS server refuses %s its subscription: %w", name, natsconn.ConnectionError(err)):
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

func (l *login) connection() uint64 {
	if !l.IsConnected() {
		return 0
	}
	return l.Stats().Reconnects + 1
}

func (s *Service) knowsEnd(ctx context.Context, l *login, connection uint64) bool {
	if connection == 0 || l.endKnown.Load() == connection {
		return connection != 0
	}
	select {
	case <-l.askedEnd.DoChan("", func() (any, error) { s.learnEnd(l); return nil, nil }):
	case <-ctx.Done():
	}
	return l.endKnown.Load() == connection
}

func (s *Service) learnEnd(l *login) {
	connection := l.connection()
	if connection == 0 || l.endRefused.Load() == connection {
		return
	}
	left, err := s.askEnd(l)
	if latest := time.UnixMilli(l.ends.Load()).Add(clocksApart); err == nil && (left <= 0 || s.clock.Now().Add(left).After(latest)) {
		err = fmt.Errorf("the NATS server ends it after %s, where 0s is never, and the sign-in ends at %s", left, latest.Add(-clocksApart).UTC().Format(time.RFC3339))
	}
	if l.connection() != connection {
		return
	}
	switch {
	case err == nil:
		l.endKnown.Store(connection)
		return
	case errors.Is(err, nats.ErrPermissionViolation):
		l.endRefused.Store(connection)
	}
	s.sayAtTimes("login_end", "catch-up does not know when its answering connection ends, so no session gets its mail", "error", err)
}

func askEnd(l *login) (left time.Duration, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), endLimit)
	defer cancel()
	ctx, refuse := context.WithCancelCause(ctx)
	defer refuse(nil)
	select {
	case <-l.refusedEnd:
	default:
	}
	go func() {
		select {
		case err := <-l.refusedEnd:
			refuse(err)
		case <-ctx.Done():
		}
	}()
	answer, err := l.RequestWithContext(ctx, natsgrant.LoginSubject, nil)
	if refused := context.Cause(ctx); err != nil && refused != nil {
		err = refused
	}
	if err != nil {
		return 0, fmt.Errorf("ask the NATS server: %w", natsconn.ConnectionError(err))
	}
	var info struct {
		Data struct {
			Expires time.Duration `json:"expires"`
		} `json:"data"`
	}
	if err := json.Unmarshal(answer.Data, &info); err != nil {
		return 0, fmt.Errorf("read when the connection ends: %w", err)
	}
	return info.Data.Expires, nil
}

func refusesEnd(err error) bool {
	if subject, refused := bus.RefusedSubscriptionSubject(err); refused {
		return strings.HasPrefix(subject, natsgrant.CatchupAnswerInbox+".")
	}
	subject, refused := bus.RefusedPublishSubject(err)
	return refused && subject == natsgrant.LoginSubject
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
		if err := s.leave(ctx, old, leaveLimit); err != nil {
			s.logger.Warn("catch-up closed a login with heartbeats unanswered", "error", err)
		}
	})
	return nil
}

func (s *Service) leave(ctx context.Context, p *logins, limit time.Duration) error {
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
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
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
