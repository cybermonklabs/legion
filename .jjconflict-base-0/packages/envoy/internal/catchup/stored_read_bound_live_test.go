//go:build natslive

package catchup_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Scope classification must consume the stored read's bound rather than starting an unbounded
// prelude before its page reads.
func TestAStoredReadsScopeReadsCountWithinItsBound(t *testing.T) {
	var once sync.Once
	var slowed atomic.Bool
	rc := newReadCaseWith(t, replicaConfig{configure: shortRequestTimes, hooks: catchup.Hooks{
		Classified: func(ctx context.Context, _, _ string, _ uint64, _ catchup.Class) {
			once.Do(func() {
				slowed.Store(true)
				// A context with no scope bound must still return so the answer assertion catches it.
				testwait.Within(ctx.Done(), shortReadsBound+(shortRequestTime-shortReadsBound)/2)
			})
		},
	}})
	c := rc.reader(catchuptest.CopyProject)
	rc.r.writer.Notification(alphaTopic, []byte(`{"first":1}`))
	answer := c.storedRead(readAfter(alphaTopic, rc.identity, 0, 10))
	if !slowed.Load() {
		t.Fatal("the stored read did not classify its context, so nothing slowed its scope")
	}
	readRefused(t, "the stored read whose scope took longer than its bound", answer.Refusal, unavailableRead())
	if answer.Result != nil {
		t.Errorf("the stored read whose scope took longer than its bound answered the page %s", encoded(answer))
	}
}
