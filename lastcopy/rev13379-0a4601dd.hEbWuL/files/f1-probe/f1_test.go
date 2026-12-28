package f1

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/testwait/slotwait"
)

func TestQueuedAfterSlotWait(t *testing.T) {
	t.Parallel()
	t.Run("holder", func(t *testing.T) {
		t.Parallel()
		slotwait.ForSlot(t, func() { time.Sleep(1200 * time.Millisecond) })
		t.Run("child", func(t *testing.T) {
			t.Parallel()
			time.Sleep(50 * time.Millisecond)
		})
	})
}

func TestHog(t *testing.T) {
	t.Parallel()
	time.Sleep(200 * time.Millisecond)
	for _, name := range []string{"h1", "h2"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			time.Sleep(3 * time.Second)
		})
	}
}
