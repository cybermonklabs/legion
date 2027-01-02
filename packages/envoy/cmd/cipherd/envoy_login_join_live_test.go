//go:build unix

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// paceDuring is pace while during runs.
func (s *judgeStand) paceDuring(t *testing.T, signIns []hubSignIn, clients int, during func()) time.Duration {
	t.Helper()
	took := make(chan time.Duration, 1)
	go func() { took <- s.pace(t, signIns, clients) }()
	during()
	return testwait.Receive(t, "the last sign-in to end", took)
}

func TestTheProgramJoinsAndLeavesUnnoticed(t *testing.T) {
	t.Parallel()
	const clients, held = 500, 300 * time.Millisecond
	s := newAnswerStand(t)
	s.startBroker(t)
	signIns := s.inAHurry(t)
	s.pace(t, signIns, clients/5)
	alone := s.pace(t, signIns, clients)
	most := alone*12/10 + 20*time.Millisecond

	var c *loginCopy
	joining := s.paceDuring(t, signIns, clients, func() {
		c = s.startCopy(t)
		c.awaitAnswering(t)
	})
	if decided := len(linesOf(t, c.brokerProcess)); decided == 0 {
		t.Error("UNKNOWN: the program decided no sign-in while it joined")
	}
	var stopped time.Duration
	leaving := s.paceDuring(t, signIns, clients, func() {
		testwait.Pause(time.Second)
		s.door.holds.Store(int64(held))
		testwait.Pause(held / 6)
		signalled := c.Terminate(t)
		c.WaitExit(t, "its stop")
		stopped = c.ExitedAt().Sub(signalled)
	})
	if s.door.held.Load() == 0 {
		t.Error("UNKNOWN: the program had no question in hand when it stopped")
	}
	t.Logf("99 of 100 sign-ins were in after %s without the program, %s while it joined and %s while it left, which took %s", alone, joining, leaving, stopped)
	if joining > most {
		t.Errorf("99 of 100 sign-ins were in after %s while the program joined, want %s at most", joining, most)
	}
	if leaving > most+held {
		t.Errorf("99 of 100 sign-ins were in after %s while the program left with each answer held for %s, want %s at most", leaving, held, most+held)
	}
	if code := c.Cmd.ProcessState.ExitCode(); code != 0 || stopped > 20*time.Second {
		t.Errorf("the program ended with %d after %s, want 0 within 20s", code, stopped)
	}
	for name, paths := range pathsOfSessions(t, s.brokers[0], c.brokerProcess) {
		if len(paths) != 1 {
			t.Errorf("%s got in on the paths %v, want one", name, paths)
		}
	}
}
