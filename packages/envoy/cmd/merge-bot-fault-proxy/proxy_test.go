package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/tunnelconn"
)

const (
	scratchRepo      = "cybermonklabs/merge-queue-spike"
	apiHost          = "api.github.com"
	otherHost        = "other.example"
	gitHost          = "github.com"
	closerHost       = "closer.example"
	silentHost       = "silent.example"
	directToken      = "ghs_direct_read_token"
	placeholderToken = "ghs_airlock_placeholder"
	realToken        = "ghs_real_installation_token"
	proxyUser        = "airlock"
	proxyPassword    = "grant-password"
	bigBodyHeader    = "X-Test-Big-Body"
	answerStatus     = "X-Test-Answer-Status"
	breakBodyHeader  = "X-Test-Break-Body"
	hangUpHeader     = "X-Test-Hang-Up"
	slowBodyHeader   = "X-Test-Slow-Body"
	answerTrailer    = "X-Test-Answer-Trailer"
	standinTrailer   = "X-Standin-Trailer"
)

var wantProxyAuthorization = "Basic " + base64.StdEncoding.EncodeToString([]byte(proxyUser+":"+proxyPassword))

type rig struct {
	clock       *clocktest.Fake
	start       time.Time
	github      *standinGitHub
	githubAddr  string
	githubRoots *x509.CertPool
	airlock     *standinAirlock
	closer      *halfCloser
	proxy       *proxy
	proxyURL    *url.URL
	control     string
	proxyCA     *authority
	stdout      *lockedBuffer
	silentHeard <-chan string
	calls       atomic.Int64
}

type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func mustAuthority(t *testing.T) *authority {
	t.Helper()
	a, err := newAuthority([]string{apiHost}, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

type rigOptions struct {
	tlsAirlock       bool
	untrustedAirlock bool
	http2GitHub      bool
}

func newRig(t *testing.T) *rig {
	t.Helper()
	return newRigWith(t, rigOptions{})
}

func newRigWith(t *testing.T, o rigOptions) *rig {
	t.Helper()
	githubCA, airlockCA, proxyCA := mustAuthority(t), mustAuthority(t), mustAuthority(t)
	github := &standinGitHub{slow: make(chan struct{})}
	t.Cleanup(github.releaseSlow)
	githubServer := httptest.NewUnstartedServer(github)
	leaf, err := githubCA.leaf(apiHost)
	if err != nil {
		t.Fatal(err)
	}
	githubServer.TLS = &tls.Config{Certificates: []tls.Certificate{*leaf}}
	if o.http2GitHub {
		githubServer.EnableHTTP2 = true
		githubServer.TLS.NextProtos = []string{"h2", "http/1.1"}
	}
	githubServer.StartTLS()
	t.Cleanup(githubServer.Close)
	echo := startEcho(t)
	closer := startHalfCloser(t)
	silent, silentHeard := startSilent(t)
	routes := map[string]string{
		apiHost + ":443":    githubServer.Listener.Addr().String(),
		otherHost + ":443":  echo,
		gitHost + ":443":    echo,
		apiHost + ":80":     echo,
		closerHost + ":443": closer.addr,
		silentHost + ":443": silent,
	}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if routed, ok := routes[addr]; ok {
			addr = routed
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	airlock := newStandinAirlock(t, airlockCA, githubCA.pool(), dial)
	airlockServer := httptest.NewUnstartedServer(airlock)
	upstreamRoots := airlockCA.pool()
	if o.tlsAirlock {
		airlockServer.StartTLS()
		if !o.untrustedAirlock {
			upstreamRoots.AddCert(airlockServer.Certificate())
		}
	} else {
		airlockServer.Start()
	}
	t.Cleanup(airlockServer.Close)
	airlockURL, _ := url.Parse(airlockServer.URL)
	start := time.Now().In(time.FixedZone("UTC+05:30", 5*3600+30*60)).Truncate(time.Second).Add(123456789)
	fake := clocktest.New(start)
	stdout := &lockedBuffer{}
	switches := newSwitchboard(fake, []string{scratchRepo}, stdout)
	p := newProxy(config{
		host:          apiHost,
		upstream:      airlockURL,
		upstreamRoots: upstreamRoots,
		githubRoots:   githubCA.pool(),
		dialDirect:    dial,
		dialUpstream:  dial,
		clock:         fake,
	}, proxyCA, switches)
	t.Cleanup(p.close)
	proxyServer := httptest.NewServer(p)
	t.Cleanup(proxyServer.Close)
	controlServer := httptest.NewServer(switches.control(proxyCA.certPEM))
	t.Cleanup(controlServer.Close)
	proxyURL, _ := url.Parse(proxyServer.URL)
	return &rig{clock: fake, start: start, github: github, githubAddr: githubServer.Listener.Addr().String(), githubRoots: githubCA.pool(), airlock: airlock,
		closer: closer, proxy: p, proxyURL: proxyURL, control: controlServer.URL, proxyCA: proxyCA, stdout: stdout, silentHeard: silentHeard}
}

func (r *rig) readsClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(r.proxyURL)
	transport.TLSClientConfig = &tls.Config{RootCAs: r.proxyCA.pool()}
	transport.DisableCompression = true
	return &http.Client{Transport: transport}
}

func (r *rig) writesClient(password string, connectAnswer *http.Response) *http.Client {
	proxyURL := *r.proxyURL
	proxyURL.User = url.UserPassword(proxyUser, password)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(&proxyURL)
	transport.TLSClientConfig = &tls.Config{RootCAs: r.proxyCA.pool(), MinVersion: tls.VersionTLS12}
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	transport.DisableCompression = true
	var once sync.Once
	transport.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, answer *http.Response) error {
		if connectAnswer != nil {
			once.Do(func() { *connectAnswer = *answer })
		}
		if answer.StatusCode != http.StatusOK {
			return fmt.Errorf("the proxy refused the CONNECT: %s", answer.Status)
		}
		return nil
	}
	return &http.Client{Transport: transport}
}

type apiCall struct {
	name    string
	method  string
	uri     string
	body    string
	gzip    bool
	headers map[string]string
	trailer map[string]string
}

type answer struct {
	status  int
	header  http.Header
	body    []byte
	trailer http.Header
	err     error
}

func (r *rig) send(ctx context.Context, client *http.Client, c apiCall, token string) (string, answer) {
	id := strconv.FormatInt(r.calls.Add(1), 10)
	var body io.Reader
	if c.body != "" {
		body = strings.NewReader(c.body)
	}
	req, err := http.NewRequestWithContext(ctx, c.method, "https://"+apiHost+c.uri, body)
	if err != nil {
		return id, answer{err: err}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "dispatch-merge-bot-test/1")
	req.Header.Set("X-Test-Call", id)
	if c.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.gzip {
		req.Header.Set("Accept-Encoding", "gzip")
	}
	for name, value := range c.headers {
		req.Header.Set(name, value)
	}
	if c.trailer != nil {
		req.ContentLength = -1
		req.Trailer = http.Header{}
		for name, value := range c.trailer {
			req.Trailer.Set(name, value)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return id, answer{err: err}
	}
	defer resp.Body.Close()
	read, err := io.ReadAll(resp.Body)
	return id, answer{status: resp.StatusCode, header: resp.Header, body: read, trailer: resp.Trailer, err: err}
}

type sent struct {
	id  string
	got answer
}

func (r *rig) sendAsync(t *testing.T, client *http.Client, c apiCall, token string) <-chan sent {
	done := make(chan sent, 1)
	go func() {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		id, got := r.send(ctx, client, c, token)
		done <- sent{id, got}
	}()
	return done
}

func receive[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(time.Minute):
		t.Fatalf("%s: nothing arrived within a minute", what)
		panic("unreachable")
	}
}

func (r *rig) requirePassesUnchanged(t *testing.T, client *http.Client, c apiCall, token string, viaAirlock bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	id, got := r.send(ctx, client, c, token)
	if got.err != nil {
		t.Fatalf("%s (%s %s) did not pass: %v", c.name, c.method, c.uri, got.err)
	}
	seen, n := r.github.calls(id)
	if n != 1 {
		t.Fatalf("%s (%s %s): the stand-in GitHub received the call %d times, want once; the caller got %d %q", c.name, c.method, c.uri, n, got.status, got.body)
	}
	wantAuthorization := "Bearer " + token
	if viaAirlock {
		wantAuthorization = "Bearer " + realToken
	}
	if seen.method != c.method || seen.uri != c.uri {
		t.Fatalf("%s: the stand-in GitHub received %s %s, want %s %s", c.name, seen.method, seen.uri, c.method, c.uri)
	}
	if !bytes.Equal(seen.body, []byte(c.body)) {
		t.Fatalf("%s: the stand-in GitHub received the body %q, want %q", c.name, seen.body, c.body)
	}
	wantHeader := map[string]string{
		"Authorization":        wantAuthorization,
		"Accept":               "application/vnd.github+json",
		"X-Github-Api-Version": "2022-11-28",
		"User-Agent":           "dispatch-merge-bot-test/1",
		"X-Test-Call":          id,
	}
	if c.body != "" {
		wantHeader["Content-Type"] = "application/json"
	}
	if c.gzip {
		wantHeader["Accept-Encoding"] = "gzip"
	}
	for name, value := range c.headers {
		wantHeader[http.CanonicalHeaderKey(name)] = value
	}
	for name, value := range wantHeader {
		if got := seen.header.Values(name); len(got) != 1 || got[0] != value {
			t.Fatalf("%s: the stand-in GitHub received %s %q, want %q", c.name, name, got, value)
		}
	}
	if len(seen.trailer) != len(c.trailer) {
		t.Fatalf("%s: the stand-in GitHub received the trailer %v, want %v", c.name, seen.trailer, c.trailer)
	}
	for name, value := range c.trailer {
		if got := seen.trailer.Values(name); len(got) != 1 || got[0] != value {
			t.Fatalf("%s: the stand-in GitHub received the trailer %s %q, want %q", c.name, name, got, value)
		}
	}
	requireGitHubsAnswer(t, c.name, got, seen)
}

var answerFields = []string{"Content-Type", "Content-Encoding", "Content-Length", "Etag", "Last-Modified", "Link", "Retry-After",
	"X-Github-Request-Id", "X-Ratelimit-Remaining", "X-Ratelimit-Reset", "X-Standin"}

func requireGitHubsAnswer(t *testing.T, name string, got answer, seen seenCall) {
	t.Helper()
	if got.status != seen.status {
		t.Fatalf("%s: the caller received status %d, the stand-in GitHub answered %d", name, got.status, seen.status)
	}
	if !bytes.Equal(got.body, seen.answered) {
		if len(got.body) > 4096 || len(seen.answered) > 4096 {
			t.Fatalf("%s: the caller received %d bytes that differ from the stand-in GitHub's %d", name, len(got.body), len(seen.answered))
		}
		t.Fatalf("%s: the caller received a body that differs from the stand-in GitHub's:\n got  %q\n want %q", name, got.body, seen.answered)
	}
	for _, field := range answerFields {
		if !slices.Equal(got.header.Values(field), seen.answerHeader.Values(field)) {
			t.Fatalf("%s: the caller received %s %q, the stand-in GitHub answered %q", name, field, got.header.Values(field), seen.answerHeader.Values(field))
		}
	}
	if !maps.EqualFunc(got.trailer, seen.answerTrailer, func(a, b []string) bool { return slices.Equal(a, b) }) {
		t.Fatalf("%s: the caller received the trailer %v, the stand-in GitHub answered %v", name, got.trailer, seen.answerTrailer)
	}
}

func (r *rig) arm(t *testing.T, body string) switchView {
	t.Helper()
	resp, err := http.Post(r.control+"/switches", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	read, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("arming %s answered %d %s", body, resp.StatusCode, read)
	}
	var view switchView
	if err := json.Unmarshal(read, &view); err != nil {
		t.Fatal(err)
	}
	return view
}

func (r *rig) disarm(t *testing.T, path string, status int) []byte {
	t.Helper()
	request, err := http.NewRequest(http.MethodDelete, r.control+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != status {
		t.Fatalf("DELETE %s answered %d %s, want %d", path, resp.StatusCode, body, status)
	}
	return body
}

func (r *rig) rawLog(t *testing.T) string {
	t.Helper()
	resp, err := http.Get(r.control + "/log")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("GET /log answered %d with Content-Type %q: %v", resp.StatusCode, resp.Header.Get("Content-Type"), err)
	}
	return string(body)
}

func linesOf(body string) []string {
	if body == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(body, "\n"), "\n")
}

