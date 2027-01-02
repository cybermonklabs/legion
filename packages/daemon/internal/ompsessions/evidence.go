package ompsessions

import (
	"context"
	"crypto/tls"
	"net"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type evidenceSocket struct {
	transport net.Conn
	ctx       context.Context
	stop      func() bool
}

func configureEvidenceTransport(config *pgx.ConnConfig) *evidenceSocket {
	s := new(evidenceSocket)
	config.AfterNetConnect = func(_ context.Context, _ *pgconn.Config, transport net.Conn) (net.Conn, error) {
		s.observe(transport)
		return transport, nil
	}
	onError := config.OnPgError
	config.OnPgError = func(conn *pgconn.PgConn, err *pgconn.PgError) bool {
		keep := onError == nil || onError(conn, err)
		if !keep {
			closeEvidenceTransport(s.transport)
		}
		return keep
	}
	return s
}

func (s *evidenceSocket) begin(ctx context.Context) {
	s.ctx = ctx
	s.observe(s.transport)
}

func (s *evidenceSocket) end() {
	if s.stop != nil {
		s.stop()
		s.stop = nil
	}
	s.ctx = nil
}

func (s *evidenceSocket) observe(transport net.Conn) {
	if s.stop != nil {
		s.stop()
		s.stop = nil
	}
	s.transport = transport
	if s.ctx != nil && transport != nil {
		s.stop = context.AfterFunc(s.ctx, func() { closeEvidenceTransport(transport) })
	}
}

func closeEvidenceTransport(transport net.Conn) {
	if tlsTransport, ok := transport.(*tls.Conn); ok {
		transport = tlsTransport.NetConn()
	}
	if transport != nil {
		_ = transport.Close()
	}
}
