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
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
)

const (
	scratchRepo      = "cybermonklabs/merge-queue-spike"
	apiHost          = "api.github.com"
	otherHost        = "other.example"
	directToken      = "ghs_direct_read_token"
	placeholderToken = "ghs_airlock_placeholder"
	realToken        = "ghs_real_installation_token"
	proxyUser        = "airlock"
	proxyPassword    = "grant-password"
)

// wantProxyAuthorization is the Proxy-Authorization a Go client sends for a proxy URL with
// proxyUser and proxyPassword, as brokertokens.Client.HTTPClient's grant URL makes it send.
var wantProxyAuthorization = "Basic " + base64.StdEncoding.EncodeToString([]byte(proxyUser+":"+proxyPassword))

// rig is the proxy between a stand-in GitHub and its callers, with a stand-in airlock as its
// upstream proxy, and an echo server as a host that is not GitHub.
type rig struct {
	clock    *clocktest.Fake
	start    time.Time
	github   *standinGitHub
	airlock  *standinAirlock
	proxy    *proxy
	proxyURL *url.URL
	control  string
	proxyCA  *authority
	stdout   *lockedBuffer
	calls    int
	mu       sync.Mutex
}

// lockedBuffer is the proxy's standard output in a test.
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

func newRig(t *testing.T) *rig {
	t.Helper()
	githubCA, err := newAuthority([]string{apiHost}, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	airlockCA, err := newAuthority([]string{apiHost}, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	proxyCA, err := newAuthority([]string{apiHost}, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	github := &standinGitHub{}
	githubServer := httptest.NewUnstartedServer(github)
	leaf, err := githubCA.leaf(apiHost)
	if err != nil {
		t.Fatal(err)
	}
	githubServer.TLS = &tls.Config{Certificates: []tls.Certificate{*leaf}}
	githubServer.StartTLS()
	t.Cleanup(githubServer.Close)
	echo := startEcho(t)
	routes := map[string]string{apiHost + ":443": githubServer.Listener.Addr().String(), otherHost + ":443": echo, apiHost + ":80": echo}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if routed, ok := routes[addr]; ok {
			addr = routed
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	airlock := newStandinAirlock(t, airlockCA, githubCA.pool(), dial)
	airlockServer := httptest.NewServer(airlock)
	t.Cleanup(airlockServer.Close)
	airlockURL, _ := url.Parse(airlockServer.URL)
	start := time.Now()
	fake := clocktest.New(start)
	stdout := &lockedBuffer{}
	switches := newSwitchboard(fake, []string{scratchRepo}, stdout)
	p := newProxy(config{
		interceptHosts: map[string]bool{apiHost: true},
		upstream:       airlockURL,
		upstreamRoots:  airlockCA.pool(),
		githubRoots:    githubCA.pool(),
		dial:           dial,
		clock:          fake,
	}, proxyCA, switches)
	t.Cleanup(p.close)
	proxyServer := httptest.NewServer(p)
	t.Cleanup(proxyServer.Close)
	controlServer := httptest.NewServer(switches.control(proxyCA.certPEM))
	t.Cleanup(controlServer.Close)
	proxyURL, _ := url.Parse(proxyServer.URL)
	return &rig{clock: fake, start: start, github: github, airlock: airlock, proxy: p, proxyURL: proxyURL, control: controlServer.URL, proxyCA: proxyCA, stdout: stdout}
}

// readsClient is a client as Dispatch's reads make one (githubapp.New's own transport, a clone of
// http.DefaultTransport, under HTTPS_PROXY): no proxy credential, and HTTP/2 offered. It keeps
// GitHub's bytes as they come: it asks for gzip itself where a call asks for it.
func (r *rig) readsClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(r.proxyURL)
	transport.TLSClientConfig = &tls.Config{RootCAs: r.proxyCA.pool()}
	transport.DisableCompression = true
	return &http.Client{Transport: transport}
}

// writesClient is a client as brokertokens.Client.HTTPClient makes one: the grant's proxy URL with
// its user and password, HTTP/1.1 alone, and the roots of DISPATCH_BROKER_CA_FILE, which in the
// rehearsal hold the proxy's CA.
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
	transport.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, answer *http.Response) error {
		if connectAnswer != nil {
			*connectAnswer = *answer
		}
		if answer.StatusCode != http.StatusOK {
			return fmt.Errorf("the proxy refused the CONNECT: %s", answer.Status)
		}
		return nil
	}
	return &http.Client{Transport: transport}
}

// apiCall is one call to GitHub's API, as the worker could send it.
type apiCall struct {
	name    string
	method  string
	uri     string
	body    string
	gzip    bool
	headers map[string]string
}

// answer is what a caller received.
type answer struct {
	status int
	header http.Header
	body   []byte
	err    error
}

// send sends c with the worker's usual fields and a field naming the call for the stand-in's
// record, and answers the call's id and what the caller received.
func (r *rig) send(ctx context.Context, client *http.Client, c apiCall, token string) (string, answer) {
	r.mu.Lock()
	r.calls++
	id := strconv.Itoa(r.calls)
	r.mu.Unlock()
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
	resp, err := client.Do(req)
	if err != nil {
		return id, answer{err: err}
	}
	defer resp.Body.Close()
	read, err := io.ReadAll(resp.Body)
	return id, answer{status: resp.StatusCode, header: resp.Header, body: read, err: err}
}

func (r *rig) sendAsync(client *http.Client, c apiCall, token string) (<-chan answer, <-chan string) {
	answers, ids := make(chan answer, 1), make(chan string, 1)
	go func() {
		id, got := r.send(context.Background(), client, c, token)
		ids <- id
		answers <- got
	}()
	return answers, ids
}

// requirePassesUnchanged sends c and requires that the stand-in GitHub received it as it was sent
// and that the caller received the stand-in's answer as it was written: status, the fields that
// matter and every byte of the body. viaAirlock says the call went through the stand-in airlock,
// which swaps its placeholder token for the real one as the real airlock does.
func (r *rig) requirePassesUnchanged(t *testing.T, client *http.Client, c apiCall, token string, viaAirlock bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	id, got := r.send(ctx, client, c, token)
	if got.err != nil {
		t.Fatalf("%s (%s %s) did not pass: %v", c.name, c.method, c.uri, got.err)
	}
	seen, ok := r.github.find(id)
	if !ok {
		t.Fatalf("%s (%s %s): the stand-in GitHub never received the call; the caller got %d %q", c.name, c.method, c.uri, got.status, got.body)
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
	if got.status != seen.status {
		t.Fatalf("%s: the caller received status %d, the stand-in GitHub answered %d", c.name, got.status, seen.status)
	}
	if !bytes.Equal(got.body, seen.answered) {
		t.Fatalf("%s: the caller received a body that differs from the stand-in GitHub's:\n got  %q\n want %q", c.name, got.body, seen.answered)
	}
	for _, name := range []string{"Content-Type", "Content-Encoding", "Etag", "Last-Modified", "Link", "X-Github-Request-Id", "X-Ratelimit-Remaining", "X-Standin"} {
		if !slices.Equal(got.header.Values(name), seen.answerHeader.Values(name)) {
			t.Fatalf("%s: the caller received %s %q, the stand-in GitHub answered %q", c.name, name, got.header.Values(name), seen.answerHeader.Values(name))
		}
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

func (r *rig) log(t *testing.T) []entry {
	t.Helper()
	resp, err := http.Get(r.control + "/log")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var entries []entry
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		var e entry
		if err := json.Unmarshal(scanner.Bytes(), &e); err != nil {
			t.Fatalf("a log line %q is no JSON object: %v", scanner.Text(), err)
		}
		entries = append(entries, e)
	}
	return entries
}

// requireCalls requires that the log's call-changed lines are exactly one for each of want, in
// any order. A line matches a want by its kind, number, method, path, action and status, and by
// the start of its detail.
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

// Calls that every switch for #7 of the scratch repository must pass unchanged.
var (
	otherMemberRead = apiCall{name: "another member's read", method: http.MethodGet, uri: "/repos/" + scratchRepo + "/pulls/8", gzip: true,
		headers: map[string]string{"If-None-Match": `W/"stale"`}}
	otherRepoRead = apiCall{name: "the same read for another repository", method: http.MethodGet, uri: "/repos/cybermonklabs/legion/pulls/7", gzip: true,
		headers: map[string]string{"If-None-Match": `W/"stale"`}}
	thirdRepoRead = apiCall{name: "the same read for a third repository", method: http.MethodGet, uri: "/repos/theorem-labs/agent-infra/pulls/7"}
	otherPathRead = apiCall{name: "another path of the same pull request", method: http.MethodGet, uri: "/repos/" + scratchRepo + "/pulls/7/files?per_page=100", gzip: true}
	graphQLCall   = apiCall{name: "a GraphQL call", method: http.MethodPost, uri: "/graphql", body: `{"query":"query{repository(owner:\"cybermonklabs\",name:\"merge-queue-spike\"){pullRequest(number:7){mergeable}}}"}`}
)

func pullRead(repo string, number int) apiCall {
	return apiCall{name: fmt.Sprintf("the read of %s#%d", repo, number), method: http.MethodGet, uri: fmt.Sprintf("/repos/%s/pulls/%d", repo, number)}
}

func mergeCall(repo string, number int) apiCall {
	return apiCall{name: fmt.Sprintf("the merge call of %s#%d", repo, number), method: http.MethodPut, uri: fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, number),
		body: fmt.Sprintf(`{"merge_method":"squash","sha":"%040d"}`, number)}
}

func TestWithholdHoldsOnlyTheChosenReadUntilItsWindowEnds(t *testing.T) {
	r := newRig(t)
	armed := r.arm(t, `{"kind":"withhold","repo":"cybermonklabs/merge-queue-spike","number":7}`)
	if armed.Duration != defaultWindow.String() {
		t.Fatalf("a withhold switch armed with no duration holds for %s, want %s", armed.Duration, defaultWindow)
	}
	reads := r.readsClient()
	held := pullRead(scratchRepo, 7)
	heldAnswer, heldID := r.sendAsync(reads, held, directToken)
	// Two timers: the switch's end and the read's hold, both when the window ends.
	deadlines := r.clock.AwaitArmed(t, "the held read of #7", 2)
	for _, deadline := range deadlines {
		if want := r.start.Add(defaultWindow); !deadline.Equal(want) {
			t.Fatalf("the read is held until %v, want %v: 10 minutes after the first matching read", deadline, want)
		}
	}
	spelled := pullRead("CyberMonkLabs/Merge-Queue-Spike", 7)
	spelledAnswer, spelledID := r.sendAsync(reads, spelled, directToken)
	r.clock.AwaitArmedCountAt(t, "the held reads of #7 in either spelling of the repository", r.start.Add(defaultWindow), 3)
	if n := r.github.count(http.MethodGet, held.uri) + r.github.count(http.MethodGet, spelled.uri); n != 0 {
		t.Fatalf("the stand-in GitHub received %d held reads before the window ended", n)
	}

	writes := r.writesClient(proxyPassword, nil)
	for _, c := range []apiCall{otherMemberRead, otherRepoRead, thirdRepoRead, otherPathRead, graphQLCall} {
		r.requirePassesUnchanged(t, reads, c, directToken, false)
	}
	r.requirePassesUnchanged(t, writes, mergeCall(scratchRepo, 7), placeholderToken, true)
	r.requirePassesUnchanged(t, writes, pullRead("cybermonklabs/legion", 7), placeholderToken, true)
	select {
	case got := <-heldAnswer:
		t.Fatalf("the held read was answered before its window ended: %d %q %v", got.status, got.body, got.err)
	default:
	}

	r.clock.Advance(defaultWindow)
	for _, c := range []struct {
		call    apiCall
		answers <-chan answer
		ids     <-chan string
	}{{held, heldAnswer, heldID}, {spelled, spelledAnswer, spelledID}} {
		got, id := <-c.answers, <-c.ids
		if got.err != nil {
			t.Fatalf("%s after its window: %v", c.call.name, got.err)
		}
		seen, ok := r.github.find(id)
		if !ok {
			t.Fatalf("%s: the stand-in GitHub never received it after its window", c.call.name)
		}
		if got.status != seen.status || !bytes.Equal(got.body, seen.answered) {
			t.Fatalf("%s after its window answered %d %q, want GitHub's %d %q", c.call.name, got.status, got.body, seen.status, seen.answered)
		}
	}
	r.requirePassesUnchanged(t, reads, held, directToken, false)

	holdUntil := r.start.Add(defaultWindow).UTC().Format(logTime)
	spelledPath := "/repos/CyberMonkLabs/Merge-Queue-Spike/pulls/7"
	heldFor := defaultWindow.Seconds()
	entries := r.log(t)
	requireCalls(t, entries, []entry{
		{Method: http.MethodGet, Path: held.uri, Kind: kindWithhold, Number: 7, Action: actionWithheld, HeldUntil: holdUntil},
		{Method: http.MethodGet, Path: spelledPath, Kind: kindWithhold, Number: 7, Action: actionWithheld, HeldUntil: holdUntil},
		{Method: http.MethodGet, Path: held.uri, Kind: kindWithhold, Number: 7, Action: actionReleased, HeldFor: &heldFor, Detail: "the window ended"},
		{Method: http.MethodGet, Path: spelledPath, Kind: kindWithhold, Number: 7, Action: actionReleased, HeldFor: &heldFor, Detail: "the window ended"},
	})
	if ended := endedLines(entries); len(ended) != 1 || ended[0].Reason != reasonWindowEnded || ended[0].Switch != armed.ID || ended[0].Time != holdUntil {
		t.Fatalf("the switch-ended lines are %+v, want one for switch %d, window-ended at %s", ended, armed.ID, holdUntil)
	}
}

func TestWithholdReleasesItsReadsWhenDisarmedAndSendsNoneWhoseCallerLeft(t *testing.T) {
	r := newRig(t)
	armed := r.arm(t, `{"kind":"withhold","repo":"cybermonklabs/merge-queue-spike","number":7,"duration":"1h"}`)
	reads := r.readsClient()
	ctx, leave := context.WithCancel(t.Context())
	left := make(chan answer, 1)
	go func() {
		_, got := r.send(ctx, reads, pullRead(scratchRepo, 7), directToken)
		left <- got
	}()
	r.clock.AwaitArmed(t, "the read whose caller leaves, and the switch's end", 2)
	leave()
	if got := <-left; got.err == nil {
		t.Fatalf("the read whose caller left was answered %d", got.status)
	}
	r.clock.AwaitArmedWhere(t, "the left read's hold ended", func(armed []time.Time) bool { return len(armed) == 1 })
	released, _ := r.sendAsync(reads, pullRead(scratchRepo, 7), directToken)
	r.clock.AwaitArmed(t, "the read the disarming releases", 2)
	request, err := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s/switches/%d", r.control, armed.ID), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("disarm: %v %v", resp, err)
	}
	resp.Body.Close()
	if got := <-released; got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the read released at the disarming answered %d %v", got.status, got.err)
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
	if ended := endedLines(entries); len(ended) != 1 || ended[0].Reason != reasonDisarmed || ended[0].Switch != armed.ID {
		t.Fatalf("the switch-ended lines are %+v, want one for switch %d, disarmed", ended, armed.ID)
	}
	if n := r.clock.Arms(); len(r.clock.Armed()) != 0 {
		t.Fatalf("after the disarming %d timers of %d stay armed, want none: the switch's end stops", len(r.clock.Armed()), n)
	}
}

func endedLines(entries []entry) []entry {
	var ended []entry
	for _, e := range entries {
		if e.Event == eventEnded {
			ended = append(ended, e)
		}
	}
	return ended
}

func TestUnknownAnswersNullForTheChosenReadAndRefusesItsFirstMergeCall(t *testing.T) {
	r := newRig(t)
	r.arm(t, `{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":7}`)
	reads := r.readsClient()
	writes := r.writesClient(proxyPassword, nil)
	path := "/repos/" + scratchRepo + "/pulls/7"

	// GitHub would answer a read with a matching If-None-Match 304 and no body, so the switch
	// drops it and answers a body of its own.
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
	id, got = r.send(t.Context(), writes, pullRead(scratchRepo, 7), placeholderToken)
	if got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the chosen read through the airlock answered %d %v", got.status, got.err)
	}
	requireNullMergeable(t, "the chosen read through the airlock", got.body, standinPullBody(scratchRepo, 7), got.header)
	if seen, ok := r.github.find(id); !ok || seen.header.Get("Authorization") != "Bearer "+realToken {
		t.Fatalf("the chosen read through the airlock reached the stand-in GitHub as %+v", seen)
	}

	for _, c := range []apiCall{otherMemberRead, otherRepoRead, thirdRepoRead, otherPathRead, graphQLCall} {
		r.requirePassesUnchanged(t, reads, c, directToken, false)
	}
	r.requirePassesUnchanged(t, writes, otherRepoRead, placeholderToken, true)
	r.requirePassesUnchanged(t, writes, mergeCall("cybermonklabs/legion", 7), placeholderToken, true)
	r.requirePassesUnchanged(t, writes, mergeCall(scratchRepo, 8), placeholderToken, true)

	merge := mergeCall(scratchRepo, 7)
	_, got = r.send(t.Context(), writes, merge, placeholderToken)
	if got.err != nil || got.status != http.StatusMethodNotAllowed || string(got.body) != notMergeableBody ||
		got.header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("the first merge call of #7 answered %d %q %v, want GitHub's 405", got.status, got.body, got.err)
	}
	if n := r.github.count(http.MethodPut, merge.uri); n != 0 {
		t.Fatalf("the stand-in GitHub received the refused merge call %d times", n)
	}
	r.requirePassesUnchanged(t, writes, merge, placeholderToken, true)
	r.requirePassesUnchanged(t, writes, merge, placeholderToken, true)
	if n := r.github.count(http.MethodPut, merge.uri); n != 2 {
		t.Fatalf("the stand-in GitHub received %d merge calls of #7, want the second and the third", n)
	}

	requireCalls(t, r.log(t), []entry{
		{Method: http.MethodGet, Path: path, Kind: kindUnknown, Number: 7, Action: actionMergeableNull, Status: http.StatusOK,
			Detail: `dropped the request's If-None-Match; set "mergeable" from true to null`},
		{Method: http.MethodGet, Path: path, Kind: kindUnknown, Number: 7, Action: actionMergeableNull, Status: http.StatusOK, Detail: `set "mergeable" from true to null`},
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

func TestOtherHostsAndPortsAreTunnelsOfBytes(t *testing.T) {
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
		{"the API host on another port", apiHost + ":80", ""},
	} {
		conn, err := net.Dial("tcp", r.proxyURL.Host)
		if err != nil {
			t.Fatal(err)
		}
		connect := "CONNECT " + c.target + " HTTP/1.1\r\nHost: " + c.target + "\r\n"
		if c.authorization != "" {
			connect += "Proxy-Authorization: " + c.authorization + "\r\n"
		}
		if _, err := io.WriteString(conn, connect+"\r\n"); err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(conn)
		resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: CONNECT answered %v %v", c.name, resp, err)
		}
		payload := "GET /repos/" + scratchRepo + "/pulls/7 HTTP/1.1\r\n\x00\x01 not TLS, bytes the proxy must not read\r\n\r\n"
		if _, err := io.WriteString(conn, payload); err != nil {
			t.Fatal(err)
		}
		echoed := make([]byte, len(payload))
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if _, err := io.ReadFull(reader, echoed); err != nil || string(echoed) != payload {
			t.Fatalf("%s: the tunnel carried back %q, %v, want the bytes sent", c.name, echoed, err)
		}
		_ = conn.Close()
	}
	connects := r.airlock.connectsSeen()
	if len(connects) != 1 || connects[0].target != otherHost+":443" || !slices.Equal(connects[0].authorization, []string{wantProxyAuthorization}) {
		t.Fatalf("the stand-in airlock received %+v, want the one CONNECT to %s with %q", connects, otherHost+":443", wantProxyAuthorization)
	}
	requireCalls(t, r.log(t), nil)
	if r.clock.Arms() != 0 {
		t.Fatal("a tunnel's bytes were held as a read")
	}
}

