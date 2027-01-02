package wirekit

import (
	"io"

	"slices"
	"sync"
	"sync/atomic"
)

type ReceivingBodies struct {
	mu     sync.Mutex
	bodies map[ReceivingKey][]*receivingBody
}

type ReceivingKey struct {
	Login, Invocation, Key string `json:"-" dispatch:"private"`
}

type receivingBody struct {
	read   atomic.Int64
	length int64
}

func (b *ReceivingBodies) Start(at ReceivingKey, body io.ReadCloser, length int64) (counted io.ReadCloser, stop func()) {
	receiving := &receivingBody{length: length}
	b.mu.Lock()
	if b.bodies == nil {
		b.bodies = map[ReceivingKey][]*receivingBody{}
	}
	b.bodies[at] = append(b.bodies[at], receiving)
	b.mu.Unlock()
	stop = func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		left := slices.DeleteFunc(b.bodies[at], func(other *receivingBody) bool { return other == receiving })
		if len(left) == 0 {
			delete(b.bodies, at)
			return
		}
		b.bodies[at] = left
	}
	return countedBody{ReadCloser: body, into: receiving, stop: stop}, stop
}

func (b *ReceivingBodies) Received(at ReceivingKey) (read, length int64, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	bodies := b.bodies[at]
	if len(bodies) == 0 {
		return 0, 0, false
	}
	latest := bodies[len(bodies)-1]
	return latest.read.Load(), latest.length, true
}

type countedBody struct {
	io.ReadCloser
	into *receivingBody
	stop func()
}

func (c countedBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.into.read.Add(int64(n))
	if err != nil {
		c.stop()
	}
	return n, err
}

func (c countedBody) Close() error {
	c.stop()
	return c.ReadCloser.Close()
}
