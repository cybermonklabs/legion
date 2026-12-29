package secrets_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type tokenAnswerFault string

const (
	answerWhole            tokenAnswerFault = ""
	answerLost             tokenAnswerFault = "lost"
	answerCut              tokenAnswerFault = "cut off"
	answerStalled          tokenAnswerFault = "stalled until the caller's context ends"
	answerPastCap          tokenAnswerFault = "past the cap"
	answerPastCapTokenLast tokenAnswerFault = "past the cap, its token after it"
	answerUndecodable      tokenAnswerFault = "undecodable"
	answerNoExpiry         tokenAnswerFault = "with no expiry"
	answerNoToken          tokenAnswerFault = "whole, with no token"
	answerCut500           tokenAnswerFault = "a 500 cut off"
	answerUnreachable      tokenAnswerFault = "unreachable"
	answerUnresolved       tokenAnswerFault = "a name that did not resolve"
	answerUntrusted        tokenAnswerFault = "a certificate the broker does not trust"
	answerWriteFails       tokenAnswerFault = "received whole, though the write reported an error"
	answerReset            tokenAnswerFault = "reset after it was received"
	answerBadRecord        tokenAnswerFault = "a TLS record error after the request went out"
	answerAlert            tokenAnswerFault = "a TLS alert after the request went out"
)

const pastTheCap = 8 << 20

type breakingGitHub struct {
	service          *proxyrulestest.Service
	client           *http.Client
	silentClient     *http.Client
	partialClient    *http.Client
	registeredClient *http.Client
	faults           []tokenAnswerFault
	received         chan struct{}
	bound            context.Context
	endCaller        func()

	mu       sync.Mutex
	asked    int
	minted   []string
	revokes  int
	refusing bool
}

func newBreakingGitHub(t *testing.T, refuseRevokes bool, faults ...tokenAnswerFault) *breakingGitHub {
	t.Helper()
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme-org": 1, "ada": 2}, DistinctTokens: true})
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	g := &breakingGitHub{service: service, faults: faults, refusing: refuseRevokes, received: make(chan struct{}, 8), bound: testwait.Context(t)}
	dialer := &net.Dialer{}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		connection, err := dialer.DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return writeFailing{Conn: connection, github: g}, nil
	}}
	t.Cleanup(transport.CloseIdleConnections)
	g.client = &http.Client{Transport: unreachableFirst{github: g, next: transport}}
	g.silentClient = &http.Client{Transport: unreachableFirst{github: g, next: silentTransport{}}}
	g.partialClient = &http.Client{Transport: partialTrace{next: g.client.Transport}}
	registered := &http.Transport{}
	registered.RegisterProtocol("http", partialTrace{next: g.client.Transport})
	g.registeredClient = &http.Client{Transport: registered}
	service.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if seen.Method == http.MethodDelete && seen.Path == "/installation/token" {
			g.mu.Lock()
			g.revokes++
			refusing := g.refusing
			g.mu.Unlock()
			if refusing {
				http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
				return true
			}
			return stand.Answer(w, r, seen)
		}
		if seen.Method != http.MethodPost || !strings.HasSuffix(seen.Path, "/access_tokens") {
			return stand.Answer(w, r, seen)
		}
		fault := g.next()
		if fault == answerCut500 {
			writeCut(w, "500 Internal Server Error", []byte(`{"token":"ghs_not_a_minted_token","message":"Server Error","status":"500"}`), 30)
			return true
		}
		answered := httptest.NewRecorder()
		stand.Answer(answered, r, seen)
		var members map[string]json.RawMessage
		if answered.Code != http.StatusCreated || json.Unmarshal(answered.Body.Bytes(), &members) != nil {
			http.Error(w, fmt.Sprintf("the stand-in answered the token request %d, want a minted token", answered.Code), http.StatusInternalServerError)
			return true
		}
		var token string
		_ = json.Unmarshal(members["token"], &token)
		g.mu.Lock()
		g.minted = append(g.minted, token)
		g.mu.Unlock()
		if fault == answerWriteFails {
			g.received <- struct{}{}
			fault = answerLost
		}
		breakAnswer(g.bound, w, fault, members)
		return true
	})
	return g
}

