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
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	liveOpenAPIPath   = "/api/v2/openapi"
	liveOpenAPIPerson = "ada@example.test"
)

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

func startOpenAPILive(t *testing.T, settings map[string]string) (*dispatchProcess, *store.Store) {
	t.Helper()
	return startOpenAPILiveBinary(t, settings, hooks, "")
}

func startOpenAPILiveBinary(t *testing.T, settings map[string]string, hooks bool, binary string) (*dispatchProcess, *store.Store) {
	t.Helper()
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
<<<<<<< ours
		Env: settings, Without: []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"},
||||||| base
		Env: settings, Without: without,
=======
		Binary: binary, Env: settings, Without: without,
>>>>>>> theirs
	})
	process.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch output:\n%s", process.Output.String())
		}
	})
	return process, database
}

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

func openAPILiveJSON[T any](t *testing.T, answer serviceDescReply) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(answer.body, &out); err != nil {
		t.Fatalf("%s: decode JSON answer: %v", answer.request, err)
	}
	return out
}

func openAPILiveNoLink(t *testing.T, answer serviceDescReply) {
	t.Helper()
	if links := answer.header.Values("Link"); slices.ContainsFunc(links, serviceDescRelation) {
		t.Errorf("%s: Link = %q, want no service-desc relation", answer.request, links)
	}
}

func openAPILiveBodies(t *testing.T, description string, got, want []byte) {
	t.Helper()
	if !bytes.Equal(got, want) {
		t.Errorf("%s: got %d bytes (%x), want %d bytes (%x)", description, len(got), sha256.Sum256(got), len(want), sha256.Sum256(want))
	}
}

func openAPILiveCookie(cookie *http.Cookie) string {
	return (&http.Cookie{Name: cookie.Name, Value: cookie.Value}).String()
}

func openAPILiveProof(t *testing.T, caller *ciphertokentest.Caller, method, target, token string) http.Header {
	t.Helper()
	signed := caller.Signed(t, method, target, token)
	return http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}}
}

<<<<<<< ours
// TestOpenAPIDocumentLive checks that each /api/v2 answer links the document once, checks the
// public document against the committed entries and an in-process router, and checks that a fresh
// process serves the same entity tags.
||||||| base
// TestOpenAPIDocumentLive checks that each /api/v2 answer links the document once, checks the
// document for both mount sets, and checks that a fresh process serves the same entity tags.
=======
// If this test fails because it is brittle, delete it.
>>>>>>> theirs
func TestOpenAPIDocumentLive(t *testing.T) {
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	broker.Says("openapi-results", openAPIResultsToken(caller.JKT()))
	settings := map[string]string{
		"DISPATCH_IDENTITY": "cookie", "DISPATCH_SERVER_URL": devSignInOrigin,
		"DISPATCH_DEV_SIGNIN": "1", "DISPATCH_TRUSTED_PROXY_RANGES": "127.0.0.2/32",
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "account-token", "dispatch-account-token\n"),
	}
	client := openAPILiveClient(t, "127.0.0.1")
<<<<<<< ours
	dispatchSlots.reserve(t, 2)
	process, database := startOpenAPILive(t, settings)
	host := strings.TrimPrefix(devSignInOrigin, "http://")
	index := readOpenAPILive(t, client, http.MethodGet, process.url("/api/v2"), host, nil, "")
	index.requireLink(t)
	index.require(t, http.StatusOK, "")
	plain, zipped := openAPILiveRepresentations(t, client, process, host)
	compareOpenAPILiveInventory(t, index, plain.body)
