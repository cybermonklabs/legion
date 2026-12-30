package main

import "context"

func (r *durableReceiver) followConnection(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	changed := r.takeConnection()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-changed:
				changed = r.takeConnection()
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (r *durableReceiver) takeConnection() <-chan struct{} {
	changed := r.client.ConnectionChanged()
	conn := r.client.Connection()
	r.clientConn.Store(conn)
	if r.client.ConnectedConn() == conn {
		select {
		case r.reconnects <- struct{}{}:
		default:
		}
	}
	return changed
}
