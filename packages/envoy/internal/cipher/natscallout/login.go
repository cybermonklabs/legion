package natscallout

import (
	"cmp"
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
	epoch   uint64
	level   int
	refuse  string
	at      time.Time
	judging bool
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
	// Judging is true while a judge (StartJudge) holds the hub's second queue. Its Level is always -1.
	Judging bool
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

func (s *loginStatus) take(answer loginAnswer) LoginState {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.epoch, s.state.Level, s.state.Judging = answer.epoch, answer.level, answer.judging
	said := answer.refuse
	switch {
	case answer.judging:
		said, s.healthy = natslevel.JudgeQueue, true
	case answer.level != noLevel:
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
	return s.state
}

func (s *loginStatus) takeUnlogged() []loginAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	answers := s.unlogged
	s.unlogged = nil
	return answers
}

// ready judges a refusal by when the hub gave it, which can be before now: a process that was healthy
// once stays so.
func (s *loginStatus) ready(now, keyRefused time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	first := cmp.Or(s.answered, keyRefused, now)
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

// LoginState is what the hub last answered the service. It reads a refused key from the hub itself, as
// LoginReady does: the login loop tells of it only after the lock on the connection that it waits for.
func (s *Service) LoginState() LoginState {
	if !s.hub.refusedKey().IsZero() {
		return LoginState{Level: noLevel, Refused: true}
	}
	state, _, _ := s.login.read()
	return state
}

// LoginReady is ErrLoginPending or ErrLoginRefused while the process that runs the service has not yet
// been healthy, and nil for good after that: the same process serves tokens, which a refusal of the hub
// does not end.
func (s *Service) LoginReady() error { return s.login.ready(s.clock.Now(), s.hub.refusedKey()) }

// Ready is Answering's error.
func (s *Service) Ready(ctx context.Context) error {
	_, err := s.Answering(ctx)
	return err
}

// Answering returns the level once the hub that the service is connected to has accepted its queue and
// gives the service each request once: it holds no other queue then. A judge's level is -1. It returns the
// error of a connection that cannot be set up at all, which no later try mends.
func (s *Service) Answering(ctx context.Context) (level int, err error) {
	waited, waitedOn := false, uint64(0)
	for {
		state, answered, changed := s.login.read()
		if epoch, connected, _ := s.hub.Connection(); (state.Level != noLevel || state.Judging) && connected && epoch == answered {
			if waited && waitedOn == epoch {
				return state.Level, nil
			}
			if err := s.hub.awaitLeft(ctx); err != nil {
				return noLevel, err
			}
			waited, waitedOn = true, epoch
			continue
		}
		if _, failed := s.hub.firstTry(); failed != nil {
			return noLevel, failed
		}
		select {
		case <-ctx.Done():
			return noLevel, ctx.Err()
		case <-changed:
		}
	}
}

func (s *Service) takeLoginAnswer(answer loginAnswer) {
	s.answer.deps.Metrics.login(s.login.take(answer))
}

func (s *Service) reportLogin() {
	for _, answer := range s.login.takeUnlogged() {
		switch judges := s.answer.reply == nil; {
		case judges && answer.refuse != "":
			s.answer.logAt(slog.LevelWarn, "natscallout: the hub refused the judge, which sees no sign-in until the hub accepts it", "detail", answer.refuse)
		case judges:
			s.answer.logAt(slog.LevelInfo, "natscallout: the hub shows the judge each sign-in", "queue", natslevel.JudgeQueue)
		case answer.refuse != "":
			s.answer.logAt(slog.LevelError, "natscallout: the hub refused the NATS auth service, which answers no client until the hub accepts it",
				"detail", answer.refuse, "levels", levelList(s.offered))
		default:
			s.answer.logAt(slog.LevelInfo, "natscallout: the hub accepted the NATS auth service", "accepted_level", answer.level, "levels", levelList(s.offered))
		}
	}
}

func levelList(levels []int) string { return strings.Trim(fmt.Sprint(levels), "[]") }
