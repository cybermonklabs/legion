package secrets_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/metrics"
)

var errNoEnds = errors.New("the ends cannot be read")

func endedAfter(judgements int, answer error) func(context.Context) error {
	var mu sync.Mutex
	return func(context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if judgements--; judgements < 0 {
			return answer
		}
		return nil
	}
}

type gitHubCalls struct {
	mu      sync.Mutex
	calls   []string
	answers map[string][]http.HandlerFunc
}

func (g *gitHubCalls) taken() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls)
}

func (g *gitHubCalls) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	call := r.Method + " " + r.URL.Path
	g.mu.Lock()
	g.calls = append(g.calls, call)
	var answer http.HandlerFunc
	if queued := g.answers[call]; len(queued) > 0 {
		answer, g.answers[call] = queued[0], queued[1:]
	}
	g.mu.Unlock()
	switch {
	case answer != nil:
		answer(w, r)
	case call == "GET /app/installations":
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"id": 1, "account": map[string]string{"login": "acme"}, "permissions": listedHolding},
			{"id": 2, "account": map[string]string{"login": "ada"}, "permissions": listedHolding},
		})
	case strings.HasSuffix(call, "/access_tokens"):
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(readToken("token-"+strings.Split(r.URL.Path, "/")[3], "2026-10-23T14:00:00Z"))
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		_, _ = io.WriteString(w, `{}`)
	}
}

func appSourceOf(t *testing.T) secrets.AppSource {
	t.Helper()
	key, err := testAppKey()
	require.NoError(t, err)
	return secrets.AppSource{Name: "WIDGETS_APP", Type: "github-app", Value: githubAppValue(t, "123456", key), AppID: "123456"}
}

const (
	listCall       = "GET /app/installations"
	acmeTokenCall  = "POST /app/installations/1/access_tokens"
	adaTokenCall   = "POST /app/installations/2/access_tokens"
	revokeCall     = "DELETE /installation/token"
	redeliveryPath = "/app/hook/deliveries/9/attempts"
)