func (r *rig) log(t *testing.T) []entry {
	t.Helper()
	var entries []entry
	for _, line := range linesOf(r.rawLog(t)) {
		var e entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("a log line %q is no JSON object: %v", line, err)
		}
		entries = append(entries, e)
	}
	return entries
}

func (r *rig) awaitLog(t *testing.T, what string, holds func([]entry) bool) []entry {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		entries := r.log(t)
		if holds(entries) {
			return entries
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: the log never held it within a minute; it holds %+v", what, entries)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func countAction(action string) func([]entry) int {
	return func(entries []entry) int {
		n := 0
		for _, e := range entries {
			if e.Event == eventChanged && e.Action == action {
				n++
			}
		}
		return n
	}
}

func (r *rig) awaitActions(t *testing.T, action string, n int) []entry {
	t.Helper()
	return r.awaitLog(t, fmt.Sprintf("%d %s lines", n, action), func(entries []entry) bool { return countAction(action)(entries) >= n })
}

func requireCalls(t *testing.T, entries []entry, want []entry) {
	t.Helper()
	var changed []entry
	for _, e := range entries {
		if e.Event == eventChanged {
			changed = append(changed, e)
		}
	}
	left := slices.Clone(changed)
	for _, w := range want {
		i := slices.IndexFunc(left, func(e entry) bool {
			return e.Kind == w.Kind && e.Number == w.Number && e.Method == w.Method && e.Path == w.Path && e.Action == w.Action &&
				e.Status == w.Status && strings.HasPrefix(e.Detail, w.Detail) && e.Switch > 0 && e.Time != "" && e.Repo == scratchRepo &&
				(w.HeldUntil == "" || e.HeldUntil == w.HeldUntil) && (w.HeldFor == nil || (e.HeldFor != nil && *e.HeldFor == *w.HeldFor))
		})
		if i < 0 {
			t.Fatalf("the log lacks a call-changed line %+v; its call-changed lines are %+v", w, changed)
		}
		left = slices.Delete(left, i, i+1)
	}
	if len(left) > 0 {
		t.Fatalf("the log has call-changed lines for calls that no switch changed: %+v", left)
	}
}

func eventLines(entries []entry, event string) []entry {
	var lines []entry
	for _, e := range entries {
		if e.Event == event {
			lines = append(lines, e)
		}
	}
	return lines
}

var (
	otherMemberRead = apiCall{name: "another member's read", method: http.MethodGet, uri: "/repos/" + scratchRepo + "/pulls/8", gzip: true,
		headers: map[string]string{"If-None-Match": `W/"stale"`}}
	otherMemberNotModified = apiCall{name: "another member's conditional read that GitHub answers 304", method: http.MethodGet,
		uri: "/repos/" + scratchRepo + "/pulls/8", headers: map[string]string{"If-None-Match": standinETag("/repos/" + scratchRepo + "/pulls/8")}}
	otherMemberRateLimited = apiCall{name: "another member's read that GitHub answers 429", method: http.MethodGet,
		uri: "/repos/" + scratchRepo + "/pulls/8", headers: map[string]string{answerStatus: "429"}}
	otherRepoRead = apiCall{name: "the same read for another repository", method: http.MethodGet, uri: "/repos/cybermonklabs/legion/pulls/7", gzip: true,
		headers: map[string]string{"If-None-Match": `W/"stale"`}}
	otherRepoForbidden = apiCall{name: "the same read for another repository that GitHub answers 403", method: http.MethodGet,
		uri: "/repos/cybermonklabs/legion/pulls/7", headers: map[string]string{answerStatus: "403"}}
	thirdRepoRead = apiCall{name: "the same read for a third repository", method: http.MethodGet, uri: "/repos/theorem-labs/agent-infra/pulls/7"}
	otherPathRead = apiCall{name: "another path of the same pull request", method: http.MethodGet, uri: "/repos/" + scratchRepo + "/pulls/7/files?per_page=100", gzip: true}
	graphQLCall   = apiCall{name: "a GraphQL call", method: http.MethodPost, uri: "/graphql", body: `{"query":"query{repository(owner:\"cybermonklabs\",name:\"merge-queue-spike\"){pullRequest(number:7){mergeable}}}"}`}
	trailerCall   = apiCall{name: "a call of the same pull request with a trailer each way", method: http.MethodPost, uri: "/repos/" + scratchRepo + "/pulls/7/reviews",
		body: `{"event":"COMMENT","body":"a review"}`, headers: map[string]string{answerTrailer: "yes"}, trailer: map[string]string{"X-Test-Request-Trailer": "the caller's trailer"}}
)

func outOfScope() []apiCall {
	return []apiCall{otherMemberRead, otherMemberNotModified, otherMemberRateLimited, otherRepoRead, otherRepoForbidden, thirdRepoRead, otherPathRead, graphQLCall, trailerCall}
}

func escapedCalls() []apiCall {
	return []apiCall{
		{name: "the read of #7 with its number escaped", method: http.MethodGet, uri: "/repos/" + scratchRepo + "/pulls/%37"},
		{name: "the read of #7 with its repository's name escaped", method: http.MethodGet, uri: "/repos/cybermonklabs/merge-queue-spik%65/pulls/7"},
		{name: "the merge call of #7 with its number escaped", method: http.MethodPut, uri: "/repos/" + scratchRepo + "/pulls/%37/merge",
			body: fmt.Sprintf(`{"merge_method":"squash","sha":"%040d"}`, 7)},
		{name: "the merge-async call of #7", method: http.MethodPut, uri: "/repos/" + scratchRepo + "/pulls/7/merge-async",
			body: fmt.Sprintf(`{"merge_method":"squash","sha":"%040d"}`, 7)},
	}
}

func pullRead(repo string, number int) apiCall {
	return apiCall{name: fmt.Sprintf("the read of %s#%d", repo, number), method: http.MethodGet, uri: fmt.Sprintf("/repos/%s/pulls/%d", repo, number)}
}

func mergeCall(repo string, number int) apiCall {
	return apiCall{name: fmt.Sprintf("the merge call of %s#%d", repo, number), method: http.MethodPut, uri: fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, number),
		body: fmt.Sprintf(`{"merge_method":"squash","sha":"%040d"}`, number)}
}

func TestWithholdHoldsOnlyTheChosenReadUntilItsWindowEnds(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	armed := r.arm(t, `{"kind":"withhold","repo":"cybermonklabs/merge-queue-spike","number":7}`)
	if armed.Duration != defaultWindow.String() {
		t.Fatalf("a withhold switch armed with no duration holds for %s, want %s", armed.Duration, defaultWindow)
	}
	if n := r.clock.Arms(); n != 0 {
		t.Fatalf("the arming armed %d timers, want none: the window starts at the first matching read", n)
	}
	r.clock.Advance(3 * time.Minute)
	firstRead := r.start.Add(3 * time.Minute)
	windowEnd := firstRead.Add(defaultWindow)
	reads := r.readsClient()
	held := pullRead(scratchRepo, 7)
	heldDone := r.sendAsync(t, reads, held, directToken)
	r.awaitActions(t, actionWithheld, 1)
	if deadlines := r.clock.AwaitArmed(t, "the switch's end", 1); !deadlines[0].Equal(windowEnd) {
		t.Fatalf("the switch ends at %v, want %v: 10 minutes after the first matching read", deadlines[0], windowEnd)
	}
	r.clock.Advance(2 * time.Minute)
	spelled := pullRead("CyberMonkLabs/Merge-Queue-Spike", 7)
	spelledDone := r.sendAsync(t, reads, spelled, directToken)
	r.awaitActions(t, actionWithheld, 2)
	if armedNow := r.clock.Armed(); len(armedNow) != 1 || !armedNow[0].Equal(windowEnd) {
		t.Fatalf("after the second read the armed timers are %v, want the one switch end at %v", armedNow, windowEnd)
	}

	writes := r.writesClient(proxyPassword, nil)
	for _, c := range append(outOfScope(), escapedCalls()...) {
		r.requirePassesUnchanged(t, reads, c, directToken, false)
	}
	r.requirePassesUnchanged(t, writes, mergeCall(scratchRepo, 7), placeholderToken, true)
	r.requirePassesUnchanged(t, writes, pullRead("cybermonklabs/legion", 7), placeholderToken, true)

	r.clock.Advance(windowEnd.Sub(r.clock.Now()) - time.Nanosecond)
	time.Sleep(50 * time.Millisecond)
	if n := r.github.count(http.MethodGet, held.uri) + r.github.count(http.MethodGet, spelled.uri); n != 0 {
		t.Fatalf("the stand-in GitHub received %d held reads a nanosecond before the window ended", n)
	}
	select {
	case s := <-heldDone:
		t.Fatalf("the held read was answered a nanosecond before its window ended: %d %q %v", s.got.status, s.got.body, s.got.err)
	case s := <-spelledDone:
		t.Fatalf("the second held read was answered a nanosecond before its window ended: %d %q %v", s.got.status, s.got.body, s.got.err)
	default:
	}

	r.clock.Advance(time.Nanosecond)
	for _, c := range []struct {
		call apiCall
		done <-chan sent
	}{{held, heldDone}, {spelled, spelledDone}} {
		s := receive(t, c.call.name, c.done)
		if s.got.err != nil {
			t.Fatalf("%s after its window: %v", c.call.name, s.got.err)
		}
		seen, ok := r.github.find(s.id)
		if !ok {
			t.Fatalf("%s: the stand-in GitHub never received it after its window", c.call.name)
		}
		requireGitHubsAnswer(t, c.call.name+" after its window", s.got, seen)
	}
	r.requirePassesUnchanged(t, reads, held, directToken, false)

	holdUntil := windowEnd.UTC().Format(logTime)
	spelledPath := "/repos/CyberMonkLabs/Merge-Queue-Spike/pulls/7"
	heldFirst, heldSecond := 600.0, 480.0
	entries := r.log(t)
	requireCalls(t, entries, []entry{
		{Method: http.MethodGet, Path: held.uri, Kind: kindWithhold, Number: 7, Action: actionWithheld, HeldUntil: holdUntil},
		{Method: http.MethodGet, Path: spelledPath, Kind: kindWithhold, Number: 7, Action: actionWithheld, HeldUntil: holdUntil},
		{Method: http.MethodGet, Path: held.uri, Kind: kindWithhold, Number: 7, Action: actionReleased, HeldFor: &heldFirst, Detail: "the window ended"},
		{Method: http.MethodGet, Path: spelledPath, Kind: kindWithhold, Number: 7, Action: actionReleased, HeldFor: &heldSecond, Detail: "the window ended"},
	})
	if ended := eventLines(entries, eventEnded); len(ended) != 1 || ended[0].Reason != reasonWindowEnded || ended[0].Switch != armed.ID || ended[0].Time != holdUntil {
		t.Fatalf("the switch-ended lines are %+v, want one for switch %d, window-ended at %s", ended, armed.ID, holdUntil)
	}
}

