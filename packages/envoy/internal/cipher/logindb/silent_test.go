package logindb_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func relayed(t *testing.T, databaseURL string, connected func() (passes func(sent []byte) bool), answered func()) (throughARelay string, endRelay func()) {
	t.Helper()
	return relayedBy(t, databaseURL, "disable", func(_ context.Context, client, server net.Conn) {
		var answers sync.WaitGroup
		answers.Go(func() {
			defer client.Close()
			copyThrough(client, server, func([]byte) bool {
				answered()
				return true
			})
		})
		copyThrough(server, client, connected())
		_ = server.Close()
		answers.Wait()
	})
}

func relayedBy(t *testing.T, databaseURL, sslMode string, relay func(ctx context.Context, client, server net.Conn)) (throughARelay string, endRelay func()) {
	t.Helper()
	address, err := url.Parse(databaseURL)
	require.NoError(t, err)
	database := address.Host
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address.Host = listener.Addr().String()
	query := address.Query()
	query.Set("sslmode", sslMode)
	address.RawQuery = query.Encode()

	ctx, end := context.WithCancel(context.Background())
	var passing sync.WaitGroup
	pass := func(client net.Conn) {
		defer client.Close()
		server, err := (&net.Dialer{}).DialContext(ctx, "tcp", database)
		if err != nil {
			return
		}
		defer server.Close()
		defer context.AfterFunc(ctx, func() {
			_ = client.Close()
			_ = server.Close()
		})()
		relay(ctx, client, server)
	}
	passing.Go(func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			passing.Go(func() { pass(client) })
		}
	})
	endRelay = sync.OnceFunc(func() {
		_ = listener.Close()
		end()
		passing.Wait()
	})
	t.Cleanup(endRelay)
	return address.String(), endRelay
}

func copyThrough(to io.Writer, from io.Reader, passes func([]byte) bool) {
	read := make([]byte, 64<<10)
	for {
		n, err := from.Read(read)
		if err != nil {
			return
		}
		if !passes(read[:n]) {
			continue
		}
		if _, err := to.Write(read[:n]); err != nil {
			return
		}
	}
}

// lostAnswers is the address of a relay to databaseURL that a program reaches over TLS. Once a connection
// has sent statement, the relay passes on nothing more of it in either direction, and no end of it.
func lostAnswers(t *testing.T, databaseURL, statement string) string {
	t.Helper()
	certified := httptest.NewTLSServer(nil)
	t.Cleanup(certified.Close)
	address, _ := relayedBy(t, databaseURL, "require", func(ctx context.Context, plain, server net.Conn) {
		const sslRequest = 8
		if _, err := io.CopyN(io.Discard, plain, sslRequest); err != nil {
			return
		}
		if _, err := plain.Write([]byte("S")); err != nil {
			return
		}
		client := tls.Server(plain, &tls.Config{Certificates: certified.TLS.Certificates})
		var lost atomic.Bool
		var answers sync.WaitGroup
		answers.Go(func() {
			copyThrough(client, server, func([]byte) bool { return !lost.Load() })
			if !lost.Load() {
				_ = client.Close()
			}
		})
		copyThrough(server, client, func(sent []byte) bool {
			if lost.Load() {
				return false
			}
			lost.Store(bytes.Contains(sent, []byte(statement)))
			return true
		})
		if lost.Load() {
			<-ctx.Done()
		}
		_ = server.Close()
		answers.Wait()
	})
	return address
}

func silentFrom(t *testing.T, databaseURL, statement string) (throughARelay string, silent <-chan struct{}, endRelay func()) {
	t.Helper()
	quieted := make(chan struct{})
	var once sync.Once
	throughARelay, endRelay = relayed(t, databaseURL, func() func([]byte) bool {
		quiet := false
		return func(sent []byte) bool {
			if bytes.Contains(sent, []byte(statement)) {
				once.Do(func() {
					quiet = true
					close(quieted)
				})
			}
			return !quiet
		}
	}, func() {})
	return throughARelay, quieted, endRelay
}

func TestARollbackThatGetsNoAnswerEndsAndItsConnectionIsClosed(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]func(context.Context, *logindb.Database) (refusal string, err error){
		"a-path": func(ctx context.Context, login *logindb.Database) (string, error) {
			paths := sessionpath.Store{Pool: login.Pool, Schema: login.Schema}
			_, refused, err := paths.Change(ctx, sessionpath.Rules{Offer: sessionpath.Offered}, sessionpath.ChangeRequest{
				Session: "ses_example", From: sessionpath.FromAny, To: string(sessionpath.Native), By: "example-operator", Operator: true,
			})
			if refused == nil {
				return "", err
			}
			return refused.Code, err
		},
		"a-hold": func(ctx context.Context, login *logindb.Database) (string, error) {
			_, err := natshold.Store{Pool: login.Pool, Schema: login.Schema}.Move(ctx, 1, natshold.Row{}, nil)
			if errors.Is(err, natshold.ErrNoRow) {
				return "no_row", nil
			}
			return "", err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const serverEndsNothing = "&idle_in_transaction_session_timeout=1h"
			address, silent, endRelay := silentFrom(t, storetest.URL(t)+serverEndsNothing, "rollback")
			defer endRelay()
			login := open(t, address)
			ended := make(chan error, 1)
			ask := func(ctx context.Context) error {
				refusal, err := refused(ctx, login)
				if err == nil && refusal == "" {
					err = errors.New("the request was not refused, so nothing was rolled back")
				}
				return err
			}
			go func() { ended <- ask(t.Context()) }()
			testwait.Receive(t, "the rollback to get no answer", silent)
			require.NoError(t, testwait.Receive(t, "the request to end though its rollback gets no answer", ended))
			require.NoError(t, ask(testwait.Context(t)), "the pool gave the silent connection to the next request")
		})
	}
}