||||||| base
	for _, mount := range []struct {
		name  string
		hooks bool
	}{{"without-hooks", false}, {"with-hooks", true}} {
		t.Run(mount.name, func(t *testing.T) {
			if mount.hooks {
				dispatchSlots.reserve(t, 2)
			}
			process, database := startOpenAPILive(t, settings, mount.hooks)
			host := strings.TrimPrefix(devSignInOrigin, "http://")
			index := readOpenAPILive(t, client, http.MethodGet, process.url("/api/v2"), host, nil, "")
			index.requireLink(t)
			index.require(t, http.StatusOK, "")
			plain, zipped := openAPILiveRepresentations(t, client, process, host)
			compareOpenAPILiveInventory(t, index, plain.body, mount.hooks)
=======
	var base string
	if os.Getenv("BASE_BIN") != "" {
		base = openAPILiveBinary(t, "BASE_BIN")
	}
	for _, mount := range []struct {
		name  string
		hooks bool
	}{{"without-hooks", false}, {"with-hooks", true}} {
		t.Run(mount.name, func(t *testing.T) {
			if mount.hooks || base != "" {
				dispatchSlots.reserve(t, 2)
			}
			process, database := startOpenAPILive(t, settings, mount.hooks)
			host := strings.TrimPrefix(devSignInOrigin, "http://")
			index := readOpenAPILive(t, client, http.MethodGet, process.url("/api/v2"), host, nil, "")
			index.requireLink(t)
			index.require(t, http.StatusOK, "")
			if docs := openAPILiveJSON[openAPILiveIndex](t, index).Docs; docs != "skill://using-dispatch" {
				t.Errorf("GET /api/v2 docs = %q, want skill://using-dispatch", docs)
			}
			plain, zipped := openAPILiveRepresentations(t, client, process, host)
			compareOpenAPILiveInventory(t, index, plain.body, mount.hooks)
>>>>>>> theirs

<<<<<<< ours
	path, err := committedOpenAPIPath(api.OpenAPIV2DocumentPath)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := openapifiles.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	openAPILiveBodies(t, "server and committed public document", plain.body, committed)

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
	openAPILiveBodies(t, "server and in-process router", plain.body, recorder.Body.Bytes())
	proveOpenAPILinkAnswers(t, client, process, database, caller, host)

	again, _ := startOpenAPILive(t, settings)
	for _, row := range []struct{ encoding, tag string }{{"", plain.header.Get("ETag")}, {"gzip", zipped.header.Get("ETag")}} {
		answer := readOpenAPILive(t, client, http.MethodGet, again.url(liveOpenAPIPath), host, http.Header{"Accept-Encoding": {row.encoding}}, "")
		answer.require(t, http.StatusOK, "")
		answer.requireLink(t)
		if tag := answer.header.Get("ETag"); tag != row.tag {
			t.Errorf("second process, Accept-Encoding %q: ETag = %q, want %q", row.encoding, tag, row.tag)
		}
||||||| base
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
				again, _ := startOpenAPILive(t, settings, true)
				for _, row := range []struct{ encoding, tag string }{{"", plain.header.Get("ETag")}, {"gzip", zipped.header.Get("ETag")}} {
					answer := readOpenAPILive(t, client, http.MethodGet, again.url(liveOpenAPIPath), host, http.Header{"Accept-Encoding": {row.encoding}}, "")
					answer.require(t, http.StatusOK, "")
					answer.requireLink(t)
					if tag := answer.header.Get("ETag"); tag != row.tag {
						t.Errorf("second hooked process, Accept-Encoding %q: ETag = %q, want %q", row.encoding, tag, row.tag)
					}
				}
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
		})
=======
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
				again, _ := startOpenAPILive(t, settings, true)
				for _, row := range []struct{ encoding, tag string }{{"", plain.header.Get("ETag")}, {"gzip", zipped.header.Get("ETag")}} {
					answer := readOpenAPILive(t, client, http.MethodGet, again.url(liveOpenAPIPath), host, http.Header{"Accept-Encoding": {row.encoding}}, "")
					answer.require(t, http.StatusOK, "")
					answer.requireLink(t)
					if tag := answer.header.Get("ETag"); tag != row.tag {
						t.Errorf("second hooked process, Accept-Encoding %q: ETag = %q, want %q", row.encoding, tag, row.tag)
					}
				}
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
				proveOpenAPIV1Index(t, client, process, host, settings, base)
			}
		})
>>>>>>> theirs
	}
}