func TestWithholdReleasesItsReadsWhenDisarmedAndSendsNoneWhoseCallerLeft(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	armed := r.arm(t, `{"kind":"withhold","repo":"cybermonklabs/merge-queue-spike","number":7,"duration":"1h"}`)
	reads := r.readsClient()
	ctx, leave := context.WithCancel(t.Context())
	left := make(chan answer, 1)
	go func() {
		_, got := r.send(ctx, reads, pullRead(scratchRepo, 7), directToken)
		left <- got
	}()
	r.awaitActions(t, actionWithheld, 1)
	r.clock.AwaitArmed(t, "the switch's end", 1)
	leave()
	if got := receive(t, "the read whose caller left", left); got.err == nil {
		t.Fatalf("the read whose caller left was answered %d", got.status)
	}
	r.awaitActions(t, actionCallerLeft, 1)
	releasedDone := r.sendAsync(t, reads, pullRead(scratchRepo, 7), directToken)
	r.awaitActions(t, actionWithheld, 2)
	r.disarm(t, fmt.Sprintf("/switches/%d", armed.ID), http.StatusOK)
	if s := receive(t, "the read released at the disarming", releasedDone); s.got.err != nil || s.got.status != http.StatusOK {
		t.Fatalf("the read released at the disarming answered %d %v", s.got.status, s.got.err)
	}
	if n := r.github.count(http.MethodGet, "/repos/"+scratchRepo+"/pulls/7"); n != 1 {
		t.Fatalf("the stand-in GitHub received %d reads of #7, want 1: the left read is never sent", n)
	}
	path := "/repos/" + scratchRepo + "/pulls/7"
	none := 0.0
	entries := r.log(t)
	requireCalls(t, entries, []entry{
		{Method: http.MethodGet, Path: path, Kind: kindWithhold, Number: 7, Action: actionWithheld},
		{Method: http.MethodGet, Path: path, Kind: kindWithhold, Number: 7, Action: actionCallerLeft},
		{Method: http.MethodGet, Path: path, Kind: kindWithhold, Number: 7, Action: actionWithheld},
		{Method: http.MethodGet, Path: path, Kind: kindWithhold, Number: 7, Action: actionReleased, HeldFor: &none, Detail: "the switch was disarmed"},
	})
	if ended := eventLines(entries, eventEnded); len(ended) != 1 || ended[0].Reason != reasonDisarmed || ended[0].Switch != armed.ID {
		t.Fatalf("the switch-ended lines are %+v, want one for switch %d, disarmed", ended, armed.ID)
	}
	if armedNow := r.clock.Armed(); len(armedNow) != 0 {
		t.Fatalf("after the disarming the timers %v stay armed, want none: the switch's end stops", armedNow)
	}
}

func TestUnknownAnswersNullForTheChosenReadAndRefusesItsFirstMergeCall(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.arm(t, `{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":7}`)
	reads := r.readsClient()
	var established http.Response
	writes := r.writesClient(proxyPassword, &established)
	path := "/repos/" + scratchRepo + "/pulls/7"

	conditional := pullRead(scratchRepo, 7)
	conditional.gzip = true
	conditional.headers = map[string]string{"If-None-Match": standinETag(path)}
	id, got := r.send(t.Context(), reads, conditional, directToken)
	if got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the chosen read answered %d %v", got.status, got.err)
	}
	seen, ok := r.github.find(id)
	if !ok {
		t.Fatal("the stand-in GitHub never received the chosen read")
	}
	if tag := seen.header.Values("If-None-Match"); len(tag) != 0 {
		t.Fatalf("the chosen read reached GitHub with If-None-Match %q", tag)
	}
	if got.header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("the chosen read's gzip answer came back as %q", got.header.Get("Content-Encoding"))
	}
	requireNullMergeable(t, "the chosen read", gunzip(t, got.body), standinPullBody(scratchRepo, 7), got.header)

	sinceOnly := pullRead(scratchRepo, 7)
	sinceOnly.headers = map[string]string{"If-Modified-Since": "Fri, 01 Jan 2027 00:00:00 GMT"}
	id, got = r.send(t.Context(), reads, sinceOnly, directToken)
	if got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the chosen read with If-Modified-Since answered %d %v", got.status, got.err)
	}
	if seen, ok := r.github.find(id); !ok || len(seen.header.Values("If-Modified-Since")) != 0 {
		t.Fatalf("the chosen read with If-Modified-Since reached GitHub as %+v", seen)
	}
	requireNullMergeable(t, "the chosen read with If-Modified-Since", got.body, standinPullBody(scratchRepo, 7), got.header)

	spelled := pullRead("CyberMonkLabs/Merge-Queue-Spike", 7)
	id, got = r.send(t.Context(), writes, spelled, placeholderToken)
	if got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the chosen read through the airlock answered %d %v", got.status, got.err)
	}
	requireNullMergeable(t, "the chosen read through the airlock", got.body, standinPullBody("CyberMonkLabs/Merge-Queue-Spike", 7), got.header)
	if seen, ok := r.github.find(id); !ok || seen.header.Get("Authorization") != "Bearer "+realToken {
		t.Fatalf("the chosen read through the airlock reached the stand-in GitHub as %+v", seen)
	}
	if established.Header.Get("X-Standin-Airlock") == "" {
		t.Fatalf("the caller's CONNECT answer carried %v, want the airlock's X-Standin-Airlock field", established.Header)
	}

	limited := pullRead(scratchRepo, 7)
	limited.name = "the chosen read that GitHub answers 403"
	limited.headers = map[string]string{answerStatus: "403"}
	r.requirePassesUnchanged(t, reads, limited, directToken, false)

	for _, c := range append(outOfScope(), escapedCalls()...) {
		r.requirePassesUnchanged(t, reads, c, directToken, false)
	}
	r.requirePassesUnchanged(t, writes, otherRepoRead, placeholderToken, true)
	r.requirePassesUnchanged(t, writes, mergeCall("cybermonklabs/legion", 7), placeholderToken, true)
	r.requirePassesUnchanged(t, writes, mergeCall(scratchRepo, 8), placeholderToken, true)

	merge := mergeCall(scratchRepo, 7)
	_, got = r.send(t.Context(), writes, merge, placeholderToken)
	if got.err != nil || got.status != http.StatusMethodNotAllowed || got.header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("the first merge call of #7 answered %d %q %v, want GitHub's 405", got.status, got.body, got.err)
	}
	var refusal struct {
		Message          string `json:"message"`
		DocumentationURL string `json:"documentation_url"`
		Status           string `json:"status"`
	}
	if err := json.Unmarshal(got.body, &refusal); err != nil || refusal.Message != "Pull Request is not mergeable" ||
		refusal.DocumentationURL != "https://docs.github.com/rest/pulls/pulls#merge-a-pull-request" || refusal.Status != "405" {
		t.Fatalf("the 405's body %q reads as %+v, %v; want GitHub's message, documentation_url and status", got.body, refusal, err)
	}
	if n := r.github.count(http.MethodPut, merge.uri); n != 0 {
		t.Fatalf("the stand-in GitHub received the refused merge call %d times", n)
	}
	r.requirePassesUnchanged(t, writes, merge, placeholderToken, true)
	r.requirePassesUnchanged(t, writes, merge, placeholderToken, true)
	if n := r.github.count(http.MethodPut, merge.uri); n != 2 {
		t.Fatalf("the stand-in GitHub received %d merge calls of #7, want the second and the third", n)
	}

	spelledPath := "/repos/CyberMonkLabs/Merge-Queue-Spike/pulls/7"
	requireCalls(t, r.log(t), []entry{
		{Method: http.MethodGet, Path: path, Kind: kindUnknown, Number: 7, Action: actionMergeableNull, Status: http.StatusOK,
			Detail: `dropped the request's If-None-Match; set "mergeable" from true to null`},
		{Method: http.MethodGet, Path: path, Kind: kindUnknown, Number: 7, Action: actionMergeableNull, Status: http.StatusOK,
			Detail: `dropped the request's If-Modified-Since; set "mergeable" from true to null`},
		{Method: http.MethodGet, Path: spelledPath, Kind: kindUnknown, Number: 7, Action: actionMergeableNull, Status: http.StatusOK, Detail: `set "mergeable" from true to null`},
		{Method: http.MethodGet, Path: path, Kind: kindUnknown, Number: 7, Action: actionNotRewritten, Status: http.StatusForbidden,
			Detail: "GitHub answered 403, so its answer passes as GitHub wrote it"},
		{Method: http.MethodPut, Path: merge.uri, Kind: kindUnknown, Number: 7, Action: actionRefused, Status: http.StatusMethodNotAllowed},
		{Method: http.MethodPut, Path: merge.uri, Kind: kindUnknown, Number: 7, Action: actionPassed, Status: http.StatusOK},
		{Method: http.MethodPut, Path: merge.uri, Kind: kindUnknown, Number: 7, Action: actionPassed, Status: http.StatusOK},
	})
	connects := r.airlock.connectsSeen()
	if len(connects) == 0 {
		t.Fatal("no CONNECT reached the stand-in airlock")
	}
	for _, c := range connects {
		if c.target != apiHost+":443" || !slices.Equal(c.authorization, []string{wantProxyAuthorization}) {
			t.Fatalf("the stand-in airlock received CONNECT %s with Proxy-Authorization %q, want %s with %q", c.target, c.authorization, apiHost+":443", wantProxyAuthorization)
		}
	}
}

