package budgetqueue

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/testwait/slotwait"
)

func TestParentHandleWait(t *testing.T) {
	t.Run("parent", func(parent *testing.T) {
		parent.Parallel()
		time.Sleep(800 * time.Millisecond)
		parent.Run("child", func(child *testing.T) {
			child.Parallel()
			started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			go func() {
				slotwait.ForSlot(parent, func() {
					close(started)
					<-release
				})
				close(done)
			}()
			<-started
			time.Sleep(600 * time.Millisecond)
			close(release)
			<-done
		})
	})
}
