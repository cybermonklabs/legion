package sessionproxy

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
)

func startRDSWithLogin(ctx context.Context, cfg Config) (*Proxy, error) {
	if cfg.Admit == nil {
		return nil, errRDSAdmission
	}
	login, err := ompsessions.NewRDSLogin(ctx, cfg.RDS)
	if err != nil {
		return nil, err
	}
	return startRDS(ctx, cfg, login.Connect)
}

var errRDSAdmission = errors.New("sessionproxy: RDS IAM requires a Unix peer admission check")

type rdsSocket struct {
	database ompsessions.Database
	bound    time.Duration
	connect  func(context.Context, map[string]string) (*pgconn.PgConn, error)
	cancels  sync.Map
}

type rdsCancel struct {
	pid uint32
	key string
}

type rdsConn struct {
	net.Conn
	release func()
}

func (c *rdsConn) Close() error {
	c.release()
	return c.Conn.Close()
}

func startRDS(ctx context.Context, cfg Config, connect func(context.Context, map[string]string) (*pgconn.PgConn, error)) (*Proxy, error) {
	listener, err := listenSocket(cfg)
	if err != nil {
		return nil, err
	}
	proofCtx, cancelProof := context.WithTimeout(ctx, cfg.ProofTimeout)
	proof, err := connect(proofCtx, nil)
	if err != nil {
		cancelProof()
		_ = listener.Close()
		return nil, fmt.Errorf("sessionproxy: prove RDS IAM login: %w", err)
	}
	_ = proof.Close(proofCtx)
	cancelProof()
	listener.SetUnlinkOnClose(false)

	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	rds := &rdsSocket{database: cfg.RDS, bound: cfg.ProofTimeout, connect: connect}
	p := &Proxy{
		instance: cfg.RDS.Host, listener: listener, connectRDS: rds.open,
		admit: cfg.Admit, cancel: cancel, drain: cfg.Drain, log: cfg.Log,
		conns: make(map[net.Conn]net.Conn),
	}
	p.logf("sessionproxy: serving RDS IAM for %s on %s", p.instance, cfg.Socket)
	p.inFlight.Add(1)
	go p.accept(runCtx)
	return p, nil
}

func (s *rdsSocket) open(ctx context.Context, client net.Conn) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, s.bound)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := client.SetDeadline(deadline); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = client.SetDeadline(time.Now()) })
	defer stop()

	message, err := readRDSStartup(client)
	if err != nil {
		return nil, err
	}
	switch request := message.(type) {
	case *pgproto3.CancelRequest:
		if upstream, ok := s.cancels.Load(rdsCancel{request.ProcessID, string(request.SecretKey)}); ok {
			return nil, upstream.(*pgconn.PgConn).CancelRequest(ctx)
		}
		return nil, nil
	case *pgproto3.StartupMessage:
		if request.ProtocolVersion != pgproto3.ProtocolVersion30 ||
			request.Parameters["user"] != s.database.User || request.Parameters["database"] != s.database.Name {
			return nil, errors.New("RDS IAM startup must name the configured database and user using PostgreSQL protocol 3.0")
		}
		delete(request.Parameters, "user")
		delete(request.Parameters, "database")
		return s.authenticate(ctx, client, request.Parameters, stop)
	default:
		return nil, errors.New("RDS IAM needs a PostgreSQL startup message on the local socket")
	}
}

func readRDSStartup(client net.Conn) (pgproto3.FrontendMessage, error) {
	var header [4]byte
	if _, err := io.ReadFull(client, header[:]); err != nil {
		return nil, err
	}
	length := binary.BigEndian.Uint32(header[:])
	if length < 8 || length > 10004 {
		return nil, errors.New("invalid PostgreSQL startup message length")
	}
	packet := io.MultiReader(bytes.NewReader(header[:]), io.LimitReader(client, int64(length)-4))
	return pgproto3.NewBackend(packet, client).ReceiveStartupMessage()
}

func (s *rdsSocket) authenticate(ctx context.Context, client net.Conn, params map[string]string, stop func() bool) (net.Conn, error) {
	conn, err := s.connect(ctx, params)
	if err != nil {
		return nil, err
	}
	if err := conn.SyncConn(ctx); err != nil {
		_ = conn.Close(ctx)
		return nil, errors.New("synchronize the authenticated RDS connection")
	}
	state, err := conn.Hijack()
	if err != nil {
		_ = conn.Close(ctx)
		return nil, errors.New("detach the authenticated RDS connection")
	}
	cancelConn, err := pgconn.Construct(state)
	if err != nil {
		_ = state.Conn.Close()
		return nil, errors.New("prepare cancellations for the authenticated RDS connection")
	}
	key := rdsCancel{state.PID, string(state.SecretKey)}
	upstream := &rdsConn{Conn: state.Conn, release: func() { s.cancels.CompareAndDelete(key, cancelConn) }}
	s.cancels.Store(key, cancelConn)
	backend := pgproto3.NewBackend(client, client)
	backend.Send(&pgproto3.AuthenticationOk{})
	for name, value := range state.ParameterStatuses {
		backend.Send(&pgproto3.ParameterStatus{Name: name, Value: value})
	}
	backend.Send(&pgproto3.BackendKeyData{ProcessID: state.PID, SecretKey: state.SecretKey})
	backend.Send(&pgproto3.ReadyForQuery{TxStatus: state.TxStatus})
	if err := backend.Flush(); err != nil {
		_ = upstream.Close()
		return nil, err
	}
	if !stop() {
		_ = upstream.Close()
		return nil, ctx.Err()
	}
	if err := client.SetDeadline(time.Time{}); err != nil {
		_ = upstream.Close()
		return nil, err
	}
	return upstream, nil
}
