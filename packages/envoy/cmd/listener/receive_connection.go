package main

import (
	"context"
	"time"
)

func (r *durableReceiver) followConnection(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	changed := r.takeConnection(false)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-changed:
				changed = r.takeConnection(true)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (r *durableReceiver) takeConnection(reconnected bool) <-chan struct{} {
	changed := r.client.ConnectionChanged()
	conn := r.client.Connection()
	r.clientConn.Store(conn)
	if r.client.ConnectedConn() == conn {
		if reconnected {
			r.reconnectedAt.Store(time.Now().UnixNano())
		}
		select {
		case r.reconnects <- struct{}{}:
		default:
		}
	}
	return changed
}
