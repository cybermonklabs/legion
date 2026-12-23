// Package githubtest holds the fake GitHub server Go tests share. A test that drives
// code which reads GitHub stands one up: an httptest server answering the handful of paths that
// code asks for, closed when the test ends. What every such fake does the same way — the server
// itself, the record it keeps of each request, the bearer gate, the JSON content type and the
// close — is Server's; what the test proves stays in the test's own handler: its switch, its
// default arm, and the state it keeps and reads. Unexpected is the default arm of a fake for
// which any request it did not plan for is a failure.
//
// A fake's URL has a path of its own, as GitHub Enterprise's API sits under /api/v3: a request
// outside it is a stranger's, from another process on the machine that dialled a port its own
// server freed, and the fake answers it 404 without recording it or handing it to the test's
// handler (http.StripPrefix). The handler and the record see each request's path without the
// fake's own part, as GitHub names it; a handler that writes a URL of the fake's into an answer
// builds it with URL.
package githubtest

import (
	"context"
	"crypto/rand"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testwait"
)

// Spec is what a fake GitHub server is made of beyond its own handler.
type Spec struct {
	// Token, when set, is the bearer every request must carry; one that does not gets 401.
	Token string
	// Record, when set, is called with each request before the handler, from the server's own
	// goroutine, so a recorder a test reads keeps a lock of its own.
	Record func(*http.Request)
	// Handle is the caller's own switch, its default arm included.
	Handle http.HandlerFunc
}

// Server starts a fake GitHub server and returns its URL, its own path included; it is closed
// when the test ends, and a handler a failed test left held fails the test by name rather than
// holding it (Serve).
func Server(t *testing.T, spec Spec) string {
	t.Helper()
	return Serve(t, spec).URL
}

// Serve is Server for a fake that needs the server itself rather than its URL — its client, its
// handler, or a close of its own beside the one Serve registers. The server's URL holds the
// fake's own path. The close Serve registers waits for the server's handlers to return under a
// bound (closeServer), under -timeout 0 too: a handler a failed test left held fails the test by
// name where that bound ends, rather than holding it until go test's alarm ends the binary, or,
// with no alarm under -timeout 0, for as long as the handler stays held.
func Serve(t *testing.T, spec Spec) *httptest.Server {
	t.Helper()
	own := "/" + rand.Text()
	owns.Store(own, struct{}{})
	t.Cleanup(func() { owns.Delete(own) })
	server := httptest.NewServer(http.StripPrefix(own, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), ownPath{}, own))
		if r.URL.Path == "" { // the fake's base itself, which GitHub names as its root
			r.URL.Path, r.URL.RawPath = "/", ""
		}
		if spec.Record != nil {
			spec.Record(r)
		}
		if spec.Token != "" && r.Header.Get("Authorization") != "Bearer "+spec.Token {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		spec.Handle(w, r)
	})))
	server.URL += own
	t.Cleanup(func() { closeServer(t, server) })
	return server
}

// closeSpan is how long the close Serve registers waits for the server's handlers to return, where
// the test binary's deadline less closeMarginOf comes no sooner: a handler a loaded machine makes
// slow still returns within it, and one a failed test left held fails that test within it under
// -timeout 0, which sets no deadline.
const closeSpan = 5 * time.Minute

// closeMarginOf is how long before the test binary's deadline, under a -timeout of timeout, the
// close Serve registers gives up at the latest: 30 s for the failing test's cleanups and its
// failure to run in before go test's alarm, or a quarter of the -timeout where that is less, so a
// close under a -timeout of 30 s or less still waits.
func closeMarginOf(timeout time.Duration) time.Duration {
	return min(30*time.Second, timeout/4)
}

// closeServer closes server on a goroutine of its own and waits for it to return until closeSpan
// has passed, or until the test binary's deadline less closeMarginOf its -timeout where that comes
// first. A handler still held then fails t naming what the close waited for: the line goes to
// stderr at once, since go test's alarm panics without printing a running test's log, and t fails
// through testwait.Fail, which prints the goroutine stacks after it. The close itself runs on.
func closeServer(t *testing.T, server *httptest.Server) {
	t.Helper()
	const what = "the fake GitHub's handlers to return as it closes"
	began := time.Now()
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		server.Close()
	}()
	end, endDescription := began.Add(closeSpan), "the end of its span of "+closeSpan.String()
	if deadline, bounded := t.Deadline(); bounded {
		margin := closeMarginOf(flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration))
		if limit := deadline.Add(-margin); !limit.After(end) {
			end, endDescription = limit, testwait.DeadlineLess(margin)
		}
	}
	timer := time.NewTimer(time.Until(end))
	defer timer.Stop()
	select {
	case <-closed:
		return
	case <-timer.C:
	}
	// The end has passed: a close that returned beside the timer still counts.
	select {
	case <-closed:
		return
	default:
	}
	gaveUp := time.Now()
	text := fmt.Sprintf("githubtest: %s: gave up waiting for %s after %s, at %s",
		t.Name(), what, gaveUp.Sub(began).Round(time.Millisecond), endDescription)
	_, _ = os.Stderr.WriteString(text + "\n")
	testwait.Fail(t, text, testwait.Wait{What: what, Began: began, End: end, GaveUp: gaveUp, EndDescription: endDescription})
}

// ownPath is the context key under which Serve hands its handler the fake's own path.
type ownPath struct{}

// owns holds the own path of each fake still serving, for Path.
var owns sync.Map

// Path is path, a request's URL path as the client sends it (URL.Path, or URL.EscapedPath), with
// a serving fake's own part taken off where that part is the whole first segment, as the fake
// sees the request: the base itself as the root "/". It is for a transport a test puts between a
// client and a fake, which reads the request before the fake takes its own part off. Any other
// path, a join that lacks its slash (<base>repos) among them, is answered as it is.
func Path(path string) string {
	first, rest, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if _, serving := owns.Load("/" + first); !serving {
		return path
	}
	return "/" + rest
}

// URL is the address of path on the fake that answers r, its own path included, for a handler
// that writes one of the fake's URLs into an answer: a redirect's Location, a page's link. A
// request a fake transport carries, rather than a server, names its own host and has no own
// path.
func URL(r *http.Request, path string) string {
	scheme, host := r.URL.Scheme, r.URL.Host
	if host == "" {
		scheme, host = "http", r.Host
	}
	own, _ := r.Context().Value(ownPath{}).(string)
	return scheme + "://" + host + own + path
}

// Unexpected answers a request the fake did not expect: it fails the test naming the method and
// path, and answers 404.
func Unexpected(t testing.TB, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
	w.WriteHeader(http.StatusNotFound)
}

// LinkNextPage adds the next-page link for the request's path and filters, on the fake that
// answers r (URL).
func LinkNextPage(w http.ResponseWriter, r *http.Request, page int) {
	q := r.URL.Query()
	q.Set("page", strconv.Itoa(page))
	w.Header().Set("Link", fmt.Sprintf(`<%s?%s>; rel="next"`, URL(r, r.URL.EscapedPath()), q.Encode()))
}
