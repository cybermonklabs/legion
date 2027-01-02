package sessionproxy

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
)

func TestRDSSessionProxyAdmitsOnlyItsPeerAndRelaysSQL(t *testing.T) {
	requirePeerReads(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dir := testtmp.Dir(t, ompsessions.SocketName)
	endpoint := ompsessions.Endpoint{SocketDir: dir, Database: "legion_sessions", User: "legion_writer"}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	cancelled := make(chan bool, 1)
	go serveRDSProxyFixture(listener, cancelled)
	var opens atomic.Int32
	connect := func(ctx context.Context, _ map[string]string) (*pgconn.PgConn, error) {
		opens.Add(1)
		return pgconn.Connect(ctx, "postgres://legion_writer@"+listener.Addr().String()+"/legion_sessions?sslmode=disable")
	}
	proxy, err := startRDS(ctx, Config{
		Socket: endpoint.Socket(), ProofTimeout: time.Second,
		RDS: ompsessions.Database{Host: "sessions.abc123.us-west-2.rds.amazonaws.com", Name: endpoint.Database, User: endpoint.User},
		Admit: func(peer Peer) error {
			if peer.PID != os.Getpid() {
				return errors.New("another process")
			}
			return nil
		},
	}, connect)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	conn, err := pgconn.Connect(ctx, endpoint.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if version := conn.ParameterStatus("server_version"); version != "17.7" {
		t.Fatalf("server version = %q, want the upstream's version", version)
	}
	results, err := conn.Exec(ctx, "select 1").ReadAll()
	if err != nil || len(results) != 1 || results[0].CommandTag.String() != "SELECT 1" {
		t.Fatalf("query result = %v, error = %v", results, err)
	}
	if rows := results[0].Rows; len(rows) != 1 || len(rows[0]) != 1 || string(rows[0][0]) != "1" {
		t.Fatalf("query read %q, want the upstream row with 1", rows)
	}
	wrongCancel, err := (&net.Dialer{}).DialContext(ctx, "unix", endpoint.Socket())
	if err != nil {
		t.Fatal(err)
	}
	defer wrongCancel.Close()
	deadline, _ := ctx.Deadline()
	if err := wrongCancel.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	cancelPacket, err := (&pgproto3.CancelRequest{ProcessID: 12, SecretKey: []byte{0, 0, 1, 8}}).Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrongCancel.Write(cancelPacket); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, wrongCancel); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cancelled:
		t.Fatal("a cancellation with the wrong key reached the upstream server")
	default:
	}
	if err := conn.CancelRequest(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case valid := <-cancelled:
		if !valid {
			t.Fatal("the upstream cancel did not use the connection's backend key")
		}
	case <-ctx.Done():
		t.Fatal("the upstream did not receive the cancel request")
	}
	wrong := endpoint
	wrong.User = "another_writer"
	if other, err := pgconn.Connect(ctx, wrong.ClientURL()); err == nil {
		_ = other.Close(ctx)
		t.Fatal("the proxy admitted a startup naming another database user")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(ctx, executable, "-test.run=^TestRDSProxyPeerHelper$", "-test.v")
	child.Env = append(os.Environ(), rdsProxyPeerDSN+"="+endpoint.ClientURL(), "TEST_TOTAL_SHARDS=")
	if out, err := child.CombinedOutput(); err != nil || !strings.Contains(string(out), "observed the peer refusal") {
		t.Fatalf("the child did not observe a refusal: %v\n%s", err, out)
	}
	if got := opens.Load(); got != 2 {
		t.Fatalf("%d upstream logins, want two for the boot proof and admitted connection", got)
	}
}

func TestRDSSessionProxyRequiresPeerAdmission(t *testing.T) {
	_, err := Start(t.Context(), Config{
		Socket: filepath.Join(t.TempDir(), ompsessions.SocketName), ProofTimeout: time.Second,
		RDS: ompsessions.Database{Host: "sessions.abc123.us-west-2.rds.amazonaws.com", Port: 5432, Region: "us-west-2", Name: "legion_sessions", User: "legion_writer", CAFile: "/run/rds/bundle.pem"},
	})
	if !errors.Is(err, errRDSAdmission) {
		t.Fatalf("Start without a peer check = %v, want an admission error", err)
	}
}

func TestRDSSessionProxyStartReadsTheConfiguredCA(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, ompsessions.SocketName)
	_, err := Start(t.Context(), Config{
		Socket: socket, ProofTimeout: time.Second, Admit: func(Peer) error { return nil },
		RDS: ompsessions.Database{
			Host: "sessions.abc123.us-west-2.rds.amazonaws.com", Port: 5432, Region: "us-west-2",
			Name: "legion_sessions", User: "legion_writer", CAFile: filepath.Join(dir, "missing-ca.pem"),
		},
	})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Start with a missing CA file = %v, want a file error", err)
	}
	if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("session socket after failed startup = %v, want no socket", err)
	}
}

const rdsProxyPeerDSN = "LEGION_TEST_RDS_PROXY_PEER_DSN"

func TestRDSProxyPeerHelper(t *testing.T) {
	dsn := os.Getenv(rdsProxyPeerDSN)
	if dsn == "" {
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if conn, err := pgconn.Connect(ctx, dsn); err == nil {
		_ = conn.Close(ctx)
		t.Fatal("the proxy served a different process")
	} else if ctx.Err() != nil {
		t.Fatal("the proxy did not refuse this process before the deadline")
	}
	t.Log("observed the peer refusal")
}

func serveRDSProxyFixture(listener net.Listener, cancelled chan<- bool) {
	for {
		socket, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer socket.Close()
			_ = socket.SetDeadline(time.Now().Add(10 * time.Second))
			backend := pgproto3.NewBackend(socket, socket)
			message, err := backend.ReceiveStartupMessage()
			if err != nil {
				return
			}
			key := []byte{0, 0, 1, 7}
			if cancel, ok := message.(*pgproto3.CancelRequest); ok {
				cancelled <- cancel.ProcessID == 12 && string(cancel.SecretKey) == string(key)
				return
			}
			backend.Send(&pgproto3.AuthenticationOk{})
			backend.Send(&pgproto3.ParameterStatus{Name: "server_version", Value: "17.7"})
			backend.Send(&pgproto3.BackendKeyData{ProcessID: 12, SecretKey: key})
			backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			if backend.Flush() != nil {
				return
			}
			message, err = backend.Receive()
			if query, ok := message.(*pgproto3.Query); err != nil || !ok || query.String != "select 1" {
				return
			}
			backend.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{
				{Name: []byte("value"), DataTypeOID: 23, DataTypeSize: 4, TypeModifier: -1},
			}})
			backend.Send(&pgproto3.DataRow{Values: [][]byte{[]byte("1")}})
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
			backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			if backend.Flush() == nil {
				_, _ = backend.Receive()
			}
		}()
	}
}