func TestUnknownPassesAnAnswerTooLargeToRewriteWhole(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.arm(t, `{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":7}`)
	big := pullRead(scratchRepo, 7)
	big.name = "the chosen read whose answer passes 16 MiB"
	big.headers = map[string]string{bigBodyHeader: "yes"}
	r.requirePassesUnchanged(t, r.readsClient(), big, directToken, false)
	seen := r.github.last()
	if len(seen.answered) <= maxRewrittenBody {
		t.Fatalf("the stand-in GitHub answered %d bytes, want more than %d", len(seen.answered), maxRewrittenBody)
	}
	requireCalls(t, r.log(t), []entry{
		{Method: http.MethodGet, Path: big.uri, Kind: kindUnknown, Number: 7, Action: actionNotRewritten, Status: http.StatusOK,
			Detail: fmt.Sprintf("GitHub's answer passes as GitHub wrote it: GitHub's answer passes %d bytes", maxRewrittenBody)},
	})
}

func TestABreakInGitHubsAnswerReachesTheCaller(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.arm(t, `{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":7}`)
	reads := r.readsClient()
	for _, number := range []int{7, 8} {
		broken := pullRead(scratchRepo, number)
		broken.headers = map[string]string{breakBodyHeader: "yes"}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		_, got := r.send(ctx, reads, broken, directToken)
		cancel()
		if got.err == nil {
			t.Fatalf("the read of #%d whose answer GitHub broke off answered %d %q as a whole answer; want the break to reach the caller", number, got.status, got.body)
		}
	}
	requireCalls(t, r.log(t), []entry{
		{Method: http.MethodGet, Path: "/repos/" + scratchRepo + "/pulls/7", Kind: kindUnknown, Number: 7, Action: actionNotRewritten, Status: http.StatusOK,
			Detail: "GitHub's answer passes as GitHub wrote it: read GitHub's answer: "},
	})
}

func TestUnknownLogsAChosenReadThatGitHubNeverAnswered(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.arm(t, `{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":7}`)
	read := pullRead(scratchRepo, 7)
	read.headers = map[string]string{hangUpHeader: "yes", "If-None-Match": `W/"stale"`}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, got := r.send(ctx, r.readsClient(), read, directToken)
	if got.err != nil || got.status != http.StatusBadGateway {
		t.Fatalf("the chosen read that GitHub never answered answered %d %q, %v; want the proxy's 502", got.status, got.body, got.err)
	}
	if n := r.github.count(http.MethodGet, read.uri); n == 0 {
		t.Fatal("the stand-in GitHub never received the chosen read")
	}
	entries := r.log(t)
	requireCalls(t, entries, []entry{
		{Method: http.MethodGet, Path: read.uri, Kind: kindUnknown, Number: 7, Action: actionNotRewritten, Detail: "GitHub sent no answer; the read may have reached it: "},
	})
	for _, e := range eventLines(entries, eventChanged) {
		if !strings.HasSuffix(e.Detail, "; dropped the request's If-None-Match") {
			t.Fatalf("the line of the read that GitHub never answered says %q; want it to name the If-None-Match the switch dropped", e.Detail)
		}
	}
}

func TestWritesGoThroughAnAirlockServedOverTLSOnlyWhenItsCertificateIsTrusted(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, rigOptions{tlsAirlock: true})
	r.arm(t, `{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":7}`)
	writes := r.writesClient(proxyPassword, nil)
	r.requirePassesUnchanged(t, writes, otherRepoRead, placeholderToken, true)
	merge := mergeCall(scratchRepo, 7)
	_, got := r.send(t.Context(), writes, merge, placeholderToken)
	if got.err != nil || got.status != http.StatusMethodNotAllowed {
		t.Fatalf("the first merge call of #7 through the TLS airlock answered %d %q, %v; want the 405", got.status, got.body, got.err)
	}
	if n := r.github.count(http.MethodPut, merge.uri); n != 0 {
		t.Fatalf("the stand-in GitHub received the refused merge call %d times", n)
	}
	r.requirePassesUnchanged(t, writes, merge, placeholderToken, true)
	connects := r.airlock.connectsSeen()
	if len(connects) == 0 {
		t.Fatal("no CONNECT reached the stand-in airlock over TLS")
	}
	for _, c := range connects {
		if c.target != apiHost+":443" || !slices.Equal(c.authorization, []string{wantProxyAuthorization}) {
			t.Fatalf("the TLS airlock received CONNECT %s with %q, want %s with %q", c.target, c.authorization, apiHost+":443", wantProxyAuthorization)
		}
	}

	untrusted := newRigWith(t, rigOptions{tlsAirlock: true, untrustedAirlock: true})
	var refusal http.Response
	refused := mergeCall(scratchRepo, 8)
	_, got = untrusted.send(t.Context(), untrusted.writesClient(proxyPassword, &refusal), refused, placeholderToken)
	if got.err == nil || refusal.StatusCode != http.StatusBadGateway {
		t.Fatalf("a write through an airlock whose certificate the proxy does not trust answered %d, %v, with a CONNECT answer %d; want the CONNECT answered 502", got.status, got.err, refusal.StatusCode)
	}
	if n := len(untrusted.airlock.connectsSeen()); n != 0 {
		t.Fatalf("an airlock whose certificate the proxy does not trust received %d CONNECTs", n)
	}
	if n := untrusted.github.count(http.MethodPut, refused.uri); n != 0 {
		t.Fatalf("the stand-in GitHub received %d merge calls through an airlock the proxy does not trust", n)
	}
}

func TestAnAnswerWithALengthAndATrailerReachesTheCallerWithTheTrailer(t *testing.T) {
	t.Parallel()
	body := fmt.Sprintf(`{"message":"%s"}`, strings.Repeat("x", 27))
	const trailerValue = "after the body"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeResponse(w, &http.Response{
			StatusCode:    http.StatusOK,
			Header:        http.Header{"Content-Type": {"application/json; charset=utf-8"}, "X-Github-Request-Id": {"with-a-length"}},
			ContentLength: int64(len(body)),
			Body:          io.NopCloser(strings.NewReader(body)),
			Trailer:       http.Header{standinTrailer: {trailerValue}},
		})
	}))
	t.Cleanup(server.Close)
	resp, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != body {
		t.Fatalf("the caller read %q, %v; want %q", got, err, body)
	}
	if length := resp.Header.Values("Content-Length"); len(length) != 0 {
		t.Fatalf("an answer of %d bytes with a Content-Length and a trailer reached the caller with Content-Length %q; want none, so the trailer can follow the body", len(body), length)
	}
	if values := resp.Trailer.Values(standinTrailer); len(values) != 1 || values[0] != trailerValue {
		t.Fatalf("the caller received the trailer %s %q, want %q", standinTrailer, values, trailerValue)
	}
	if id := resp.Header.Get("X-Github-Request-Id"); id != "with-a-length" {
		t.Fatalf("the caller received X-Github-Request-Id %q, want %q", id, "with-a-length")
	}
}

func TestAStandinGitHubThatSpeaksHTTP2GetsHTTP1FromTheProxy(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, rigOptions{http2GitHub: true})
	direct := &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: r.githubRoots, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, r.githubAddr)
		},
	}
	t.Cleanup(direct.CloseIdleConnections)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	id, got := r.send(ctx, &http.Client{Transport: direct}, otherMemberRead, directToken)
	if seen, n := r.github.calls(id); got.err != nil || n != 1 || seen.proto != "HTTP/2.0" {
		t.Fatalf("a direct HTTP/2 client's read reached the stand-in GitHub %d times as %q (%v); want once as HTTP/2.0, or this test cannot tell the protocols apart", n, seen.proto, got.err)
	}
	r.arm(t, `{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":7}`)
	for _, c := range []apiCall{otherMemberRead, trailerCall} {
		r.requirePassesUnchanged(t, r.readsClient(), c, directToken, false)
		if proto := r.github.last().proto; proto != "HTTP/1.1" {
			t.Fatalf("%s reached a stand-in GitHub that speaks HTTP/2 as %s, want HTTP/1.1: the proxy speaks HTTP/1.1 to GitHub on purpose, and TestAnAnswerWithALengthAndATrailerReachesTheCallerWithTheTrailer covers the answers HTTP/2 could bring", c.name, proto)
		}
	}
}

type blockedWriter struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockedWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	return len(p), nil
}

func TestABlockedStandardOutputHoldsNoCallOfAnotherPullRequest(t *testing.T) {
	t.Parallel()
	out := &blockedWriter{started: make(chan struct{}), release: make(chan struct{})}
	released := false
	release := func() {
		if !released {
			released = true
			close(out.release)
		}
	}
	t.Cleanup(release)
	fake := clocktest.New(time.Now())
	b := newSwitchboard(fake, []string{scratchRepo}, out)
	armed := make(chan *refusal, 1)
	go func() {
		_, refused := b.arm(arming{Kind: kindWithhold, Repo: scratchRepo, Number: 7, Duration: "1m"})
		armed <- refused
	}()
	receive(t, "the arming's line on standard output", out.started)
	decided := make(chan decision, 3)
	go func() {
		for _, c := range []call{{kind: callPullRead, repo: "cybermonklabs/legion", number: 7}, {kind: callMerge, repo: "theorem-labs/agent-infra", number: 7},
			{kind: callPullRead, repo: scratchRepo, number: 8}} {
			decided <- b.plan(c, http.MethodGet, "/", false)
		}
	}()
	for range 3 {
		select {
		case d := <-decided:
			if d != (decision{}) {
				t.Fatalf("a call of another pull request was decided %+v, want no change", d)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a call of another pull request waited on the blocked standard output")
		}
	}
	b.mu.Lock()
	var s *armedSwitch
	if len(b.armed) == 1 {
		s = b.armed[0]
	}
	b.mu.Unlock()
	if s == nil {
		t.Fatal("the arming kept no switch")
	}
	held := make(chan decision, 1)
	go func() {
		held <- b.plan(call{kind: callPullRead, repo: scratchRepo, number: 7}, http.MethodGet, "/repos/"+scratchRepo+"/pulls/7", false)
	}()
	fake.AwaitArmed(t, "the window's end", 1)
	advanced := make(chan struct{})
	go func() {
		defer close(advanced)
		fake.Advance(time.Minute)
	}()
	select {
	case <-s.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the withhold window did not end while standard output was blocked")
	}
	release()
	receive(t, "the move past the window's end", advanced)
	if refused := receive(t, "the arming", armed); refused != nil {
		t.Fatal(refused.reason)
	}
	if d := receive(t, "the chosen read", held); d.hold != s {
		t.Fatalf("the chosen read was decided %+v, want it held by the switch", d)
	}
	var events []string
	for _, line := range b.log() {
		var e entry
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e.Event+" "+e.Action)
	}
	if want := []string{eventArmed + " ", eventChanged + " " + actionWithheld, eventEnded + " "}; !slices.Equal(events, want) {
		t.Fatalf("the log holds %q, want %q", events, want)
	}
}

