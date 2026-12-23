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

type Spec struct {
	Token  string
	Record func(*http.Request)
	Handle http.HandlerFunc
}

func Server(t *testing.T, spec Spec) string {
	t.Helper()
	return Serve(t, spec).URL
}

func Serve(t *testing.T, spec Spec) *httptest.Server {
	t.Helper()
	own := "/" + rand.Text()
	owns.Store(own, struct{}{})
	t.Cleanup(func() { owns.Delete(own) })
	server := httptest.NewServer(http.StripPrefix(own, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), ownPath{}, own))
		if r.URL.Path == "" {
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

const closeSpan = 5 * time.Minute

func closeMarginOf(timeout time.Duration) time.Duration {
	return min(30*time.Second, timeout/4)
}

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

type ownPath struct{}

var owns sync.Map

func Path(path string) string {
	first, rest, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if _, serving := owns.Load("/" + first); !serving {
		return path
	}
	return "/" + rest
}

func URL(r *http.Request, path string) string {
	scheme, host := r.URL.Scheme, r.URL.Host
	if host == "" {
		scheme, host = "http", r.Host
	}
	own, _ := r.Context().Value(ownPath{}).(string)
	return scheme + "://" + host + own + path
}

func Unexpected(t testing.TB, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
	w.WriteHeader(http.StatusNotFound)
}

func LinkNextPage(w http.ResponseWriter, r *http.Request, page int) {
	q := r.URL.Query()
	q.Set("page", strconv.Itoa(page))
	w.Header().Set("Link", fmt.Sprintf(`<%s?%s>; rel="next"`, URL(r, r.URL.EscapedPath()), q.Encode()))
}
