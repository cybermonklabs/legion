package launcher

import (
	"testing"
	"testing/synctest"
	"time"
)

func endedAgent(t *testing.T) (active *child, order func(), returned <-chan struct{}) {
	t.Helper()
	ordered := make(chan struct{})
	active = &child{generation: 1, runEnded: make(chan struct{}), runOrdered: ordered}
	m := &manager{role: "a"}
	done := make(chan struct{})
	go func() {
		m.agentProgramEnded(active)
		close(done)
	}()
	return active, func() { close(ordered) }, done
}

func isOver(done <-chan struct{}) bool {
	synctest.Wait()
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func TestTheExitOfAnAgentThatEndedByItselfWaitsForItsRunner(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		active, _, returned := endedAgent(t)
		time.Sleep(24 * time.Hour)
		if isOver(returned) {
			t.Fatal("the launcher told the exit while the runner still had a report without an answer")
		}
		close(active.runEnded)
		if !isOver(returned) {
			t.Fatal("the launcher still waits after its runner has returned")
		}
	})
}

func TestAnOrderToEndBoundsTheWaitForTheRunner(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		_, order, returned := endedAgent(t)
		time.Sleep(time.Hour)
		order()
		time.Sleep(agentEndBound - time.Second)
		if isOver(returned) {
			t.Fatal("the runner got no time to send what is left after the order")
		}
		time.Sleep(2 * time.Second)
		if !isOver(returned) {
			t.Fatalf("a runner that does not return holds the stop back for more than %s", agentEndBound)
		}
	})
}
