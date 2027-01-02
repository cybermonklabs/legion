package loginclient_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/loginclient"
	"github.com/sjawhar/envoy/internal/cipher/loginwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

const toldNative = `{"answer":{"path":"native","place":0,"problem":""}}`

type account string

func (a account) Read() (string, error) { return string(a), nil }

type asking struct {
	*loginclient.Client
	registry *metrics.Registry
	log      *logtest.Buffer
}

func newAsking(address string, client *http.Client) asking {
	a := asking{registry: metrics.New(), log: &logtest.Buffer{}}
	a.Client = loginclient.New(address, account("example-token"), client, a.registry, slog.New(slog.NewTextHandler(a.log, nil)))
	return a
}

func (a asking) tell(ctx context.Context) (sessionpath.Told, error) {
	return a.Tell(ctx, sessionpath.TokenRequest{Session: "example-session"})
}

func (a asking) requireCounted(t *testing.T, outcome string, times string) {
	t.Helper()
	require.Contains(t, string(a.registry.Text("broker_nats_login_requests_total")),
		`broker_nats_login_requests_total{ask="tell",outcome="`+outcome+`"} `+times+"\n")
}

func serve(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server.URL
}

func answers(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func closes(_ http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	panic(http.ErrAbortHandler)
}

func TestTheProgramIsAskedWithTheBrokersToken(t *testing.T) {
	t.Parallel()
	asked := newAsking(serve(t, func(w http.ResponseWriter, r *http.Request) {
		if shown := r.Header.Get("Authorization"); r.Method != http.MethodPost || r.URL.Path != loginwire.TellPath || shown != "Bearer example-token" {
			t.Errorf("the program is asked %s %s with the authorization %q", r.Method, r.URL.Path, shown)
		}
		answers(http.StatusOK, toldNative)(w, r)
	}), nil)
	told, err := asked.tell(t.Context())
	require.NoError(t, err)
	require.Equal(t, sessionpath.Told{Path: sessionpath.Native, Place: new(int64)}, told)
	asked.requireCounted(t, "answered", "1")
}

func TestAnAnswerThatTellsNothingIsAnError(t *testing.T) {
	t.Parallel()
	elsewhere := serve(t, func(http.ResponseWriter, *http.Request) { t.Error("the question went on to another address") })
	for name, row := range map[string]struct {
		answer  http.HandlerFunc
		outcome string
		says    string
	}{
		"another account than the program lets ask": {answers(http.StatusForbidden, `{"code":"ACCOUNT_NOT_LISTED","error":"name it"}`), "refused", "403 ACCOUNT_NOT_LISTED name it"},
		"a program without the route":               {http.NotFound, "refused", "404"},
		"its database is away":                      {answers(http.StatusServiceUnavailable, `{"code":"DATABASE_UNAVAILABLE"}`), "refused", "503 DATABASE_UNAVAILABLE"},
		"a redirect":                                {http.RedirectHandler(elsewhere, http.StatusTemporaryRedirect).ServeHTTP, "refused", "307"},
		"a page":                                    {answers(http.StatusOK, "<html>"), "failed", "decode its answer"},
		"another server's JSON":                     {answers(http.StatusOK, `{"path":"native"}`), "failed", "no member answer"},
		"more than an answer has":                   {answers(http.StatusOK, strings.Repeat(" ", loginwire.MaxBytes)+toldNative), "failed", "decode its answer"},
		"a connection that ends":                    {closes, "failed", "ask the program"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asked := newAsking(serve(t, row.answer), nil)
			told, err := asked.tell(t.Context())
			require.ErrorContains(t, err, row.says)
			require.Zero(t, told)
			asked.requireCounted(t, row.outcome, "1")
		})
	}
}

func TestADialThatIsRefusedIsTriedOnceMore(t *testing.T) {
	t.Parallel()
	address := serve(t, answers(http.StatusOK, toldNative))
	for name, row := range map[string]struct{ refused, dials int64 }{
		"once":  {1, 2},
		"twice": {2, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var dials atomic.Int64
			transport := ciphertoken.NewTransport()
			t.Cleanup(transport.CloseIdleConnections)
			transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				if dials.Add(1) <= row.refused {
					return nil, &net.OpError{Op: "dial", Net: network, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
				}
				return new(net.Dialer).DialContext(ctx, network, address)
			}
			_, err := newAsking(address, &http.Client{Transport: transport}).tell(t.Context())
			if row.refused < row.dials {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, syscall.ECONNREFUSED)
			}
			require.Equal(t, row.dials, dials.Load())
		})
	}
}

func TestAConnectionThatTheProgramJustClosedCostsNoAnswer(t *testing.T) {
	t.Parallel()
	var questions atomic.Int64
	asked := newAsking(serve(t, func(w http.ResponseWriter, r *http.Request) {
		if questions.Add(1) == 2 {
			closes(w, r)
		}
		answers(http.StatusOK, toldNative)(w, r)
	}), nil)
	for range 2 {
		_, err := asked.tell(t.Context())
		require.NoError(t, err)
	}
	require.EqualValues(t, 3, questions.Load(), "the questions that reached the program")
}

func TestAnOutageIsToldOnceAndItsEndOnce(t *testing.T) {
	t.Parallel()
	var away atomic.Bool
	asked := newAsking(serve(t, func(w http.ResponseWriter, r *http.Request) {
		if away.Load() {
			answers(http.StatusServiceUnavailable, "")(w, r)
			return
		}
		answers(http.StatusOK, toldNative)(w, r)
	}), nil)
	lines := func() []string { return strings.Split(strings.TrimSpace(asked.log.String()), "\n") }

	_, err := asked.tell(t.Context())
	require.NoError(t, err)
	gone, leave := context.WithCancel(t.Context())
	leave()
	_, err = asked.tell(gone)
	require.ErrorIs(t, err, context.Canceled)
	asked.requireCounted(t, "left", "1")
	require.Empty(t, asked.log.String(), "a question that whoever asked gave up is no outage")

	away.Store(true)
	for range 3 {
		_, err = asked.tell(t.Context())
		require.Error(t, err)
	}
	require.Len(t, lines(), 1)
	require.Contains(t, lines()[0], "does not say which mail path")

	away.Store(false)
	for range 2 {
		_, err = asked.tell(t.Context())
		require.NoError(t, err)
	}
	require.Len(t, lines(), 2)
	require.Contains(t, lines()[1], "says again which mail path")
}
