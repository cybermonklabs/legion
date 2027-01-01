package main

import (
	"slices"
	"strings"
	"testing"
)

const httpOperatorShape = `
import ("bytes"; "context"; "encoding/json"; "io"; "net/http"; "net/url"; "strconv"; "sync")

var DaemonClient = sync.OnceValue(func() *http.Client { return &http.Client{} })

type Operator struct {
	Base   string
	Bearer string
}

func (op Operator) Do(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	route := op.Base + path
	request, err := http.NewRequestWithContext(ctx, method, route, reader)
	if err != nil {
		return 0, nil, err
	}
	if op.Bearer != "" {
		request.Header.Set("Authorization", "Bearer "+op.Bearer)
	}
	response, err := DaemonClient().Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(response.Body)
	return response.StatusCode, answer, err
}

type operatorCall struct{ address string }

func (c *operatorCall) connect() (Operator, bool) { return Operator{Base: c.address}, true }

func (c *operatorCall) send(ctx context.Context, op Operator, method, path string, body any) int {
	_, _, ok := c.request(ctx, op, method, path, body)
	if !ok {
		return 1
	}
	return 0
}

func (c *operatorCall) request(ctx context.Context, op Operator, method, path string, body any) (int, []byte, bool) {
	status, answer, _, ok := c.requestCut(ctx, op, method, path, body)
	return status, answer, ok
}

func (c *operatorCall) requestCut(ctx context.Context, op Operator, method, path string, body any) (int, []byte, bool, bool) {
	status, answer, err := op.Do(ctx, method, path, body)
	if err != nil {
		return 0, nil, false, false
	}
	return status, answer, false, true
}

const OperatorCheckRescheduleRoute = "/legion/v1/operator/checks/reschedule"

func reschedule(ctx context.Context, c *operatorCall) int {
	op, ok := c.connect()
	if !ok {
		return 1
	}
	return c.send(ctx, op, http.MethodPost, OperatorCheckRescheduleRoute, nil)
}

const claimsRoute = "/legion/v1/operator/claims"

type claimsCall struct{ *operatorCall }

func (c *claimsCall) send(ctx context.Context, op Operator, method, path string, body any) int {
	return c.operatorCall.send(ctx, op, method, claimsRoute+path, body)
}

type Action func(ctx context.Context) int

func claimRequest(request string) func(c *claimsCall) Action {
	return func(c *claimsCall) Action {
		token := new(string)
		return func(ctx context.Context) int {
			op, ok := c.connect()
			if !ok {
				return 1
			}
			return c.send(ctx, op, http.MethodPost, "/"+url.PathEscape(*token)+"/"+request, nil)
		}
	}
}

func Commands() []func(c *claimsCall) Action {
	return []func(c *claimsCall) Action{
		claimRequest("stop"),
		claimRequest("close"),
	}
}

func claimsPagePath(after string) string {
	query := url.Values{"limit": {strconv.Itoa(100)}}
	if after != "" {
		query.Set("after", after)
	}
	return claimsRoute + "?" + query.Encode()
}

func claimPages(get func(path string) ([]byte, bool), read func(page int, answer []byte) (string, error)) (bool, error) {
	for page, after := 0, ""; ; page++ {
		answer, ok := get(claimsPagePath(after))
		if !ok {
			return false, nil
		}
		next, err := read(page, answer)
		if err != nil {
			return true, err
		}
		if next == "" {
			return true, nil
		}
		after = next
	}
}

func everyClaimPaged(get func(path string) ([]byte, bool)) (bool, error) {
	return claimPages(get, func(page int, answer []byte) (string, error) { return "", nil })
}

func (c *claimsCall) listPage(ctx context.Context, op Operator) func(path string) ([]byte, bool) {
	return func(path string) ([]byte, bool) {
		_, answer, ok := c.request(ctx, op, http.MethodGet, path, nil)
		return answer, ok
	}
}

func (c *claimsCall) EveryClaim(ctx context.Context, op Operator) bool {
	ok, _ := everyClaimPaged(c.listPage(ctx, op))
	return ok
}

func (c *claimsCall) Failed(ctx context.Context, op Operator) bool {
	ok, _ := claimPages(c.listPage(ctx, op), func(int, []byte) (string, error) { return "", nil })
	return ok
}

func List(ctx context.Context, c *claimsCall, op Operator) bool {
	return c.EveryClaim(ctx, op) && c.Failed(ctx, op)
}

func rescheduleHandler(http.ResponseWriter, *http.Request) {}
func listClaims(http.ResponseWriter, *http.Request)        {}
func stopClaim(http.ResponseWriter, *http.Request)         {}
func closeClaim(http.ResponseWriter, *http.Request)        {}

func Install(m *http.ServeMux) {
	m.HandleFunc("POST /legion/v1/operator/checks/reschedule", rescheduleHandler)
	m.HandleFunc("GET /legion/v1/operator/claims", listClaims)
	m.HandleFunc("POST /legion/v1/operator/claims/{claim}/stop", stopClaim)
	m.HandleFunc("POST /legion/v1/operator/claims/{claim}/close", closeClaim)
}
`

