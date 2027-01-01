package main

import (
	"strings"
	"testing"
)

const httpSharedSend = `
import ("bytes"; "context"; "net/http")
type Client struct{ baseURL string; httpClient *http.Client }
func (c *Client) roundTrip(request *http.Request) (*http.Response, error) {
	return c.httpClient.Do(request)
}
func (c *Client) do(ctx context.Context, route string, build func() (*http.Request, error), transport func(error) error) (*http.Response, error) {
	try := func(shared bool) (*http.Response, error) {
		request, err := build()
		if err != nil {
			return nil, err
		}
		if shared {
			request.Header.Set("Authorization", "shared")
		}
		response, err := c.roundTrip(request)
		if err != nil {
			return nil, transport(err)
		}
		return response, nil
	}
	tryIdentity := func() (*http.Response, error) { return try(false) }
	response, err := tryIdentity()
	if err == nil {
		return response, nil
	}
	return try(true)
}
func (c *Client) get(ctx context.Context, route, query string) (*http.Response, error) {
	return c.do(ctx, "GET "+route, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+route+query, nil)
	}, func(err error) error { return err })
}
func (c *Client) ListSessions(ctx context.Context) (*http.Response, error) {
	return c.get(ctx, "/v1/sessions", "")
}
func (c *Client) Unsubscribe(ctx context.Context, body []byte) (*http.Response, error) {
	return c.do(ctx, "POST /v1/interests/unsubscribe", func() (*http.Request, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/interests/unsubscribe", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		request.Header.Set("Content-Type", "application/json")
		return request, nil
	}, func(err error) error { return err })
}
func sessions(http.ResponseWriter, *http.Request) {}
func unsubscribe(http.ResponseWriter, *http.Request) {}
func Install(m *http.ServeMux) {
	m.HandleFunc("GET /v1/sessions", sessions)
	m.HandleFunc("POST /v1/interests/unsubscribe", unsubscribe)
}
`

// A request a closure builds through a function parameter of the function that encloses it is
// the request each caller of that function passes: one row per caller, each joined to its route.
func TestHTTPRequestFromAPassedBuilderIsEachCallersRequest(t *testing.T) {
	w := fixture(t, "", httpSharedSend)
	for _, r := range w.http(w.routes()) {
		if strings.Contains(r.From[0].Symbol, ".do$") {
			t.Fatalf("no row stays in the shared send: %+v", r)
		}
	}
	list, ok := httpRowsFrom(w, "(*example.org/fixture.Client).ListSessions")["GET /v1/sessions"]
	if !ok || !strings.HasSuffix(handlerSymbol(list), ".sessions") {
		t.Fatalf("ListSessions's route joins its handler: %+v", httpRowsFrom(w, "(*example.org/fixture.Client).ListSessions"))
	}
	if v := onlyVia(t, list); !strings.Contains(v.How, "(*example.org/fixture.Client).do") {
		t.Fatalf("the how names the shared send the request passes through: %+v", v)
	}
	unsub, ok := httpRowsFrom(w, "(*example.org/fixture.Client).Unsubscribe")["POST /v1/interests/unsubscribe"]
	if !ok || !strings.HasSuffix(handlerSymbol(unsub), ".unsubscribe") {
		t.Fatalf("Unsubscribe's route joins its handler: %+v", httpRowsFrom(w, "(*example.org/fixture.Client).Unsubscribe"))
	}
}

// A request a closure captures is the request its enclosing function holds: one the function
// builds, or its own parameter, whose callers pass the request; a parameter a closure reads is
// kept in a cell that the function's own call reads too.
func TestHTTPCapturedRequestIsTheEnclosingFunctionsRequest(t *testing.T) {
	got := httpRowsAt(fixture(t, "", `
import "net/http"
func send(client *http.Client, request *http.Request) error {
	_, err := client.Do(request)
	return err
}
func watch(client *http.Client, request *http.Request, name func() string) error {
	_ = name()
	return send(client, request)
}
func call(client *http.Client, request *http.Request) error {
	return watch(client, request, func() string { return request.URL.Path })
}
func Mint(client *http.Client, base string) error {
	request, _ := http.NewRequest(http.MethodPost, base+"/app/installations/1/access_tokens", nil)
	return call(client, request)
}
func inTx(f func() error) error { return f() }
func retry(client *http.Client, request *http.Request) error {
	return inTx(func() error { return send(client, request) })
}
func Refresh(client *http.Client, base string) error {
	request, _ := http.NewRequest(http.MethodPost, base+"/api/oauth.v2.access", nil)
	return retry(client, request)
}
func await(try func() error) error { return try() }
func AwaitServer(url string) error {
	client := http.Client{}
	request, err := http.NewRequest(http.MethodGet, url+"/ping", nil)
	if err != nil {
		return err
	}
	return await(func() error {
		_, err := client.Do(request)
		return err
	})
}
`))
	for expr, name := range map[string]string{
		"call(client, request)":  "POST /app/installations/1/access_tokens",
		"retry(client, request)": "POST /api/oauth.v2.access",
		"client.Do(request)":     "GET /ping",
	} {
		if r, ok := got[expr]; !ok || r.Name != name {
			t.Fatalf("the row at %s sends %s: %+v", expr, name, got[expr])
		}
	}
}
