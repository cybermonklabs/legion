//go:build natslive

package catchup_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestALaterOwedObservationCannotBeErasedByAnEarlierOne(t *testing.T) {
	clock := &fixedClock{}
	v := newViewCase(t, replicaConfig{now: clock.now})
	copy := v.own()
	at := v.r.storedAt(copy).Add(time.Hour)
	clock.set(at)
	held, release := make(chan struct{}), make(chan struct{})
	var released sync.Once
	t.Cleanup(func() { released.Do(func() { close(release) }) })
	var armed atomic.Bool
	armed.Store(true)
	answerPinnedReads(t, v.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if read.Stream == native.MailboxStream && read.Seq != 0 && armed.CompareAndSwap(true, false) {
			close(held)
			select {
			case <-release:
			case <-testwait.Context(t).Done():
			}
		}
		return msg, err
	})
	v.c.tail()
	testwait.Receive(t, "the earlier observation's copy read", held)
	v.r.writer.Position(rigSession, v.n, native.NativePosition{
		MailboxStreamID: v.identity, RegistrationSeq: v.cut, RegistrationStream: v.r.writer.RegistrationStream(), ReadSeq: copy,
	})
	clock.set(at.Add(time.Second))
	v.c.tail()
	testwait.Until(t, "the later observation to finish before the earlier one", func() (int64, bool) {
		n, _ := catchup.OwedObservationsRunning(v.a.service)
		return n, n == 1
	})
	released.Do(func() { close(release) })
	if got := owedAge(t, v.a.service); got != 0 {
		t.Errorf("the earlier observation replaced the later debt-free sample with %d seconds of debt", got)
	}
}
