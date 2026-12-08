package testnats

import (
	"context"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/testnatsinprocess"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// Every NATS server this package starts runs inside the test process, one row for each of its
// exported starts: URL and JetStream, which take a server of the pool, StartNkeyAuthorized and
// StartNkeyAuthorizedUsers, a test's own, StartInProcess, and StartAnnouncing, whose relay
// announces another release's version. The server the start's URL names is one this process runs
// (testnatsinprocess.ServerAt), on an address of 127.0.0.0/8 and a port other than NATS's default,
// 4222, at an endpoint other than a second start's of the same kind, and it keeps its store under
// the test's TEST_TMPDIR, the directory Bazel gives each test action. Each start takes a loopback
// address and a port of its own, so two starts may share a port on two addresses, and what tells
// them apart is the address and port together. Each pool row runs on a pool of its own
// (aPoolOfItsOwn), so its take starts a server under the row's TEST_TMPDIR rather than handing over
// one an earlier test started, and its second start is the pool's own (newServer), the start a take
// makes when every server is held.
func TestEveryStartRunsInTheProcess(t *testing.T) {
	// Not parallel: it sets the environment and sets the package's pool aside.
	_, public := testnkeys.User(t)
	pool := func(t *testing.T) string {
		s := newServer(t)
		t.Cleanup(func() {
			if err := s.stop(); err != nil {
				t.Errorf("shut down the second server: %v", err)
			}
		})
		return s.url
	}
	nkeyAuthorized := func(t *testing.T) string { return StartNkeyAuthorized(t, public) }
	nkeyUsers := func(t *testing.T) string {
		_, url := StartNkeyAuthorizedUsers(t, NkeyUser{Public: public, Permissions: `{ publish: { deny: ["x.>"] } }`})
		return url
	}
	inProcess := func(t *testing.T) string {
		_, url := StartInProcess(t)
		return url
	}
	announcing := func(t *testing.T) string {
		_, url := StartAnnouncing(t, "2.10.29")
		return url
	}
	for _, row := range []struct {
		name          string
		start, second func(t *testing.T) string
	}{
		{"URL", func(t *testing.T) string { return URL(t) }, pool},
		{"JetStream", func(t *testing.T) string { return JetStream(t).Conn().ConnectedUrl() }, pool},
		{"StartNkeyAuthorized", nkeyAuthorized, nkeyAuthorized},
		{"StartNkeyAuthorizedUsers", nkeyUsers, nkeyUsers},
		{"StartInProcess", inProcess, inProcess},
		{"StartAnnouncing", announcing, announcing},
	} {
		t.Run(row.name, func(t *testing.T) {
			tmpdir := t.TempDir()
			t.Setenv("TEST_TMPDIR", tmpdir)
			aPoolOfItsOwn(t)
			first := row.start(t)
			server := testnatsinprocess.ServerAt(first)
			if server == nil {
				t.Fatalf("no NATS server of this process serves %s, the URL %s answered", first, row.name)
			}
			address := addressOf(t, first)
			if loopback := netip.MustParsePrefix("127.0.0.0/8"); !loopback.Contains(address.Addr()) {
				t.Errorf("the server listens on %s, want an address in %s", address, loopback)
			}
			second := addressOf(t, row.second(t))
			if address.Port() == 4222 || address == second {
				t.Errorf("the server listens on %s, want a port other than 4222 and an endpoint other than a second start's, %s", address, second)
			}
			if rel, err := filepath.Rel(tmpdir, server.StoreDir()); err != nil || strings.HasPrefix(rel, "..") {
				t.Errorf("the server's store is %s, want it under TEST_TMPDIR %s", server.StoreDir(), tmpdir)
			}
		})
	}
}

// addressOf is the address and port a NATS URL names, which fails t when it names none.
func addressOf(t *testing.T, uri string) netip.AddrPort {
	t.Helper()
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse the NATS URL %q: %v", uri, err)
	}
	address, err := netip.ParseAddrPort(parsed.Host)
	if err != nil {
		t.Fatalf("the NATS URL %q names no address and port: %v", uri, err)
	}
	return address
}

// aPoolOfItsOwn gives t a pool of its own until it ends: the package's pool is set aside, so t's
// first take starts a server (newServer), and when t ends the servers t's pool started are shut
// down and the package's pool is back. The pool is the package's, so only a test that runs alone,
// with no t.Parallel test of the package beside it, calls it.
func aPoolOfItsOwn(t *testing.T) {
	poolMu.Lock()
	keptFree, keptStarted := free, started
	free, started = nil, nil
	poolMu.Unlock()
	t.Cleanup(func() {
		poolMu.Lock()
		own := started
		free, started = keptFree, keptStarted
		poolMu.Unlock()
		for _, s := range own {
			if err := s.stop(); err != nil {
				t.Errorf("shut down a server of the test's own pool: %v", err)
			}
		}
	})
}

// A forced-order test restarts the server it holds and reads the stream back from the same URL,
// as a server restarted on its own volume serves it: the in-process server keeps both.
func TestStartInProcessKeepsItsURLAndItsStreamAcrossARestart(t *testing.T) {
	server, url := StartInProcess(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	js := inProcessJetStream(t, url)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "KEPT", Subjects: []string{"kept.>"}}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	if _, err := js.Publish(ctx, "kept.one", []byte("one")); err != nil {
		t.Fatalf("publish: %v", err)
	}

	server.Stop(t)
	server.Start(t)
	if server.URL() != url {
		t.Fatalf("the restarted server's URL is %s, want %s", server.URL(), url)
	}
	js = inProcessJetStream(t, url)
	var last error
	for {
		stream, err := js.Stream(ctx, "KEPT")
		if err == nil {
			info, err := stream.Info(ctx)
			if err != nil {
				t.Fatalf("read the stream after the restart: %v", err)
			}
			if info.State.Msgs != 1 {
				t.Fatalf("the stream holds %d messages after the restart, want the 1 published before it", info.State.Msgs)
			}
			return
		}
		if ctx.Err() != nil {
			t.Fatalf("the stream was not served again after the restart; the last answer before the deadline: %v", last)
		}
		last = err
		time.Sleep(100 * time.Millisecond)
	}
}

// inProcessJetStream is a JetStream client of the server at url, named after t and closed when t
// ends.
func inProcessJetStream(t *testing.T, url string) jetstream.JetStream {
	t.Helper()
	conn, err := nats.Connect(url, nats.Name(t.Name()), nats.Timeout(time.Second))
	if err != nil {
		t.Fatalf("connect to the in-process server: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	return js
}
