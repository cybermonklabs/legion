package natscallout

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/natslevel"
)

type levelHub interface {
	Subscribe(queue string) (levelSub, error)
	// RoundTrip returns nil once the hub has answered. It ends with an error when the connection is lost,
	// and when enough, which it asks as each refusal arrives, is true.
	RoundTrip(ctx context.Context, enough func() bool) error
	// Connection is the connection that stands now. epoch rises with each new one. keyRefused is when a
	// server of the hub refused the service's key, and zero where none did since a connection last stood.
	Connection() (epoch uint64, connected bool, keyRefused time.Time)
	// Changed gives a value after each new connection and each loss of one.
	Changed() <-chan struct{}
}

type levelSub interface {
	// Refused is the hub's refusal on the connection that stands. A round trip that began after the
	// subscription settles it.
	Refused() error
	// Leave ends the subscription, so that no new connection sends it again. A request that was
	// already delivered to it is still answered.
	Leave()
}

const noLevel = -1

type loginLoop struct {
	hub     levelHub
	offered []int
	now     func() time.Time
	report  func(loginAnswer)

	held   levelSub
	asked  bool
	answer loginAnswer
}

type loginAnswer struct {
	epoch  uint64
	level  int
	refuse string
	at     time.Time
}

const (
	refusedKey    = "the hub refused the service's key"
	refusedLevels = "the hub refused each level that the service offers"
)

func (l *loginLoop) run(ctx context.Context) {
	defer l.leaveHeld()
	for {
		l.settle(ctx)
		select {
		case <-ctx.Done():
			return
		case <-l.hub.Changed():
		}
	}
}

func (l *loginLoop) settle(ctx context.Context) {
	for ctx.Err() == nil {
		epoch, connected, keyRefused := l.hub.Connection()
		switch {
		case !keyRefused.IsZero():
			l.report(loginAnswer{epoch: epoch, level: noLevel, refuse: refusedKey, at: keyRefused})
			return
		case !connected:
			l.report(loginAnswer{epoch: epoch, level: noLevel})
			return
		case l.asked && epoch == l.answer.epoch:
			l.report(l.answer)
			return
		}
		if l.ask(ctx, epoch) {
			if l.held != nil {
				l.report(l.answer)
			}
			return
		}
	}
}

// ask reports a refusal before it leaves the queues: a Leave can wait for the whole of a dial, and a
// process whose hub has given no answer by then counts as healthy. A refusal of each level is an answer
// also where the hub answers no round trip after it, and where its connection has ended, since no later
// connection has to follow. A newer connection has the queues sent again, which clears their refusals.
func (l *loginLoop) ask(ctx context.Context, epoch uint64) (answered bool) {
	asked := make(map[int]levelSub, len(l.offered)+1)
	if l.held != nil {
		asked[l.answer.level] = l.held
	}
	defer func() {
		for _, sub := range asked {
			if sub != l.held {
				sub.Leave()
			}
		}
	}()
	for _, level := range append([]int{noLevel}, l.offered...) {
		if _, held := asked[level]; held {
			continue
		}
		queue := natslevel.NoneQueue
		if level != noLevel {
			queue = natslevel.Queue(level)
		}
		sub, err := l.hub.Subscribe(queue)
		if err != nil {
			return false
		}
		asked[level] = sub
	}
	settled := l.hub.RoundTrip(ctx, func() bool {
		return !slices.ContainsFunc(l.offered, func(level int) bool { return asked[level].Refused() == nil })
	}) == nil
	answer := loginAnswer{epoch: epoch, level: noLevel, refuse: refusedLevels, at: l.now()}
	for _, level := range l.offered {
		if asked[level].Refused() != nil {
			continue
		}
		answer.level, answer.refuse = level, ""
		if asked[noLevel].Refused() == nil {
			break
		}
	}
	if answer.level == noLevel {
		l.asked, l.answer, l.held = true, answer, nil
		l.report(answer)
		return true
	}
	if !settled {
		return false
	}
	if now, connected, _ := l.hub.Connection(); !connected || now != epoch {
		return false
	}
	l.asked, l.answer, l.held = true, answer, asked[answer.level]
	return true
}

func (l *loginLoop) leaveHeld() {
	if l.held != nil {
		l.held.Leave()
		l.held = nil
	}
}

// LoginState is what the hub last answered the login service.
type LoginState struct {
	// Level is the level that the service answers at, or -1 while it holds no queue.
	Level int
	// Refused is true from a refusal of each offered level, or of the service's key, to the next
	// accepted queue.
	Refused bool
}

var (
	ErrLoginPending = errors.New("the hub has not yet accepted or refused the NATS auth service")
	ErrLoginRefused = errors.New("the hub refuses the NATS auth service")
)

const loginPendingBound = 10 * time.Second

type loginStatus struct {
	mu       sync.Mutex
	state    LoginState
	epoch    uint64
	last     string
	unlogged []loginAnswer
	started  time.Time
	answered time.Time
	healthy  bool
	changed  chan struct{}
}

func newLoginStatus(started time.Time) *loginStatus {
	return &loginStatus{state: LoginState{Level: noLevel}, started: started, changed: make(chan struct{})}
}

func (s *loginStatus) take(answer loginAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.epoch, s.state.Level = answer.epoch, answer.level
	said := answer.refuse
	if answer.level != noLevel {
		said, s.healthy = natslevel.Queue(answer.level), true
	}
	if said != "" {
		s.state.Refused = answer.refuse != ""
		if said != s.last {
			s.last, s.unlogged = said, append(s.unlogged, answer)
		}
		if s.answered.IsZero() {
			s.answered = answer.at
		}
	}
	close(s.changed)
	s.changed = make(chan struct{})
}