func (g *breakingGitHub) next() tokenAnswerFault {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked++
	if g.asked <= len(g.faults) {
		return g.faults[g.asked-1]
	}
	return answerWhole
}

func (g *breakingGitHub) peek() tokenAnswerFault {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.asked < len(g.faults) {
		return g.faults[g.asked]
	}
	return answerWhole
}

type unreachableFirst struct {
	github *breakingGitHub
	next   http.RoundTripper
}

func (u unreachableFirst) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method != http.MethodPost || !strings.HasSuffix(request.URL.Path, "/access_tokens") {
		return u.next.RoundTrip(request)
	}
	var failed error
	switch fault := u.github.peek(); fault {
	case answerUnreachable:
		failed = &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	case answerUnresolved:
		failed = &net.DNSError{Err: "no such host", Name: "api.github.com", IsNotFound: true}
	case answerUntrusted:
		failed = &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}
	case answerBadRecord, answerAlert:
		response, err := u.next.RoundTrip(request)
		if err == nil {
			_ = response.Body.Close()
		}
		if fault == answerBadRecord {
			return nil, tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}
		}
		return nil, &net.OpError{Op: "remote error", Err: tls.AlertError(20)}
	case answerStalled:
		response, err := u.next.RoundTrip(request)
		if err == nil && u.github.endCaller != nil {
			response.Body = &stallWatch{ReadCloser: response.Body, end: u.github.endCaller}
		}
		return response, err
	default:
		return u.next.RoundTrip(request)
	}
	u.github.next()
	if request.Body != nil {
		_ = request.Body.Close()
	}
	return nil, failed
}

type silentTransport struct{}

func (silentTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	connection, err := (&net.Dialer{}).DialContext(request.Context(), "tcp", request.URL.Host)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(request.Context(), func() { _ = connection.Close() })
	if err := request.Clone(context.Background()).Write(connection); err != nil {
		stop()
		_ = connection.Close()
		return nil, err
	}
	response, err := http.ReadResponse(bufio.NewReader(connection), request)
	if err != nil {
		stop()
		_ = connection.Close()
		return nil, err
	}
	response.Body = closingBody{ReadCloser: response.Body, connection: connection, stop: stop}
	return response, nil
}

type partialTrace struct{ next http.RoundTripper }

func (p partialTrace) RoundTrip(request *http.Request) (*http.Response, error) {
	forwarded := &httptrace.ClientTrace{}
	if trace := httptrace.ContextClientTrace(request.Context()); trace != nil {
		forwarded.GetConn = trace.GetConn
	}
	return p.next.RoundTrip(request.WithContext(httptrace.WithClientTrace(withoutTrace{request.Context()}, forwarded)))
}

type withoutTrace struct{ context.Context }

func (c withoutTrace) Value(key any) any {
	if value := c.Context.Value(key); value != nil {
		if _, isTrace := value.(*httptrace.ClientTrace); isTrace {
			return nil
		}
		return value
	}
	return nil
}

type closingBody struct {
	io.ReadCloser
	connection net.Conn
	stop       func() bool
}

func (b closingBody) Close() error {
	b.stop()
	err := b.ReadCloser.Close()
	_ = b.connection.Close()
	return err
}

type stallWatch struct {
	io.ReadCloser
	end  func()
	read []byte
}

func (s *stallWatch) Read(p []byte) (int, error) {
	n, err := s.ReadCloser.Read(p)
	if s.end != nil {
		s.read = append(s.read, p[:n]...)
		if bytes.HasSuffix(s.read, []byte(cutAfter)) {
			s.end()
			s.end = nil
		}
	}
	return n, err
}

type writeFailing struct {
	net.Conn
	github *breakingGitHub
}