const httpCipherShape = `
import ("bytes"; "context"; "io"; "net/http")

type client struct {
	base string
	http *http.Client
}

func (c *client) doProof(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	return io.ReadAll(response.Body)
}

func retryStale(ctx context.Context, what string, call func(ctx context.Context) ([]byte, error)) ([]byte, error) {
	return call(ctx)
}

func (c *client) GrantValues(ctx context.Context, grantID string, body []byte) ([]byte, error) {
	path := "/v1/grants/" + grantID + "/values"
	return retryStale(ctx, "release a grant", func(ctx context.Context) ([]byte, error) {
		raw, err := c.doProof(ctx, http.MethodPost, path, body)
		if body != nil && err != nil {
			body = nil
			return c.doProof(ctx, http.MethodPost, path, nil)
		}
		return raw, err
	})
}

func Release(ctx context.Context, c *client, grantID *string) error {
	_, err := c.GrantValues(ctx, *grantID, nil)
	return err
}

func grantValues(http.ResponseWriter, *http.Request) {}

func Install(m *http.ServeMux) { m.HandleFunc("POST /v1/grants/{id}/values", grantValues) }
`

const httpRevokeShape = `
import ("context"; "encoding/json"; "net/http"; "net/url"; "strings")

type provider struct{ raw []byte }

func (p *provider) Claims(v any) error { return json.Unmarshal(p.raw, v) }

type endpointString string

type codeFlowIssuer struct {
	clientID      string
	revocationURL string
}

func discoverCodeFlow(p *provider, clientID string) (*codeFlowIssuer, error) {
	var metadata struct {
		RevocationEndpoint endpointString ` + "`json:\"revocation_endpoint\"`" + `
	}
	if err := p.Claims(&metadata); err != nil {
		return nil, err
	}
	return &codeFlowIssuer{clientID: clientID, revocationURL: string(metadata.RevocationEndpoint)}, nil
}

type CodeFlow struct {
	p            *provider
	revokeClient *http.Client
}

func (f *CodeFlow) Revoke(ctx context.Context, refreshToken string) error {
	issuer, err := discoverCodeFlow(f.p, "dispatch")
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, issuer.revocationURL, strings.NewReader(url.Values{"token": {refreshToken}}.Encode()))
	if err != nil {
		return err
	}
	response, err := f.revokeClient.Do(request)
	if err != nil {
		return err
	}
	return response.Body.Close()
}
`

const httpRegistryShape = `
import ("bytes"; "context"; "net/http"; "net/url"; "strings")

type Writer struct {
	baseURL, token string
	client         *http.Client
}

func New(baseURL string) *Writer { return &Writer{baseURL: strings.TrimRight(baseURL, "/"), client: &http.Client{}} }

func (w *Writer) Entry(ctx context.Context, session string) int {
	return w.put(ctx, "PUT /v1/legion/agents/sessions/{id}", "/v1/legion/agents/sessions/"+url.PathEscape(session), session)
}

func (w *Writer) Answering(ctx context.Context, project string) int {
	return w.put(ctx, "PUT /v1/legion/projects/{project}", "/v1/legion/projects/"+url.PathEscape(project), "")
}

func (w *Writer) put(ctx context.Context, route, path, session string) int {
	target := w.baseURL + path
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, target, bytes.NewReader(nil))
	if err != nil {
		return 1
	}
	response, err := w.client.Do(request)
	if err != nil {
		return 2
	}
	defer response.Body.Close()
	return 0
}

func sessionEntry(http.ResponseWriter, *http.Request) {}
func projectEntry(http.ResponseWriter, *http.Request) {}

func Install(m *http.ServeMux) {
	m.HandleFunc("/v1/legion/agents/sessions/", sessionEntry)
	m.HandleFunc("/v1/legion/projects/", projectEntry)
}
`

func httpWrapperRows(w *world) map[string]row {
	got := map[string]row{}
	for _, r := range w.httpClients(w.routes()) {
		got[r.From[0].Expr+" | "+r.Name] = r
	}
	return got
}

