package main

// relay_socket_conn.go is an edge replica's NATS connections, the only ones the edge opens: one for
// each pair of an agent token and a session that holds a relay socket on this replica
// (edgeSessionConns). The NATS auth service admits each with the edge's platform token and the
// pair's agent token (natscred.EdgeSession), asks Dispatch about that token, names it
// edge-session/<machine>/<session>, and grants it the session's delivery subject spelled with the
// token's id and the publish of that session's own receipts (natsgrant.EdgeSession), so it can
// carry no message of a project the token does not see but the frames the shared listener sends
// that session, which its hold keeps to the token's projects. The user it answers lives at most
// 30 s (natscallout's edgeSessionLife): the server ends the connection at its expiry and nats.go
// connects again with the same credential, which the auth service decides again, so a revoked
// token, or a Dispatch that does not answer, ends the connection's reach within that life.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/natscred"
)

// edgePair is a pair of an agent token, named by Dispatch's id for it (agenttoken.Caller.TokenID),
// and a session: what a socket's place and its NATS connection are kept under.
type edgePair struct {
	token, session string
}

// edgeSessionConnWait bounds the first connect of a pair's connection, each server's dial and the
// auth service's decision: the auth service decides within its own budget, which asks Dispatch.
const edgeSessionConnWait = 5 * time.Second

// edgeSessionConnReconnectWait is how long a pair's connection waits between two connects to one
// server: at the end of its user's life it connects again at once, since it held that server
// longer than this, and while the auth service refuses it, it asks again this often.
const edgeSessionConnReconnectWait = time.Second

// edgeSessionConns is the pair connections an edge replica holds: one for each pair with a socket
// open, shared by that pair's sockets and closed with its last.
type edgeSessionConns struct {
	urls     []string
	platform natscred.TokenReader
	machine  string
	logger   *logging.Logger

	mu     sync.Mutex
	held   map[edgePair]*edgeSessionConn
	closed bool
}

// edgeSessionConn is one pair's connection: ready is closed once its first connect has ended, nc
// set where it connected and err where it did not, each written under the conns' lock before ready
// closes, and sockets counts the sockets holding it or waiting for it.
type edgeSessionConn struct {
	pair    edgePair
	ready   chan struct{}
	nc      *nats.Conn
	err     error
	sockets int
}

// newEdgeSessionConns opens each pair's connection to urls, the hub, presenting the platform token
// platform reads at each connect, as the edge of machine.
func newEdgeSessionConns(urls []string, platform natscred.TokenReader, machine string, logger *logging.Logger) *edgeSessionConns {
	return &edgeSessionConns{urls: urls, platform: platform, machine: machine, logger: logger, held: map[edgePair]*edgeSessionConn{}}
}

// errEdgeConnsClosed is a socket's ask for its pair's connection once the replica is stopping.
var errEdgeConnsClosed = errors.New("the edge is stopping and opens no session connection")

// acquire is pair's connection for one more socket: the one a socket of the pair holds already, or
// a new one, opened with token, the pair's agent token, by a connect of its own (open). Every
// socket that asks, the first among them, waits for that connect until ctx ends, and a socket
// whose ctx ends first gives its place back (release) and is answered ctx's end: a socket's open
// waits no longer than its upgrade's answer may (edgeAdmitted.answerBy), whatever the connect's own
// bound across the hub's servers (edgeSessionConnWait for each). A connection that did not open is
// answered as an error and forgotten, so the next socket of the pair opens it anew; one every
// asking socket gave up on stays held while its connect runs, so the pair's next socket joins that
// connect rather than dialling a second, and is closed once it opens if no socket holds it then.
func (c *edgeSessionConns) acquire(ctx context.Context, pair edgePair, token string) (*edgeSessionConn, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errEdgeConnsClosed
	}
	held := c.held[pair]
	if held == nil {
		held = &edgeSessionConn{pair: pair, ready: make(chan struct{})}
		c.held[pair] = held
		go c.open(held, token)
	}
	held.sockets++
	c.mu.Unlock()
	select {
	case <-held.ready:
	case <-ctx.Done():
		c.release(held)
		return nil, fmt.Errorf("the session connection did not open before the upgrade's answer was due: %w", ctx.Err())
	}
	if held.err != nil {
		return nil, held.err
	}
	return held, nil
}

// open makes held's first connect, with token, and records its outcome. A connection that did not
// open is forgotten; one that opened after every socket that asked for it gave up is forgotten and
// closed, since no socket will release it.
func (c *edgeSessionConns) open(held *edgeSessionConn, token string) {
	nc, err := c.dial(held.pair, token)
	c.mu.Lock()
	held.nc, held.err = nc, err
	abandoned := err == nil && held.sockets == 0
	if (err != nil || abandoned) && c.held[held.pair] == held {
		delete(c.held, held.pair)
	}
	c.mu.Unlock()
	close(held.ready)
	if abandoned {
		nc.Close()
	}
}

// release gives back held for one socket, and closes it with the pair's last. A connection still
// opening when its last socket gives it back stays held, so the pair's next socket joins its
// connect, and is forgotten and closed once it opens with no socket holding it (open).
func (c *edgeSessionConns) release(held *edgeSessionConn) {
	c.mu.Lock()
	held.sockets--
	last := held.sockets == 0
	opening := held.nc == nil && held.err == nil
	if last && !opening && c.held[held.pair] == held {
		delete(c.held, held.pair)
	}
	nc := held.nc
	c.mu.Unlock()
	if last && nc != nil {
		nc.Close()
	}
}

// closeAll closes every pair's connection and opens none after, at the replica's stop.
func (c *edgeSessionConns) closeAll() {
	c.mu.Lock()
	c.closed = true
	held := c.held
	c.held = map[edgePair]*edgeSessionConn{}
	c.mu.Unlock()
	for _, conn := range held {
		<-conn.ready
		if conn.nc != nil {
			conn.nc.Close()
		}
	}
}

// dial opens pair's connection with the edge-session credential of the pair's session and token
// (natscred.EdgeSession), retried forever across the user's expiries and the auth service's
// refusals (natscred.EdgeSession sets IgnoreAuthErrorAbort), with the reconnect buffer nats.go
// keeps by default, so a receipt published while it connects again goes out once it is back. A
// server's asynchronous error, a permission violation among them, is logged, but the end of the
// user's life, which comes every 30 s at most, is not.
func (c *edgeSessionConns) dial(pair edgePair, token string) (*nats.Conn, error) {
	return nats.Connect(strings.Join(c.urls, ","),
		natscred.EdgeSession(pair.session, token, c.platform),
		nats.Name("envoy-listener edge "+c.machine+" session "+pair.session),
		nats.Timeout(edgeSessionConnWait),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(edgeSessionConnReconnectWait),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			if errors.Is(err, nats.ErrAuthExpired) {
				return
			}
			c.logger.Warn("edge: a session connection's server reported an error",
				slog.String("session_id", pair.session), slog.String("token_id", pair.token), slog.String("error", err.Error()))
		}),
	)
}
