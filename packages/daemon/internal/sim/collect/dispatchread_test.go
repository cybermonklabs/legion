package collect

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// A collection given a proxy's socket reads Dispatch through that socket alone. A socket nothing
// answers on fails the collection once the reader's retries are spent, with an error that names
// the socket, and the collection reads nothing of Dispatch at the URL and with the token it was
// also given: no read falls back to them.
func TestACollectionWhoseProxySocketDoesNotAnswerReadsNothingElse(t *testing.T) {
	t.Parallel()
	fixture := newFixture(t, filepath.Join(t.TempDir(), "raw"))
	socket := testtmp.Socket(t, "sock")
	cfg := fixture.cfg
	cfg.DispatchProxySocket = socket
	waits := 0
	cfg.Wait = func(context.Context, time.Duration) error { waits++; return nil }
	_, err := Collect(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), socket) {
		t.Fatalf("Collect through a socket nothing answers on = %v, want a failure naming %s", err, socket)
	}
	if waits != retryAttempts-1 {
		t.Errorf("the collection waited %d times before it failed, want %d: a read no proxy answers is tried again "+
			"as a read Dispatch does not answer is", waits, retryAttempts-1)
	}
	for _, sent := range fixture.dispatch.all() {
		t.Errorf("the collection read %s?%s of Dispatch at its URL; given a proxy's socket, it reads through that alone",
			sent.path, sent.query)
	}
}

// A pod whose Dispatch credential the secrets broker holds has no token file: the collection
// reads Dispatch through the unix socket of `dispatch proxy`, which sends each read on with the
// session's own credential. Through that socket the collection sends no Authorization header,
// sends the reads a collection over HTTP with a token sends, and writes the raw directory that
// collection writes, byte for byte.
func TestACollectionReadsDispatchThroughTheProxySocket(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	direct, proxied := filepath.Join(dirs, "direct"), filepath.Join(dirs, "proxied")
	fixture := newFixture(t, direct)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection over HTTP with a token: %v", err)
	}

	// The proxy's stand-in on the socket keeps each request as it came and hands the fake
	// Dispatch that request with the session's token added, as `dispatch proxy` sends it on.
	socket := testtmp.Socket(t, "sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on %s: %v", socket, err)
	}
	seen := &served{}
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.record(r)
		if held := r.Header.Values("Authorization"); len(held) > 0 {
			t.Errorf("the collection sent GET %s to the proxy's socket with an Authorization header; the proxy "+
				"adds the session's credential, and the collection holds none", r.URL.RequestURI())
		}
		r.Header.Set("Authorization", "Bearer "+fixtureDispatchToken)
		fixture.serveDispatch(t, w, r)
	}))
	_ = proxy.Listener.Close()
	proxy.Listener = listener
	proxy.Start()
	t.Cleanup(proxy.Close)

	cfg := fixture.cfg
	cfg.Out = proxied
	cfg.DispatchURL, cfg.DispatchToken, cfg.DispatchProxySocket = "", "", socket
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection through the proxy's socket: %v", err)
	}
	want, got := dispatchReads(fixture.dispatch.all()), dispatchReads(seen.all())
	if len(want) == 0 {
		t.Fatal("the collection over HTTP read nothing of Dispatch, so this test compares nothing")
	}
	if !slices.Equal(got, want) {
		t.Errorf("the collection through the proxy's socket read\n%v\nof Dispatch; the collection over HTTP read\n%v",
			got, want)
	}
	sameRawDirectories(t, direct, proxied)
}

// dispatchReads is each request of Dispatch's API, as its method, path and query, sorted: the
// reads of a collection, whose issues are read at once and so arrive in no one order.
func dispatchReads(sent []request) []string {
	reads := make([]string, 0, len(sent))
	for _, r := range sent {
		reads = append(reads, r.method+" "+r.path+"?"+r.query)
	}
	slices.Sort(reads)
	return reads
}