func TestTheUpstreamRefusalOfACONNECTReachesTheCaller(t *testing.T) {
	r := newRig(t)
	var refusal http.Response
	client := r.writesClient("a-password-the-airlock-refuses", &refusal)
	_, got := r.send(t.Context(), client, mergeCall(scratchRepo, 7), placeholderToken)
	if got.err == nil {
		t.Fatalf("a refused CONNECT answered %d", got.status)
	}
	if refusal.StatusCode != http.StatusProxyAuthRequired || refusal.Header.Get("Cipher-Proxy-Code") != "PROXY_AUTH_REQUIRED" ||
		refusal.Header.Get("Proxy-Authenticate") != `Basic realm="airlock"` {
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
}

func TestTheControlListenerRefusesArmingsItCannotKeep(t *testing.T) {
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
	} {
		resp, err := http.Post(r.control+"/switches", "application/json", strings.NewReader(c.body))
		if err != nil {
			t.Fatal(err)
		}
		read, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.status {
			t.Fatalf("arming %s answered %d %s, want %d", c.body, resp.StatusCode, read, c.status)
		}
	}
	resp, err := http.Get(r.control + "/switches")
	if err != nil {
		t.Fatal(err)
	}
	var views []switchView
	if err := json.NewDecoder(resp.Body).Decode(&views); err != nil || len(views) != 1 || views[0].Kind != kindUnknown || views[0].Number != 7 {
		t.Fatalf("the armed switches are %+v, %v; want the one unknown switch", views, err)
	}
	resp.Body.Close()
	request, _ := http.NewRequest(http.MethodDelete, r.control+"/switches/99", nil)
	if resp, err := http.DefaultClient.Do(request); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disarming an unknown switch answered %v %v, want 404", resp, err)
	}
	request, _ = http.NewRequest(http.MethodDelete, r.control+"/switches", nil)
	if resp, err := http.DefaultClient.Do(request); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("disarming every switch answered %v %v", resp, err)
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