func TestNothingNewStartsAfterAnEnd(t *testing.T) {
	key, err := testAppKey()
	require.NoError(t, err)
	appValue := githubAppValue(t, "123456", key)

	t.Run("a_mint_of_each_type", func(t *testing.T) {
		var mu sync.Mutex
		sent := 0
		stand := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			sent++
			mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(stand.Close)
		cluster := newKubernetesStand(t, azureClusterIssuer)
		file, _ := azureProjectedTokenFile(t)
		federation := newFederationRig(t)
		taken := func() int {
			mu.Lock()
			defer mu.Unlock()
			return sent + len(cluster.Recorded()) + len(federation.anthropic.requests())
		}
		retry := secrets.NewRetry(metrics.New())
		for _, row := range []struct {
			name    string
			mint    func(context.Context, secrets.MintRequest) (secrets.Minted, error)
			request secrets.MintRequest
		}{
			{"github-app", secrets.GitHubApp{Base: stand.URL, Retry: retry}.Mint, mintFor(appValue, "acme")},
			{"google-login", secrets.GoogleLogin{TokenURL: stand.URL, Retry: retry}.Mint,
				secrets.MintRequest{Value: `{"type":"authorized_user","client_id":"client-id","cli` + `ent_secret":"client-secret","ref` + `resh_token":"refresh-token"}`}},
			{"google-service-account", (&secrets.GoogleServiceAccount{BaseURL: stand.URL, Source: brokerSource(), Accounts: map[string]string{"GCP_FLEET": serviceAccountEmail}, Retry: retry}).Mint,
				secrets.MintRequest{Name: "GCP_FLEET", Source: "GCP_FLEET", Value: serviceAccountValue}},
			{"userdata", (&secrets.UserData{IAMBaseURL: stand.URL, STSURL: stand.URL, Source: brokerSource(), Accounts: map[string]string{"USER_DATA": userDataAccount}, Retry: retry}).Mint,
				userDataRequest("ada@" + userDataDomain)},
			{"azure-login", tokenRequestMinter(file, cluster).Mint, azureRequest("AZURE_OTHER", "azure-other", true, "client-id")},
			{"anthropic-federation", federation.minter.Mint,
				secrets.MintRequest{Name: "FED_ADMIN", Source: "FED_ADMIN", Type: "anthropic-federation", HumanTier: true, Value: federationValue(federationAccount, "")}},
		} {
			for _, end := range []struct {
				name         string
				answer, want error
			}{{"ended", serviceends.ErrEnded, serviceends.ErrEnded}, {"ends_unread", errNoEnds, serviceends.ErrUnjudged}} {
				t.Run(row.name+"/"+end.name, func(t *testing.T) {
					before := taken()
					minted, err := row.mint(serviceends.WithJudge(t.Context(), endedAfter(0, end.answer)), row.request)
					require.ErrorIs(t, err, end.want)
					require.Empty(t, minted.Value)
					require.Equal(t, before, taken(), "a call left for the other service")
				})
			}
		}
	})

	mint := func(t *testing.T, github *gitHubCalls, judgements int, retry *secrets.Retry) error {
		t.Helper()
		server := httptest.NewServer(github)
		t.Cleanup(server.Close)
		_, err := secrets.GitHubApp{Base: server.URL, Retry: retry}.Mint(
			serviceends.WithJudge(t.Context(), endedAfter(judgements, serviceends.ErrEnded)), mintFor(appValue, "acme", "ada"))
		return err
	}
	t.Run("a_later_step", func(t *testing.T) {
		github := &gitHubCalls{}
		require.ErrorIs(t, mint(t, github, 2, nil), serviceends.ErrEnded)
		require.Equal(t, []string{listCall, acmeTokenCall, revokeCall}, github.taken(), "the token of the first step is given back, and the second step is not sent")
	})
	t.Run("a_retry", func(t *testing.T) {
		outage := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }
		retry := secrets.NewRetry(metrics.New())
		retry.Draw = func(time.Duration) time.Duration { return 0 }
		github := &gitHubCalls{answers: map[string][]http.HandlerFunc{listCall: {outage}}}
		require.NoError(t, mint(t, github, 9, retry))
		require.Equal(t, []string{listCall, listCall, acmeTokenCall, adaTokenCall}, github.taken(), "a caller that has not ended gets the retry")
		github = &gitHubCalls{answers: map[string][]http.HandlerFunc{listCall: {outage}}}
		err := mint(t, github, 1, retry)
		require.ErrorIs(t, err, serviceends.ErrEnded)
		require.Equal(t, 1, secrets.MintAttempts(err))
		require.Equal(t, []string{listCall}, github.taken())
	})
	t.Run("an_operation_as_the_App", func(t *testing.T) {
		github := &gitHubCalls{}
		server := httptest.NewServer(github)
		t.Cleanup(server.Close)
		_, err := secrets.GitHubApp{Base: server.URL}.AppOperation(serviceends.WithJudge(t.Context(), endedAfter(0, serviceends.ErrEnded)),
			appSourceOf(t), secrets.AppRequest{Method: http.MethodPost, Path: redeliveryPath})
		require.ErrorIs(t, err, serviceends.ErrEnded)
		require.Empty(t, github.taken())
	})
	t.Run("a_check_before_an_approval", func(t *testing.T) {
		github := &gitHubCalls{}
		server := httptest.NewServer(github)
		t.Cleanup(server.Close)
		request := mintFor(appValue, "acme")
		request.GitHub.Value, request.Check = githubname.ValueToken, true
		_, err := secrets.GitHubApp{Base: server.URL}.Mint(serviceends.WithJudge(t.Context(), endedAfter(2, serviceends.ErrEnded)), request)
		require.NoError(t, err)
		require.Equal(t, []string{listCall, acmeTokenCall, revokeCall}, github.taken(), "the probe's token is given back although its caller has ended")
	})
}

type memoryNet struct {
	mu        sync.Mutex
	listeners map[string]chan net.Conn
	delays    map[string][]time.Duration
	broken    map[int]time.Duration
	dials     int
}

func (n *memoryNet) dial(_ context.Context, _, address string) (net.Conn, error) {
	n.mu.Lock()
	accepted := n.listeners[address]
	var delay time.Duration
	if delays := n.delays[address]; len(delays) > 0 {
		delay, n.delays[address] = delays[0], delays[1:]
	}
	n.dials++
	failsAfter, breaks := n.broken[n.dials]
	n.mu.Unlock()
	time.Sleep(delay)
	client, server := net.Pipe()
	accepted <- server
	if breaks {
		return &secondWriteFails{Conn: client, after: failsAfter}, nil
	}
	return client, nil
}

type secondWriteFails struct {
	net.Conn
	after  time.Duration
	writes int
}

func (c *secondWriteFails) Write(b []byte) (int, error) {
	if c.writes++; c.writes > 1 {
		time.Sleep(c.after)
		return 0, io.ErrClosedPipe
	}
	return c.Conn.Write(b)
}

type memoryListener struct {
	conns  chan net.Conn
	closed chan struct{}
}

