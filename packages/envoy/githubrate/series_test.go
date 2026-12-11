package githubrate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

type failedRoundTrip struct{}

func (failedRoundTrip) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection failed")
}

type interruptedBody struct { sent, closed bool }

func (b *interruptedBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, `{"query":`), nil
	}
	return 0, errInterruptedBody
}
func (b *interruptedBody) Close() error { b.closed = true; return nil }

var errInterruptedBody = errors.New("body interrupted")

func TestObserverCountsEachAttemptIncludingNotModifiedAndTransportFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Resource", "core")
		switch r.URL.Path {
		case "/not-modified":
			w.WriteHeader(http.StatusNotModified)
		case "/forbidden":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"secondary rate limit"}`)
		case "/limited":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/repos/o/r/issues/1/comments":
			w.WriteHeader(http.StatusCreated)
		}
	}))
	defer server.Close()
	counter := NewCounter()
	counter.RegisterInstallation("token", "4242", "implement")
	counter.RegisterAppIdentity("jwt", "review")
	var got []Answered
	counter.SetObserver(func(a Answered) { got = append(got, a) })
	client := &http.Client{Transport: counter.Transport(nil)}
	send := func(method, path, token, caller string) {
		t.Helper()
		req, err := http.NewRequestWithContext(WithCaller(context.Background(), caller), method, server.URL+path, nil)
		if err != nil { t.Fatal(err) }
		req.Header.Set("Authorization", "Bearer "+token)
		response, err := client.Do(req)
		if err != nil { t.Fatal(err) }
		response.Body.Close()
	}
	for _, path := range []string{"/ok", "/not-modified", "/forbidden", "/limited"} {
		send(http.MethodGet, path, "token", "pull_request_reads")
	}
	send(http.MethodPost, "/repos/o/r/issues/1/comments", "token", "outbox")
	send(http.MethodPost, "/app/installations/4242/access_tokens", "jwt", "other")
	req, _ := http.NewRequestWithContext(WithCaller(context.Background(), "outbox"), http.MethodGet, server.URL+"/failed", nil)
	req.Header.Set("Authorization", "Bearer token")
	_, _ = counter.Transport(failedRoundTrip{}).RoundTrip(req)
	want := []Answered{
		{Installation: "4242", App: "implement", Caller: "pull_request_reads", Bucket: "core", Status: 200},
		{Installation: "4242", App: "implement", Caller: "pull_request_reads", Bucket: "core", Status: 304},
		{Installation: "4242", App: "implement", Caller: "pull_request_reads", Bucket: "core", Status: 403},
		{Installation: "4242", App: "implement", Caller: "pull_request_reads", Bucket: "core", Status: 429},
		{Installation: "4242", App: "implement", Caller: "outbox", Bucket: "core", Status: 201, ContentWrite: true},
		{Installation: "none", App: "review", Caller: "other", Bucket: "core", Status: 200},
		{Installation: "4242", App: "implement", Caller: "outbox", Bucket: "other", Status: 0},
	}
	if !reflect.DeepEqual(got, want) { t.Fatalf("answers = %#v; want %#v", got, want) }
}

func TestContentWriteExcludesReadsMintAndGraphQL(t *testing.T) {
	for _, row := range []struct{ method, path string; want bool }{
		{"GET", "/repos/o/r/issues", false}, {"HEAD", "/repos/o/r/issues", false},
		{"POST", "/repos/o/r/issues/1/comments", true}, {"PATCH", "/repos/o/r/issues/1", true},
		{"POST", "/app/installations/4242/access_tokens", false},
		{"POST", "/api/v3/app/installations/4242/access_tokens", false},
		{"POST", "/graphql", false}, {"POST", "/api/graphql", false},
	} {
		req := httptest.NewRequest(row.method, "http://example.test"+row.path, nil)
		if got := ContentWrite(req); got != row.want { t.Errorf("%s %s = %t; want %t", row.method, row.path, got, row.want) }
	}
}

func TestContentWriteClassifiesGraphQLOperations(t *testing.T) {
	for _, row := range []struct { query string; want bool }{
		{"query { viewer { login } }", false},
		{"{ viewer { login } }", false},
		{"# comment\nmutation($id: ID!) { updateRefs(input: {repositoryId: $id}) { clientMutationId } }", true},
		{"query mutationName { viewer { login } }", false},
	} {
		encoded, err := json.Marshal(map[string]string{"query": row.query})
		if err != nil { t.Fatal(err) }
		req, err := http.NewRequest(http.MethodPost, "https://example.test/graphql", bytes.NewReader(encoded))
		if err != nil { t.Fatal(err) }
		if got := ContentWrite(req); got != row.want { t.Errorf("%q = %t; want %t", row.query, got, row.want) }
		got, err := io.ReadAll(req.Body)
		if err != nil || !bytes.Equal(got, encoded) { t.Errorf("request body changed: %q, %v", got, err) }
	}
}

func TestGraphQLNamedOperationAndNonReplayableBody(t *testing.T) {
	const document = `fragment Person on User { login }
query Read($v: Input = {text: "mutation"}) { viewer { ...Person } }
mutation Write { updateRefs(input: {message: "query { ignored }"}) { clientMutationId } }`
	for _, row := range []struct { operation string; want bool }{
		{"Read", false}, {"Write", true},
	} {
		body, err := json.Marshal(map[string]string{"query": document, "operationName": row.operation})
		if err != nil { t.Fatal(err) }
		req := httptest.NewRequest(http.MethodPost, "http://example.test/graphql", io.NopCloser(bytes.NewReader(body)))
		if req.GetBody != nil { t.Fatal("test requires a non-replayable request") }
		if got := ContentWrite(req); got != row.want { t.Errorf("%s: got %t, want %t", row.operation, got, row.want) }
		got, err := io.ReadAll(req.Body)
		if err != nil || !bytes.Equal(got, body) { t.Fatalf("%s: body changed: %q, %v", row.operation, got, err) }
	}
}

func TestGraphQLNonReplayableMutationReachesServerUnchanged(t *testing.T) {
	body := []byte(`{"query":"mutation Write { updateRefs { clientMutationId } }","operationName":"Write"}`)
	var received []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	counter := NewCounter()
	var answer Answered
	counter.SetObserver(func(a Answered) { answer = a })
	req, err := http.NewRequest(http.MethodPost, server.URL+"/graphql", io.NopCloser(bytes.NewReader(body)))
	if err != nil { t.Fatal(err) }
	if req.GetBody != nil { t.Fatal("test requires a non-replayable request") }
	response, err := (&http.Client{Transport: counter.Transport(nil)}).Do(req)
	if err != nil { t.Fatal(err) }
	response.Body.Close()
	if !bytes.Equal(received, body) || !answer.ContentWrite {
		t.Fatalf("body = %q, answer = %+v; want unchanged mutation and a content write", received, answer)
	}
}

func TestGraphQLInterruptedBodyKeepsItsBytesErrorAndClose(t *testing.T) {
	body := &interruptedBody{}
	req, err := http.NewRequest(http.MethodPost, "http://example.test/graphql", body)
	if err != nil { t.Fatal(err) }
	if ContentWrite(req) { t.Fatal("an unreadable document is not a classified mutation") }
	got, err := io.ReadAll(req.Body)
	if string(got) != `{"query":` || !errors.Is(err, errInterruptedBody) {
		t.Fatalf("body = %q, error = %v; want original bytes and error", got, err)
	}
	if err := req.Body.Close(); err != nil || !body.closed { t.Fatalf("close = %v, underlying closed = %t", err, body.closed) }
}
