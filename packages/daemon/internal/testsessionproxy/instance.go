package testsessionproxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

type Startup struct {
	Token, Application, User, Database string
	// Answered is whether the instance answered a query on this connection with SELECT 1's
	// row, CommandComplete and an idle ReadyForQuery.
	Answered bool
}

// The token association comes from the Admin API's actual certificate request,
// not from a token supplied by a test dialer.
type Instance struct {
	Hold      <-chan struct{}
	Entered   chan struct{}
	FailNext  atomic.Bool
	DialCount atomic.Int64
	Maximum   atomic.Int64

	t          testing.TB
	admin      *AdminAPI
	listener   net.Listener
	tls        *tls.Config
	user       string
	database   string
	mu         sync.Mutex
	conns      map[net.Conn]struct{}
	startups   []Startup
	terminated int
	script     []string
	workers    sync.WaitGroup
	open       atomic.Int64
}

func NewInstance(t testing.TB, admin *AdminAPI, listener net.Listener, user, database string) *Instance {
	t.Helper()
	t.Cleanup(func() { _ = listener.Close() })
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: "example-project:example-instance"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, admin.ca, key.Public(), admin.caKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(admin.ca)
	f := &Instance{t: t, admin: admin, listener: listener, user: user, database: database,
		conns: make(map[net.Conn]struct{}), Entered: make(chan struct{}, 128),
		tls: &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots,
			Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
	}
	f.workers.Add(1)
	go func() {
		defer f.workers.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conns[conn] = struct{}{}
			f.mu.Unlock()
			f.workers.Add(1)
			go func() {
				defer f.workers.Done()
				defer conn.Close()
				defer func() { f.mu.Lock(); delete(f.conns, conn); f.mu.Unlock() }()
				f.serve(conn)
			}()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		f.mu.Lock()
		for conn := range f.conns {
			_ = conn.Close()
		}
		f.mu.Unlock()
		f.workers.Wait()
	})
	return f
}

type countedConn struct {
	net.Conn
	once sync.Once
	open *atomic.Int64
}

func (c *countedConn) Close() error {
	c.once.Do(func() { c.open.Add(-1) })
	return c.Conn.Close()
}

func (f *Instance) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	if network != "tcp" || address != net.JoinHostPort(f.admin.PrivateIP, "3307") {
		f.t.Errorf("connector dial = %s %s, want the fake private IP on port 3307", network, address)
	}
	f.DialCount.Add(1)
	if f.FailNext.Swap(false) {
		return nil, errors.New("refused dial with secret remote text")
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", f.listener.Addr().String())
	if err != nil {
		return nil, err
	}
	n := f.open.Add(1)
	for old := f.Maximum.Load(); n > old && !f.Maximum.CompareAndSwap(old, n); old = f.Maximum.Load() {
	}
	return &countedConn{Conn: conn, open: &f.open}, nil
}

func (f *Instance) serve(raw net.Conn) {
	conn := tls.Server(raw, f.tls)
	if err := conn.Handshake(); err != nil {
		return
	}
	backend := pgproto3.NewBackend(conn, conn)
	message, err := backend.ReceiveStartupMessage()
	if err != nil {
		// The connector's preserved proof dial closes after TLS without startup.
		return
	}
	startup, ok := message.(*pgproto3.StartupMessage)
	if !ok {
		f.t.Errorf("startup = %T", message)
		return
	}
	if startup.Parameters["user"] != f.user || startup.Parameters["database"] != f.database {
		// Complete the handshake so a wrong mapping fails without exhausting
		// the production round's retry budget.
		f.t.Errorf("startup principal = %q/%q, want %q/%q", startup.Parameters["user"], startup.Parameters["database"], f.user, f.database)
	}
	token := f.admin.certificateToken(conn.ConnectionState().PeerCertificates[0])
	if token == "" {
		f.t.Error("startup certificate was not issued by the fake Admin API")
	}
	application := startup.Parameters["application_name"]
	f.mu.Lock()
	index := len(f.startups)
	f.startups = append(f.startups, Startup{Token: token, Application: application, User: startup.Parameters["user"], Database: startup.Parameters["database"]})
	mode := "ok"
	if application == "" && len(f.script) > 0 {
		mode, f.script = f.script[0], f.script[1:]
	}
	f.mu.Unlock()
	if application == "" {
		select {
		case f.Entered <- struct{}{}:
		default:
		}
	}
	switch mode {
	case "tls-only":
		return
	case "silent":
		_, _ = io.Copy(io.Discard, conn)
		return
	case "hold":
		select {
		case <-f.Hold:
		case <-time.After(time.Minute):
			f.t.Error("test never released held startup")
			return
		}
	case "error":
		backend.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: "28000", Message: "secret-login-token"})
		_ = backend.Flush()
		return
	case "error-malformed-code":
		backend.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: "08p01", Message: "secret-login-token"})
		_ = backend.Flush()
		return
	case "error-mid-message":
		backend.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: "08P01", Message: "secret-login-token: server login has been failing"})
		_ = backend.Flush()
		return
	case "missing-auth":
		backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		_ = backend.Flush()
		return
	case "reversed":
		backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		backend.Send(&pgproto3.AuthenticationOk{})
		_ = backend.Flush()
		return
	case "missing-ready":
		backend.Send(&pgproto3.AuthenticationOk{})
		_ = backend.Flush()
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	backend.Send(&pgproto3.AuthenticationOk{})
	backend.Send(&pgproto3.ParameterStatus{Name: "server_version", Value: "16.0"})
	backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	if backend.Flush() != nil {
		return
	}
	for {
		message, err := backend.Receive()
		if err != nil {
			return
		}
		switch message.(type) {
		case *pgproto3.Terminate:
			f.mu.Lock()
			f.terminated++
			f.mu.Unlock()
			return
		case *pgproto3.Query:
			if !f.answer(conn, backend, mode, index) {
				return
			}
		default:
			f.t.Errorf("client sent unexpected %T", message)
			return
		}
	}
}

// answer answers a query as mode says and reports whether the connection stays open. A mode
// named query-* answers with an ErrorResponse, nothing, no row or a ReadyForQuery that is not
// idle; any other answers SELECT 1's row, CommandComplete and an idle ReadyForQuery, and
// records that the connection's query was answered.
func (f *Instance) answer(conn net.Conn, backend *pgproto3.Backend, mode string, startup int) bool {
	switch mode {
	case "query-failing":
		backend.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: "08P01", Message: "server login has been failing, cached error: secret-login-token"})
		_ = backend.Flush()
		return false
	case "query-silent":
		_, _ = io.Copy(io.Discard, conn)
		return false
	case "query-no-row":
		backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 0")})
		backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		return backend.Flush() == nil
	}
	status := byte('I')
	if mode == "query-busy" {
		status = 'T'
	} else {
		f.mu.Lock()
		f.startups[startup].Answered = true
		f.mu.Unlock()
	}
	backend.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("?column?"), DataTypeOID: 23, DataTypeSize: 4, TypeModifier: -1}}})
	backend.Send(&pgproto3.DataRow{Values: [][]byte{[]byte("1")}})
	backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
	backend.Send(&pgproto3.ReadyForQuery{TxStatus: status})
	return backend.Flush() == nil
}

func (f *Instance) SetScript(script ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.script = script
}

func (f *Instance) Snapshot() ([]Startup, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.startups), f.terminated
}
