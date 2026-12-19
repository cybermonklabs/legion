package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const wantServiceDescLink = `</api/v2/openapi>; rel="service-desc"`

// TestEveryAPIV2AnswerLinksTheDocumentOnce follows discovery through the handler main serves,
// including answers written before a route runs and answers the drain or keyed layer writes.
// The path as received decides which answers link the document, even on redirects.
func TestEveryAPIV2AnswerLinksTheDocumentOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const person = "alice@example.com"

	// The same boot settings enable the host and trusted-proxy refusals in both inventories.
	router := func(t *testing.T, hooks string) http.Handler {
		t.Helper()
		boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{
			"DISPATCH_SERVER_URL":           devSignInOrigin,
			"DISPATCH_TRUSTED_PROXY_RANGES": "192.0.2.0/24",
			"DISPATCH_TEST_HOOKS":           hooks,
		}))
		if err != nil {
			t.Fatal(err)
		}
		return routerFor(t, boot, routes.AppContextOptions{Store: database, ServerURL: devSignInOrigin})
	}
	serve := func(inner http.Handler) http.Handler {
		return dispatchHandler(inner, metrics.New(), database, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil, consumernames.ModeFixed)
	}
	// The test client sees the redirect itself, not the answer at its Location. The proxy row
	// uses a recorder because its peer must be in the trusted range, not on loopback.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(client.CloseIdleConnections)
	request := func(t *testing.T, serverURL, method, path, body string) *http.Request {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, serverURL+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = strings.TrimPrefix(devSignInOrigin, "http://")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		return req
	}
	send := func(t *testing.T, req *http.Request) serviceDescReply {
		t.Helper()
		response, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", req.Method, req.URL.RequestURI(), err)
		}
		return readServiceDescReply(t, response)
	}

	t.Run("every-mounted-route", func(t *testing.T) {
		wildcard := regexp.MustCompile(`\{[^{}]+\}`)
		for _, mount := range []struct{ name, hooks string }{{"no-hooks", ""}, {"with-hooks", "1"}} {
			t.Run(mount.name, func(t *testing.T) {
				url := serviceDescServer(t, serve(router(t, mount.hooks)))
				index := send(t, request(t, url, http.MethodGet, "/api/v2", ""))
				index.require(t, http.StatusOK, "")
				var inventory struct {
					Total int `json:"total"`
					Items []struct {
						Method string `json:"method"`
						Path   string `json:"path"`
					} `json:"items"`
				}
				if err := json.Unmarshal(index.body, &inventory); err != nil {
					t.Fatalf("read route index: %v", err)
				}
				walked, hasHooks := 0, false
				for _, entry := range inventory.Items {
					hasHooks = hasHooks || strings.HasPrefix(entry.Path, "/api/v2/_test/")
					path := wildcard.ReplaceAllString(entry.Path, "x")
					answer := send(t, request(t, url, entry.Method, path, ""))
					answer.requireLink(t)
					walked++
				}
				if inventory.Total == 0 || walked < inventory.Total {
					t.Errorf("walked %d routes on the index's first page, want all %d routes and a nonempty index", walked, inventory.Total)
				}
				if hasHooks != (mount.hooks == "1") {
					t.Errorf("the index lists test hooks: %t, want %t", hasHooks, mount.hooks == "1")
				}
				t.Logf("walked %d of %d routes", walked, inventory.Total)
			})
		}
	})

	handler := serve(router(t, ""))
	url := serviceDescServer(t, handler)
	for _, row := range []struct {
		name, method, path string
		status             int
		code               string
	}{
		{"index", http.MethodGet, "/api/v2", http.StatusOK, ""},
		{"no-route", http.MethodGet, "/api/v2/no-such-route", http.StatusNotFound, "NO_ROUTE"},
		{"ORIGIN_REFUSED", http.MethodPost, "/api/v2/issues", http.StatusForbidden, "ORIGIN_REFUSED"},
		{"HOST_MISMATCH", http.MethodGet, "/api/v2", http.StatusMisdirectedRequest, "HOST_MISMATCH"},
		{"QUERY_KEY_UNKNOWN", http.MethodGet, "/api/v2?typo=1", http.StatusBadRequest, "QUERY_KEY_UNKNOWN"},
		{"body-drain", http.MethodPost, "/api/v2/issues?typo=1", http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := ""
			if row.name == "body-drain" {
				// The decoder refuses the query without reading the body; the drain replaces its 400.
				body = `{"title":"` + strings.Repeat("x", contracts.JSONRequestMaxBytes) + `"}`
			}
			req := request(t, url, row.method, row.path, body)
			switch row.name {
			case "HOST_MISMATCH":
				req.Host = "elsewhere.example"
			case "ORIGIN_REFUSED":
				signedIn(t, req, person)
				req.Header.Set("Origin", "https://elsewhere.example")
			case "body-drain":
				signedIn(t, req, person)
				req.Header.Set("Origin", devSignInOrigin)
			}
			answer := send(t, req)
			answer.require(t, row.status, row.code)
			answer.requireLink(t)
		})
	}

	t.Run("FORWARDED_FOR_INVALID", func(t *testing.T) {
		req := request(t, url, http.MethodGet, "/api/v2", "")
		req.RemoteAddr = "192.0.2.10:12345"
		req.Header.Set("X-Forwarded-For", "198.51.100.20")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		response := recorder.Result()
		response.Request = req
		answer := readServiceDescReply(t, response)
		answer.require(t, http.StatusBadRequest, "FORWARDED_FOR_INVALID")
		answer.requireLink(t)
	})

	// Go's outer mux answers 307 before the router can see the original path.
	t.Run("outer-mux-redirects", func(t *testing.T) {
		for _, row := range []struct{ name, path, location string }{
			{"double-slash", "/api/v2//issues", "/api/v2/issues"},
			{"dot", "/api/v2/./issues", "/api/v2/issues"},
			{"dot-dot", "/api/v2/../v1", "/api/v1"},
		} {
			t.Run(row.name, func(t *testing.T) {
				answer := send(t, request(t, url, http.MethodGet, row.path, ""))
				answer.require(t, http.StatusTemporaryRedirect, "")
				if got := answer.header.Get("Location"); got != row.location {
					t.Errorf("%s: Location = %q, want %q", answer.request, got, row.location)
				}
				answer.requireLink(t)
			})
		}
	})

	t.Run("document-and-304", func(t *testing.T) {
		document := send(t, request(t, url, http.MethodGet, "/api/v2/openapi", ""))
		document.require(t, http.StatusOK, "")
		document.requireLink(t)
		tag := document.header.Get("ETag")
		if tag == "" {
			t.Fatal("GET /api/v2/openapi did not answer an ETag for revalidation")
		}
		req := request(t, url, http.MethodGet, "/api/v2/openapi", "")
		req.Header.Set("If-None-Match", tag)
		answer := send(t, req)
		answer.require(t, http.StatusNotModified, "")
		answer.requireLink(t)
	})

	t.Run("keyed-write-and-replay", func(t *testing.T) {
		if _, err := database.Pool.Exec(t.Context(), `insert into people (email) values ($1)`, person); err != nil {
			t.Fatalf("record the signed-in person: %v", err)
		}
		if _, err := database.Pool.Exec(t.Context(), `
			insert into projects (key, name, default_assignee) values ('DESC', 'Discovery', $1)`, person); err != nil {
			t.Fatalf("seed the issue's project: %v", err)
		}
		for _, attempt := range []struct{ name, replayed string }{{"first", ""}, {"repeat", "?1"}} {
			t.Run(attempt.name, func(t *testing.T) {
				req := signedIn(t, request(t, url, http.MethodPost, "/api/v2/issues", `{"project":"DESC","title":"Link discovery"}`), person)
				req.Header.Set("Origin", devSignInOrigin)
				req.Header.Set("Idempotency-Key", `"link-discovery"`)
				answer := send(t, req)
				answer.require(t, http.StatusCreated, "")
				if got := answer.header.Get("Idempotency-Replayed"); got != attempt.replayed {
					t.Errorf("Idempotency-Replayed = %q, want %q", got, attempt.replayed)
				}
				answer.requireLink(t)
			})
		}
	})

	t.Run("outside-v2", func(t *testing.T) {
		for _, row := range []struct {
			path   string
			status int
		}{
			{"/api/v1", http.StatusOK},
			{"/api/v1/no-such-route", http.StatusNotFound},
			{"/api/v1/../v2/issues", http.StatusTemporaryRedirect},
			{"/api/v20", http.StatusNotFound},
			{"/healthz", http.StatusOK},
			{"/livez", http.StatusNoContent},
			{"/metrics", http.StatusOK},
			{"/auth/whoami", http.StatusUnauthorized},
		} {
			answer := send(t, request(t, url, http.MethodGet, row.path, ""))
			if answer.status != row.status {
				t.Errorf("%s: status %d, want %d", answer.request, answer.status, row.status)
			}
			if row.status == http.StatusTemporaryRedirect && answer.header.Get("Location") != "/api/v2/issues" {
				t.Errorf("%s: Location = %q, want /api/v2/issues", answer.request, answer.header.Get("Location"))
			}
			links := answer.header.Values("Link")
			if slices.ContainsFunc(links, serviceDescRelation) {
				t.Errorf("%s: Link %q, want no service-desc relation", answer.request, links)
			}
			if row.path == "/api/v1" && !slices.Contains(links, `</api/v2>; rel="successor-version"`) {
				t.Errorf("%s: Link %q does not name /api/v2 as successor-version", answer.request, links)
			}
		}
	})

	t.Run("alongside-next", func(t *testing.T) {
		const nextLink = `</api/v2/next>; rel="next"`
		inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Add("Link", nextLink)
			w.WriteHeader(http.StatusNoContent)
		})
		url := serviceDescServer(t, serve(inner))
		answer := send(t, request(t, url, http.MethodGet, "/api/v2/issues", ""))
		answer.require(t, http.StatusNoContent, "")
		answer.requireLink(t)
		if links := answer.header.Values("Link"); len(links) != 2 || !slices.Contains(links, nextLink) {
			t.Errorf("%s: Link %q, want the handler's %q beside the service-desc link", answer.request, links, nextLink)
		}
	})
}