func (c writeFailing) Write(p []byte) (int, error) {
	failing := bytes.HasSuffix(p, []byte("}")) && c.github.peek() == answerWriteFails
	n, err := c.Conn.Write(p)
	if !failing || err != nil || n != len(p) {
		return n, err
	}
	select {
	case <-c.github.received:
		return n, io.ErrUnexpectedEOF
	case <-c.github.bound.Done():
		return n, fmt.Errorf("the stand-in never received the request")
	}
}

const cutAfter = `,"expires_at"`

func breakAnswer(bound context.Context, w http.ResponseWriter, fault tokenAnswerFault, members map[string]json.RawMessage) {
	whole := orderedAnswer(members, "token", "expires_at", "permissions", "repository_selection", "repositories")
	padding := []byte(`"padding":"` + strings.Repeat("x", pastTheCap) + `"`)
	pastToken := len(`{"token":`) + len(members["token"]) + len(cutAfter)
	switch fault {
	case answerWhole, answerBadRecord, answerAlert:
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(whole)
	case answerLost:
		connection, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = connection.Close()
		}
	case answerReset:
		connection, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		if tcp, isTCP := connection.(*net.TCPConn); isTCP {
			_ = tcp.SetLinger(0)
		}
		_ = connection.Close()
	case answerCut:
		writeCut(w, "201 Created", whole, pastToken)
	case answerStalled:
		connection, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		fmt.Fprintf(buffered, "HTTP/1.1 201 Created\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", len(whole))
		_, _ = buffered.Write(whole[:pastToken])
		_ = buffered.Flush()
		stop := context.AfterFunc(bound, func() { _ = connection.Close() })
		defer stop()
		_, _ = io.Copy(io.Discard, connection)
		_ = connection.Close()
	case answerPastCap:
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(append(append(append(whole[:len(whole)-1:len(whole)-1], ','), padding...), '}'))
	case answerPastCapTokenLast:
		w.WriteHeader(http.StatusCreated)
		rest := orderedAnswer(members, "expires_at", "permissions", "repository_selection", "repositories", "token")
		_, _ = w.Write(append(append(append([]byte{'{'}, padding...), ','), rest[1:]...))
	case answerUndecodable:
		members["expires_at"] = json.RawMessage(`"soon"`)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(orderedAnswer(members, "token", "expires_at", "permissions", "repository_selection", "repositories"))
	case answerNoExpiry:
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(orderedAnswer(members, "token", "permissions", "repository_selection", "repositories"))
	case answerNoToken:
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(orderedAnswer(members, "expires_at", "permissions", "repository_selection", "repositories"))
	}
}

func writeCut(w http.ResponseWriter, status string, body []byte, cut int) {
	connection, buffered, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	fmt.Fprintf(buffered, "HTTP/1.1 %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", status, len(body))
	_, _ = buffered.Write(body[:cut])
	_ = buffered.Flush()
	_ = connection.Close()
}

func orderedAnswer(members map[string]json.RawMessage, order ...string) []byte {
	var answer bytes.Buffer
	answer.WriteByte('{')
	for _, name := range order {
		value, held := members[name]
		if !held {
			continue
		}
		if answer.Len() > 1 {
			answer.WriteByte(',')
		}
		fmt.Fprintf(&answer, "%q:%s", name, value)
	}
	answer.WriteByte('}')
	return answer.Bytes()
}

func (g *breakingGitHub) tokens() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.minted...)
}

func (g *breakingGitHub) revoked() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.revokes
}

func (g *breakingGitHub) live(t *testing.T, tokens []string) []string {
	t.Helper()
	var live []string
	for _, token := range tokens {
		if reachesWith(t, g.service, token) != http.StatusUnauthorized {
			live = append(live, token)
		}
	}
	return live
}

const (
	saysNotRevokedUnusable   = "did not revoke a token it minted whose answer the broker could not use"
	saysNotRevokedUnreleased = "did not revoke a token a release minted and handed to nobody"
	saysUnrevokable          = "cannot revoke, since the answer it holds does not name it"
)

func warned(log, says string) (lines, warnings int) {
	warn := regexp.MustCompile(`level=WARN msg="[^"]*` + regexp.QuoteMeta(says))
	for line := range strings.Lines(log) {
		if strings.Contains(line, says) {
			lines++
			if warn.MatchString(line) {
				warnings++
			}
		}
	}
	return lines, warnings
}