// The rehearsal's proof harness reads the log. This test reads GET /log after each event and
// each action, requires every field of each new line, and requires that standard output holds
// the same lines.
func TestTheLogHasOneLineForEachEventWithItsFields(t *testing.T) {
	r := newRig(t)
	at := func(d time.Duration) string { return r.start.Add(d).UTC().Format(logTime) }
	read := 0
	newLines := func(t *testing.T, n int) []map[string]any {
		t.Helper()
		resp, err := http.Get(r.control + "/log")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.Header.Get("Content-Type") != "application/x-ndjson" {
			t.Fatalf("GET /log answered Content-Type %q", resp.Header.Get("Content-Type"))
		}
		if string(body) != r.stdout.String() {
			t.Fatalf("GET /log answered\n%s\nand standard output holds\n%s", body, r.stdout.String())
		}
		lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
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

	withhold := r.arm(t, `{"kind":"withhold","repo":"cybermonklabs/merge-queue-spike","number":7}`)
	requireLine(t, newLines(t, 1)[0], base(0, eventArmed, withhold.ID, kindWithhold, 7, map[string]any{"duration": "10m0s"}))

	read7 := pullRead(scratchRepo, 7)
	held, _ := r.sendAsync(reads, read7, directToken)
	r.clock.AwaitArmed(t, "the held read and the switch's end", 2)
	requireLine(t, newLines(t, 1)[0], base(0, eventChanged, withhold.ID, kindWithhold, 7, map[string]any{
		"method": http.MethodGet, "path": read7.uri, "action": actionWithheld, "held_until": at(defaultWindow)}))

	r.clock.Advance(defaultWindow)
	if got := <-held; got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the held read answered %d %v after its window", got.status, got.err)
	}
	lines := newLines(t, 2)
	slices.SortFunc(lines, func(a, b map[string]any) int { return strings.Compare(a["event"].(string), b["event"].(string)) })
	requireLine(t, lines[0], base(defaultWindow, eventChanged, withhold.ID, kindWithhold, 7, map[string]any{
		"method": http.MethodGet, "path": read7.uri, "action": actionReleased, "held_for": defaultWindow.Seconds(), "detail": "the window ended"}))
	requireLine(t, lines[1], base(defaultWindow, eventEnded, withhold.ID, kindWithhold, 7, map[string]any{"reason": reasonWindowEnded}))

	unknown := r.arm(t, `{"kind":"unknown","repo":"cybermonklabs/merge-queue-spike","number":8}`)
	requireLine(t, newLines(t, 1)[0], base(defaultWindow, eventArmed, unknown.ID, kindUnknown, 8, nil))

	read8 := pullRead(scratchRepo, 8)
	if _, got := r.send(t.Context(), reads, read8, directToken); got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the read of #8 answered %d %v", got.status, got.err)
	}
	requireLine(t, newLines(t, 1)[0], base(defaultWindow, eventChanged, unknown.ID, kindUnknown, 8, map[string]any{
		"method": http.MethodGet, "path": read8.uri, "action": actionMergeableNull, "status": float64(http.StatusOK),
		"detail": `set "mergeable" from true to null and dropped the answer's ETag and Last-Modified`}))

	merge8 := mergeCall(scratchRepo, 8)
	if _, got := r.send(t.Context(), writes, merge8, placeholderToken); got.err != nil || got.status != http.StatusMethodNotAllowed {
		t.Fatalf("the first merge call of #8 answered %d %v", got.status, got.err)
	}
	requireLine(t, newLines(t, 1)[0], base(defaultWindow, eventChanged, unknown.ID, kindUnknown, 8, map[string]any{
		"method": http.MethodPut, "path": merge8.uri, "action": actionRefused, "status": float64(http.StatusMethodNotAllowed)}))

	if _, got := r.send(t.Context(), writes, merge8, placeholderToken); got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the second merge call of #8 answered %d %v", got.status, got.err)
	}
	requireLine(t, newLines(t, 1)[0], base(defaultWindow, eventChanged, unknown.ID, kindUnknown, 8, map[string]any{
		"method": http.MethodPut, "path": merge8.uri, "action": actionPassed, "status": float64(http.StatusOK)}))

	request, _ := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s/switches/%d", r.control, unknown.ID), nil)
	resp, err := http.DefaultClient.Do(request)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("disarm: %v %v", resp, err)
	}
	resp.Body.Close()
	requireLine(t, newLines(t, 1)[0], base(defaultWindow, eventEnded, unknown.ID, kindUnknown, 8, map[string]any{"reason": reasonDisarmed}))
}