func (l memoryListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l memoryListener) Close() error   { close(l.closed); return nil }
func (l memoryListener) Addr() net.Addr { return &net.TCPAddr{} }

type arrivals struct {
	mu    sync.Mutex
	start time.Time
	at    []time.Duration
}

func (a *arrivals) note() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.at = append(a.at, time.Since(a.start))
}

func (a *arrivals) taken() []time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.at)
}

func (n *memoryNet) serve(address string, handler http.Handler) (stop func()) {
	listener := memoryListener{conns: make(chan net.Conn, 8), closed: make(chan struct{})}
	n.listeners[address] = listener.conns
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	return func() { _ = server.Close() }
}

// TestTheClientsOwnSecondSendKeepsTheFirstOnesLimit runs on the bubble's clock. The HTTP client sends a request
// again by itself after a connection that broke, after a refused HTTP/2 stream and for a redirect. Each of them
// leaves within five seconds of the start of the judgement, or not at all.
func TestTheClientsOwnSecondSendKeepsTheFirstOnesLimit(t *testing.T) {
	const github, other = "github.test:80", "other.test:80"
	operate := func(t *testing.T, transport *http.Transport, got *arrivals) error {
		t.Helper()
		judge := serviceends.WithJudge(t.Context(), endedAfter(9, serviceends.ErrEnded))
		app := secrets.GitHubApp{Base: "http://github.test", HTTP: &http.Client{Transport: transport}}
		operation := secrets.AppRequest{Method: http.MethodPost, Path: redeliveryPath}
		source := appSourceOf(t)
		if got.start.IsZero() {
			got.start = time.Now()
		}
		response, err := app.AppOperation(judge, source, operation)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, response.Body)
		return response.Body.Close()
	}
	for _, row := range []struct {
		name          string
		breaks, dials time.Duration
		sent          []time.Duration
	}{
		{"in_time", time.Second, 2 * time.Second, []time.Duration{3 * time.Second}},
		{"too_late", 4 * time.Second, 2 * time.Second, nil},
	} {
		t.Run("a_broken_connection/"+row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				got := &arrivals{}
				network := &memoryNet{listeners: map[string]chan net.Conn{}, delays: map[string][]time.Duration{github: {0, row.dials}}, broken: map[int]time.Duration{1: row.breaks}}
				stop := network.serve(github, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { got.note() }))
				defer stop()
				transport := &http.Transport{DialContext: network.dial}
				defer transport.CloseIdleConnections()
				require.NoError(t, operate(t, transport, got))
				synctest.Wait()
				got.start, got.at = time.Now(), nil
				err := operate(t, transport, got)
				time.Sleep(time.Minute)
				require.Equal(t, row.sent, got.taken())
				if row.sent == nil {
					require.ErrorIs(t, err, secrets.ErrAppUnanswered)
				} else {
					require.NoError(t, err)
				}
			})
		})
	}

	t.Run("a_connection_that_comes_too_late", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			got := &arrivals{}
			network := &memoryNet{listeners: map[string]chan net.Conn{}, delays: map[string][]time.Duration{github: {6 * time.Second}}}
			defer network.serve(github, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { got.note() }))()
			transport := &http.Transport{DialContext: network.dial}
			defer transport.CloseIdleConnections()
			err := operate(t, transport, got)
			time.Sleep(time.Minute)
			require.Empty(t, got.taken(), "the write left after its limit")
			require.ErrorIs(t, err, secrets.ErrAppUnanswered)
		})
	})

	for _, row := range []struct {
		name     string
		refusals []time.Duration
		sent     []time.Duration
	}{
		{"in_time", []time.Duration{time.Second}, []time.Duration{0, time.Second}},
		{"too_late", []time.Duration{4500 * time.Millisecond, 0}, []time.Duration{0, 4500 * time.Millisecond}},
	} {
		t.Run("a_refused_stream/"+row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				got := &arrivals{start: time.Now()}
				network := &memoryNet{listeners: map[string]chan net.Conn{github: make(chan net.Conn, 8)}}
				served := make(chan struct{})
				go func() {
					defer close(served)
					refuseStreams(<-network.listeners[github], got, row.refusals)
				}()
				protocols := new(http.Protocols)
				protocols.SetUnencryptedHTTP2(true)
				transport := &http.Transport{DialContext: network.dial, Protocols: protocols}
				err := operate(t, transport, got)
				time.Sleep(time.Minute)
				require.Equal(t, row.sent, got.taken())
				if len(row.sent) > len(row.refusals) {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, secrets.ErrAppUnanswered)
				}
				transport.CloseIdleConnections()
				<-served
			})
		})
	}

	for _, row := range []struct {
		name  string
		dials time.Duration
		sent  []time.Duration
	}{
		{"in_time", 500 * time.Millisecond, []time.Duration{4 * time.Second, 4500 * time.Millisecond}},
		{"too_late", 2 * time.Second, []time.Duration{4 * time.Second}},
	} {
		t.Run("a_redirect/"+row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				got := &arrivals{start: time.Now()}
				network := &memoryNet{listeners: map[string]chan net.Conn{}, delays: map[string][]time.Duration{other: {row.dials}}}
				defer network.serve(github, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					time.Sleep(4 * time.Second)
					got.note()
					http.Redirect(w, r, "http://other.test/token", http.StatusTemporaryRedirect)
				}))()
				defer network.serve(other, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					got.note()
					_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "example", "expireTime": "2100-01-01T00:00:00Z"})
				}))()
				transport := &http.Transport{DialContext: network.dial}
				defer transport.CloseIdleConnections()
				minter := &secrets.GoogleServiceAccount{BaseURL: "http://github.test", HTTP: &http.Client{Transport: transport}, Source: brokerSource(), Accounts: map[string]string{"GCP_FLEET": serviceAccountEmail}}
				_, err := minter.Mint(serviceends.WithJudge(t.Context(), endedAfter(1, serviceends.ErrEnded)), secrets.MintRequest{Name: "GCP_FLEET", Source: "GCP_FLEET", Value: serviceAccountValue})
				time.Sleep(time.Minute)
				require.Equal(t, row.sent, got.taken())
				require.Equal(t, len(row.sent) == 2, err == nil, "the mint answered %v", err)
			})
		})
	}
}

