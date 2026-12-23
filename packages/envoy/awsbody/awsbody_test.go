package awsbody

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The request body ends with endMark, so the client's connection knows which write carries its
// last byte.
const endMark = `"end":"the last byte of the body"}`

// Hold the last request write until an HTTP/1.1 server has accepted the body
// and returned response headers. Closing the request body at that point must
// not destroy the still-unread response. The unwrapped control plants a
// WriterTo that fails after Close, independently of the installed SDK version.
func TestClientPreservesTheAnswerAfterAnEarlyRequestBodyClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		wrapped bool
	}{
		{"unwrapped control", false},
		{"wrapped client", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := strings.Repeat("x", 64<<10) + endMark
			answer := bytes.Repeat([]byte("a"), 256<<10)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got, err := io.ReadAll(r.Body); err != nil || string(got) != payload {
					http.Error(w, "incomplete request body", http.StatusBadRequest)
					return
				}
				_, _ = w.Write(answer)
			}))
			defer server.Close()

			held := &heldWrite{release: make(chan struct{}), closed: make(chan struct{})}
			defer held.releaseWrite()
			dial := (&net.Dialer{}).DialContext
			transport := &http.Transport{
				DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
					conn, err := dial(ctx, network, address)
					if err != nil {
						return nil, err
					}
					held.Conn = conn
					return held, nil
				},
			}
			defer transport.CloseIdleConnections()
			httpClient := &http.Client{Transport: transport}
			send := httpClient.Do
			if tc.wrapped {
				send = Client(httpClient).Do
			}

			wrote := make(chan error, 1)
			ctx := httptrace.WithClientTrace(testwait.Context(t), &httptrace.ClientTrace{
				WroteRequest: func(info httptrace.WroteRequestInfo) { wrote <- info.Err },
			})
			body := &closeFaultBody{data: strings.NewReader(payload)}
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, body)
			if err != nil {
				t.Fatal(err)
			}
			request.ContentLength = int64(len(payload))
			response, err := send(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK || !held.didHold() {
				t.Fatalf("status = %d, held final write = %t; want 200 while the write is held", response.StatusCode, held.didHold())
			}

			_ = body.Close()
			writeErr, err := held.letGo(wrote)
			if err != nil {
				t.Fatal(err)
			}
			got, readErr := io.ReadAll(response.Body)
			if tc.wrapped {
				if writeErr != nil || readErr != nil || !bytes.Equal(got, answer) {
					t.Fatalf("wrapped client wrote with %v, read %d of %d response bytes with %v", writeErr, len(got), len(answer), readErr)
				}
			} else if !errors.Is(writeErr, io.EOF) || !errors.Is(readErr, net.ErrClosed) {
				t.Fatalf("unwrapped control wrote with %v and read with %v, want EOF and a closed connection", writeErr, readErr)
			}
		})
	}
}

type closeFaultBody struct {
	data   *strings.Reader
	closed atomic.Bool
}

func (b *closeFaultBody) Read(p []byte) (int, error) { return b.data.Read(p) }
func (b *closeFaultBody) Close() error {
	b.closed.Store(true)
	return nil
}
func (b *closeFaultBody) WriteTo(w io.Writer) (int64, error) {
	if b.closed.Load() {
		return 0, io.EOF
	}
	return b.data.WriteTo(w)
}

// heldWrite is a client connection that holds the write carrying the request body's last byte,
// after the byte has gone, until letGo, and reports its own Close.
//
// Mark the hold before writing the bytes, so the server cannot reply before the
// test knows the write is held. Close the socket before signalling `closed`,
// so the control cannot read a complete response on a still-open connection.
type heldWrite struct {
	net.Conn
	release chan struct{}
	closed  chan struct{}

	mu          sync.Mutex
	tail        []byte // the last len(endMark) bytes written
	held        bool
	closeOnce   sync.Once
	releaseOnce sync.Once
}

func (c *heldWrite) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.tail = append(c.tail, p...)
	if len(c.tail) > len(endMark) {
		c.tail = c.tail[len(c.tail)-len(endMark):]
	}
	hold := !c.held && string(c.tail) == endMark
	c.held = c.held || hold
	c.mu.Unlock()
	n, err := c.Conn.Write(p)
	if hold {
		if _, waitErr := testwait.ReceiveInHelper("heldWrite.Write", "letGo's release of the held write", c.release); waitErr != nil {
			return n, errors.Join(waitErr, err)
		}
	}
	return n, err
}

func (c *heldWrite) Close() error {
	err := c.Conn.Close()
	// The response reader may resume as soon as letGo sees closed.
	c.closeOnce.Do(func() { close(c.closed) })
	return err
}

func (c *heldWrite) didHold() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held
}

// letGo waits for the write result and, if the write failed, for net/http to
// close the connection before the test reads the response.
func (c *heldWrite) letGo(wrote <-chan error) (writeErr, waitErr error) {
	c.releaseWrite()
	writeErr, waitErr = testwait.ReceiveInHelper("heldWrite.letGo", "net/http's request write result", wrote)
	if waitErr != nil || writeErr == nil {
		return writeErr, waitErr
	}
	_, waitErr = testwait.ReceiveInHelper("heldWrite.letGo", fmt.Sprintf("the connection to close after %v", writeErr), c.closed)
	return writeErr, waitErr
}

func (c *heldWrite) releaseWrite() {
	c.releaseOnce.Do(func() { close(c.release) })
}