// standinGitHub answers as GitHub's REST API does for the calls the tests send, and records each
// call it received and each byte it answered.
type standinGitHub struct {
	mu   sync.Mutex
	seen []seenCall
}

type seenCall struct {
	id           string
	method       string
	uri          string
	header       http.Header
	body         []byte
	status       int
	answerHeader http.Header
	answered     []byte
}

func standinETag(path string) string { return `W/"etag-` + path + `"` }

// standinPullBody is the stand-in's pull request, with white space around "mergeable" that a
// rewrite must keep.
func standinPullBody(repo string, number int) string {
	return fmt.Sprintf(`{"url":"https://api.github.com/repos/%s/pulls/%d","number":%d,"state":"open","head": {"sha":"%040d"},"mergeable" : true ,"mergeable_state":"clean","title":"pull %d of %s"}`,
		repo, number, number, number, number, repo)
}

func (g *standinGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	status, answer := http.StatusOK, ""
	parts := strings.Split(r.URL.Path, "/")
	h := w.Header()
	switch authorization := r.Header.Get("Authorization"); {
	case authorization != "Bearer "+directToken && authorization != "Bearer "+realToken:
		status, answer = http.StatusUnauthorized, `{"message":"Bad credentials","status":"401"}`
	case r.Method == http.MethodGet && len(parts) == 6 && parts[1] == "repos" && parts[4] == "pulls":
		number, _ := strconv.Atoi(parts[5])
		answer = standinPullBody(parts[2]+"/"+parts[3], number)
		h.Set("ETag", standinETag(r.URL.Path))
		h.Set("Last-Modified", "Fri, 01 Jan 2027 00:00:00 GMT")
		if r.Header.Get("If-None-Match") == standinETag(r.URL.Path) {
			status, answer = http.StatusNotModified, ""
		}
	case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/merge"):
		answer = `{"sha":"merged","merged":true,"message":"Pull Request successfully merged"}`
	case r.Method == http.MethodPost && r.URL.Path == "/graphql":
		answer = `{"data":{"repository":{"pullRequest":{"mergeable":"MERGEABLE"}}}}`
	default:
		answer = `[{"filename":"a.go","status":"modified"}]`
		h.Set("Link", `<https://api.github.com/next>; rel="next"`)
	}
	g.mu.Lock()
	id := r.Header.Get("X-Test-Call")
	h.Set("X-GitHub-Request-Id", "standin-"+id)
	g.mu.Unlock()
	h.Set("X-RateLimit-Remaining", "4999")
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
		h.Set("Content-Length", strconv.Itoa(len(written)))
	}
	g.mu.Lock()
	g.seen = append(g.seen, seenCall{id: id, method: r.Method, uri: r.RequestURI, header: r.Header.Clone(), body: body, status: status, answerHeader: h.Clone(), answered: written})
	g.mu.Unlock()
	w.WriteHeader(status)
	_, _ = w.Write(written)
}

