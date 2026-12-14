//go:build e2e

package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	liveOpenAPIPath      = "/api/v2/openapi"
	liveOpenAPIRenderLog = "dispatch: rendered the /api/v2 OpenAPI document"
	liveOpenAPIAudience  = "dispatch-openapi-document-e2e"
	liveOpenAPISubject   = "system:serviceaccount:openapi-proof:reader"
	e2eCanonicalHost     = "a.example.test"
)

// TestOpenAPIDocumentLive proves discovery, credential admission and the two route indexes on
// real Dispatch processes. A missing input fails the proof rather than skipping a subtest.
func TestOpenAPIDocumentLive(t *testing.T) {
	if strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv)) == "" {
		t.Fatalf("%s is required", storetest.DatabaseURLEnv)
	}
	head := openAPILiveBinary(t, e2eDispatchBinEnv)
	base := openAPILiveBinary(t, e2eBaseBinEnv)
	t.Setenv(e2eIssuerBinEnv, openAPILiveBinary(t, e2eIssuerBinEnv))
	t.Setenv(e2eDispatchBinEnv, head)
	t.Run("document", func(t *testing.T) { proveOpenAPIDocument(t, head) })
	t.Run("introspection", func(t *testing.T) { proveOpenAPIIntrospection(t, head, base) })
	t.Run("index-docs", func(t *testing.T) { proveOpenAPIIndexDocs(t, head, base) })
}

// openAPILiveBinary resolves a required executable before child processes change directory.
func openAPILiveBinary(t *testing.T, setting string) string {
	t.Helper()
	raw := os.Getenv(setting)
	if raw == "" {
		t.Fatalf("%s must name a built executable", setting)
	}
	path, err := filepath.Abs(raw)
	if err != nil {
		t.Fatalf("%s: %v", setting, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("%s: %v", setting, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("%s=%s is not an executable file", setting, path)
	}
	return path
}

// startOpenAPILive starts a real server on its own database and leaves the store open for setup.
func startOpenAPILive(t *testing.T, binary string, settings map[string]string, hooks bool) (*dispatchProcess, *store.Store) {
	t.Helper()
	database := storetest.Open(t)
	without := []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"}
	if !hooks {
		without = append(without, "DISPATCH_TEST_HOOKS", "DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY")
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Binary: binary, Env: settings, Without: without,
	})
	process.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("output of %s:\n%s", binary, process.Output.String())
		}
	})
	return process, database
}

// openAPILiveClient reads the wire representation and redirects, never following or decoding them.
func openAPILiveClient(t *testing.T, from string) *http.Client {
	t.Helper()
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}}
	transport := &http.Transport{DialContext: dialer.DialContext, DisableCompression: true}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{
		Transport: transport, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// readOpenAPILive sends the requested headers unchanged and preserves the route name in failures.
func readOpenAPILive(t *testing.T, client *http.Client, method, target, host string, header http.Header, body string) serviceDescReply {
	t.Helper()
	var content io.Reader
	if body != "" {
		content = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, target, content)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	for name, values := range header {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	return readServiceDescReply(t, res)
}

// openAPILiveJSON reads a named answer without printing its body, which may carry a minted token.
func openAPILiveJSON[T any](t *testing.T, answer serviceDescReply) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(answer.body, &out); err != nil {
		t.Fatalf("%s: decode JSON answer: %v", answer.request, err)
	}
	return out
}

// openAPILiveNoLink allows the v1 successor link, but never the v2 discovery relation.
func openAPILiveNoLink(t *testing.T, answer serviceDescReply) {
	t.Helper()
	if links := answer.header.Values("Link"); slices.ContainsFunc(links, serviceDescRelation) {
		t.Errorf("%s: Link = %q, want no service-desc relation", answer.request, links)
	}
}

// openAPILiveBodies compares answers byte for byte and reports a compact fingerprint on failure.
func openAPILiveBodies(t *testing.T, description string, got, want []byte) {
	t.Helper()
	if !bytes.Equal(got, want) {
		t.Errorf("%s: got %d bytes (%x), want %d bytes (%x)", description, len(got), sha256.Sum256(got), len(want), sha256.Sum256(want))
	}
}

// openAPILiveCookie sends a session cookie without the attributes that only Set-Cookie carries.
func openAPILiveCookie(cookie *http.Cookie) string {
	return (&http.Cookie{Name: cookie.Name, Value: cookie.Value}).String()
}

// openAPILiveProof copies only the broker credential and its single-use proof for one request.
func openAPILiveProof(t *testing.T, caller *ciphertokentest.Caller, method, target, token string) http.Header {
	t.Helper()
	signed := caller.Signed(t, method, target, token)
	return http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}}
}

