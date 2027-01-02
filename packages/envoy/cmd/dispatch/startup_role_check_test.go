package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type servedAnswer struct {
	all    bool
	err    error
	silent bool
}

type toldServedRoles struct {
	answers []servedAnswer
	asked   atomic.Int32
}

func (s *toldServedRoles) ListenerServesAll(ctx context.Context) (bool, error) {
	index := int(s.asked.Add(1)) - 1
	answer := s.answers[min(index, len(s.answers)-1)]
	if answer.silent {
		<-ctx.Done()
		return false, ctx.Err()
	}
	return answer.all, answer.err
}

func TestTheStartAsksWhoServes(t *testing.T) {
	t.Parallel()
	unavailable := servedAnswer{err: errors.New("the role service answered unavailable")}
	for _, row := range []struct {
		name    string
		answers []servedAnswer
		seconds int
		asked   int32
		refused bool
		lines   []slog.Level
	}{
		{name: "the listener serves every role", answers: []servedAnswer{{all: true}}, asked: 1},
		{name: "a group of roles has moved", answers: []servedAnswer{{all: false}}, asked: 1, refused: true},
		{name: "nobody listens", answers: []servedAnswer{{err: envoybus.ErrNobodyListens}}, asked: 1, lines: []slog.Level{slog.LevelInfo}},
		{name: "NATS refuses the right to ask", answers: []servedAnswer{{err: fmt.Errorf("who holds each role: %w", envoybus.ErrRefused)}}, asked: 1, lines: []slog.Level{slog.LevelError}},
		{name: "unavailable for ten seconds", answers: []servedAnswer{unavailable}, seconds: 10, asked: 10, lines: []slog.Level{slog.LevelError}},
		{name: "no answer for ten seconds", answers: []servedAnswer{{silent: true}}, seconds: 10, asked: 1, lines: []slog.Level{slog.LevelError}},
		{name: "unavailable, then the listener serves every role", answers: []servedAnswer{unavailable, unavailable, {all: true}}, seconds: 2, asked: 3},
		{name: "unavailable, then a group has moved", answers: []servedAnswer{unavailable, {all: false}}, seconds: 1, asked: 2, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			fake := clocktest.New(start)
			served := &toldServedRoles{answers: row.answers}
			logged := &logtest.Recorder{}
			ended := make(chan error, 1)
			go func() { ended <- requireListenerServesAll(t.Context(), served, fake, slog.New(logged)) }()
			for second := range row.seconds {
				next, armed := start.Add(time.Duration(second+1)*time.Second), 1
				if row.answers[0].silent {
					next = start.Add(roleCheckWait)
				} else if next.Equal(start.Add(roleCheckWait)) {
					armed = 2
				}
				fake.AwaitArmedCountAt(t, "the start to wait", next, armed)
				select {
				case err := <-ended:
					t.Fatalf("the start went on after %d s with %v, want it to wait %d s", second, err, row.seconds)
				default:
				}
				fake.Set(start.Add(time.Duration(second+1) * time.Second))
			}
			err := testwait.Receive(t, "the start to go on", ended)
			if refused := errors.Is(err, errRolesMoved); refused != row.refused || !refused && err != nil {
				t.Errorf("the start answered %v, want a refusal: %t", err, row.refused)
			}
			if row.refused && err != nil && !strings.Contains(err.Error(), roleDeliverySetting) {
				t.Errorf("the refusal %q does not name %s", err, roleDeliverySetting)
			}
			if asked := served.asked.Load(); asked != row.asked {
				t.Errorf("the start asked %d times, want %d", asked, row.asked)
			}
			var levels []slog.Level
			for _, record := range logged.Records() {
				levels = append(levels, record.Level)
			}
			if len(levels) != len(row.lines) || len(levels) != 0 && levels[0] != row.lines[0] {
				t.Errorf("the start wrote lines at %v, want %v", levels, row.lines)
			}
		})
	}
}
