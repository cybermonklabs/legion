//go:build testhooks

package bus

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAFastBatchIsNotClosedOnALifeNatsGoReportedLostBeforeItsListenerTookIt(t *testing.T) {
	t.Parallel()
	w, proxy := pinnedThroughProxy(t)
	life := w.lifeEnded()
	held, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	hold := sync.OnceFunc(func() { close(held) })
	taken := func() {
		hold()
		<-release
	}
	lifeOf(w.conn).reportTaken.Store(&taken)
	proxy.Cut()
	testwait.Receive(t, "the connection's listener to hold the report of its loss", held)
	if !lifeCurrent(life) {
		t.Fatal("control: the window's life ended before the listener took the report of its loss")
	}
	publisher := &heldClose{closing: make(chan struct{}), ended: make(chan error, 1)}
	ids, answered := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(answered)
		ids <- goroutinetest.ID()
		w.closeBatch(context.Background(), publisher, life, publishAcknowledgementTimeout)
	}()
	id := testwait.Receive(t, "the closer's goroutine", ids)
	testwait.Until(t, "the close to wait for the report, or to be made", func() (string, bool) {
		select {
		case <-publisher.closing:
			return "the close was made", true
		default:
			return "the close has neither been made nor waited", waitsForTheDrain(id)
		}
	})
	letGo()
	testwait.Receive(t, "the closer to return", answered)
	select {
	case <-publisher.closing:
		t.Fatal("the batch was closed on a connection nats.go had reported lost, where a reconnect can carry its empty message to a server that stores it")
	default:
	}
}
