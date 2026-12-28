package budgetqueue

import (
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testwait/slotwait"
)

var processWaitStarted = make(chan struct{})
var busyChildrenReady = make(chan struct{})

func TestBudgetWithQueuedChild(t *testing.T) {
	t.Parallel()
	t.Run("parent", func(t *testing.T) {
		t.Parallel()
		slotwait.ForSlot(t, func() {
			close(processWaitStarted)
			<-busyChildrenReady
			time.Sleep(1200 * time.Millisecond)
		})
		queued := time.Now()
		t.Run("child", func(t *testing.T) {
			t.Parallel()
			wait := time.Since(queued)
			if wait < time.Second {
				t.Fatalf("no qualifying external slot wait: %v", wait)
			}
			t.Logf("external slot wait: %v", wait)
			time.Sleep(200 * time.Millisecond)
		})
	})
}

func TestOutsideSlots(t *testing.T) {
	t.Parallel()
	<-processWaitStarted
	for i := range 4 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			time.Sleep(2 * time.Second)
		})
	}
	close(busyChildrenReady)
}