func TestATokenWhoseAnswerTheMinterCannotUseIsGivenBack(t *testing.T) {
	t.Parallel()
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	value := githubAppValue(t, "123456", key)
	lean := readScope("ada")
	lean.Repositories = []string{"ada/lean"}
	wide := readScope("ada")
	for i := range 100 {
		wide.Repositories = append(wide.Repositories, fmt.Sprintf("ada/%02d-%s", i, strings.Repeat("r", 90)))
	}

	for _, tc := range []struct {
		name              string
		check             bool
		scope             *secrets.GitHubScope
		faults            []tokenAnswerFault
		refuseRevokes     bool
		silent            bool
		partial           bool
		registered        bool
		endsCaller        bool
		requests          int
		live              int
		released, verdict bool
		noRevoke          bool
		says              []string
		unrevokable       bool
	}{
		{name: "an answer lost, to a check", check: true, scope: lean, faults: []tokenAnswerFault{answerLost, answerLost, answerLost}, requests: 1, live: 1},
		{name: "an answer lost, to a release", scope: lean, faults: []tokenAnswerFault{answerLost, answerLost, answerLost}, requests: 3, live: 3},
		{name: "an answer cut off, to a check", check: true, scope: lean, faults: []tokenAnswerFault{answerCut, answerCut, answerCut}, requests: 1},
		{name: "an answer cut off, to a release", scope: lean, faults: []tokenAnswerFault{answerCut, answerCut, answerCut}, requests: 3},
		{name: "an answer cut off and then a whole one, to a check", check: true, scope: lean, faults: []tokenAnswerFault{answerCut}, requests: 1},
		{name: "an answer cut off and then a whole one, to a release", scope: lean, faults: []tokenAnswerFault{answerCut}, requests: 2, live: 1, released: true},
		{name: "an answer the caller's context ends during, to a check", check: true, scope: lean, faults: []tokenAnswerFault{answerStalled}, endsCaller: true, requests: 1},
		{name: "an answer the caller's context ends during, to a release", scope: lean, faults: []tokenAnswerFault{answerStalled}, endsCaller: true, requests: 1},
		{name: "a release of two accounts whose caller's context ends during the second answer", faults: []tokenAnswerFault{answerWhole, answerStalled}, endsCaller: true, requests: 2},
		{name: "an answer past the cap, to a check", check: true, scope: lean, faults: []tokenAnswerFault{answerPastCap}, requests: 1},
		{name: "an answer past the cap, to a release", scope: lean, faults: []tokenAnswerFault{answerPastCap}, requests: 1},
		{name: "an answer past the cap with its token after it, to a check", check: true, scope: lean, faults: []tokenAnswerFault{answerPastCapTokenLast}, requests: 1, live: 1, unrevokable: true},
		{name: "an answer past the cap with its token after it, to a release", scope: lean, faults: []tokenAnswerFault{answerPastCapTokenLast}, requests: 1, live: 1, unrevokable: true},
		{name: "an undecodable answer, to a check", check: true, scope: lean, faults: []tokenAnswerFault{answerUndecodable}, requests: 1},
		{name: "an undecodable answer, to a release", scope: lean, faults: []tokenAnswerFault{answerUndecodable}, requests: 1},
		{name: "an answer with no expiry, to a check", check: true, scope: lean, faults: []tokenAnswerFault{answerNoExpiry}, requests: 1},
		{name: "an answer with no expiry, to a release", scope: lean, faults: []tokenAnswerFault{answerNoExpiry}, requests: 1},
		{name: "a whole answer with no token, to a check", check: true, scope: lean, faults: []tokenAnswerFault{answerNoToken}, requests: 1, live: 1, unrevokable: true},
		{name: "a whole answer with no token, to a release", scope: lean, faults: []tokenAnswerFault{answerNoToken}, requests: 1, live: 1, unrevokable: true},
		{name: "a 500 cut off, to a check", check: true, scope: lean, faults: []tokenAnswerFault{answerCut500, answerCut500, answerCut500}, noRevoke: true},
		{name: "a 500 cut off, to a release", scope: lean, faults: []tokenAnswerFault{answerCut500, answerCut500, answerCut500}, noRevoke: true},
		{name: "a token request that never reached GitHub, to a check", check: true, scope: lean, faults: []tokenAnswerFault{answerUnreachable}, requests: 1, verdict: true},
		{name: "a token request that never reached GitHub, to a release", scope: lean, faults: []tokenAnswerFault{answerUnreachable}, requests: 1, live: 1, released: true},
		{name: "a token request whose name did not resolve, to a check", check: true, scope: lean, faults: []tokenAnswerFault{answerUnresolved}, requests: 1, verdict: true},
		{name: "a token request whose TLS handshake the broker refused, to a check", check: true, scope: lean, faults: []tokenAnswerFault{answerUntrusted}, requests: 1, verdict: true},
		{name: "a token request GitHub received whole though its write reported an error, to a check", check: true, scope: wide,
			faults: []tokenAnswerFault{answerWriteFails, answerWriteFails, answerWriteFails}, requests: 1, live: 1},
		{name: "a token request GitHub received whole though its write reported an error, to a release", scope: wide,
			faults: []tokenAnswerFault{answerWriteFails, answerWriteFails, answerWriteFails}, requests: 3, live: 3},
		{name: "a connection GitHub reset after it received the request, to a check", check: true, scope: lean,
			faults: []tokenAnswerFault{answerReset, answerReset, answerReset}, requests: 1, live: 1},
		{name: "a connection GitHub reset after it received the request, to a release", scope: lean,
			faults: []tokenAnswerFault{answerReset, answerReset, answerReset}, requests: 3, live: 3},
		{name: "a TLS record error after the request went out, to a check", check: true, scope: lean,
			faults: []tokenAnswerFault{answerBadRecord, answerBadRecord, answerBadRecord}, requests: 1, live: 1},
		{name: "a TLS alert after the request went out, to a check", check: true, scope: lean,
			faults: []tokenAnswerFault{answerAlert, answerAlert, answerAlert}, requests: 1, live: 1},
		{name: "a TLS record error after the request went out, to a release", scope: lean,
			faults: []tokenAnswerFault{answerBadRecord, answerBadRecord, answerBadRecord}, requests: 3, live: 3},
		{name: "an answer lost through a transport that reports no connection, to a check", check: true, scope: lean, silent: true,
			faults: []tokenAnswerFault{answerLost, answerLost, answerLost}, requests: 1, live: 1},
		{name: "an answer lost through a transport that reports no connection, to a release", scope: lean, silent: true,
			faults: []tokenAnswerFault{answerLost, answerLost, answerLost}, requests: 3, live: 3},
		{name: "a token request that never reached GitHub through a transport that reports no connection, to a check", check: true, scope: lean, silent: true,
			faults: []tokenAnswerFault{answerUnreachable}, requests: 1, verdict: true},
		{name: "an answer lost through a wrapper that forwards GetConn and not GotConn, to a check", check: true, scope: lean, partial: true,
			faults: []tokenAnswerFault{answerLost, answerLost, answerLost}, requests: 1, live: 1},
		{name: "an answer lost through an *http.Transport whose protocol is registered to that wrapper, to a check", check: true, scope: lean, registered: true,
			faults: []tokenAnswerFault{answerLost, answerLost, answerLost}, requests: 1, live: 1},
		{name: "an undecodable answer whose revoke GitHub refuses, to a check", check: true, scope: lean, faults: []tokenAnswerFault{answerUndecodable}, refuseRevokes: true, requests: 1, live: 1, says: []string{saysNotRevokedUnusable}},
		{name: "an undecodable answer whose revoke GitHub refuses, to a release", scope: lean, faults: []tokenAnswerFault{answerUndecodable}, refuseRevokes: true, requests: 1, live: 1, says: []string{saysNotRevokedUnusable}},
		{name: "a release of two accounts whose second answer is undecodable", faults: []tokenAnswerFault{answerWhole, answerUndecodable}, requests: 2},
		{name: "a release of two accounts whose second answer is undecodable and whose revokes GitHub refuses", faults: []tokenAnswerFault{answerWhole, answerUndecodable}, refuseRevokes: true, requests: 2, live: 2,
			says: []string{saysNotRevokedUnusable, saysNotRevokedUnreleased}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logged logtest.Buffer
			github := newBreakingGitHub(t, tc.refuseRevokes, tc.faults...)
			retry, _, _ := testRetry(atTheBottom)
			client := github.client
			if tc.silent {
				client = github.silentClient
			}
			if tc.partial {
				client = github.partialClient
			}
			if tc.registered {
				client = github.registeredClient
			}
			app := secrets.GitHubApp{Base: github.service.URL(), HTTP: client, Retry: retry, Log: slog.New(slog.NewTextHandler(&logged, nil))}

			ctx := t.Context()
			if tc.endsCaller {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				defer cancel()
				github.endCaller = cancel
			}
			scope := tc.scope
			if scope == nil {
				scope = readScope("acme-org", "ada")
			}
			minted, err := app.Mint(ctx, secrets.MintRequest{Value: value, GitHub: scope, Check: tc.check})
			switch {
			case tc.released:
				if err != nil || minted.Value == "" {
					t.Fatalf("the release answered %v, handing over %d bytes; want a value", err, len(minted.Value))
				}
			case tc.verdict:
				if err != nil || minted.Value != "" {
					t.Fatalf("the check answered %q, %v; want nil and nothing handed over: the release would have succeeded", minted.Value, err)
				}
			case minted.Value != "" || secrets.MintErrorClass(err) != "upstream":
				t.Fatalf("the run answered %q, %v (class %s); want nothing handed over and the upstream's trouble, which lets the request through to its approver",
					minted.Value, err, secrets.MintErrorClass(err))
			}
			tokens := github.tokens()
			if len(tokens) != tc.requests {
				t.Fatalf("GitHub minted %d tokens for the run, want %d", len(tokens), tc.requests)
			}
			for _, token := range append(tokens, "ghs_not_a_minted_token") {
				if (err != nil && strings.Contains(err.Error(), token)) || strings.Contains(logged.String(), token) {
					t.Fatalf("the error %v or the log %q holds a token", err, logged.String())
				}
			}
			live := github.live(t, tokens)
			if len(live) != tc.live {
				t.Fatalf("%d of the %d tokens GitHub minted are still live after the run (%q), want %d; log %q", len(live), len(tokens), live, tc.live, logged.String())
			}
			if tc.noRevoke && github.revoked() != 0 {
				t.Fatalf("the run sent GitHub %d revokes for answers that minted nothing, want none", github.revoked())
			}
			if tc.released {
				var handed mintedGitHubApp
				if err := json.Unmarshal([]byte(minted.Value), &handed); err != nil {
					t.Fatalf("the release's value: %v", err)
				}
				if got := handed.Installations["ada"].Token; len(live) != 1 || got != live[0] || got != tokens[len(tokens)-1] {
					t.Fatalf("the release handed over the token of request %d of %d; want the last one, the only one left live", indexOf(tokens, got)+1, len(tokens))
				}
			}
			for _, line := range tc.says {
				if lines, warnings := warned(logged.String(), line); lines == 0 || warnings != lines {
					t.Fatalf("log = %q; want a line saying %q, at WARN: %d lines say it, %d of them at WARN", logged.String(), line, lines, warnings)
				}
			}
			lines, warnings := warned(logged.String(), saysUnrevokable)
			if said := lines > 0; said != tc.unrevokable || warnings != lines {
				t.Fatalf("log = %q; a line saying the token cannot be revoked: %t, want %t; %d lines say it, %d of them at WARN", logged.String(), said, tc.unrevokable, lines, warnings)
			}
		})
	}
}

func indexOf(tokens []string, token string) int {
	for i, minted := range tokens {
		if minted == token {
			return i
		}
	}
	return -1
}