func TestAReadThatWasHeldIsNeverHeldAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	first := r.arm(t, `{"kind":"withhold","repo":"cybermonklabs/merge-queue-spike","number":7,"duration":"1h"}`)
	read := pullRead(scratchRepo, 7)
	done := r.sendAsync(t, r.readsClient(), read, directToken)
	r.awaitActions(t, actionWithheld, 1)
	board := r.proxy.switches
	board.mu.Lock()
	board.disarmLocked(func(s *armedSwitch) bool { return s.id == first.ID })
	second, refused := board.armLocked(kindWithhold, scratchRepo, 7, time.Hour)
	board.mu.Unlock()
	if refused != nil {
		t.Fatal(refused.reason)
	}
	select {
	case s := <-done:
		if s.got.err != nil || s.got.status != http.StatusOK {
			t.Fatalf("the read released at the disarming answered %d %v", s.got.status, s.got.err)
		}
		seen, ok := r.github.find(s.id)
		if !ok {
			t.Fatal("the stand-in GitHub did not receive the released read once")
		}
		requireGitHubsAnswer(t, "the read released at the disarming", s.got, seen)
	case <-time.After(20 * time.Second):
		t.Fatal("the read released at the disarming was held again by the switch armed in its place; a read that was held is never held again")
	}
	none := 0.0
	requireCalls(t, r.log(t), []entry{
		{Method: http.MethodGet, Path: read.uri, Kind: kindWithhold, Number: 7, Action: actionWithheld},
		{Method: http.MethodGet, Path: read.uri, Kind: kindWithhold, Number: 7, Action: actionReleased, HeldFor: &none, Detail: "the switch was disarmed"},
	})
	if views := board.views(); len(views) != 1 || views[0].ID != second.ID || views[0].WindowEnds != nil {
		t.Fatalf("the armed switches are %+v; want the second switch, with its window not started", views)
	}
}

func requireNullMergeable(t *testing.T, name string, got []byte, github string, header http.Header) {
	t.Helper()
	want := strings.Replace(github, `"mergeable" : true`, `"mergeable" : null`, 1)
	if string(got) != want {
		t.Fatalf("%s answered\n %q\nwant GitHub's body with \"mergeable\": null\n %q", name, got, want)
	}
	if header.Get("ETag") != "" || header.Get("Last-Modified") != "" {
		t.Fatalf("%s kept GitHub's validators ETag %q, Last-Modified %q for a body GitHub never wrote", name, header.Get("ETag"), header.Get("Last-Modified"))
	}
}

func connectRaw(t *testing.T, proxyAddr, target, authorization string) (net.Conn, *bufio.Reader, *http.Response) {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	connect := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if authorization != "" {
		connect += "Proxy-Authorization: " + authorization + "\r\n"
	}
	if _, err := io.WriteString(conn, connect+"\r\n"); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("CONNECT %s: %v", target, err)
	}
	return conn, reader, resp
}

func TestOtherHostsAndPortsAreTunnelsOfBytes(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.arm(t, `{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":7}`)
	r.arm(t, `{"kind":"withhold","repo":"cybermonklabs/merge-queue-spike","number":7}`)
	for _, c := range []struct {
		name          string
		target        string
		authorization string
	}{
		{"another host", otherHost + ":443", ""},
		{"another host through the airlock", otherHost + ":443", wantProxyAuthorization},
		{"the conflict worker's Git through the airlock", gitHost + ":443", wantProxyAuthorization},
		{"the API host on another port", apiHost + ":80", ""},
	} {
		conn, reader, resp := connectRaw(t, r.proxyURL.Host, c.target, c.authorization)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: CONNECT answered %d", c.name, resp.StatusCode)
		}
		payload := "GET /repos/" + scratchRepo + "/pulls/7 HTTP/1.1\r\n\x00\x01 not TLS, bytes the proxy must not read\r\n\r\n"
		if _, err := io.WriteString(conn, payload); err != nil {
			t.Fatal(err)
		}
		echoed := make([]byte, len(payload))
		if _, err := io.ReadFull(reader, echoed); err != nil || string(echoed) != payload {
			t.Fatalf("%s: the tunnel carried back %q, %v, want the bytes sent", c.name, echoed, err)
		}
		_ = conn.Close()
	}
	connects := r.airlock.connectsSeen()
	want := []string{otherHost + ":443", gitHost + ":443"}
	if len(connects) != len(want) {
		t.Fatalf("the stand-in airlock received %+v, want one CONNECT to each of %v with %q", connects, want, wantProxyAuthorization)
	}
	for i, c := range connects {
		if c.target != want[i] || !slices.Equal(c.authorization, []string{wantProxyAuthorization}) {
			t.Fatalf("the stand-in airlock received %+v, want one CONNECT to each of %v with %q", connects, want, wantProxyAuthorization)
		}
	}
	entries := r.log(t)
	if armedLines := eventLines(entries, eventArmed); len(armedLines) != 2 {
		t.Fatalf("the log has %d switch-armed lines, want the 2 armings", len(armedLines))
	}
	requireCalls(t, entries, nil)
	for _, at := range r.clock.Armed() {
		if !at.Equal(r.start.Add(defaultTunnelIdle)) {
			t.Fatalf("a timer is armed for %s, which is no tunnel's idle limit: a tunnel's bytes were held as a read", at)
		}
	}
}

func TestATunnelPassesTheServersHalfCloseOn(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	conn, reader, resp := connectRaw(t, r.proxyURL.Host, closerHost+":443", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT answered %d", resp.StatusCode)
	}
	first, err := io.ReadAll(reader)
	if err != nil || string(first) != halfCloserGreeting {
		t.Fatalf("the tunnel carried %q, %v before the server's half-close; want %q and then the end of the stream", first, err, halfCloserGreeting)
	}
	if _, err := io.WriteString(conn, "the caller's words after the server's half-close\n"); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if got := receive(t, "what the server read", r.closer.read); got != "the caller's words after the server's half-close\n" {
		t.Fatalf("the server read %q after its half-close, want the caller's words", got)
	}
}

func ownUnicastAddress(t *testing.T) string {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var sixes []string
	for _, a := range addresses {
		ipNet, ok := a.(*net.IPNet)
		if !ok || ipNet.IP.IsLoopback() || ipNet.IP.IsLinkLocalUnicast() || ipNet.IP.IsUnspecified() {
			continue
		}
		if ipNet.IP.To4() != nil {
			return ipNet.IP.String()
		}
		sixes = append(sixes, ipNet.IP.String())
	}
	if len(sixes) > 0 {
		return sixes[0]
	}
	return ""
}

func TestAProxyRefusesADirectTunnelIntoItsOwnPod(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	var accepted atomic.Int64
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = conn.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	start := func(dial dialFunc) string {
		p := newProxy(config{dialDirect: dial}, mustAuthority(t), newSwitchboard(clock.Real(), []string{scratchRepo}, nil))
		t.Cleanup(p.close)
		server := httptest.NewServer(p)
		t.Cleanup(server.Close)
		return server.Listener.Addr().String()
	}
	refused := []string{"127.0.0.1:" + port, "localhost:" + port, "[::ffff:127.0.0.1]:" + port}
	reached := []string{"127.0.0.1:" + port}
	if own := ownUnicastAddress(t); own != "" {
		refused = append(refused, net.JoinHostPort(own, port))
		reached = append(reached, net.JoinHostPort(own, port))
	} else {
		t.Log("this host has no address but loopback and link-local ones, so no tunnel to a network address of the pod is tried here; TestTheOwnPodCheckRefusesEachAddressOfThePodAndEachLinkLocalOne checks those")
	}
	refusing := start(nil)
	for _, target := range refused {
		_, _, resp := connectRaw(t, refusing, target, "")
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("a CONNECT to %s answered %d, want 502: the proxy opens no tunnel into its own pod", target, resp.StatusCode)
		}
	}
	if n := accepted.Load(); n != 0 {
		t.Fatalf("the pod's own listener accepted %d connections through the proxy", n)
	}
	permissive := start((&net.Dialer{}).DialContext)
	for _, target := range reached {
		if _, _, resp := connectRaw(t, permissive, target, ""); resp.StatusCode != http.StatusOK {
			t.Fatalf("control: a proxy that may dial its own pod answered %d for %s", resp.StatusCode, target)
		}
	}
	deadline := time.Now().Add(time.Minute)
	for accepted.Load() != int64(len(reached)) {
		if time.Now().After(deadline) {
			t.Fatalf("control: the listener saw %d of the %d permitted tunnels, so the refusals above prove nothing", accepted.Load(), len(reached))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestTheOwnPodCheckRefusesEachAddressOfThePodAndEachLinkLocalOne(t *testing.T) {
	t.Parallel()
	check := refuseOwnPod(func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
			&net.IPNet{IP: net.ParseIP("10.8.3.17"), Mask: net.CIDRMask(24, 32)},
			&net.IPNet{IP: net.ParseIP("fd00:8::17"), Mask: net.CIDRMask(64, 128)},
			&net.IPAddr{IP: net.ParseIP("100.64.9.2")},
		}, nil
	})
	for _, address := range []string{"10.8.3.17:8889", "[::ffff:10.8.3.17]:8889", "[fd00:8::17]:8889", "100.64.9.2:8889", "127.0.0.1:8889", "127.9.9.9:443", "[::1]:8889", "0.0.0.0:8889", "[::]:8889"} {
		if err := check("tcp", address, nil); err == nil {
			t.Errorf("a direct dial to %s, an address of the proxy's own pod, passed the check", address)
		}
	}
	for _, address := range []string{"169.254.169.254:80", "169.254.169.252:988", "[fe80::a9fe:a9fe]:80", "[::ffff:169.254.169.254]:80", "[ff02::1]:80"} {
		if err := check("tcp", address, nil); err == nil || !strings.Contains(err.Error(), "link-local") {
			t.Errorf("a direct dial to %s, a link-local address, answered %v, want a refusal that says link-local", address, err)
		}
	}
	for _, address := range []string{"10.8.3.18:8889", "140.82.112.6:443", "[fd00:8::18]:443", "[2606:50c0:8000::154]:443"} {
		if err := check("tcp", address, nil); err != nil {
			t.Errorf("control: a direct dial to %s, no address of the pod, was refused: %v", address, err)
		}
	}
	blind := refuseOwnPod(func() ([]net.Addr, error) { return nil, errors.New("netlink gave no answer") })
	if err := blind("tcp", "140.82.112.6:443", nil); err == nil || !strings.Contains(err.Error(), "cannot list its own pod's addresses") {
		t.Errorf("a check that cannot list the pod's addresses answered %v for a dial, want a refusal that says so", err)
	}
}

