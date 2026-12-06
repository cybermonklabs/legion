package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// heldIssuesFaultConns leaves middleware and every unrelated statement untouched.
// Like lossyConns it wraps the real PostgreSQL connection, but never buffers a
// commit: it drops the selected SELECT at Execute, or just after its first row.
// It dials without TLS so the wrapper sees PostgreSQL protocol frames.
type heldIssuesFaultConns struct {
	armed     atomic.Bool
	afterRow  bool
	executed  atomic.Int32
	described atomic.Int32
	rows      atomic.Int32
	dropped   atomic.Int32
}

func (f *heldIssuesFaultConns) store(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.TLSConfig = nil
		config.ConnConfig.Fallbacks = nil
		config.ConnConfig.DialFunc = f.dial
	})
}

func (f *heldIssuesFaultConns) dial(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &heldIssuesFaultConn{Conn: conn, fault: f}, nil
}

type heldIssuesFaultConn struct {
	net.Conn
	fault     *heldIssuesFaultConns
	target    atomic.Bool
	executing atomic.Bool
	// These buffers and cut are owned by Read, as in lossyConn.
	in, out []byte
	cut     bool
}

func (c *heldIssuesFaultConn) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("/* held-issues */")) && c.fault.armed.CompareAndSwap(true, false) {
		c.target.Store(true)
	}
	if c.target.Load() && !c.executing.Load() {
		for frames := p; len(frames) >= 5; {
			size := 1 + int(binary.BigEndian.Uint32(frames[1:5]))
			if size < 5 || size > len(frames) {
				break
			}
			if frames[0] == 'E' || frames[0] == 'Q' {
				c.executing.Store(true)
				c.fault.executed.Add(1)
				if !c.fault.afterRow {
					c.fault.dropped.Add(1)
					_ = c.Conn.Close()
					return 0, io.ErrUnexpectedEOF
				}
				break
			}
			frames = frames[size:]
		}
	}
	return c.Conn.Write(p)
}

func (c *heldIssuesFaultConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if !c.target.Load() && len(c.out) == 0 {
		return c.Conn.Read(p)
	}
	for len(c.out) == 0 {
		if c.cut {
			return 0, io.ErrUnexpectedEOF
		}
		var buffer [32 << 10]byte
		n, err := c.Conn.Read(buffer[:])
		c.in = append(c.in, buffer[:n]...)
		for len(c.in) >= 5 {
			size := 1 + int(binary.BigEndian.Uint32(c.in[1:5]))
			if size < 5 {
				return 0, io.ErrUnexpectedEOF
			}
			if size > len(c.in) {
				break
			}
			message := c.in[:size]
			c.out = append(c.out, message...)
			c.in = c.in[size:]
			if message[0] == 'T' {
				c.fault.described.Add(1)
			}
			if message[0] == 'D' && c.executing.Load() {
				c.fault.rows.Add(1)
				c.fault.dropped.Add(1)
				c.cut = true
				c.in = nil
				_ = c.Conn.Close()
				break // No second row, CommandComplete or ReadyForQuery passes.
			}
		}
		if err != nil && len(c.out) == 0 {
			return 0, err
		}
	}
	n := copy(p, c.out)
	c.out = c.out[n:]
	return n, nil
}

func (f *heldIssuesFaultConns) requireReached(t *testing.T) {
	t.Helper()
	if f.armed.Load() || f.executed.Load() != 1 || f.dropped.Load() != 1 {
		t.Fatalf("held statement fault not reached: armed=%v executed=%d dropped=%d", f.armed.Load(), f.executed.Load(), f.dropped.Load())
	}
	if !f.afterRow && f.rows.Load() != 0 {
		t.Fatalf("before-read fault passed %d rows", f.rows.Load())
	}
	if f.afterRow && (f.described.Load() == 0 || f.rows.Load() != 1) {
		t.Fatalf("fault did not pass RowDescription and one DataRow: descriptions=%d rows=%d", f.described.Load(), f.rows.Load())
	}
}
