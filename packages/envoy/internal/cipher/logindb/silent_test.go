package logindb_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// silentFrom answers a way to the database on which the first connection that sends statement gets no
// answer from then on, and stays open. Each other connection is passed on.
func silentFrom(t *testing.T, databaseURL, statement string) (string, <-chan struct{}) {
	t.Helper()
	address, err := url.Parse(databaseURL)
	require.NoError(t, err)
	database := address.Host
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address.Host = listener.Addr().String()
	query := address.Query()
	query.Set("sslmode", "disable")
	address.RawQuery = query.Encode()

	silent := make(chan struct{})
	var once sync.Once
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
		passing.Go(func() {
			_, _ = io.Copy(client, server)
			_ = client.Close()
		})
		quiet := false
		sent := make([]byte, 64<<10)
		for {
			n, err := client.Read(sent)
			if err != nil {
				return
			}
			if bytes.Contains(sent[:n], []byte(statement)) {
				once.Do(func() {
					quiet = true
					close(silent)
				})
			}
			if quiet {
				continue
			}
			if _, err := server.Write(sent[:n]); err != nil {
				return
			}
		}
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
	t.Cleanup(func() {
		_ = listener.Close()
		end()
		passing.Wait()
	})
	return address.String(), silent
}

func TestARollbackThatGetsNoAnswerEndsAndItsConnectionIsClosed(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]func(context.Context, *logindb.Database) (refusal string, err error){
		"a-path": func(ctx context.Context, login *logindb.Database) (string, error) {
			paths := sessionpath.Store{Pool: login.Pool, Schema: login.Schema}
			_, refused, err := paths.Change(ctx, sessionpath.Rules{Offer: sessionpath.Offered}, sessionpath.ChangeRequest{
				Session: "ses_example", Transfer: strings.Repeat("ab", 16), From: sessionpath.FromAny, To: string(sessionpath.Native), Place: 1, By: "example-operator", Operator: true,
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
			address, silent := silentFrom(t, storetest.URL(t, "pool_max_conns=1"), "rollback")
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
