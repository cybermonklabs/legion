package githubrest

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
)

// answeringTransport answers every request itself, counting them, so a test sees which transport
// a call went through; with err set it answers none, as a transport that reached no server. It
// answers status (200 where zero), a Location header where location is set, the declared length
// length (ContentLength), and body, or {} where body is empty, whose read then fails with bodyErr
// where bodyErr is set, as a connection cut in the body does. read counts the bytes the client read
// of the bodies it answered.
type answeringTransport struct {
	calls    atomic.Int32
	read     atomic.Int64
	err      error
	status   int
	location string
	length   int64
	body     string
	bodyErr  error
}

func (a *answeringTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	a.calls.Add(1)
	if a.err != nil {
		return nil, a.err
	}
	status := a.status
	if status == 0 {
		status = http.StatusOK
	}
	headers := http.Header{}
	if a.location != "" {
		headers.Set("Location", a.location)
	}
	body := a.body
	if body == "" {
		body = `{}`
	}
	var read io.Reader = strings.NewReader(body)
	if a.bodyErr != nil {
		read = io.MultiReader(read, iotest.ErrReader(a.bodyErr))
	}
	return &http.Response{StatusCode: status, Header: headers, ContentLength: a.length,
		Body: io.NopCloser(countedReader{read, &a.read}), Request: request}, nil
}

// countedReader adds to n each byte read reads.
type countedReader struct {
	read io.Reader
	n    *atomic.Int64
}

func (c countedReader) Read(p []byte) (int, error) {
	n, err := c.read.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// A Client call goes through the transport SetTransport set, which HTTPClient carries, GetPage's
// call too (without following redirects), and SetTransport(nil) gives every call back to
// http.DefaultClient, which is all a process that never calls it uses.
func TestSetTransportCarriesEveryClientCallUntilItIsSetBack(t *testing.T) {
	t.Cleanup(func() { SetTransport(nil) })
	if HTTPClient() != http.DefaultClient {
		t.Fatalf("HTTPClient before any SetTransport = %v, want http.DefaultClient", HTTPClient())
	}
	through := &answeringTransport{}
	SetTransport(through)
	if HTTPClient().Transport != through {
		t.Fatalf("HTTPClient's transport = %v, want the one SetTransport set", HTTPClient().Transport)
	}
	// No server listens at github.invalid: only the set transport can answer this call.
	if err := (Client{Token: "token", API: "http://github.invalid/repos/acme/widgets"}).Get(context.Background(), "", "", nil); err != nil {
		t.Fatalf("a call through the set transport: %v", err)
	}
	if calls := through.calls.Load(); calls != 1 {
		t.Fatalf("the set transport carried %d calls, want the one", calls)
	}
	redirecting := &answeringTransport{status: http.StatusMovedPermanently, location: "/repositories/42/pulls?per_page=100"}
	SetTransport(redirecting)
	moved, err := GetPage[string](context.Background(), Client{Token: "token", API: "http://github.invalid/repos/acme/widgets"}, "/pulls")
	if calls := redirecting.calls.Load(); calls != 1 {
		t.Fatalf("GetPage of a redirect through the set transport carried %d calls, want 1: it followed the redirect", calls)
	}
	wantRedirect := "http://github.invalid/repositories/42/pulls?per_page=100"
	if err != nil || moved.Items != nil || moved.Next != "" || moved.Redirect != wantRedirect {
		t.Fatalf("GetPage of a redirect through the set transport = %+v, %v; want no items and Redirect %s", moved, err, wantRedirect)
	}
	paged := &answeringTransport{body: `[]`}
	SetTransport(paged)
	if _, err := GetPage[string](context.Background(), Client{Token: "token", API: "http://github.invalid/repos/acme/widgets"}, "/pulls"); err != nil {
		t.Fatalf("GetPage through the set transport: %v", err)
	}
	if calls := paged.calls.Load(); calls != 1 {
		t.Fatalf("the set transport carried %d of GetPage's calls, want the one", calls)
	}

	SetTransport(nil)
	if HTTPClient() != http.DefaultClient {
		t.Errorf("HTTPClient after SetTransport(nil) = %v, want http.DefaultClient", HTTPClient())
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) }))
	defer server.Close()
	if err := (Client{Token: "token", API: server.URL}).Get(context.Background(), "/repos/acme/widgets", "", nil); err != nil {
		t.Fatalf("a call after SetTransport(nil): %v", err)
	}
	if calls := paged.calls.Load(); calls != 1 {
		t.Fatalf("the transport set before SetTransport(nil) carried %d calls, want still 1", calls)
	}
}