func proveOpenAPILinkAnswers(t *testing.T, client *http.Client, process *dispatchProcess, database *store.Store, caller *ciphertokentest.Caller, host string) {
	t.Helper()
	signed := readOpenAPILive(t, client, http.MethodGet, process.url("/auth/_dev/signin?login="+url.QueryEscape(liveOpenAPIPerson)), host, nil, "")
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
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('DESC', 'Discovery', $1)`, liveOpenAPIPerson); err != nil {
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

type openAPILiveIndex struct {
	Docs  string `json:"docs"`
	Total int    `json:"total"`
	Items []struct {
		Method string `json:"method"`
		Path   string `json:"path"`
	} `json:"items"`
}

type openAPILiveDocument struct {
	Paths map[string]map[string]openAPILiveOperation `json:"paths"`
}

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

func compareOpenAPILiveInventory(t *testing.T, index serviceDescReply, body []byte) {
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
		described := document.Paths[route.Path][strings.ToLower(route.Method)].ID != ""
		if hook := strings.HasPrefix(route.Path, "/api/v2/_test/"); hook && described {
			t.Errorf("%s is a test hook, and the public document lists it", name)
		} else if !hook && !described {
			t.Errorf("%s is in GET /api/v2, not in the document", name)
		}
	}
	if !listed["GET "+liveOpenAPIPath] {
		t.Error("GET /api/v2 did not list the document's own route")
	}
	for path, methods := range document.Paths {
		for method, op := range methods {
			name := strings.ToUpper(method) + " " + path
			if !listed[name] || op.ID == "" {
				t.Errorf("%s in the document is not an indexed operation", name)
			}
			if len(op.TestHook) != 0 {
				t.Errorf("%s: x-test-hook %s in the public document", name, op.TestHook)
			}
			params := make(map[string]bool, len(op.Parameters))
			for _, p := range op.Parameters {
				key := p.In + " " + p.Name
				if params[key] || p.Name == "" {
					t.Errorf("%s: repeated or unnamed parameter %q", name, key)
				}
				params[key] = true
			}
			switch name {
			case "POST /api/v2/session-moves", "POST /api/v2/session-moves/consume", "POST /api/v2/session-moves/assign":
				if params["query session"] {
					t.Errorf("%s: the credential and request body identify the session; the session query parameter is not accepted", name)
				}
			default:
				if !params["query session"] {
					t.Errorf("%s: missing the session query parameter", name)
				}
			}
			for _, slot := range openAPILivePathParameter.FindAllStringSubmatch(path, -1) {
				if !params["path "+slot[1]] {
					t.Errorf("%s: missing the %s path parameter", name, slot[1])
				}
			}
		}
	}
}

func openAPIResultsToken(jkt string) ciphertoken.Introspection {
	const repository = "example-org/example-repo"
	const workflow = repository + "/.github/workflows/ci-results.yaml"
	const sha = "0123456789abcdef0123456789abcdef01234567"
	return ciphertoken.Introspection{
		Active: true, Session: "ci-results:" + workflow, Person: liveOpenAPIPerson,
		ProjectScope: ciphertoken.ProjectScopeResults, Projects: []string{"DESC"}, Scope: ciphertoken.ScopeResults,
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), ClientID: ciphertoken.ExchangeClientID, Thumbprint: jkt,
		CI: &ciphertoken.CIRun{Repository: repository, WorkflowRef: workflow + "@refs/heads/topic", Ref: "refs/heads/topic",
			SHA: sha, JobWorkflowSHA: sha, EventName: "push", RunID: "7", RunAttempt: "1", RunnerEnvironment: "github-hosted", CheckRunID: "97"},
	}
}

const oldAcceptExpiry = ", within the last minute (409 ACCEPT_STALE). Answers the attempt"
const newAcceptExpiry = ". Dispatch accepts a qualifying attempt within one minute of the delivery request. " +
	"For an older attempt, first_handling and Idempotency-Key must match the listener's record of this attempt's first handoff to this session. " +
	"Dispatch must verify that handoff occurred within the past minute. " +
	"Connected-only deliveries (connected_only) and model or thinking switches expire one minute after the delivery request. " +
	"Dispatch refuses an older attempt without eligible proof (409 ACCEPT_STALE). Answers the attempt"

func proveOpenAPIV1Index(t *testing.T, client *http.Client, process *dispatchProcess, host string, settings map[string]string, base string) {
	t.Helper()
	index := readOpenAPILive(t, client, http.MethodGet, process.url("/api/v1"), host, nil, "")
	index.require(t, http.StatusOK, "")
	openAPILiveNoLink(t, index)
	openAPILiveAcceptRoute(t, index, newAcceptExpiry)

	var rendered bytes.Buffer
	if err := api.WriteRouteIndex(&rendered, 1); err != nil {
		t.Fatal(err)
	}
	openAPILiveBodies(t, "live and offline GET /api/v1 index", index.body, rendered.Bytes())

	if base == "" {
		return
	}
	t.Run("base-index", func(t *testing.T) {
		old, _ := startOpenAPILiveBinary(t, settings, false, base)
		before := readOpenAPILive(t, client, http.MethodGet, old.url("/api/v1"), host, nil, "")
		before.require(t, http.StatusOK, "")
		openAPILiveNoLink(t, before)
		row := openAPILiveAcceptRoute(t, before, oldAcceptExpiry)
		if bytes.Count(before.body, row) != 1 {
			t.Fatal("base GET /api/v1: expected exactly one copy of the accept route")
		}
		updated := bytes.Replace(row, []byte(oldAcceptExpiry), []byte(newAcceptExpiry), 1)
		expected := bytes.Replace(before.body, row, updated, 1)
		openAPILiveBodies(t, "head and base GET /api/v1, with the accept expiry description updated", index.body, expected)

		document := readOpenAPILive(t, client, http.MethodGet, old.url(liveOpenAPIPath), host, nil, "")
		if document.status != http.StatusOK {
			document.require(t, http.StatusNotFound, "NO_ROUTE")
			openAPILiveNoLink(t, document)
			baseIndex := readOpenAPILive(t, client, http.MethodGet, old.url("/api/v2"), host, nil, "")
			baseIndex.require(t, http.StatusOK, "")
			openAPILiveNoLink(t, baseIndex)
			if docs := openAPILiveJSON[openAPILiveIndex](t, baseIndex).Docs; docs != "skills/dispatch/SKILL.md" {
				t.Errorf("base GET /api/v2 docs = %q, want skills/dispatch/SKILL.md", docs)
			}
		}
	})
}

func openAPILiveAcceptRoute(t *testing.T, index serviceDescReply, expiry string) json.RawMessage {
	t.Helper()
	var accept json.RawMessage
	for _, row := range openAPILiveJSON[struct {
		Routes []json.RawMessage `json:"routes"`
	}](t, index).Routes {
		var route struct {
			Method      string `json:"method"`
			Path        string `json:"path"`
			Description string `json:"description"`
		}
		if err := json.Unmarshal(row, &route); err != nil {
			t.Fatalf("%s: decode accept route candidate: %v", index.request, err)
		}
		if route.Method != http.MethodPost || route.Path != "/api/v1/messages/{id}/deliveries/{attempt}/accept" {
			continue
		}
		if accept != nil {
			t.Fatalf("%s: duplicate accept route", index.request)
		}
		if strings.Count(route.Description, expiry) != 1 || bytes.Count(row, []byte(expiry)) != 1 {
			t.Fatalf("%s: accept route description %q does not contain exactly one copy of %q", index.request, route.Description, expiry)
		}
		accept = row
	}
	if accept == nil {
		t.Fatalf("%s: no POST accept route", index.request)
	}
	return accept
}