// proveOpenAPIDocument checks that each /api/v2 answer links the document once, checks the
// document for both mount sets, and checks that a fresh process serves the same entity tags.
func proveOpenAPIDocument(t *testing.T, head string) {
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	broker.Says("openapi-results", openAPIResultsToken(caller.JKT()))
	settings := map[string]string{
		"DISPATCH_IDENTITY": "cookie", "DISPATCH_SERVER_URL": devSignInOrigin,
		"DISPATCH_DEV_SIGNIN": "1", "DISPATCH_TRUSTED_PROXY_RANGES": "127.0.0.2/32",
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "account-token", e2eAccountToken),
	}
	client := openAPILiveClient(t, "127.0.0.1")
	for _, mount := range []struct {
		name  string
		hooks bool
	}{{"without-hooks", false}, {"with-hooks", true}} {
		t.Run(mount.name, func(t *testing.T) {
			if mount.hooks {
				dispatchSlots.reserve(t, 2)
			}
			process, database := startOpenAPILive(t, head, settings, mount.hooks)
			host := strings.TrimPrefix(devSignInOrigin, "http://")
			index := readOpenAPILive(t, client, http.MethodGet, process.url("/api/v2"), host, nil, "")
			index.requireLink(t)
			index.require(t, http.StatusOK, "")
			plain, zipped := openAPILiveRepresentations(t, client, process, host)
			compareOpenAPILiveInventory(t, index, plain.body, mount.hooks)

			if mount.hooks {
				path, err := committedOpenAPIPath(api.OpenAPIV2DocumentPath)
				if err != nil {
					t.Fatal(err)
				}
				committed, err := openapifiles.Read(path)
				if err != nil {
					t.Fatal(err)
				}
				openAPILiveBodies(t, "hooked server and committed document", plain.body, committed)
				again, _ := startOpenAPILive(t, head, settings, true)
				for _, row := range []struct{ encoding, tag string }{{"", plain.header.Get("ETag")}, {"gzip", zipped.header.Get("ETag")}} {
					answer := readOpenAPILive(t, client, http.MethodGet, again.url(liveOpenAPIPath), host, http.Header{"Accept-Encoding": {row.encoding}}, "")
					answer.require(t, http.StatusOK, "")
					answer.requireLink(t)
					if tag := answer.header.Get("ETag"); tag != row.tag {
						t.Errorf("second hooked process, Accept-Encoding %q: ETag = %q, want %q", row.encoding, tag, row.tag)
					}
				}
				requireOpenAPIRenderOnce(t, again)
			} else {
				boot, err := resolveBootConfig(devSignInEnvironment(settings))
				if err != nil {
					t.Fatal(err)
				}
				recorder := httptest.NewRecorder()
				request := httptest.NewRequest(http.MethodGet, devSignInOrigin+liveOpenAPIPath, nil)
				request.RemoteAddr = "127.0.0.1:12345"
				routerFor(t, boot, routes.AppContextOptions{Store: database, ServerURL: devSignInOrigin}).ServeHTTP(recorder, request)
				if recorder.Code != http.StatusOK {
					t.Fatalf("in-process document = %d: %.512s", recorder.Code, recorder.Body.Bytes())
				}
				openAPILiveBodies(t, "unhooked server and in-process router", plain.body, recorder.Body.Bytes())
				proveOpenAPILinkAnswers(t, client, process, database, caller, host)
			}
			requireOpenAPIRenderOnce(t, process)
		})
	}
}

// requireOpenAPIRenderOnce counts the render line in this child process, not the test router.
func requireOpenAPIRenderOnce(t *testing.T, process *dispatchProcess) {
	t.Helper()
	if count := strings.Count(process.Output.Lines(liveOpenAPIRenderLog), liveOpenAPIRenderLog); count != 1 {
		t.Errorf("process rendered the document %d times, want exactly once", count)
	}
}