// serviceDescServer listens on a test-only loopback address so clients can read the actual wire
// headers without sharing a listener with any other command test.
func serviceDescServer(t *testing.T, handler http.Handler) string {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return server.URL
}

// serviceDescReply keeps the request label beside the response so a failed inventory row names
// the route it read rather than stopping the walk.
type serviceDescReply struct {
	request string
	status  int
	header  http.Header
	body    []byte
}

// readServiceDescReply reads and closes the body so the client can reuse its connection when
// walking the index. A row that needs to check an error code reads it from these bytes.
func readServiceDescReply(t *testing.T, response *http.Response) serviceDescReply {
	t.Helper()
	defer response.Body.Close()
	label := response.Request.Method + " " + response.Request.URL.RequestURI()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("%s: read response: %v", label, err)
	}
	return serviceDescReply{label, response.StatusCode, response.Header, body}
}

// require checks that the request reached the intended writer before the test checks its Link.
func (answer serviceDescReply) require(t *testing.T, status int, code string) {
	t.Helper()
	gotCode := ""
	if answer.status >= http.StatusBadRequest {
		gotCode = errorCodeOf(string(answer.body))
	}
	if answer.status != status || gotCode != code {
		t.Fatalf("%s answered %d %q, want %d %q: %.512s", answer.request, answer.status, gotCode, status, code, answer.body)
	}
}

// requireLink reports missing, duplicate or misdirected discovery links without stopping the
// walk at the first route that fails.
func (answer serviceDescReply) requireLink(t *testing.T) {
	t.Helper()
	links := answer.header.Values("Link")
	count := 0
	for _, link := range links {
		if serviceDescRelation(link) {
			count++
		}
	}
	if count != 1 || !slices.Contains(links, wantServiceDescLink) {
		t.Errorf("%s answered %d with Link %q, want exactly one %q", answer.request, answer.status, links, wantServiceDescLink)
	}
}

// serviceDescRelation identifies discovery links by relation so a link to the wrong target is
// not mistaken for a different kind of link.
func serviceDescRelation(value string) bool {
	return strings.Contains(value, `; rel="service-desc"`)
}
