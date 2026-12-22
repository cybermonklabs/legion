//go:build natslive

package catchup_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
)

// storedReadBound is the stored read's service bound of 30 seconds, after a read's wait.
const storedReadBound = 30 * time.Second

// The stored read's bound runs from the moment the endpoint takes the request, so the reads that
// decide the caller's scope count within it: a read of the context's head key that takes longer
// than the bound leaves the read no time for its page, and it answers unavailable.
func TestAStoredReadsScopeReadsCountWithinItsBound(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	c := rc.reader(catchuptest.CopyProject)
	rc.r.writer.Notification(alphaTopic, []byte(`{"first":1}`))
	headKey := catchuptest.HeadKey(t, c.sid, c.ctx)
	var once sync.Once
	var slowed atomic.Bool
	answerPinnedReads(t, rc.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Subject == headKey {
			once.Do(func() {
				slowed.Store(true)
				time.Sleep(storedReadBound + time.Second)
			})
		}
		return leader()
	})
	answer := c.storedRead(readAfter(alphaTopic, rc.identity, 0, 10))
	if !slowed.Load() {
		t.Fatal("the stored read did not read the context's head key, so nothing slowed its scope")
	}
	readRefused(t, "the stored read whose scope took longer than its bound", answer.Refusal, unavailableRead())
	if answer.Result != nil {
		t.Errorf("the stored read whose scope took longer than its bound answered the page %s", encoded(answer))
	}
}