// takeUnlogged leaves each answer that the hub gave after until to a later call.
func (s *loginStatus) takeUnlogged(until time.Time) []loginAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	given := 0
	for given < len(s.unlogged) && !s.unlogged[given].at.After(until) {
		given++
	}
	answers := s.unlogged[:given:given]
	s.unlogged = s.unlogged[given:]
	return answers
}

// silentUntil is when the hub gave its first answer, or now where it has given none.
func (s *loginStatus) silentUntil(now, keyRefused time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, answered := range []time.Time{s.answered, keyRefused} {
		if !answered.IsZero() && answered.Before(now) {
			now = answered
		}
	}
	return now
}

// ready judges a refusal by when the hub gave it, which can be before now: a process that was healthy
// once stays so.
func (s *loginStatus) ready(now, keyRefused time.Time) error {
	first := s.silentUntil(now, keyRefused)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.healthy || first.Sub(s.started) >= loginPendingBound:
		s.healthy = true
		return nil
	case s.state.Refused || !keyRefused.IsZero():
		return ErrLoginRefused
	default:
		return ErrLoginPending
	}
}

func (s *loginStatus) read() (state LoginState, epoch uint64, changed <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state, s.epoch, s.changed
}

// LoginState is what the hub last answered the service. With two sets of keys it is the higher level of their
// connections, and refused only while the hub refuses both: one that it refuses and one that is away are no refusal.
func (s *Service) LoginState() LoginState {
	return joinedState(s.logins, (*hubLogin).state)
}

func joinedState(logins []*hubLogin, state func(*hubLogin) LoginState) LoginState {
	all := LoginState{Level: noLevel}
	for _, login := range logins {
		one := state(login)
		all.Level, all.Refused = max(all.Level, one.Level), all.Refused || one.Refused
	}
	all.Refused = all.Refused && all.Level == noLevel
	return all
}

// LoginReady is ErrLoginPending or ErrLoginRefused while the process that runs the service has not yet
// been healthy, and nil for good after that: the same process serves tokens, which a refusal of the hub
// does not end. One of two sets of keys is enough, so ErrLoginRefused says that the hub refuses both. The hub's
// silence makes the process healthy only where it lasted on both: once one is refused, the other has to be accepted.
func (s *Service) LoginReady() error {
	silent, answer := s.clock.Now(), ErrLoginRefused
	for _, login := range s.logins {
		err := login.status.ready(silent, login.hub.refusedKey())
		if err == nil {
			return nil
		}
		if errors.Is(err, ErrLoginPending) {
			answer = err
		}
	}
	return answer
}

// HoldsQueue reports whether the service holds a queue of the hub now by its next keys, or by its first ones.
func (s *Service) HoldsQueue(next bool) bool {
	return slices.ContainsFunc(s.logins, func(login *hubLogin) bool { return login.next == next && login.state().Level != noLevel })
}

// Ready is Answering's error.
func (s *Service) Ready(ctx context.Context) error {
	_, err := s.Answering(ctx)
	return err
}

// Answering returns the level once the hub that the service is connected to has accepted its queue and
// gives the service each request once: it holds no other queue then. It returns the error of a connection
// that cannot be set up at all, which no later try mends. Of two connections it waits for the first.
func (s *Service) Answering(ctx context.Context) (level int, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type answer struct {
		level int
		err   error
	}
	answers := make(chan answer, len(s.logins))
	for _, login := range s.logins {
		go func() {
			level, err := login.answering(ctx)
			answers <- answer{level, err}
		}()
	}
	for range s.logins {
		answer := <-answers
		if answer.err == nil {
			return answer.level, nil
		}
		if err == nil {
			err = answer.err
		}
	}
	return noLevel, err
}

func (s *Service) takeLoginAnswer(login *hubLogin, answer loginAnswer) {
	s.gauging.Lock()
	defer s.gauging.Unlock()
	login.status.take(answer)
	s.answer.deps.Metrics.login(joinedState(s.logins, func(login *hubLogin) LoginState {
		state, _, _ := login.status.read()
		return state
	}))
}

// reportLogin tells of a refusal as an error, but of two sets of keys only where neither holds a queue. While the
// hub is silent on the other set, the refusal waits for its answer for loginPendingBound.
func (s *Service) reportLogin(final bool) {
	state, until, two := s.LoginState(), s.clock.Now(), len(s.logins) > 1
	if two && state.Level == noLevel && !state.Refused && !final {
		until = until.Add(-loginPendingBound)
	}
	for _, login := range s.logins {
		fields := []any{"levels", levelList(s.offered)}
		if two {
			fields = append(fields, "keys", login.keys)
		}
		for _, answer := range login.status.takeUnlogged(until) {
			level, message, said := slog.LevelInfo, "natscallout: the hub accepted the NATS auth service", []any{"accepted_level", answer.level}
			if answer.refuse != "" {
				said = []any{"detail", answer.refuse}
				switch {
				case !slices.ContainsFunc(s.logins, func(other *hubLogin) bool { return other != login && !other.state().Refused }):
					level, message = slog.LevelError, "natscallout: the hub refused the NATS auth service, which answers no client until the hub accepts it"
				case login.next && answer.refuse == refusedKey:
					message = "natscallout: the hub doesn't know the next keys yet"
				default:
					message = "natscallout: the hub refused one of the auth service's two sets of keys"
				}
			}
			s.answer.logAt(level, message, append(said, fields...)...)
		}
	}
}

func levelList(levels []int) string { return strings.Trim(fmt.Sprint(levels), "[]") }