// A redirect's body is no part of GetPage's answer: it is drained as Go's own client drains a
// redirect's, a failed read ignored, so a connection cut in it still answers the redirect.
func TestGetPageAnswersARedirectWhoseBodyIsCut(t *testing.T) {
	t.Cleanup(func() { SetTransport(nil) })
	cut := errors.New("the connection was cut in the body")
	SetTransport(&answeringTransport{status: http.StatusFound, location: "/repositories/42/pulls?per_page=100", bodyErr: cut})
	moved, err := GetPage[string](context.Background(), Client{Token: "token", API: "http://github.invalid/repos/acme/widgets"}, "/pulls")
	want := "http://github.invalid/repositories/42/pulls?per_page=100"
	if err != nil || moved.Items != nil || moved.Next != "" || moved.Redirect != want {
		t.Fatalf("GetPage of a redirect whose body is cut = %+v, %v; want no error, no items and Redirect %s", moved, err, want)
	}
}

// A redirect's body is drained only where its declared length is unknown or at most
// redirectDrain, as Go's own client drains one it follows (net/http's maxBodySlurpSize); a longer
// body is closed unread.
func TestGetPageDrainsARedirectsBodyOnlyUpToItsBound(t *testing.T) {
	t.Cleanup(func() { SetTransport(nil) })
	body := strings.Repeat("x", 3*redirectDrain)
	for _, tc := range []struct {
		length int64
		read   int64
	}{
		{-1, redirectDrain},
		{redirectDrain, redirectDrain},
		{redirectDrain + 1, 0},
	} {
		moving := &answeringTransport{status: http.StatusMovedPermanently, location: "/repositories/42/pulls", length: tc.length, body: body}
		SetTransport(moving)
		if _, err := GetPage[string](context.Background(), Client{Token: "token", API: "http://github.invalid/repos/acme/widgets"}, "/pulls"); err != nil {
			t.Fatalf("GetPage of a redirect whose body declares %d bytes: %v", tc.length, err)
		}
		if read := moving.read.Load(); read != tc.read {
			t.Errorf("GetPage of a redirect whose body declares %d bytes read %d of them, want %d", tc.length, read, tc.read)
		}
	}
}

// GetHeaders returns the headers of an answer other than 2xx beside the *Answer, since a refusal
// names the rate limit too, and no headers when no answer arrived.
func TestGetHeadersReturnsARefusalsHeadersAndNoneWithoutAnAnswer(t *testing.T) {
	t.Cleanup(func() { SetTransport(nil) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Used", "5000")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"API rate limit exceeded"}`)
	}))
	defer server.Close()
	client := Client{Token: "token", API: server.URL + "/repos/acme/widgets"}

	headers, err := client.GetHeaders(context.Background(), "/actions/workflows?per_page=1", nil)
	var refused *Answer
	if !errors.As(err, &refused) || refused.Status != http.StatusForbidden {
		t.Fatalf("GetHeaders of a 403 answered %v, want the *Answer naming 403", err)
	}
	if used := headers.Get("X-RateLimit-Used"); used != "5000" {
		t.Fatalf("GetHeaders of a 403 returned X-RateLimit-Used %q, want the answer's 5000", used)
	}

	cut := errors.New("the connection was refused")
	SetTransport(&answeringTransport{err: cut})
	headers, err = client.GetHeaders(context.Background(), "/actions/workflows?per_page=1", nil)
	if !errors.Is(err, cut) {
		t.Fatalf("GetHeaders with no answer = %v, want the transport's error", err)
	}
	if headers != nil {
		t.Fatalf("GetHeaders with no answer returned headers %v, want none", headers)
	}
}

// APIRoot is the REST root a call that names no repository goes to: GitHub's own for an endpoint
// that is empty once its trailing slashes are trimmed, and the endpoint given with no trailing
// slash, so a path under it never doubles one. appauth's token manager takes its base from it too.
func TestAPIRootIsGitHubsRootOrTheEndpointTrimmed(t *testing.T) {
	for endpoint, want := range map[string]string{
		"":                           "https://api.github.com",
		"/":                          "https://api.github.com",
		"http://github.example":      "http://github.example",
		"http://github.example/":     "http://github.example",
		"http://github.example/api/": "http://github.example/api",
	} {
		if got := APIRoot(endpoint); got != want {
			t.Errorf("APIRoot(%q) = %q, want %q", endpoint, got, want)
		}
	}
}