func TestAnInterceptedTunnelServesOnlyItsOwnHost(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.arm(t, `{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":7}`)
	conn, _, resp := connectRaw(t, r.proxyURL.Host, apiHost+":443", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT answered %d", resp.StatusCode)
	}
	if err := tls.Client(conn, &tls.Config{ServerName: "evil.example", RootCAs: r.proxyCA.pool()}).HandshakeContext(t.Context()); err == nil {
		t.Fatal("the proxy completed a TLS handshake for a name other than the CONNECT's host")
	}
	conn, reader, resp := connectRaw(t, r.proxyURL.Host, apiHost+":443", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT answered %d", resp.StatusCode)
	}
	secured := tls.Client(&prefixConn{Conn: conn, rest: drain(reader)}, &tls.Config{ServerName: apiHost, RootCAs: r.proxyCA.pool()})
	if err := secured.HandshakeContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest(http.MethodGet, "https://"+otherHost+"/repos/"+scratchRepo+"/pulls/7", nil)
	request.Header.Set("Authorization", "Bearer "+directToken)
	request.Header.Set("X-Test-Call", "host-"+otherHost)
	if err := request.Write(secured); err != nil {
		t.Fatal(err)
	}
	answered, err := http.ReadResponse(bufio.NewReader(secured), request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(answered.Body)
	seen, ok := r.github.find("host-" + otherHost)
	if !ok {
		t.Fatal("the stand-in GitHub never received the request that names another host")
	}
	requireGitHubsAnswer(t, "a request inside the tunnel that names another host", answer{status: answered.StatusCode, header: answered.Header, body: body}, seen)
	requireCalls(t, r.log(t), nil)
}

func drain(reader *bufio.Reader) []byte {
	rest, _ := reader.Peek(reader.Buffered())
	return bytes.Clone(rest)
}

func TestTheUpstreamRefusalOfACONNECTReachesTheCaller(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	var refusal http.Response
	client := r.writesClient("a-password-the-airlock-refuses", &refusal)
	_, got := r.send(t.Context(), client, mergeCall(scratchRepo, 7), placeholderToken)
	if got.err == nil {
		t.Fatalf("a refused CONNECT answered %d", got.status)
	}
	if refusal.StatusCode != http.StatusProxyAuthRequired || refusal.Header.Get("Cipher-Proxy-Code") != "PROXY_AUTH_REQUIRED" ||
		refusal.Header.Get("Proxy-Authenticate") != `Basic realm="airlock"` || refusal.Header.Get("Cipher-Proxy-Forwarded") != "false" {
		t.Fatalf("the caller's CONNECT answered %d %v, want the airlock's 407 with its fields", refusal.StatusCode, refusal.Header)
	}
	connects := r.airlock.connectsSeen()
	wrong := "Basic " + base64.StdEncoding.EncodeToString([]byte(proxyUser+":a-password-the-airlock-refuses"))
	if len(connects) != 1 || !slices.Equal(connects[0].authorization, []string{wrong}) {
		t.Fatalf("the stand-in airlock received %+v, want the caller's Proxy-Authorization %q", connects, wrong)
	}
	if n := r.github.count(http.MethodPut, "/repos/"+scratchRepo+"/pulls/7/merge"); n != 0 {
		t.Fatalf("a call of a refused CONNECT reached the stand-in GitHub %d times", n)
	}
	_, _, raw := connectRaw(t, r.proxyURL.Host, apiHost+":443", wrong)
	body, err := io.ReadAll(raw.Body)
	if raw.StatusCode != http.StatusProxyAuthRequired || err != nil || string(body) != "the stand-in airlock refuses this proxy password\n" {
		t.Fatalf("a raw CONNECT the airlock refuses answered %d %q, %v; want the airlock's 407 with its whole body", raw.StatusCode, body, err)
	}
	r.airlock.refuseHuge.Store(true)
	_, _, raw = connectRaw(t, r.proxyURL.Host, apiHost+":443", wantProxyAuthorization)
	body, err = io.ReadAll(raw.Body)
	if raw.StatusCode != http.StatusBadGateway || err != nil || !strings.Contains(string(body), "the upstream proxy refused the CONNECT with 503 Service Unavailable, and its answer could not be read whole") {
		t.Fatalf("a CONNECT whose refusal passes %d bytes answered %d %q, %v; want 502 that says the refusal could not be read whole", maxRefusalBody, raw.StatusCode, body, err)
	}
}

func TestARefusedSecondCONNECTReachesTheCallerInsideItsTunnel(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	armed := r.arm(t, `{"kind":"withhold","repo":"cybermonklabs/merge-queue-spike","number":7,"duration":"1m"}`)
	writes := r.writesClient(proxyPassword, nil)
	read := pullRead(scratchRepo, 7)
	done := r.sendAsync(t, writes, read, placeholderToken)
	r.awaitActions(t, actionWithheld, 1)
	r.airlock.refuseNext.Store(true)
	r.clock.Advance(time.Minute)
	s := receive(t, "the released read whose CONNECT the airlock refuses", done)
	if s.got.err != nil || s.got.status != http.StatusServiceUnavailable || s.got.header.Get("Cipher-Proxy-Code") != "POLICY_STALE" ||
		s.got.header.Get("Cipher-Proxy-Forwarded") != "false" || s.got.header.Get("Retry-After") != "1" || string(s.got.body) != standinStaleBody {
		t.Fatalf("the released read answered %d %v %q, %v; want the airlock's 503 POLICY_STALE with its fields and body", s.got.status, s.got.header, s.got.body, s.got.err)
	}
	if n := r.github.count(http.MethodGet, read.uri); n != 0 {
		t.Fatalf("the stand-in GitHub received the read %d times, want none: its CONNECT was refused", n)
	}
	if connects := r.airlock.connectsSeen(); len(connects) != 2 || !slices.Equal(connects[1].authorization, []string{wantProxyAuthorization}) {
		t.Fatalf("the stand-in airlock received %+v, want the tunnel's CONNECT and the refused second one, each with %q", connects, wantProxyAuthorization)
	}
	entries := r.log(t)
	requireCalls(t, entries, []entry{
		{Method: http.MethodGet, Path: read.uri, Kind: kindWithhold, Number: 7, Action: actionWithheld},
		{Method: http.MethodGet, Path: read.uri, Kind: kindWithhold, Number: 7, Action: actionNotSent, Status: http.StatusServiceUnavailable,
			Detail: "the upstream proxy refused the CONNECT: 503"},
	})
	if ended := eventLines(entries, eventEnded); len(ended) != 1 || ended[0].Switch != armed.ID {
		t.Fatalf("the switch-ended lines are %+v, want the window's end", ended)
	}
	r.requirePassesUnchanged(t, writes, read, placeholderToken, true)
}

func TestTheControlListenerRefusesArmingsItCannotKeep(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.arm(t, `{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":7}`)
	for _, c := range []struct {
		body   string
		status int
	}{
		{`{"kind":"slow","repo":"cybermonklabs/merge-queue-spike","number":7}`, http.StatusBadRequest},
		{`{"kind":"unknown","repo":"cybermonklabs/legion","number":7}`, http.StatusForbidden},
		{`{"kind":"withhold","repo":"theorem-labs/agent-infra","number":7}`, http.StatusForbidden},
		{`{"kind":"unknown","repo":"merge-queue-spike","number":7}`, http.StatusBadRequest},
		{`{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":0}`, http.StatusBadRequest},
		{`{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":8,"duration":"10m"}`, http.StatusBadRequest},
		{`{"kind":"withhold","repo":"cybermonklabs/merge-queue-spike","number":8,"duration":"-1m"}`, http.StatusBadRequest},
		{`{"kind":"unknown","repo":"CYBERMONKLABS/merge-queue-spike","number":7}`, http.StatusConflict},
		{`{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":9,"extra":true}`, http.StatusBadRequest},
		{`{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":9} trailing-junk`, http.StatusBadRequest},
		{`{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":9}{"kind":"unknown"}`, http.StatusBadRequest},
		{`{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":9,"duration":"` + strings.Repeat("x", 1<<16) + `"}`, http.StatusRequestEntityTooLarge},
		{`{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":9}` + strings.Repeat(" ", 1<<16), http.StatusRequestEntityTooLarge},
	} {
		resp, err := http.Post(r.control+"/switches", "application/json", strings.NewReader(c.body))
		if err != nil {
			t.Fatal(err)
		}
		read, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.status {
			shown := c.body
			if len(shown) > 200 {
				shown = shown[:200] + "..."
			}
			t.Fatalf("arming %s answered %d %s, want %d", shown, resp.StatusCode, read, c.status)
		}
	}
	resp, err := http.Get(r.control + "/switches")
	if err != nil {
		t.Fatal(err)
	}
	var views []switchView
	if err := json.NewDecoder(resp.Body).Decode(&views); err != nil || len(views) != 1 || views[0].Kind != kindUnknown || views[0].Number != 7 ||
		views[0].MergeCalls == nil || *views[0].MergeCalls != 0 {
		t.Fatalf("the armed switches are %+v, %v; want the one unknown switch, with 0 merge calls", views, err)
	}
	resp.Body.Close()
	if armedLines := eventLines(r.log(t), eventArmed); len(armedLines) != 1 {
		t.Fatalf("the log has %d switch-armed lines, want the one arming that was kept", len(armedLines))
	}
	r.disarm(t, "/switches/99", http.StatusNotFound)
	r.disarm(t, "/switches", http.StatusOK)
	if body := r.disarm(t, "/switches", http.StatusOK); strings.TrimSpace(string(body)) != "[]" {
		t.Fatalf("disarming every switch with none armed answered %q, want []", body)
	}
	r.requirePassesUnchanged(t, r.readsClient(), pullRead(scratchRepo, 7), directToken, false)
	requireCalls(t, r.log(t), nil)
	resp, err = http.Get(r.control + "/ca.pem")
	if err != nil {
		t.Fatal(err)
	}
	served, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(served, r.proxyCA.certPEM) {
		t.Fatal("GET /ca.pem answered another certificate than the proxy's CA")
	}
}

func TestTheLogHasOneLineForEachEventWithItsFields(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	at := func(d time.Duration) string { return r.start.Add(d).UTC().Format("2006-01-02T15:04:05.000000000Z") }
	read := 0
	newLines := func(t *testing.T, n int) []map[string]any {
		t.Helper()
		deadline := time.Now().Add(time.Minute)
		var body string
		for {
			body = r.rawLog(t)
			if len(linesOf(body)) >= read+n || time.Now().After(deadline) {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		written, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if !r.proxy.switches.awaitWritten(written) {
			t.Fatal("standard output did not take the log's lines within a minute")
		}
		if body != r.stdout.String() {
			t.Fatalf("GET /log answered\n%s\nand standard output holds\n%s", body, r.stdout.String())
		}
		if !strings.HasSuffix(body, "\n") {
			t.Fatalf("GET /log answered %q, which does not end its last line", body)
		}
		lines := linesOf(body)
		if len(lines) != read+n {
			t.Fatalf("the log has %d lines, want %d after %d: %s", len(lines), read+n, read, body)
		}
		var fresh []map[string]any
		for _, line := range lines[read:] {
			t.Logf("log line: %s", line)
			var fields map[string]any
			if err := json.Unmarshal([]byte(line), &fields); err != nil {
				t.Fatalf("the log line %q is no JSON object: %v", line, err)
			}
			fresh = append(fresh, fields)
		}
		read = len(lines)
		return fresh
	}
	requireLine := func(t *testing.T, got, want map[string]any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("a log line has the fields\n %v\nwant exactly\n %v", got, want)
		}
	}
	base := func(d time.Duration, event string, id int, kind string, number int, more map[string]any) map[string]any {
		fields := map[string]any{"time": at(d), "event": event, "switch": float64(id), "kind": kind, "repo": scratchRepo, "number": float64(number)}
		maps.Copy(fields, more)
		return fields
	}
	reads, writes := r.readsClient(), r.writesClient(proxyPassword, nil)

	withhold := r.arm(t, `{"kind":"withhold","repo":"CyberMonkLabs/Merge-Queue-Spike","number":7}`)
	requireLine(t, newLines(t, 1)[0], base(0, "switch-armed", withhold.ID, "withhold", 7, map[string]any{"duration": "10m0s"}))

	read7 := pullRead(scratchRepo, 7)
	held := r.sendAsync(t, reads, read7, directToken)
	requireLine(t, newLines(t, 1)[0], base(0, "call-changed", withhold.ID, "withhold", 7, map[string]any{
		"method": "GET", "path": read7.uri, "action": "withheld", "held_until": at(10 * time.Minute)}))

	ctx, leave := context.WithCancel(t.Context())
	left := make(chan answer, 1)
	go func() {
		_, got := r.send(ctx, reads, read7, directToken)
		left <- got
	}()
	requireLine(t, newLines(t, 1)[0], base(0, "call-changed", withhold.ID, "withhold", 7, map[string]any{
		"method": "GET", "path": read7.uri, "action": "withheld", "held_until": at(10 * time.Minute)}))
	leave()
	receive(t, "the read whose caller left", left)
	requireLine(t, newLines(t, 1)[0], base(0, "call-changed", withhold.ID, "withhold", 7, map[string]any{
		"method": "GET", "path": read7.uri, "action": "caller-left-not-sent"}))

	r.clock.Advance(10 * time.Minute)
	if s := receive(t, "the held read", held); s.got.err != nil || s.got.status != http.StatusOK {
		t.Fatalf("the held read answered %d %v after its window", s.got.status, s.got.err)
	}
	lines := newLines(t, 2)
	requireLine(t, lines[0], base(10*time.Minute, "switch-ended", withhold.ID, "withhold", 7, map[string]any{"reason": "window-ended"}))
	requireLine(t, lines[1], base(10*time.Minute, "call-changed", withhold.ID, "withhold", 7, map[string]any{
		"method": "GET", "path": read7.uri, "action": "released", "held_for": 600.0, "detail": "the window ended"}))

	unknown := r.arm(t, `{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":8}`)
	requireLine(t, newLines(t, 1)[0], base(10*time.Minute, "switch-armed", unknown.ID, "unknown", 8, nil))

	read8 := pullRead(scratchRepo, 8)
	if _, got := r.send(t.Context(), reads, read8, directToken); got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the read of #8 answered %d %v", got.status, got.err)
	}
	requireLine(t, newLines(t, 1)[0], base(10*time.Minute, "call-changed", unknown.ID, "unknown", 8, map[string]any{
		"method": "GET", "path": read8.uri, "action": "mergeable-null", "status": 200.0,
		"detail": `set "mergeable" from true to null and dropped the answer's ETag and Last-Modified`}))

	missing := read8
	missing.headers = map[string]string{answerStatus: "404"}
	if _, got := r.send(t.Context(), reads, missing, directToken); got.err != nil || got.status != http.StatusNotFound {
		t.Fatalf("the read of #8 that GitHub answers 404 answered %d %v", got.status, got.err)
	}
	requireLine(t, newLines(t, 1)[0], base(10*time.Minute, "call-changed", unknown.ID, "unknown", 8, map[string]any{
		"method": "GET", "path": read8.uri, "action": "not-rewritten", "status": 404.0,
		"detail": "GitHub answered 404, so its answer passes as GitHub wrote it"}))

	merge8 := mergeCall(scratchRepo, 8)
	if _, got := r.send(t.Context(), writes, merge8, placeholderToken); got.err != nil || got.status != http.StatusMethodNotAllowed {
		t.Fatalf("the first merge call of #8 answered %d %v", got.status, got.err)
	}
	requireLine(t, newLines(t, 1)[0], base(10*time.Minute, "call-changed", unknown.ID, "unknown", 8, map[string]any{
		"method": "PUT", "path": merge8.uri, "action": "refused-405-not-sent", "status": 405.0}))

	conflicted := merge8
	conflicted.headers = map[string]string{answerStatus: "409"}
	if _, got := r.send(t.Context(), writes, conflicted, placeholderToken); got.err != nil || got.status != http.StatusConflict {
		t.Fatalf("the second merge call of #8 answered %d %v", got.status, got.err)
	}
	requireLine(t, newLines(t, 1)[0], base(10*time.Minute, "call-changed", unknown.ID, "unknown", 8, map[string]any{
		"method": "PUT", "path": merge8.uri, "action": "passed", "status": 409.0}))

	r.disarm(t, fmt.Sprintf("/switches/%d", unknown.ID), http.StatusOK)
	requireLine(t, newLines(t, 1)[0], base(10*time.Minute, "switch-ended", unknown.ID, "unknown", 8, map[string]any{"reason": "disarmed"}))
}

type standinGitHub struct {
	mu   sync.Mutex
	seen []seenCall

	slow     chan struct{}
	slowOnce sync.Once
}

func (g *standinGitHub) releaseSlow() { g.slowOnce.Do(func() { close(g.slow) }) }

type seenCall struct {
	id            string
	proto         string
	method        string
	uri           string
	header        http.Header
	body          []byte
	trailer       http.Header
	status        int
	answerHeader  http.Header
	answered      []byte
	answerTrailer http.Header
}

const standinListBody = `[{"filename":"a.go","status":"modified"}]`

func standinETag(path string) string { return `W/"etag-` + path + `"` }

func standinPullBody(repo string, number int) string {
	return fmt.Sprintf(`{"url":"https://api.github.com/repos/%s/pulls/%d","number":%d,"state":"open","head": {"sha":"%040d"},"mergeable" : true ,"mergeable_state":"clean","title":"pull %d of %s"}`,
		repo, number, number, number, number, repo)
}

func (g *standinGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	status, answer := http.StatusOK, ""
	parts := strings.Split(r.URL.Path, "/")
	h := w.Header()
	id := r.Header.Get("X-Test-Call")
	if r.Header.Get(hangUpHeader) != "" {
		g.mu.Lock()
		g.seen = append(g.seen, seenCall{id: id, proto: r.Proto, method: r.Method, uri: r.RequestURI, header: r.Header.Clone(), body: body})
		g.mu.Unlock()
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
		return
	}
	broken := r.Header.Get(breakBodyHeader) != ""
	var trailer http.Header
	if r.Header.Get(answerTrailer) != "" {
		trailer = http.Header{standinTrailer: {"trailer-" + id}}
		h.Set("Trailer", standinTrailer)
	}
	switch authorization := r.Header.Get("Authorization"); {
	case authorization != "Bearer "+directToken && authorization != "Bearer "+realToken:
		status, answer = http.StatusUnauthorized, `{"message":"Bad credentials","status":"401"}`
	case r.Header.Get(answerStatus) != "":
		status, _ = strconv.Atoi(r.Header.Get(answerStatus))
		answer = fmt.Sprintf(`{"message":"the stand-in's answer %d","status":"%d"}`, status, status)
		switch status {
		case http.StatusTooManyRequests:
			h.Set("Retry-After", "120")
		case http.StatusForbidden:
			h.Set("X-RateLimit-Remaining", "0")
			h.Set("X-RateLimit-Reset", "1798790400")
		}
	case r.Method == http.MethodGet && len(parts) == 6 && parts[1] == "repos" && parts[4] == "pulls":
		number, _ := strconv.Atoi(parts[5])
		answer = standinPullBody(parts[2]+"/"+parts[3], number)
		if r.Header.Get(bigBodyHeader) != "" {
			answer = `{"padding":"` + strings.Repeat("p", maxRewrittenBody) + `",` + answer[1:]
		}
		h.Set("ETag", standinETag(r.URL.Path))
		h.Set("Last-Modified", "Fri, 01 Jan 2027 00:00:00 GMT")
		if r.Header.Get("If-None-Match") == standinETag(r.URL.Path) || r.Header.Get("If-Modified-Since") != "" {
			status, answer = http.StatusNotModified, ""
		}
	case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/merge"):
		answer = `{"sha":"merged","merged":true,"message":"Pull Request successfully merged"}`
	case r.Method == http.MethodPost && r.URL.Path == "/graphql":
		answer = `{"data":{"repository":{"pullRequest":{"mergeable":"MERGEABLE"}}}}`
	default:
		answer = standinListBody
		h.Set("Link", `<https://api.github.com/next>; rel="next"`)
	}
	h.Set("X-GitHub-Request-Id", "standin-"+id)
	if h.Get("X-RateLimit-Remaining") == "" {
		h.Set("X-RateLimit-Remaining", "4999")
		h.Set("X-RateLimit-Reset", "1798794000")
	}
	h.Set("X-Standin", "yes")
	written := []byte(answer)
	if answer != "" {
		h.Set("Content-Type", "application/json; charset=utf-8")
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			var packed bytes.Buffer
			writer := gzip.NewWriter(&packed)
			_, _ = writer.Write(written)
			_ = writer.Close()
			written = packed.Bytes()
			h.Set("Content-Encoding", "gzip")
		}
		if trailer == nil && !broken {
			h.Set("Content-Length", strconv.Itoa(len(written)))
		}
	}
	g.mu.Lock()
	g.seen = append(g.seen, seenCall{id: id, proto: r.Proto, method: r.Method, uri: r.RequestURI, header: r.Header.Clone(), body: body, trailer: r.Trailer.Clone(),
		status: status, answerHeader: h.Clone(), answered: written, answerTrailer: trailer})
	g.mu.Unlock()
	w.WriteHeader(status)
	if broken {
		_, _ = w.Write(written[:len(written)/2])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
	if r.Header.Get(slowBodyHeader) != "" {
		_, _ = w.Write(written[:len(written)/2])
		w.(http.Flusher).Flush()
		select {
		case <-g.slow:
		case <-r.Context().Done():
			return
		}
		written = written[len(written)/2:]
	}
	_, _ = w.Write(written)
	for name, values := range trailer {
		h[name] = values
	}
}

func (g *standinGitHub) find(id string) (seenCall, bool) {
	seen, n := g.calls(id)
	return seen, n == 1
}

func (g *standinGitHub) calls(id string) (seenCall, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var first seenCall
	n := 0
	for _, seen := range g.seen {
		if seen.id == id {
			if n == 0 {
				first = seen
			}
			n++
		}
	}
	return first, n
}

func (g *standinGitHub) last() seenCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.seen) == 0 {
		return seenCall{}
	}
	return g.seen[len(g.seen)-1]
}

