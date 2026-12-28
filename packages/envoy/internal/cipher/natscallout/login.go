package natscallout

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/natslevel"
)

type levelHub interface {
	Subscribe(queue string) (levelSub, error)
	RoundTrip(ctx context.Context) error
	// Connection is the connection that stands now. epoch rises with each new one, and keyRefused is
	// true while none stands because the hub refused the service's key.
	Connection() (epoch uint64, connected, keyRefused bool)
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
	report  func(loginAnswer)

	held     levelSub
	level    int
	asked    bool
	askedFor uint64
}

type loginAnswer struct {
	epoch  uint64
	level  int
	refuse string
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
		case keyRefused:
			l.report(loginAnswer{epoch: epoch, level: noLevel, refuse: refusedKey})
			return
		case !connected:
			l.report(loginAnswer{epoch: epoch, level: noLevel})
			return
		case l.asked && epoch == l.askedFor:
			return
		}
		if answer, answered := l.ask(ctx, epoch); answered {
			l.report(answer)
		}
	}
}

func (l *loginLoop) ask(ctx context.Context, epoch uint64) (answer loginAnswer, answered bool) {
	asked := make(map[int]levelSub, len(l.offered)+1)
	if l.held != nil {
		asked[l.level] = l.held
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
			return loginAnswer{}, false
		}
		asked[level] = sub
	}
	if l.hub.RoundTrip(ctx) != nil {
		return loginAnswer{}, false
	}
	answer = loginAnswer{epoch: epoch, level: noLevel, refuse: refusedLevels}
	for _, level := range l.offered {
		if asked[level].Refused() != nil {
			continue
		}
		answer.level, answer.refuse = level, ""
		if asked[noLevel].Refused() == nil {
			break
		}
	}
	if now, connected, _ := l.hub.Connection(); !connected || now != epoch {
		return loginAnswer{}, false
	}
	l.asked, l.askedFor, l.held = true, epoch, nil
	if answer.level != noLevel {
		l.held, l.level = asked[answer.level], answer.level
	}
	return answer, true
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
	accepted bool
	changed  chan struct{}
}

func newLoginStatus(started time.Time) *loginStatus {
	return &loginStatus{state: LoginState{Level: noLevel}, started: started, changed: make(chan struct{})}
}

func (s *loginStatus) take(answer loginAnswer, now time.Time) LoginState {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.epoch, s.state.Level = answer.epoch, answer.level
	said := answer.refuse
	if answer.level != noLevel {
		said, s.accepted = natslevel.Queue(answer.level), true
	}
	if said != "" {
		s.state.Refused = answer.refuse != ""
		if said != s.last {
			s.last, s.unlogged = said, append(s.unlogged, answer)
		}
		if s.answered.IsZero() {
			s.answered = now
		}
	}
	close(s.changed)
	s.changed = make(chan struct{})
	return s.state
}

func (s *loginStatus) takeUnlogged() []loginAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	answers := s.unlogged
	s.unlogged = nil
	return answers
}

func (s *loginStatus) ready(now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	first := s.answered
	if first.IsZero() {
		first = now
	}
	switch {
	case s.accepted || first.Sub(s.started) >= loginPendingBound:
		return nil
	case s.state.Refused:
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

// LoginState is what the hub last answered the service.
func (s *Service) LoginState() LoginState {
	state, _, _ := s.login.read()
	return state
}

// LoginReady is ErrLoginPending or ErrLoginRefused while the process that runs the service has not yet
// been healthy, and nil for good after that: the same process serves tokens, which a refusal of the hub
// does not end.
func (s *Service) LoginReady() error { return s.login.ready(s.clock.Now()) }

// Ready returns nil once the hub that the service is connected to has accepted a queue and gives the
// service each request once: it holds no other queue then. It returns the error of a connection that
// cannot be set up at all, which no later try mends.
func (s *Service) Ready(ctx context.Context) error {
	for {
		state, answered, changed := s.login.read()
		if epoch, connected, _ := s.hub.Connection(); state.Level != noLevel && connected && epoch == answered {
			return s.hub.awaitLeft(ctx)
		}
		if _, failed := s.hub.firstTry(); failed != nil {
			return failed
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func (s *Service) takeLoginAnswer(answer loginAnswer) {
	s.answer.deps.Metrics.login(s.login.take(answer, s.clock.Now()))
}

func (s *Service) reportLogin() {
	for _, answer := range s.login.takeUnlogged() {
		if answer.refuse != "" {
			s.answer.logAt(slog.LevelError, "natscallout: the hub refused the NATS auth service, which answers no client until the hub accepts it",
				"detail", answer.refuse, "levels", levelList(s.offered))
		} else {
			s.answer.logAt(slog.LevelInfo, "natscallout: the hub accepted the NATS auth service", "level", answer.level, "levels", levelList(s.offered))
		}
	}
}

func levelList(levels []int) string { return strings.Trim(fmt.Sprint(levels), "[]") }