// proveOpenAPILinkAnswers reaches the writers outside the route as well as its keyed replay.
func proveOpenAPILinkAnswers(t *testing.T, client *http.Client, process *dispatchProcess, database *store.Store, caller *ciphertokentest.Caller, host string) {
	t.Helper()
	signed := readOpenAPILive(t, client, http.MethodGet, process.url("/auth/_dev/signin?login="+url.QueryEscape(e2ePerson)), host, nil, "")
	signed.require(t, http.StatusFound, "")
	var session *http.Cookie
	for _, cookie := range (&http.Response{Header: signed.header}).Cookies() {
		if cookie.Name == "dsession" && cookie.Value != "" {
			session = cookie
		}
	}
	if session == nil {
		t.Fatal("dev sign-in did not set the dsession cookie")
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('DESC', 'Discovery', $1)`, e2ePerson); err != nil {
		t.Fatalf("seed the issue's project: %v", err)
	}
	trusted := openAPILiveClient(t, "127.0.0.2")
	for _, row := range []struct {
		name, method, path, code, body string
		status                         int
	}{
		{name: "unknown-path", method: http.MethodGet, path: "/api/v2/no-such-route", status: http.StatusNotFound, code: "NO_ROUTE"},
		{name: "refused-origin", method: http.MethodPost, path: "/api/v2/issues", status: http.StatusForbidden, code: "ORIGIN_REFUSED", body: `{}`},
		{name: "wrong-host", method: http.MethodGet, path: "/api/v2", status: http.StatusMisdirectedRequest, code: "HOST_MISMATCH"},
		{name: "bad-forwarded-address", method: http.MethodGet, path: "/api/v2", status: http.StatusBadRequest, code: "FORWARDED_FOR_INVALID"},
		{name: "decoder-refusal", method: http.MethodGet, path: "/api/v2?typo=1", status: http.StatusBadRequest, code: "QUERY_KEY_UNKNOWN"},
		{name: "results-only", method: http.MethodGet, path: "/api/v2/me", status: http.StatusForbidden, code: "RESULTS_ONLY_TOKEN"},
		{name: "body-drain", method: http.MethodPost, path: "/api/v2/issues?typo=1", status: http.StatusRequestEntityTooLarge, code: "REQUEST_TOO_LARGE"},
		{name: "outer-mux-redirect", method: http.MethodGet, path: "/api/v2//issues", status: http.StatusTemporaryRedirect},
	} {
		t.Run(row.name, func(t *testing.T) {
			headers := make(http.Header)
			from, authority, body := client, host, row.body
			switch row.name {
			case "refused-origin":
				headers.Set("Cookie", openAPILiveCookie(session))
				headers.Set("Origin", "https://elsewhere.example")
			case "wrong-host":
				authority = "elsewhere.example"
			case "bad-forwarded-address":
				from = trusted
				headers.Set("X-Forwarded-For", "198.51.100.20")
			case "results-only":
				headers = openAPILiveProof(t, caller, row.method, devSignInOrigin+row.path, "openapi-results")
			case "body-drain":
				headers.Set("Cookie", openAPILiveCookie(session))
				headers.Set("Origin", devSignInOrigin)
				body = `{"title":"` + strings.Repeat("x", contracts.JSONRequestMaxBytes) + `"}`
			}
			answer := readOpenAPILive(t, from, row.method, process.url(row.path), authority, headers, body)
			answer.requireLink(t)
			answer.require(t, row.status, row.code)
			if row.name == "outer-mux-redirect" && answer.header.Get("Location") != "/api/v2/issues" {
				t.Errorf("Location = %q, want /api/v2/issues", answer.header.Get("Location"))
			}
		})
	}
	for _, replay := range []string{"", "?1"} {
		answer := readOpenAPILive(t, client, http.MethodPost, process.url("/api/v2/issues"), host, http.Header{
			"Cookie": {openAPILiveCookie(session)}, "Origin": {devSignInOrigin}, "Idempotency-Key": {`"openapi-document-proof"`},
		}, `{"project":"DESC","title":"OpenAPI discovery"}`)
		answer.requireLink(t)
		answer.require(t, http.StatusCreated, "")
		if got := answer.header.Get("Idempotency-Replayed"); got != replay {
			t.Errorf("Idempotency-Replayed = %q, want %q", got, replay)
		}
	}
	for _, row := range []struct {
		path, code string
		status     int
	}{{"/api/v1", "", http.StatusOK}, {"/api/v1/no-such-route", "NOT_FOUND", http.StatusNotFound},
		{"/api/v1/../v2/issues", "", http.StatusTemporaryRedirect}} {
		answer := readOpenAPILive(t, client, http.MethodGet, process.url(row.path), host, nil, "")
		answer.require(t, row.status, row.code)
		openAPILiveNoLink(t, answer)
	}
}

// openAPILiveRepresentations reads both codings and revalidates each with matching and other tags.
func openAPILiveRepresentations(t *testing.T, client *http.Client, process *dispatchProcess, host string) (plain, zipped serviceDescReply) {
	t.Helper()
	target := process.url(liveOpenAPIPath)
	plain = readOpenAPILive(t, client, http.MethodGet, target, host, nil, "")
	zipped = readOpenAPILive(t, client, http.MethodGet, target, host, http.Header{"Accept-Encoding": {"gzip"}}, "")
	for _, coding := range []struct {
		encoding  string
		wire      serviceDescReply
		otherETag string
	}{{"", plain, zipped.header.Get("ETag")}, {"gzip", zipped, plain.header.Get("ETag")}} {
		wire := coding.wire
		wire.requireLink(t)
		wire.require(t, http.StatusOK, "")
		tag := wire.header.Get("ETag")
		if want := fmt.Sprintf(`"%x"`, sha256.Sum256(wire.body)); tag != want || tag == coding.otherETag {
			t.Fatalf("Accept-Encoding %q: ETag %q, want %q and distinct from the other coding", coding.encoding, tag, want)
		}
		if ct, ce := wire.header.Get("Content-Type"), wire.header.Get("Content-Encoding"); ct != "application/json" || ce != coding.encoding {
			t.Errorf("Accept-Encoding %q: Content-Type %q, Content-Encoding %q, want application/json and %q", coding.encoding, ct, ce, coding.encoding)
		}
		requireOpenAPICache(t, wire, tag)
		const stale = `"other"`
		for _, row := range []struct {
			name  string
			lines []string
		}{
			{"strong", []string{tag}}, {"weak", []string{"W/" + tag}}, {"list", []string{stale + ", " + tag}},
			{"comma-in-tag", []string{`"a,b", ` + tag}}, {"empty-elements", []string{" , " + tag + " , ,"}},
			{"second-line", []string{stale, tag}}, {"wildcard", []string{"*"}},
		} {
			answer := readOpenAPILive(t, client, http.MethodGet, target, host, http.Header{
				"Accept-Encoding": {coding.encoding}, "If-None-Match": row.lines,
			}, "")
			answer.request += fmt.Sprintf(" (coding %q, %s)", coding.encoding, row.name)
			answer.requireLink(t)
			answer.require(t, http.StatusNotModified, "")
			if len(answer.body) != 0 {
				t.Errorf("%s: 304 has %d body bytes", answer.request, len(answer.body))
			}
			requireOpenAPICache(t, answer, tag)
		}
		letter := strings.IndexAny(tag, "abcdef")
		if letter < 0 {
			t.Fatalf("ETag %q has no lowercase hex letter for the case check", tag)
		}
		wrongCase := tag[:letter] + strings.ToUpper(tag[letter:letter+1]) + tag[letter+1:]
		for _, field := range []string{coding.otherETag, "w/" + tag, wrongCase, stale + ", *", "unquoted", ""} {
			answer := readOpenAPILive(t, client, http.MethodGet, target, host, http.Header{
				"Accept-Encoding": {coding.encoding}, "If-None-Match": {field},
			}, "")
			answer.request += fmt.Sprintf(" (coding %q, If-None-Match %q)", coding.encoding, field)
			answer.requireLink(t)
			answer.require(t, http.StatusOK, "")
			requireOpenAPICache(t, answer, tag)
			openAPILiveBodies(t, answer.request, answer.body, wire.body)
		}
	}
	reader, err := gzip.NewReader(bytes.NewReader(zipped.body))
	if err != nil {
		t.Fatalf("read gzip document: %v", err)
	}
	defer reader.Close()
	if reader.Name != "" || reader.Comment != "" || len(reader.Extra) != 0 || !reader.ModTime.IsZero() {
		t.Errorf("gzip header = %+v, want no name, comment, extra field or time", reader.Header)
	}
	decoded, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("decompress document: %v", err)
	}
	openAPILiveBodies(t, "gzip document after one decompression", decoded, plain.body)
	return plain, zipped
}

// requireOpenAPICache checks the same cache metadata on a full and a revalidated answer.
func requireOpenAPICache(t *testing.T, answer serviceDescReply, tag string) {
	t.Helper()
	if got := answer.header.Get("Cache-Control"); got != "max-age=300" {
		t.Errorf("%s: Cache-Control = %q, want max-age=300", answer.request, got)
	}
	if got := answer.header.Get("ETag"); got != tag {
		t.Errorf("%s: ETag = %q, want %q", answer.request, got, tag)
	}
	for _, key := range []string{"Accept-Encoding", "Dispatch-Trees"} {
		count := 0
		for _, line := range answer.header.Values("Vary") {
			for _, field := range strings.Split(line, ",") {
				if strings.EqualFold(strings.TrimSpace(field), key) {
					count++
				}
			}
		}
		if count != 1 {
			t.Errorf("%s: Vary = %q, want %s once", answer.request, answer.header.Values("Vary"), key)
		}
	}
}

// openAPILiveIndex is the part of GET /api/v2 needed to compare its inventory and guide.
type openAPILiveIndex struct {
	Docs  string `json:"docs"`
	Total int    `json:"total"`
	Items []struct {
		Method string `json:"method"`
		Path   string `json:"path"`
	} `json:"items"`
}

// openAPILiveDocument keeps the operation members read by the inventory and admission proofs.
type openAPILiveDocument struct {
	Paths map[string]map[string]openAPILiveOperation `json:"paths"`
}

// openAPILiveOperation holds the consumer-visible members checked on each operation.
type openAPILiveOperation struct {
	ID         string          `json:"operationId"`
	TestHook   json.RawMessage `json:"x-test-hook"`
	Refusals   map[string]any  `json:"x-refusal-codes"`
	Responses  map[string]any  `json:"responses"`
	Parameters []struct {
		In   string `json:"in"`
		Name string `json:"name"`
	} `json:"parameters"`
}

var openAPILivePathParameter = regexp.MustCompile(`\{([^{}]+)\}`)

// compareOpenAPILiveInventory compares both directions with the running server's own route index.
func compareOpenAPILiveInventory(t *testing.T, index serviceDescReply, body []byte, hooks bool) {
	t.Helper()
	inventory := openAPILiveJSON[openAPILiveIndex](t, index)
	if inventory.Total == 0 || len(inventory.Items) != inventory.Total {
		t.Fatalf("GET /api/v2 listed %d of %d routes, want one complete nonempty page", len(inventory.Items), inventory.Total)
	}
	document := openAPILiveJSON[openAPILiveDocument](t, serviceDescReply{request: "GET " + liveOpenAPIPath, body: body})
	listed := make(map[string]bool, inventory.Total)
	for _, route := range inventory.Items {
		name := route.Method + " " + route.Path
		if listed[name] {
			t.Errorf("GET /api/v2 lists %s twice", name)
		}
		listed[name] = true
		if document.Paths[route.Path][strings.ToLower(route.Method)].ID == "" {
			t.Errorf("%s is in GET /api/v2, not in the document", name)
		}
	}
	if !listed["GET "+liveOpenAPIPath] {
		t.Error("GET /api/v2 did not list the document's own route")
	}
	foundHooks := false
	for path, methods := range document.Paths {
		for method, op := range methods {
			name := strings.ToUpper(method) + " " + path
			if !listed[name] || op.ID == "" {
				t.Errorf("%s in the document is not an indexed operation", name)
			}
			if len(op.TestHook) != 0 {
				foundHooks = true
				if !hooks || string(op.TestHook) != "true" {
					t.Errorf("%s: unexpected x-test-hook %s (hooks enabled: %t)", name, op.TestHook, hooks)
				}
			}
			params := make(map[string]bool, len(op.Parameters))
			for _, p := range op.Parameters {
				key := p.In + " " + p.Name
				if params[key] || p.Name == "" {
					t.Errorf("%s: repeated or unnamed parameter %q", name, key)
				}
				params[key] = true
			}
			if !params["query session"] {
				t.Errorf("%s: missing the session query parameter", name)
			}
			for _, slot := range openAPILivePathParameter.FindAllStringSubmatch(path, -1) {
				if !params["path "+slot[1]] {
					t.Errorf("%s: missing the %s path parameter", name, slot[1])
				}
			}
		}
	}
	if foundHooks != hooks {
		t.Errorf("document contains x-test-hook operations: %t, want %t", foundHooks, hooks)
	}
}

// openAPIResultsToken is the broker's answer for a workflow token narrowed to recording results.
func openAPIResultsToken(jkt string) ciphertoken.Introspection {
	const repository = "example-org/example-repo"
	const workflow = repository + "/.github/workflows/ci-results.yaml"
	const sha = "0123456789abcdef0123456789abcdef01234567"
	return ciphertoken.Introspection{
		Active: true, Session: "ci-results:" + workflow, Person: e2ePerson,
		ProjectScope: ciphertoken.ProjectScopeResults, Projects: []string{"DESC"}, Scope: ciphertoken.ScopeResults,
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: jkt,
		CI: &ciphertoken.CIRun{Repository: repository, WorkflowRef: workflow + "@refs/heads/topic", Ref: "refs/heads/topic",
			SHA: sha, JobWorkflowSHA: sha, EventName: "push", RunID: "7", RunAttempt: "1", RunnerEnvironment: "github-hosted", CheckRunID: "97"},
	}
}

// openAPILiveMe identifies the caller independently of the public document's answer.
type openAPILiveMe struct {
	Kind           string   `json:"kind"`
	Person         string   `json:"person"`
	Service        string   `json:"service"`
	Session        string   `json:"session"`
	Cut            string   `json:"cut"`
	Scopes         []string `json:"scopes"`
	SignInRequired bool     `json:"sign_in_required"`
}

// openAPILiveCredential keeps the control answer and a way to present the same credential again.
type openAPILiveCredential struct {
	name, refusal string
	headers       func(*testing.T, string, string) http.Header
	me            openAPILiveMe
}

// openAPILiveCredentials constructs real issuer and personal tokens and fresh proofs for broker tokens.
func openAPILiveCredentials(t *testing.T, rig *e2eRig, server *e2eServer, client *http.Client, cookie *http.Cookie) []openAPILiveCredential {
	t.Helper()
	bearer := func(token string) func(*testing.T, string, string) http.Header {
		return func(*testing.T, string, string) http.Header {
			return http.Header{"Authorization": {"Bearer " + token}}
		}
	}
	browser := func(*testing.T, string, string) http.Header {
		return http.Header{"Cookie": {openAPILiveCookie(cookie)}}
	}
	mintPersonal := func(scope string) string {
		headers := browser(t, "", "")
		headers.Set("Origin", e2eCanonical)
		answer := readOpenAPILive(t, client, http.MethodPost, server.process.url("/api/v1/me/agent-tokens"), e2eCanonicalHost,
			headers, fmt.Sprintf(`{"name":"OpenAPI %s proof","scopes":[%q]}`, scope, scope))
		answer.require(t, http.StatusCreated, "")
		minted := openAPILiveJSON[struct{ Token string }](t, answer)
		if minted.Token == "" {
			t.Fatalf("personal token mint for %s returned no token", scope)
		}
		return minted.Token
	}
	serviceAnswer := readOpenAPILive(t, client, http.MethodPost, rig.issuer+"/_dev/mint", "", nil,
		fmt.Sprintf(`{"subject":%q,"audience":%q}`, liveOpenAPISubject, liveOpenAPIAudience))
	serviceAnswer.require(t, http.StatusOK, "")
	serviceToken := openAPILiveJSON[struct{ Token string }](t, serviceAnswer).Token
	if serviceToken == "" {
		t.Fatal("issuer returned no service token")
	}
	const session = "openapi-document-proof-session"
	const brokerService = "openapi-broker-worker"
	expires := time.Now().Add(time.Hour).Unix()
	broker := func(token string, answer ciphertoken.Introspection) func(*testing.T, string, string) http.Header {
		rig.broker.Says(token, answer)
		return func(t *testing.T, method, path string) http.Header {
			return openAPILiveProof(t, rig.agent, method, e2eCanonical+path, token)
		}
	}
	person := ciphertoken.Introspection{
		Active: true, Session: session, Person: e2ePerson, ProjectScope: ciphertoken.ProjectScopePerson,
		Scope: "dispatch.write", ExpiresAt: expires, ClientID: ciphertoken.ExchangeClientID, Thumbprint: rig.agent.JKT(),
	}
	box := person
	box.Scope = "person approve"
	approve := person
	approve.Scope = ciphertoken.ScopeApprove
	service := person
	service.Person, service.Service = "", brokerService
	reader := service
	reader.ProjectScope, reader.Scope = ciphertoken.ProjectScopeNone, ciphertoken.ScopeRead
	cut := asof.CutAt(time.Now().Add(-time.Hour))
	cutToken := ciphertokentest.NarrowedAnswers(t, rig.agent.JKT(), session, expires)["machine-login-with-a-cut"]
	cutToken.AsOf, cutToken.Person = cut.String(), e2ePerson
	return []openAPILiveCredential{
		{name: "browser", headers: browser, me: openAPILiveMe{Kind: "user", Person: e2ePerson}},
		{name: "person-broker", headers: broker("openapi-person", person), me: openAPILiveMe{Kind: "agent", Person: e2ePerson, Session: session}},
		{name: "service-broker", headers: broker("openapi-broker-service", service), me: openAPILiveMe{Kind: "agent", Service: brokerService, Session: session, SignInRequired: true}},
		{name: "box-sign-in", headers: broker("openapi-box", box), me: openAPILiveMe{Kind: "agent", Person: e2ePerson, Session: session, Scopes: []string{"inbox", "asks", "messages", "people", "subscribers", "documents", "comments", "credentials", "claims", "results", "approve", "issue-create"}}},
		{name: "results-only", headers: broker("openapi-results", openAPIResultsToken(rig.agent.JKT())), refusal: "RESULTS_ONLY_TOKEN"},
		{name: "approve-only", headers: broker("openapi-approve", approve), refusal: "APPROVE_ONLY_TOKEN"},
		{name: "read-only-broker", headers: broker("openapi-read", reader), me: openAPILiveMe{Kind: "agent", Service: brokerService, Session: session, Scopes: []string{"read"}}},
		{name: "read-with-a-cut", headers: broker("openapi-cut", cutToken), me: openAPILiveMe{Kind: "agent", Person: e2ePerson, Session: session, Cut: cut.Time().Format(time.RFC3339Nano), Scopes: []string{"inbox", "asks", "messages", "people", "subscribers", "documents", "comments", "credentials", "claims", "results", "read"}}},
		{name: "read-only-personal", headers: bearer(mintPersonal("read")), me: openAPILiveMe{Kind: "agent", Person: e2ePerson, Scopes: []string{"read"}}},
		{name: "writing-personal", headers: bearer(mintPersonal("messages")), me: openAPILiveMe{Kind: "agent", Person: e2ePerson, Scopes: []string{"messages"}}},
		{name: "shared-agent", headers: bearer(dispatchTestAgentToken), me: openAPILiveMe{Kind: "agent"}},
		{name: "service-token", headers: bearer(serviceToken), me: openAPILiveMe{Kind: "agent", Service: liveOpenAPISubject}},
	}
}

// proveOpenAPIIntrospection first identifies every credential on a control route, then compares
// their public answers and the limited-token refusals with those of the base process.
func proveOpenAPIIntrospection(t *testing.T, head, base string) {
	dispatchSlots.reserve(t, 2)
	rig := newE2ERig(t)
	settings := rig.settings(rig.atCanonical)
	settings["DISPATCH_OIDC_ISSUER"] = rig.issuer
	settings["DISPATCH_OIDC_AUDIENCE"] = liveOpenAPIAudience
	server := rig.start(t, head, settings)
	old, _ := startOpenAPILive(t, base, settings, true)
	client := openAPILiveClient(t, "127.0.0.1")
	signIn := server.signIn(t, e2eCanonicalHost)
	if signIn.cookie == nil {
		t.Fatalf("issuer sign-in did not set a session cookie: %s; %s; %s", signIn.started, signIn.authorized, signIn.called)
	}
	anonymous := readOpenAPILive(t, client, http.MethodGet, server.process.url(liveOpenAPIPath), e2eCanonicalHost, nil, "")
	anonymous.require(t, http.StatusOK, "")
	anonymous.requireLink(t)
	requireOpenAPILiveRefusalCodes(t, anonymous)

	testwait.Until(t, "Dispatch to discover the service token issuer", func() (healthBody, bool) {
		answer := readOpenAPILive(t, client, http.MethodGet, server.process.url("/healthz"), "", nil, "")
		health := openAPILiveJSON[healthBody](t, answer)
		return health, answer.status == http.StatusOK && health.ServiceTokens != nil && *health.ServiceTokens
	})
	for _, credential := range openAPILiveCredentials(t, rig, server, client, signIn.cookie) {
		t.Run(credential.name, func(t *testing.T) {
			const me = "/api/v2/me"
			control := readOpenAPILive(t, client, http.MethodGet, server.process.url(me), e2eCanonicalHost,
				credential.headers(t, http.MethodGet, me), "")
			control.requireLink(t)
			if credential.refusal != "" {
				control.require(t, http.StatusForbidden, credential.refusal)
				compareOpenAPILiveRefusals(t, client, server.process, old, credential, control)
			} else {
				control.require(t, http.StatusOK, "")
				got := openAPILiveJSON[openAPILiveMe](t, control)
				want := credential.me
				if got.Kind != want.Kind || got.Person != want.Person || got.Service != want.Service || got.Session != want.Session ||
					got.Cut != want.Cut || got.SignInRequired != want.SignInRequired || (want.Scopes != nil && !slices.Equal(got.Scopes, want.Scopes)) {
					t.Fatalf("GET %s = %+v, want %+v", me, got, want)
				}
			}
			switch credential.name {
			case "read-with-a-cut":
				const path = "/api/v2/block-schema"
				answer := readOpenAPILive(t, client, http.MethodGet, server.process.url(path), e2eCanonicalHost,
					credential.headers(t, http.MethodGet, path), "")
				answer.require(t, http.StatusForbidden, "AS_OF_TOKEN_NOT_SERVED")
				if !bytes.Contains(answer.body, []byte(credential.me.Cut)) {
					t.Errorf("cut refusal did not name %s: %s", credential.me.Cut, answer.body)
				}
			case "service-broker":
				const path = "/api/v2/issues"
				answer := readOpenAPILive(t, client, http.MethodPost, server.process.url(path), e2eCanonicalHost,
					credential.headers(t, http.MethodPost, path), `{"project":"DESC","title":"Must not run"}`)
				answer.require(t, http.StatusForbidden, "SIGN_IN_REQUIRED")
			}
			answer := readOpenAPILive(t, client, http.MethodGet, server.process.url(liveOpenAPIPath), e2eCanonicalHost,
				credential.headers(t, http.MethodGet, liveOpenAPIPath), "")
			answer.require(t, http.StatusOK, "")
			answer.requireLink(t)
			if cut := answer.header.Get("Dispatch-As-Of"); cut != "" {
				t.Errorf("document set Dispatch-As-Of to %q, want no cut", cut)
			}
			openAPILiveBodies(t, "credentialed and anonymous document", answer.body, anonymous.body)
		})
	}
}

// requireOpenAPILiveRefusalCodes checks the declared contract, not just the observed answers.
func requireOpenAPILiveRefusalCodes(t *testing.T, answer serviceDescReply) {
	t.Helper()
	document := openAPILiveJSON[openAPILiveDocument](t, answer)
	me, openapi := document.Paths["/api/v2/me"]["get"], document.Paths[liveOpenAPIPath]["get"]
	if got := me.Refusals["APPROVE_ONLY_TOKEN"]; got != float64(http.StatusForbidden) {
		t.Errorf("GET /api/v2/me lists APPROVE_ONLY_TOKEN at %v, want 403", got)
	}
	if openapi.ID == "" || openapi.Refusals == nil || openapi.Responses["200"] == nil {
		t.Fatal("the document has no GET /api/v2/openapi operation with refusals and a 200 response")
	}
	for _, code := range []string{"RESULTS_ONLY_TOKEN", "APPROVE_ONLY_TOKEN", "READ_ONLY_TOKEN", "AS_OF_TOKEN_NOT_SERVED"} {
		if _, found := openapi.Refusals[code]; found {
			t.Errorf("GET %s lists a limited-token refusal %s", liveOpenAPIPath, code)
		}
	}
	for code, status := range openapi.Refusals {
		if status == float64(http.StatusUnauthorized) {
			t.Errorf("GET %s lists a 401 refusal %s", liveOpenAPIPath, code)
		}
	}
	if _, found := openapi.Responses["401"]; found {
		t.Errorf("GET %s declares a 401 response", liveOpenAPIPath)
	}
}

// compareOpenAPILiveRefusals holds status, code and the results or approve list to the base.
// The head adds its caller-introspection routes whether or not the base already lists its own.
func compareOpenAPILiveRefusals(t *testing.T, client *http.Client, head, base *dispatchProcess, credential openAPILiveCredential, control serviceDescReply) {
	t.Helper()
	type refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	message := openAPILiveJSON[refusal](t, control).Error
	for _, path := range []string{"/api/v2/me", "/api/v1/whoami", "/ws/live"} {
		baseAnswer := readOpenAPILive(t, client, http.MethodGet, base.url(path), e2eCanonicalHost, credential.headers(t, http.MethodGet, path), "")
		baseAnswer.require(t, http.StatusForbidden, credential.refusal)
		answer := control
		if path != "/api/v2/me" {
			answer = readOpenAPILive(t, client, http.MethodGet, head.url(path), e2eCanonicalHost, credential.headers(t, http.MethodGet, path), "")
			openAPILiveNoLink(t, answer)
		}
		before := openAPILiveJSON[refusal](t, baseAnswer)
		answer.require(t, baseAnswer.status, before.Code)
		list, found := strings.CutSuffix(before.Error, ": nothing ran")
		list, _, _ = strings.Cut(list, " and the caller-introspection routes (")
		if !found || !strings.Contains(list, "/api/v1/") || (credential.refusal == "APPROVE_ONLY_TOKEN" && !strings.Contains(list, "/api/v2/")) {
			t.Fatalf("base %s did not name the %s route list: %q", baseAnswer.request, credential.refusal, before.Error)
		}
		want := list + " and the caller-introspection routes (GET /api/v2/openapi): nothing ran"
		if got := openAPILiveJSON[refusal](t, answer).Error; got != want || got != message {
			t.Errorf("%s: refusal message = %q, want the shared message %q", answer.request, got, want)
		}
	}
}

// proveOpenAPIIndexDocs compares the full head and base v1 JSON, allowing only the committed
// scope mapping and permission-description changes, with the same settings and mounts.
// If the base lacks GET /api/v2/openapi, it also checks the old docs name and absence of the
// service-desc link. Once the base serves the route, there are no old answers to check.
func proveOpenAPIIndexDocs(t *testing.T, head, base string) {
	dispatchSlots.reserve(t, 2)
	settings := map[string]string{"DISPATCH_IDENTITY": "cookie", "DISPATCH_SERVER_URL": devSignInOrigin}
	current, _ := startOpenAPILive(t, head, settings, false)
	old, _ := startOpenAPILive(t, base, settings, false)
	client := openAPILiveClient(t, "127.0.0.1")
	index := readOpenAPILive(t, client, http.MethodGet, current.url("/api/v2"), "", nil, "")
	index.require(t, http.StatusOK, "")
	index.requireLink(t)
	if docs := openAPILiveJSON[openAPILiveIndex](t, index).Docs; docs != "skill://using-dispatch" {
		t.Errorf("head GET /api/v2 docs = %q, want skill://using-dispatch", docs)
	}
	baseDocument := readOpenAPILive(t, client, http.MethodGet, old.url(liveOpenAPIPath), "", nil, "")
	if baseDocument.status == http.StatusOK {
		t.Logf("base already serves GET %s; not checking the old /api/v2 docs name or links", liveOpenAPIPath)
	} else {
		baseDocument.require(t, http.StatusNotFound, "NO_ROUTE")
		openAPILiveNoLink(t, baseDocument)
		baseIndex := readOpenAPILive(t, client, http.MethodGet, old.url("/api/v2"), "", nil, "")
		baseIndex.require(t, http.StatusOK, "")
		if docs := openAPILiveJSON[openAPILiveIndex](t, baseIndex).Docs; docs != "skills/dispatch/SKILL.md" {
			t.Errorf("base GET /api/v2 docs = %q, want skills/dispatch/SKILL.md", docs)
		}
		openAPILiveNoLink(t, baseIndex)
	}
	v1 := readOpenAPILive(t, client, http.MethodGet, current.url("/api/v1"), "", nil, "")
	before := readOpenAPILive(t, client, http.MethodGet, old.url("/api/v1"), "", nil, "")
	for _, answer := range []serviceDescReply{v1, before} {
		answer.require(t, http.StatusOK, "")
		openAPILiveNoLink(t, answer)
	}
	compareOpenAPILiveIndexes(t, v1, before)
}

var openAPILivePersonPermission = regexp.MustCompile("\\b(person[`'\"]? scopes?|scopes? [`'\"]?person|person[`'\"]? or [`'\"]?issue-create)\\b")

// compareOpenAPILiveIndexes validates scope and permission-description changes against the
// committed document before requiring every remaining field, including unknown metadata, to match.
func compareOpenAPILiveIndexes(t *testing.T, head, base serviceDescReply) {
	t.Helper()
	path, err := committedOpenAPIPath(api.OpenAPIDocumentPath)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := openapifiles.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Paths map[string]map[string]struct {
			Description string   `json:"description"`
			Scopes      []string `json:"x-oauth-scopes"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(committed, &document); err != nil {
		t.Fatalf("decode committed v1 document: %v", err)
	}
	decode := func(answer serviceDescReply) map[string]any {
		t.Helper()
		var body map[string]any
		decoder := json.NewDecoder(bytes.NewReader(answer.body))
		decoder.UseNumber()
		if err := decoder.Decode(&body); err != nil || body == nil {
			t.Fatalf("%s: decode route index object: %v", answer.request, err)
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			t.Fatalf("%s: trailing JSON or bytes in route index: %v", answer.request, err)
		}
		return body
	}
	current, before := decode(head), decode(base)
	routes, currentOK := current["routes"].([]any)
	oldRoutes, baseOK := before["routes"].([]any)
	if !currentOK || !baseOK || len(routes) == 0 || len(routes) != len(oldRoutes) {
		t.Fatalf("head and base GET /api/v1 list %d and %d routes, want equal nonempty inventories", len(routes), len(oldRoutes))
	}
	scopes := func(route map[string]any) []any {
		t.Helper()
		raw, present := route["scopes"]
		if !present {
			return nil
		}
		words, ok := raw.([]any)
		if !ok {
			t.Fatalf("%v %v: scopes is not an array: %v", route["method"], route["path"], raw)
		}
		for index, word := range words {
			if _, ok := word.(string); !ok {
				t.Fatalf("%v %v: scope %d is not a string: %v", route["method"], route["path"], index, word)
			}
		}
		return words
	}
	for index, raw := range routes {
		route, routeOK := raw.(map[string]any)
		old, oldOK := oldRoutes[index].(map[string]any)
		if !routeOK || !oldOK {
			t.Fatalf("head or base GET /api/v1 route %d is not an object", index)
		}
		method, _ := route["method"].(string)
		path, _ := route["path"].(string)
		if method == "" || path == "" || method != old["method"] || path != old["path"] {
			t.Fatalf("head and base GET /api/v1 route %d differ in method or path: %v %v, %v %v",
				index, route["method"], route["path"], old["method"], old["path"])
		}
		operation, found := document.Paths[path][strings.ToLower(method)]
		if !found {
			t.Fatalf("%s %s is absent from the committed v1 document", method, path)
		}
		got, was := scopes(route), scopes(old)
		if !slices.EqualFunc(got, operation.Scopes, func(word any, want string) bool { return word == want }) || slices.Contains(got, "person") {
			t.Fatalf("%s %s: head scopes = %q, want committed scopes %q without person", method, path, got, operation.Scopes)
		}
		heldPerson := slices.Contains(was, "person")
		if !reflect.DeepEqual(route["scopes"], old["scopes"]) {
			if !heldPerson {
				t.Fatalf("%s %s: scopes changed from %q without a base person scope", method, path, was)
			}
			for _, word := range was {
				if word != "person" && !slices.Contains(got, word) {
					t.Fatalf("%s %s: scope change dropped base scope %q", method, path, word)
				}
			}
			route["scopes"] = old["scopes"]
		}
		if !reflect.DeepEqual(route["description"], old["description"]) {
			description, _ := old["description"].(string)
			headDescription, _ := route["description"].(string)
			fallback := len(was) == 0 && openAPIFallbackScopeNamed(method, path, description, headDescription)
			if !heldPerson && !openAPILivePersonPermission.MatchString(description) && !fallback {
				t.Fatalf("%s %s: description changed without a base person scope, a permission description or the route's listed fallback scope", method, path)
			}
			if operation.Description == "" || route["description"] != operation.Description {
				t.Fatalf("%s %s: head description differs from the committed operation", method, path)
			}
			route["description"] = old["description"]
		}
	}
	if !reflect.DeepEqual(current, before) {
		t.Errorf("head and base GET /api/v1 differ beyond approved scopes and permission descriptions\nhead: %#v\nbase: %#v", current, before)
	}
}
