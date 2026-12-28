package api

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type receivingBodies struct {
	mu     sync.Mutex
	bodies map[receivingKey][]*receivingBody
}

// receivingKey is one body's key: a step's key is its own within its invocation, and a plain key
// has no invocation.
type receivingKey struct{ login, invocation, key string }

type receivingBody struct {
	read   atomic.Int64
	length int64
}

func (b *receivingBodies) start(at receivingKey, body io.ReadCloser, length int64) (counted io.ReadCloser, stop func()) {
	receiving := &receivingBody{length: length}
	b.mu.Lock()
	if b.bodies == nil {
		b.bodies = map[receivingKey][]*receivingBody{}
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

func (b *receivingBodies) received(at receivingKey) (read, length int64, ok bool) {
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

type requestKeyReceived struct {
	Received int64 `json:"received"`
	Length   int64 `json:"length"`
}

var (
	requestKeyMalformedRefusal    = apicode.Refusal{Condition: apicode.RequestKeyMalformed, Code: apicode.KeyInvalid}
	requestKeyNotReceivingRefusal = apicode.Refusal{Condition: apicode.RequestKeyNotReceiving, Code: apicode.KeyNotReceiving}
)

func (s *server) getRequestKeyReceived(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if !requestKeyPattern.MatchString(key) {
		writeError(w, r, apicode.KeyInvalid, fmt.Sprintf("the key must be 1 to %d letters, digits, '.', '_', ':' or '-'",
			contracts.IdempotencyKeyMax))
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	read, length, ok := s.receiving.received(receivingKey{login: requestKeyLogin(actor, human), key: key})
	if !ok {
		writeError(w, r, apicode.KeyNotReceiving, "this Dispatch process is reading no body of yours under that key")
		return
	}
	WriteJSON(w, http.StatusOK, requestKeyReceived{Received: read, Length: length})
}
