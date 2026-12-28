package gap

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testwait/slotwait"
)

func ms(name string, def int) time.Duration {
	if v := os.Getenv(name); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			panic(err)
		}
		return time.Duration(n) * time.Millisecond
	}
	return time.Duration(def) * time.Millisecond
}

// A released parallel subtest waits for a slot in its own body, then runs a parallel child.
func TestWaitThenParallelChild(t *testing.T) {
	t.Run("holder", func(t *testing.T) {
		t.Parallel()
		slotwait.ForSlot(t, func() { time.Sleep(ms("WAIT_MS", 1200)) })
		t.Run("child", func(t *testing.T) {
			t.Parallel()
			time.Sleep(ms("WORK_MS", 200))
		})
	})
}

// The same wait in a released parallel subtest with no child of its own.
func TestWaitInParallelLeaf(t *testing.T) {
	t.Run("holder", func(t *testing.T) {
		t.Parallel()
		slotwait.ForSlot(t, func() { time.Sleep(ms("WAIT_MS", 1200)) })
		time.Sleep(ms("WORK_MS", 200))
	})
}

// Own work above the cap after a slot wait.
func TestOwnWorkAfterAWait(t *testing.T) {
	t.Parallel()
	slotwait.ForSlot(t, func() { time.Sleep(ms("WAIT_MS", 1200)) })
	time.Sleep(ms("OWN_MS", 1200))
}
