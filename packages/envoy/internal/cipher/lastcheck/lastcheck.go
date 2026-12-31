// Package lastcheck asks a question of one HTTP request at the last moment nothing of it has left:
// once the connection it will leave on is open, and before a byte of it is written. A caller that
// decided to send the request some time ago, and then signed it or waited for a dial, asks there
// whether the decision still holds.
package lastcheck

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
)

// Check is the question asked of one armed request, and what came of it.
type Check struct {
	ask    func(context.Context) error
	cancel context.CancelCauseFunc

	// repeats is whether HTTP lets a client send the request again after its peer may have read it.
	repeats bool

	mu      sync.Mutex
	refusal error
	// conn is the connection the request was last let go on, and written whether its headers were
	// written there. sent is whether it may have reached its peer on an earlier connection.
	conn          net.Conn
	written, sent bool
}

// Arm is request with ask asked of it each time net/http's Transport has a connection for it, before
// it writes the request there: a Transport can try a request on more than one. Where ask answers an
// error, nothing is written on that connection and the send fails; Refusal then answers ask's error.
//
// The question hangs on httptrace's GotConn, which the Transport calls on the way from the
// connection to the write, on HTTP/1 and HTTP/2 alike. A RoundTripper that is not net/http's asks
// nothing unless it calls that hook. The request's context must end once its answer has been read.
//
// The answer is final for that connection. HTTP/1 writes the request at once. An HTTP/2 request can
// wait while the connection's other requests write, and it is not taken back from that wait: nothing
// outside the Transport can tell a request it is about to write from one it has written, and closing
// the connection would end the others on it. Its context ends it there, as it ends any request. A
// connection with no free stream sends the request to another one, where the question is asked again.
func Arm(request *http.Request, ask func(context.Context) error) (*http.Request, *Check) {
	ctx, cancel := context.WithCancelCause(request.Context())
	c := &Check{ask: ask, cancel: cancel, repeats: repeatable(request)}
	return request.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn:      func(info httptrace.GotConnInfo) { c.connected(ctx, info.Conn) },
		WroteHeaders: c.wrote,
	})), c
}

// Refusal is the error ask refused the request with, nil where it never did, and whether the request
// may have reached its peer before that, which on an earlier connection it can have. A refused request
// is always one the Transport was about to write, so a caller that sends it again in place of that
// write sends it no more often than the Transport would have.
func (c *Check) Refusal() (err error, sent bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refusal, c.sent || c.written
}

// connected runs for each connection the Transport has for the request. It has one more for a request
// it has written only where it holds that safe. On HTTP/2 the peer has then said that it did not take
// the request up. On HTTP/1 nothing was written, or the kept connection ended with no answer and the
// request is one HTTP lets a client repeat, and only that one may have reached the peer: the Transport
// tells no caller which of the two it was.
func (c *Check) connected(ctx context.Context, conn net.Conn) {
	c.mu.Lock()
	if c.written && c.repeats && !multiplexed(c.conn) {
		c.sent = true
	}
	c.conn, c.written = conn, false
	c.mu.Unlock()
	refusal := c.ask(ctx)
	if refusal == nil {
		return
	}
	c.mu.Lock()
	c.refusal = refusal
	c.mu.Unlock()
	c.cancel(refusal)
	// HTTP/2 reads the context again just before it writes the headers, and its connection carries
	// other requests. HTTP/1 does not, and its connection is this request's alone.
	if !multiplexed(conn) {
		_ = conn.Close()
	}
}

// wrote runs once the headers are written, into HTTP/1's buffer even where the connection is closed.
func (c *Check) wrote() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refusal == nil {
		c.written = true
	}
}

// repeatable is whether net/http's Transport sends request again on HTTP/1 after a peer that may have
// read it, by its method or its idempotency key. One with a body it sends only once, and is counted
// here all the same.
func repeatable(request *http.Request) bool {
	switch request.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return len(request.Header.Values("Idempotency-Key"))+len(request.Header.Values("X-Idempotency-Key")) > 0
}

func multiplexed(conn net.Conn) bool {
	secured, ok := conn.(interface{ ConnectionState() tls.ConnectionState })
	return ok && secured.ConnectionState().NegotiatedProtocol == "h2"
}
