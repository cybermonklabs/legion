package main

import (
	"net"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
)

type cleartextServer struct {
	addr      string
	passwords atomic.Int32
	logins    atomic.Int32
}

func newCleartextServer(t *testing.T) *cleartextServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	server := &cleartextServer{addr: listener.Addr().String()}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go server.serve(conn)
		}
	}()
	return server
}

func (s *cleartextServer) serve(conn net.Conn) {
	defer conn.Close()
	backend := pgproto3.NewBackend(conn, conn)
	startup, err := backend.ReceiveStartupMessage()
	if err != nil {
		return
	}
	if _, ok := startup.(*pgproto3.StartupMessage); !ok {
		return
	}
	s.logins.Add(1)
	backend.Send(&pgproto3.AuthenticationCleartextPassword{})
	if backend.Flush() != nil || backend.SetAuthType(pgproto3.AuthTypeCleartextPassword) != nil {
		return
	}
	msg, err := backend.Receive()
	if err != nil {
		return
	}
	if _, ok := msg.(*pgproto3.PasswordMessage); ok {
		s.passwords.Add(1)
	}
	backend.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: "28P01", Message: "password authentication failed"})
	_ = backend.Flush()
}

func TestStorePrecheckSendsNoPasswordToAServerItsFileDoesNotTrust(t *testing.T) {
	t.Parallel()
	file := func(host string, query url.Values) string {
		query.Set("sslmode", "disable")
		u := url.URL{Scheme: "postgres", User: url.UserPassword("fixture-login", "fixture-secret"), Host: host, Path: "/fixture-db", RawQuery: query.Encode()}
		return u.String()
	}
	modes := []struct {
		name string
		run  func(t *testing.T, server *cleartextServer, query url.Values) precheckRun
	}{
		{"direct", func(t *testing.T, server *cleartextServer, query url.Values) precheckRun {
			return storePrecheck(t, precheckTestSettings(""), "--postgres-dsn-file", dsnFile(t, file(server.addr, query)), "--project", "PROOF")
		}},
		{"through the local proxy", func(t *testing.T, server *cleartextServer, query url.Values) precheckRun {
			return storePrecheck(t, precheckTestSettings(server.addr), "--postgres-dsn-file", dsnFile(t, file("fixture-host.example", query)), "--project", "PROOF", "--through-local-proxy")
		}},
	}
	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			control := newCleartextServer(t)
			wantFailure(t, mode.run(t, control, url.Values{}), "permission")
			if control.passwords.Load() != 1 {
				t.Fatalf("control: a file that restricts nothing sent the password %d times to a server that asks for it in clear text; want once", control.passwords.Load())
			}
			for _, restriction := range []url.Values{{"require_auth": {"scram-sha-256"}}, {"channel_binding": {"require"}}} {
				server := newCleartextServer(t)
				run := mode.run(t, server, restriction)
				if server.logins.Load() == 0 {
					t.Fatalf("%v: the command never reached the server, so the test shows nothing", restriction)
				}
				if got := server.passwords.Load(); got != 0 {
					t.Fatalf("%v: the command sent the password %d times to a server that asks for it in clear text", restriction, got)
				}
				if got := precheckCode(t, run); got != "connect" && got != "permission" {
					t.Fatalf("%v: error %q; want connect or permission", restriction, got)
				}
				if run.code != 3 {
					t.Fatalf("%v: exit %d; want 3", restriction, run.code)
				}
			}
		})
	}
}
