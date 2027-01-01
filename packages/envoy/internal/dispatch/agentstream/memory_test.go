//go:build testhooks

package agentstream

import (
	"testing"
	"testing/synctest"
)

func TestMemoryUnsubscribeJoinsRunningDelivery(t *testing.T) {
	t.Parallel()
	for _, frame := range []Frame{Frame("held-frame"), nil} {
		name := "frame"
		if frame == nil {
			name = "drop"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				source := NewMemory()
				entered, release, published := make(chan struct{}), make(chan struct{}), make(chan struct{})
				defer close(release)
				calls := 0
				stop, err := source.Subscribe("session", func(got Frame) {
					calls++
					if string(got) != string(frame) || (got == nil) != (frame == nil) {
						t.Errorf("delivery = %q, want %q with nil preserved", got, frame)
					}
					close(entered)
					<-release
					source.Viewers("session")
				})
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					source.Publish("session", frame)
					close(published)
				}()
				<-entered
				stopped := []chan struct{}{make(chan struct{}), make(chan struct{})}
				for _, done := range stopped {
					go func() { stop(); close(done) }()
				}
				synctest.Wait()
				for _, done := range stopped {
					select {
					case <-done:
						t.Error("unsubscribe returned while its callback was running")
					default:
					}
				}
				if viewers := source.Viewers("session"); viewers != 0 {
					t.Errorf("viewers while unsubscribe waits = %d, want 0", viewers)
				}
				source.Publish("session", Frame("after-stop"))
				source.Drop("session")
				release <- struct{}{}
				<-published
				for _, done := range stopped {
					<-done
				}
				stop()
				if calls != 1 {
					t.Errorf("deliveries = %d, want only the admitted callback", calls)
				}
			})
		})
	}
}

func TestMemoryUnsubscribeRefusesCopiedDelivery(t *testing.T) {
	t.Parallel()
	source := NewMemory()
	calls := 0
	stop, err := source.Subscribe("session", func(Frame) { calls++ })
	if err != nil {
		t.Fatal(err)
	}
	var copied func(Frame)
	source.mu.Lock()
	for _, deliver := range source.viewers["session"] {
		copied = deliver
	}
	source.mu.Unlock()
	stop()
	copied(Frame("copied-before-unsubscribe"))
	copied(nil)
	if calls != 0 {
		t.Errorf("a callback copied before unsubscribe ran %d times after it returned", calls)
	}
}