func (g *standinGitHub) count(method, uri string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, seen := range g.seen {
		if seen.method == method && seen.uri == uri {
			n++
		}
	}
	return n
}

const standinStaleBody = "the stand-in airlock's policy is stale\n"

type standinAirlock struct {
	ca         *authority
	dial       dialFunc
	inner      *http.Server
	innerLn    *tunnelconn.Listener
	refuseNext atomic.Bool
	refuseHuge atomic.Bool

	mu       sync.Mutex
	connects []seenConnect
}

type seenConnect struct {
	target        string
	authorization []string
}

func newStandinAirlock(t *testing.T, ca *authority, githubRoots *x509.CertPool, dial dialFunc) *standinAirlock {
	a := &standinAirlock{ca: ca, dial: dial, innerLn: tunnelconn.NewListener()}
	forward := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(&url.URL{Scheme: "https", Host: apiHost})
			pr.Out.Host = pr.In.Host
			pr.Out.Trailer = pr.In.Trailer
			if pr.Out.Header.Get("Authorization") == "Bearer "+placeholderToken {
				pr.Out.Header.Set("Authorization", "Bearer "+realToken)
			}
		},
		Transport: &http.Transport{DialContext: dial, TLSClientConfig: &tls.Config{RootCAs: githubRoots}, DisableCompression: true},
	}
	a.inner = &http.Server{Handler: forward, ReadHeaderTimeout: time.Minute}
	go func() { _ = a.inner.Serve(a.innerLn) }()
	t.Cleanup(func() { _ = a.inner.Close() })
	return a
}

