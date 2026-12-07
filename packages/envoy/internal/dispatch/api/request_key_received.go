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

// receivingBodies tracks each caller's keyed request bodies while this process reads them.
// A body leaves at EOF, a read error, Close, or an earlier request exit.
// A client holds each attempt of a write to a silence bound, and sees its body go out only as its
// connection takes it, into buffers that hold megabytes ahead of the line; so while it waits it
// asks GET /api/v2/request-keys/{key}/received, or its /api/v1 path, whether the body still
// arrives (envoy-client's #askReceived, the page's askReceived), and only a number that grew
// restarts its bound. The answer is this process's own: a body another process reads is answered
// 404 here, which tells the client nothing, and its bound runs on as it did before the route.
type receivingBodies struct {
	mu     sync.Mutex
	bodies map[receivingKey][]*receivingBody
}

// receivingKey is whose key, and which.
type receivingKey struct{ login, key string }

// receivingBody is one request's body as it arrives: the bytes read off it so far, of length, its
// Content-Length (-1 where it declared none).
type receivingBody struct {
	read   atomic.Int64
	length int64
}

// start wraps body to count bytes for login and key until EOF, a read error, or Close.
// The caller must defer stop for requests that return before consuming or closing the body.
// stop is idempotent and removes only this body.
func (b *receivingBodies) start(login, key string, body io.ReadCloser, length int64) (counted io.ReadCloser, stop func()) {
	at := receivingKey{login: login, key: key}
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

// received is how much has arrived of the body login's key began receiving last, and its length;
// ok is false where the key is receiving none here.
func (b *receivingBodies) received(login, key string) (read, length int64, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	bodies := b.bodies[receivingKey{login: login, key: key}]
	if len(bodies) == 0 {
		return 0, 0, false
	}
	latest := bodies[len(bodies)-1]
	return latest.read.Load(), latest.length, true
}

// countedBody counts bytes and unregisters this body when Read returns an error or Close is called.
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

// requestKeyReceived is GET /api/v2/request-keys/{key}/received's answer: how many bytes of the
// body have arrived, and how many it declared (-1 for none).
type requestKeyReceived struct {
	Received int64 `json:"received"`
	Length   int64 `json:"length"`
}

// The refusals of GET /api/v2/request-keys/{key}/received.
var (
	requestKeyMalformedRefusal    = apicode.Refusal{Condition: apicode.RequestKeyMalformed, Code: apicode.KeyInvalid}
	requestKeyNotReceivingRefusal = apicode.Refusal{Condition: apicode.RequestKeyNotReceiving, Code: apicode.KeyNotReceiving}
)

// getRequestKeyReceived reports progress for the caller's latest active body under {key}.
// Bodies end at EOF, a read error, Close, or an earlier request exit.
// A key with no active body for this login in this process gets 404 KEY_NOT_RECEIVING.
func (s *server) getRequestKeyReceived(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if !requestKeyPattern.MatchString(key) {
		writeError(w, r, apicode.KeyInvalid, fmt.Sprintf("the key must be 1 to %d letters, digits, '.', '_', ':' or '-'",
			contracts.IdempotencyKeyMax))
		return
	}
	read, length, ok := s.receiving.received(requestKeyLogin(actor, human), key)
	if !ok {
		writeError(w, r, apicode.KeyNotReceiving, "this Dispatch process is reading no body of yours under that key")
		return
	}
	WriteJSON(w, http.StatusOK, requestKeyReceived{Received: read, Length: length})
}
