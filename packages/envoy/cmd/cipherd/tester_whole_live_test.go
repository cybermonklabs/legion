//go:build unix

package main

import (
	"testing"
	"time"
)

// TestTesterTheWholeHubWasAway: the login that cuts has lost every connection to the hub, after its pauses have
// had time to grow. Once every server answers again, sessions sign in and are moved at once. Their connections
// have to be gone within the bound, counted from the move.
func TestTesterTheWholeHubWasAway(t *testing.T) {
	for _, c := range []struct {
		name    string
		n2, all time.Duration
	}{
		{name: "ALL AWAY 4 S", all: 4 * time.Second},
		{name: "ALL AWAY 70 S", all: 70 * time.Second},
		{name: "ONE AWAY 70 S, THEN ALL 4 S", n2: 70 * time.Second, all: 4 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := testerStand(t)
			all := s.members(t, "whole", 36, func(i int) bool { return i/3%2 == 0 })
			if c.n2 > 0 {
				s.hubs[1].TesterKill(t)
				time.Sleep(c.n2)
			}
			for i, hub := range s.hubs {
				if i != 1 || c.n2 == 0 {
					hub.TesterKill(t)
				}
			}
			gone := time.Now()
			time.Sleep(c.all)
			before := make([]int, len(s.brokers))
			for i, broker := range s.brokers {
				before[i] = len(recordsWith(broker.Log(), cutSignedIn, nil))
			}
			for _, hub := range s.hubs {
				hub.TesterStartAgain(t)
			}
			back := time.Now()
			testerEach(t, 16, all, func(i int, m *member) { m.old = m.signInTried(t, s, m.url(s, m.place), m.token) })
			in := time.Since(back)
			var moved []*member
			for _, m := range all {
				if m.moves {
					moved = append(moved, m)
				}
			}
			testerEach(t, 16, moved, func(i int, m *member) { m.move(t, s, s.brokers[i%2], -1) })
			t.Logf("SEEN | %s: no server answered for %s; all are back; 36 sessions were in %s later, and %d of them were moved %s later", c.name, back.Sub(gone).Round(time.Millisecond), in.Round(time.Millisecond), len(moved), time.Since(back).Round(time.Millisecond))
			again := make([]time.Duration, len(s.brokers))
			for time.Since(back) < 60*time.Second {
				waits := 0
				for _, m := range moved {
					if m.old.open() {
						waits++
					}
				}
				for i, broker := range s.brokers {
					if again[i] == 0 && len(recordsWith(broker.Log(), cutSignedIn, nil)) > before[i] {
						again[i] = time.Since(back)
					}
					if again[i] == 0 {
						waits++
					}
				}
				if waits == 0 {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			for i := range again {
				t.Logf("SEEN | %s: broker %d had its first login that cuts %s after the hub was back", c.name, i, again[i].Round(time.Millisecond))
			}
			var took []time.Duration
			late, open := 0, 0
			for _, m := range moved {
				if m.old.open() {
					open++
					continue
				}
				after := m.old.closed.Load().Sub(m.asked)
				took = append(took, after)
				if after > cutBound {
					late++
				}
			}
			t.Logf("SEEN | %s: the old connections ended after the move: %s; %d later than %s, %d still open", c.name, spread(took), late, cutBound, open)
			if late+open > 0 {
				t.Errorf("UNMET | %s: %d of %d old connections stood longer than %s after the move, though every server answered again", c.name, late+open, len(moved), cutBound)
			}
			s.requireRowsDone(t, c.name, all, 60*time.Second)
			for _, m := range all {
				if !m.moves && !m.old.open() {
					t.Errorf("UNMET | %s: %s, whose right has not ended, is cut", c.name, m.name)
				}
			}
			s.requireCutsOnlyOf(t, c.name, s.brokers, movedUsers(all))
		})
	}
}
