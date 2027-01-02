package natscallout

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natslevel"
)

const (
	judgeName     = "envoy-login-judge"
	noSecondQueue = "the hub's file names no second queue"
)

var (
	// ErrJudgePending is why a judge sees no sign-in while the hub has not answered it or is away.
	ErrJudgePending = errors.New("the hub has not answered the judge, or is away")
	// ErrNoSecondQueue is why a judge sees no sign-in of a hub whose file has no queue for it.
	ErrNoSecondQueue = errors.New(noSecondQueue)
	// ErrJudgeKeyRefused is why a judge sees no sign-in of a hub that does not know its key.
	ErrJudgeKeyRefused = errors.New(refusedKey)
)

var judges = part{judgeName, nil, func(hub levelHub, _ []int, now func() time.Time, report func(loginAnswer)) loop {
	return &judgeLoop{hub: hub, now: now, report: report}
}}

// StartJudge starts a service that decides each sign-in as the one of Start does, and answers nobody: it has no
// function that sends. It listens in the hub's second queue alone (natslevel.JudgeQueue), where it sees each
// question beside the service that answers it.
func StartJudge(_ context.Context, settings Settings, deps Deps) (*Service, error) {
	return startAs(answers, settings, deps, func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		time.Sleep(300 * time.Millisecond)
		return Decide(ctx, deps, services, req)
	})
}

// JudgeReady is nil while the judge holds the second queue of the hub, and else why it does not.
func (s *Service) JudgeReady() error {
	switch state := s.LoginState(); {
	case state.Judging:
		return nil
	case !s.hub.refusedKey().IsZero():
		return ErrJudgeKeyRefused
	case state.Refused:
		return ErrNoSecondQueue
	}
	return ErrJudgePending
}

type judgeLoop struct {
	hub    levelHub
	now    func() time.Time
	report func(loginAnswer)

	held   levelSub
	asked  bool
	answer loginAnswer
}

func (l *judgeLoop) run(ctx context.Context) {
	defer func() {
		if l.held != nil {
			l.held.Leave()
		}
	}()
	for {
		l.settle(ctx)
		select {
		case <-ctx.Done():
			return
		case <-l.hub.Changed():
		}
	}
}

func (l *judgeLoop) settle(ctx context.Context) {
	for ctx.Err() == nil {
		epoch, connected, keyRefused := l.hub.Connection()
		switch {
		case !keyRefused.IsZero():
			l.report(loginAnswer{epoch: epoch, level: noLevel, refuse: refusedKey, at: keyRefused})
			return
		case !connected:
			l.report(loginAnswer{epoch: epoch, level: noLevel})
			return
		case l.asked && epoch == l.answer.epoch, l.ask(ctx, epoch):
			l.report(l.answer)
			return
		}
	}
}

// ask subscribes only where no subscription is held: nats.go sends a held one again on each new connection, and a
// second one would give the judge each question twice.
func (l *judgeLoop) ask(ctx context.Context, epoch uint64) (answered bool) {
	if l.held == nil {
		sub, err := l.hub.Subscribe(natslevel.JudgeQueue)
		if err != nil {
			return false
		}
		l.held = sub
	}
	settled := l.hub.RoundTrip(ctx, func() bool { return l.held.Refused() != nil }) == nil
	if l.held.Refused() != nil {
		l.held.Leave()
		l.asked, l.held, l.answer = true, nil, loginAnswer{epoch: epoch, level: noLevel, refuse: noSecondQueue, at: l.now()}
		return true
	}
	if now, connected, _ := l.hub.Connection(); !settled || !connected || now != epoch {
		return false
	}
	l.asked, l.answer = true, loginAnswer{epoch: epoch, level: noLevel, judging: true, at: l.now()}
	return true
}