func httpWrapperKeys(got map[string]row) []string {
	var keys []string
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// The wrappers the pin calls through (clicmd.Operator.Do under operatorCall.send, registrywrite's
// put) give a row at each caller with the caller's fixed method and path. No rule of this file:
// the climb already does it; this pins it.
func TestHTTPWrapperCallersAreRows(t *testing.T) {
	got := httpWrapperRows(fixture(t, "", httpOperatorShape))
	reschedule, ok := got["c.send(ctx, op, http.MethodPost, OperatorCheckRescheduleRoute, nil) | POST /legion/v1/operator/checks/reschedule"]
	if !ok || !strings.HasSuffix(handlerSymbol(reschedule), ".rescheduleHandler") {
		t.Fatalf("operatorCall.send's caller is a row joined to its route: %v", httpWrapperKeys(got))
	}
	registry := httpWrapperRows(fixture(t, "", httpRegistryShape))
	for key, handler := range map[string]string{
		`w.put(ctx, "PUT /v1/legion/agents/sessions/{id}", "/v1/legion/agents/sessions/"+url.PathEscape(session), session) | PUT /v1/legion/agents/sessions/{x}`: ".sessionEntry",
		`w.put(ctx, "PUT /v1/legion/projects/{project}", "/v1/legion/projects/"+url.PathEscape(project), "") | PUT /v1/legion/projects/{x}`:                      ".projectEntry",
	} {
		if r, ok := registry[key]; !ok || !strings.HasSuffix(handlerSymbol(r), handler) {
			t.Fatalf("put's caller %q is a row joined to %s: %v", key, handler, httpWrapperKeys(registry))
		}
	}
}

// A closure a factory returns reads the factory's parameter through the variable it captured, two
// closures deep (claimRequest("stop") -> func(c) -> func(ctx)): the send is one row per value the
// factory's callers pass, each joined to its own route, and the how names those callers.
func TestHTTPFactoryParameterIsEachCallersValue(t *testing.T) {
	got := httpWrapperRows(fixture(t, "", httpOperatorShape))
	site := `c.send(ctx, op, http.MethodPost, "/"+url.PathEscape(*token)+"/"+request, nil)`
	for name, handler := range map[string]string{
		"POST /legion/v1/operator/claims/{x}/stop":  ".stopClaim",
		"POST /legion/v1/operator/claims/{x}/close": ".closeClaim",
	} {
		r, ok := got[site+" | "+name]
		if !ok || !strings.HasSuffix(handlerSymbol(r), handler) {
			t.Fatalf("claimRequest's send is a row %s joined to %s: %v", name, handler, httpWrapperKeys(got))
		}
		if how := onlyVia(t, r).How; !strings.Contains(how, `parameter request of example.org/fixture.claimRequest, which its callers pass as "stop" at fixture.go:`) || !strings.Contains(how, `and "close" at fixture.go:`) {
			t.Fatalf("the how names the factory's callers and their values: %s", how)
		}
	}
	if _, ok := got[site+" | POST /legion/v1/operator/claims/{x}/{x}"]; ok {
		t.Fatalf("no row leaves the action open: %v", httpWrapperKeys(got))
	}
}

// A closure the code calls only through a function value (listPage returns it, everyClaimPaged and
// claimPages pass it down, claimPages calls it with a fixed path and a query) is climbed through
// that call: the row is at the call, with its fixed path, and the how says the call is through a
// function value.
func TestHTTPClosureCalledThroughAFunctionValue(t *testing.T) {
	got := httpWrapperRows(fixture(t, "", httpOperatorShape))
	r, ok := got["get(claimsPagePath(after)) | GET /legion/v1/operator/claims"]
	if !ok || !strings.HasSuffix(handlerSymbol(r), ".listClaims") || r.From[0].Symbol != "example.org/fixture.claimPages" {
		t.Fatalf("claimPages's call of the page reader is a row joined to the claims list: %v", httpWrapperKeys(got))
	}
	if how := onlyVia(t, r).How; !strings.Contains(how, "calls (*example.org/fixture.claimsCall).listPage$1 through a function value that (*example.org/fixture.claimsCall).listPage makes") {
		t.Fatalf("the how names the call through a function value: %s", how)
	}
	for key := range got {
		if strings.HasPrefix(key, "c.request(ctx, op, http.MethodGet, path, nil)") {
			t.Fatalf("the closure itself keeps no open row: %v", httpWrapperKeys(got))
		}
	}
}

// A path a method builds into a local that a retry closure reads is that local's value: the
// fixed prefix and suffix around the grant id. The closure runs within the method, so the method's
// callers fill the grant id: the row is at each caller, joined to the route.
func TestHTTPCapturedPathIsTheEnclosingFunctionsValue(t *testing.T) {
	got := httpWrapperRows(fixture(t, "", httpCipherShape))
	r, ok := got["c.GrantValues(ctx, *grantID, nil) | POST /v1/grants/{x}/values"]
	if !ok || !strings.HasSuffix(handlerSymbol(r), ".grantValues") {
		t.Fatalf("GrantValues's caller is a row joined to the grant values route: %v", httpWrapperKeys(got))
	}
	if len(got) != 1 {
		t.Fatalf("the two sends of the retry closure are the caller's one request: %v", httpWrapperKeys(got))
	}
}

// A URL a decoder reads from a document at run time stays open, and the reason says where the
// code sets the field and what fills the value it copies.
func TestHTTPDecodedURLStaysOpenAndSaysWhereItIsSet(t *testing.T) {
	got := httpWrapperRows(fixture(t, "", httpRevokeShape))
	r, ok := got["f.revokeClient.Do(request) | POST (runtime path)"]
	if !ok {
		t.Fatalf("Revoke's send is an open row: %v", httpWrapperKeys(got))
	}
	open, isOpen := r.To.(openEnd)
	want := "field revocationURL of codeFlowIssuer, which fixture.go:"
	fills := "sets it from field RevocationEndpoint of local metadata, which (*example.org/fixture.provider).Claims fills at fixture.go:"
	if !isOpen || !strings.Contains(open.Reason, want) || !strings.Contains(open.Reason, fills) {
		t.Fatalf("the open reason names where the field is set and what fills it: %+v", r.To)
	}
}