func refuseStreams(conn net.Conn, got *arrivals, refusals []time.Duration) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	if _, err := io.ReadFull(reader, make([]byte, len(http2.ClientPreface))); err != nil {
		return
	}
	framer := http2.NewFramer(conn, reader)
	writes := make(chan func() error, 16)
	defer close(writes)
	go func() {
		for write := range writes {
			_ = write()
		}
	}()
	writes <- func() error { return framer.WriteSettings() }
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			return
		}
		switch frame := frame.(type) {
		case *http2.SettingsFrame:
			if !frame.IsAck() {
				writes <- framer.WriteSettingsAck
			}
		case *http2.PingFrame:
			if !frame.IsAck() {
				writes <- func() error { return framer.WritePing(true, frame.Data) }
			}
		case *http2.HeadersFrame:
			got.note()
			stream := frame.StreamID
			if len(refusals) == 0 {
				writes <- func() error {
					return framer.WriteHeaders(http2.HeadersFrameParam{StreamID: stream, BlockFragment: []byte{0x88}, EndStream: true, EndHeaders: true})
				}
				continue
			}
			wait := refusals[0]
			refusals = refusals[1:]
			writes <- func() error {
				time.Sleep(wait)
				return framer.WriteRSTStream(stream, http2.ErrCodeRefusedStream)
			}
		}
	}
}

// TestAWriteOfThirtySecondsInAllEnds is a caller that has not ended: the limit is each send's own, not the
// request's.
func TestAWriteOfThirtySecondsInAllEnds(t *testing.T) {
	const accounts = 7
	key, err := testAppKey()
	require.NoError(t, err)
	appValue := githubAppValue(t, "123456", key)
	synctest.Test(t, func(t *testing.T) {
		got := &arrivals{start: time.Now()}
		network := &memoryNet{listeners: map[string]chan net.Conn{}}
		var listed []map[string]any
		var names []string
		for id := range accounts {
			names = append(names, fmt.Sprintf("account-%d", id))
			listed = append(listed, map[string]any{"id": id + 1, "account": map[string]string{"login": names[id]}, "permissions": listedHolding})
		}
		defer network.serve("github.test:80", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(listed)
				return
			}
			got.note()
			time.Sleep(4500 * time.Millisecond)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(readToken("token-"+strings.Split(r.URL.Path, "/")[3], "2100-01-01T00:00:00Z"))
		}))()
		transport := &http.Transport{DialContext: network.dial}
		defer transport.CloseIdleConnections()
		minted, err := secrets.GitHubApp{Base: "http://github.test", HTTP: &http.Client{Transport: transport}}.
			Mint(serviceends.WithJudge(t.Context(), endedAfter(accounts+1, serviceends.ErrEnded)), mintFor(appValue, names...))
		require.NoError(t, err)
		require.NotEmpty(t, minted.Value)
		require.Len(t, got.taken(), accounts)
		require.Greater(t, time.Since(got.start), 30*time.Second)
	})
}