func (a *standinAirlock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "the stand-in airlock answers CONNECT alone", http.StatusMethodNotAllowed)
		return
	}
	authorization := r.Header.Values("Proxy-Authorization")
	a.mu.Lock()
	a.connects = append(a.connects, seenConnect{target: r.Host, authorization: slices.Clone(authorization)})
	n := len(a.connects)
	a.mu.Unlock()
	if !slices.Equal(authorization, []string{wantProxyAuthorization}) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="airlock"`)
		w.Header().Set("Cipher-Proxy-Code", "PROXY_AUTH_REQUIRED")
		w.Header().Set("Cipher-Proxy-Forwarded", "false")
		http.Error(w, "the stand-in airlock refuses this proxy password", http.StatusProxyAuthRequired)
		return
	}
	if a.refuseNext.CompareAndSwap(true, false) {
		w.Header().Set("Cipher-Proxy-Code", "POLICY_STALE")
		w.Header().Set("Cipher-Proxy-Forwarded", "false")
		w.Header().Set("Retry-After", "1")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, standinStaleBody)
		return
	}
	if a.refuseHuge.CompareAndSwap(true, false) {
		w.Header().Set("Cipher-Proxy-Code", "POLICY_STALE")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write(bytes.Repeat([]byte("s"), maxRefusalBody+1))
		return
	}
	var upstream net.Conn
	if r.Host != apiHost+":443" {
		dialed, err := a.dial(r.Context(), "tcp", r.Host)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		upstream = dialed
	}
	client, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(client, "HTTP/1.1 200 Connection established\r\nX-Standin-Airlock: connect-%d\r\n\r\n", n)
	if upstream != nil {
		go func() { _, _ = io.Copy(upstream, client); _ = upstream.Close() }()
		go func() { _, _ = io.Copy(client, upstream); _ = client.Close() }()
		return
	}
	decrypted := tls.Server(client, &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return a.ca.leaf(apiHost) }})
	if !a.innerLn.Hand(decrypted) {
		_ = decrypted.Close()
	}
}

func (a *standinAirlock) connectsSeen() []seenConnect {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.connects)
}

func startEcho(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return listener.Addr().String()
}

const halfCloserGreeting = "the server speaks first and then half-closes\n"

type halfCloser struct {
	addr string
	read chan string
}

func startHalfCloser(t *testing.T) *halfCloser {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	h := &halfCloser{addr: listener.Addr().String(), read: make(chan string, 4)}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(time.Minute))
				_, _ = io.WriteString(conn, halfCloserGreeting)
				_ = conn.(*net.TCPConn).CloseWrite()
				got, _ := io.ReadAll(conn)
				h.read <- string(got)
			}()
		}
	}()
	return h
}

func gunzip(t *testing.T, body []byte) []byte {
	t.Helper()
	reader, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("the answer %q is no gzip: %v", body, err)
	}
	plain, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	return plain
}

func startSilent(t *testing.T) (string, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	heard := make(chan string, 8)
	var mu sync.Mutex
	var held []net.Conn
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			_ = c.Close()
		}
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, conn)
			mu.Unlock()
			go func() {
				read, err := io.ReadAll(conn)
				if err != nil {
					return
				}
				select {
				case heard <- string(read):
				default:
				}
			}()
		}
	}()
	return listener.Addr().String(), heard
}

func TestASlowAnswerReachesTheCallerAsGitHubSendsIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+apiHost+"/repos/"+scratchRepo+"/pulls/7/files", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+directToken)
	req.Header.Set("X-Test-Call", "slow")
	req.Header.Set(slowBodyHeader, "yes")
	half := len(standinListBody) / 2
	first, rest := make(chan string, 1), make(chan string, 1)
	go func() {
		defer close(rest)
		resp, err := r.readsClient().Do(req)
		if err != nil {
			first <- "error: " + err.Error()
			return
		}
		defer resp.Body.Close()
		head := make([]byte, half)
		if _, err := io.ReadFull(resp.Body, head); err != nil {
			first <- "error: " + err.Error()
			return
		}
		first <- string(head)
		tail, _ := io.ReadAll(resp.Body)
		rest <- string(tail)
	}()
	select {
	case got := <-first:
		if got != standinListBody[:half] {
			t.Fatalf("the caller read %q first, want GitHub's first %d bytes %q", got, half, standinListBody[:half])
		}
	case <-time.After(10 * time.Second):
		t.Fatal("GitHub's first bytes did not reach the caller within 10 s while GitHub held the rest of its answer")
	}
	r.github.releaseSlow()
	if got := receive(t, "the rest of the slow answer", rest); got != standinListBody[half:] {
		t.Fatalf("the caller read %q after GitHub sent the rest, want %q", got, standinListBody[half:])
	}
}

func TestAHalfClosedTunnelToAHostThatNeverAnswersEndsAtTheIdleLimit(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	conn, reader, resp := connectRaw(t, r.proxyURL.Host, silentHost+":443", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT answered %d", resp.StatusCode)
	}
	if _, err := io.WriteString(conn, "the caller's last words\n"); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if heard := receive(t, "the caller's words and half-close at the host that never answers", r.silentHeard); heard != "the caller's last words\n" {
		t.Fatalf("the host that never answers read %q before the half-close, want the caller's words", heard)
	}
	r.clock.AwaitArmedWhere(t, "the idle limit of both ends of the tunnel", func(armed []time.Time) bool { return len(armed) >= 2 })
	r.clock.Advance(time.Hour)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(reader); err != nil {
		t.Fatalf("an hour with no byte after the caller's half-close, the tunnel to a host that never answers still held the caller: %v", err)
	}
}

func TestABlockedStandardOutputHoldsNoChosenCallAndNoReadOfTheLog(t *testing.T) {
	t.Parallel()
	out := &blockedWriter{started: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() { close(out.release) })
	b := newSwitchboard(clocktest.New(time.Now()), []string{scratchRepo}, out)
	armed := make(chan *refusal, 1)
	go func() {
		_, refused := b.arm(arming{Kind: kindUnknown, Repo: scratchRepo, Number: 8})
		armed <- refused
	}()
	select {
	case refused := <-armed:
		if refused != nil {
			t.Fatal(refused.reason)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the arming waited on the blocked standard output")
	}
	decided := make(chan decision, 1)
	go func() {
		decided <- b.plan(call{kind: callMerge, repo: scratchRepo, number: 8}, http.MethodPut, "/repos/"+scratchRepo+"/pulls/8/merge", false)
	}()
	select {
	case d := <-decided:
		if !d.refused {
			t.Fatalf("the first merge call was decided %+v, want it refused", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the first merge call of the chosen pull request waited on the blocked standard output, so its 405 could come after the caller gave up")
	}
	logged := make(chan [][]byte, 1)
	go func() { logged <- b.log() }()
	select {
	case lines := <-logged:
		if len(lines) != 2 {
			t.Fatalf("GET /log answered %d lines, want the arming and the refused merge call", len(lines))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a read of the log waited on the blocked standard output")
	}
}