func (g *standinGitHub) find(id string) (seenCall, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, seen := range g.seen {
		if seen.id == id {
			return seen, true
		}
	}
	return seenCall{}, false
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

// standinAirlock is a CONNECT proxy as the secrets broker's airlock is one: it requires its
// Proxy-Authorization, opens the TLS of api.github.com with a leaf of its own CA, swaps its
// placeholder token for the real one and forwards each call to the stand-in GitHub, and carries
// any other host as bytes.
type standinAirlock struct {
	ca      *authority
	dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	inner   *http.Server
	innerLn *chanListener

	mu       sync.Mutex
	connects []seenConnect
}

type seenConnect struct {
	target        string
	authorization []string
}

func newStandinAirlock(t *testing.T, ca *authority, githubRoots *x509.CertPool, dial func(ctx context.Context, network, addr string) (net.Conn, error)) *standinAirlock {
	a := &standinAirlock{ca: ca, dial: dial, innerLn: newChanListener()}
	forward := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(&url.URL{Scheme: "https", Host: apiHost})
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
	a.mu.Unlock()
	if !slices.Equal(authorization, []string{wantProxyAuthorization}) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="airlock"`)
		w.Header().Set("Cipher-Proxy-Code", "PROXY_AUTH_REQUIRED")
		http.Error(w, "the stand-in airlock refuses this proxy password", http.StatusProxyAuthRequired)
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
	_, _ = io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n")
	if upstream != nil {
		splice(client, upstream)
		return
	}
	decrypted := tls.Server(client, &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return a.ca.leaf(apiHost) }})
	if !a.innerLn.hand(decrypted) {
		_ = decrypted.Close()
	}
}

func (a *standinAirlock) connectsSeen() []seenConnect {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.connects)
}

// startEcho starts a TCP server that writes back each byte it reads.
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
