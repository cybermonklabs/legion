package agentloop

import (
	"context"
	"io"
	"sync/atomic"
	"time"
)

const streamIdleLimit = 5 * time.Minute

type idleBody struct {
	io.ReadCloser
	cancel context.CancelFunc
	done   chan struct{}
	clock  Clock
	start  time.Time
	last   atomic.Int64
}

func (t *modelTransport) watchIdle(ctx context.Context, cancel context.CancelFunc, body io.ReadCloser) *idleBody {
	b := &idleBody{ReadCloser: body, cancel: cancel, clock: t.clock, start: t.clock.Now(), done: make(chan struct{})}
	go func() {
		defer close(b.done)
		for {
			due := time.Duration(b.last.Load()) + streamIdleLimit - b.clock.Now().Sub(b.start)
			if due <= 0 {
				if ctx.Err() == nil {
					t.idled.Store(true)
					b.cancel()
				}
				return
			}
			wait, stop := b.clock.WithTimeout(ctx, due)
			<-wait.Done()
			stop()
			if ctx.Err() != nil {
				return
			}
		}
	}()
	return b
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n != 0 {
		b.last.Store(int64(b.clock.Now().Sub(b.start)))
	}
	return n, err
}

func (b *idleBody) Close() error {
	b.cancel()
	<-b.done
	return b.ReadCloser.Close()
}
