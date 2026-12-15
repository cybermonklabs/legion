// Package testnats serves daemon tests two pools of JetStream servers per test binary, each
// started on first use and all shut down by Main. URL takes an external server or a container;
// InProcessURL takes a server running inside the test process. A test holds one server, of either
// pool, until it ends; it gets the server empty, and a test that leaves a client connected to it
// fails at its own cleanup (leakcheck.go). Connect names a client after the test and closes it when
// the test ends.
//
// Each pool holds as many servers as the binary runs tests at once (-test.parallel), each started
// only when every server already started is held: a binary whose tests run one at a time starts
// one and hands it from each test to the next, and one whose tests call t.Parallel starts one for
// each test that holds one at the same moment, rather than queueing them all on one server. A
// server freed by a test goes to the next test that asks, newest freed first, so a run one test at
// a time takes the same server throughout.
//
// A server per slot, not per test: a sequential run starts one container rather than one per test,
// while a parallel run starts no more containers than it has simultaneous holders. Each returned
// server is drained, reset and leak-checked before another test takes it, so reuse shares no
// streams, consumers, messages or connections. Main owns both pools: it removes the containers and
// shuts down the in-process servers at the end of the binary. A test-owned container or server
// (StartImage or either kind of NKey start) is removed or shut down at that test's end.
//
// A host with no Docker, such as a Sandbox pod, runs a nats-server of its own with JetStream and
// its monitoring endpoint, and names it in LEGION_TEST_NATS_URL (its client URL) and
// LEGION_TEST_NATS_MONITOR_URL (the monitoring endpoint's base URL). With both set, the pool is that
// one server, emptied for each test exactly as a container is, it starts no container, and Main
// removes nothing; one set without the other fails the test, since a half-named server is a
// mistake rather than a reason to fall back to Docker. That server must be nats-server 2.15.3 or
// later, as Image is, and the reset fails a test that takes an older server or one whose version
// it cannot read (refuseOlderServer). On either kind of server each test also empties it again
// when it ends (leaveEmpty), so an external server, which outlives the test binary, holds no
// stream of it for what runs there next. A test holds that server, from its take until it is freed
// after leaveEmpty, under a lock named for its URL (lockExternal), so test binaries in one network
// namespace (every role of an issue pod shares the pod's) that name the server by the same URL hold
// it one test at a time, under any -p; on darwin, those that share /tmp. A binary outside them does
// not take that lock and must not share the server. The reset waits for every client connection to
// it to end, and deletes each stream's consumers and empties the stream before it deletes it. The
// leak check at the end of each test depends on the lock: with one test holding the server, every
// connection on it is that test's.
//
// InProcessURL and InProcessJetStream opt into a separate pool that never reads those variables
// or starts a container. Its servers run the linked nats-server through testnatsinprocess, listen
// on random ports of their own loopback addresses and keep their stores under TEST_TMPDIR when
// Bazel sets it. Both pools use the same reset and leak check, and one shared holder record
// refuses a second take of either kind by a test or one of its subtests.
package testnats

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/testnatsinprocess"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Image is the NATS server image the daemon's NATS tests use: ghcr.io/cybermonklabs/legion/ci, the
// copy of nats:2.15.3-alpine (.github/ci-images.yaml), the server the clustered hub runs. The
// daemon refuses a server that can skip a message on a consumer filtering on a wildcard and a
// literal at the same token (envoy's natsversion.Refusal, intake.OpenConsumers), which nats:2.10 is.
const Image = "ghcr.io/cybermonklabs/legion/ci@sha256:558394a23dd3c36f2d3a64b51865fd09908010e80a542cea5e75c2af543ed62a"

// SkippingImage is ghcr.io/cybermonklabs/legion/ci, the copy of nats:2.10 (.github/ci-images.yaml),
// whose v2.10.29 is such a server: the one test that shows the daemon refusing it starts it.
const SkippingImage = "ghcr.io/cybermonklabs/legion/ci@sha256:5498ba57b9471840be3d15b033a4eec554d1c02fa6c2cc0ca2d888637f6c6e2f"

// readinessTimeout bounds the wait for the JetStream API once the container runs. The container
// start is not bounded by it: how long Docker takes to create a container is the daemon's load.
const readinessTimeout = 30 * time.Second

// externalURLEnv and externalMonitorEnv name a running NATS server for URL to serve in place of a
// container (the package comment): its client URL, and its monitoring endpoint's base URL, where
// the reset reads the server's version (refuseOlderServer) and the client connections it waits out.
const (
	externalURLEnv     = "LEGION_TEST_NATS_URL"
	externalMonitorEnv = "LEGION_TEST_NATS_MONITOR_URL"
)

// server is one server of either pool: its container or in-process server (neither for an external
// server), the in-process shutdown Main runs, its client URL and its monitoring endpoint's base
// URL, and the leak check's record of it (leakcheck.go), which leakMu guards.
type server struct {
	container *Container
	inProcess *InProcessServer
	stop      func() error
	url       string
	monitor   string

	// fixtureConns are the connections the fixture opened for the test holding the server: its
	// reset client, and every client that test took from Connect. The leak check closes them, so
	// whatever is open after that is a connection the fixture does not hold.
	fixtureConns []*nats.Conn
	// leftOpen is what the last test's leak check on this server found still open once it had
	// closed the fixture's own clients, and leftOpenBy names that test, for the next test's drain.
	leftOpen   []Connection
	leftOpenBy string

	// versionKnown is whether a test's reset has read the server's version from its /varz, and
	// refused is the verdict that read left (refuseOlderServer): nil for a server the pool hands
	// out. A read that failed sets neither, so the next test that takes the server reads again.
	// Only the test holding the server reads or writes either.
	versionKnown bool
	refused      error
}

// serverPool keeps the servers of one kind apart: free holds those no test holds, newest freed
// last; started every server Main must remove or shut down; starting the starts under way.
// poolMu guards both instances.
type serverPool struct {
	free     []*server
	started  []*server
	starting int
}

var (
	// holders is shared by both pools, so a second take of either kind by a test or one of its
	// subtests fails instead of waiting for itself. poolFreed wakes takes of both kinds when a
	// server is freed or a start fails.
	poolMu        sync.Mutex
	poolFreed     = sync.NewCond(&poolMu)
	legacyPool    serverPool
	inProcessPool serverPool
	holders       = map[string]*server{}

	mainRuns bool
)

// init runs in every test binary that imports this package, whichever helper its tests use. Every
// server these helpers start has no users unless a test configures some, and nats.go refuses an
// nkey when the server sends no nonce ("nats: nkeys not supported by the server"), so an
// operator's NATS_NKEY_SEED, NATS_DAEMON_NKEY_SEED, or either's _FILE pointer never reaches the
// tests' clients. Nor does an operator's NATS_DAEMON_SERVICE_TOKEN_FILE, which would make a daemon
// test's boot present that file's token in place of the seed or no credential the test set up, or
// refuse the boot beside a daemon seed. A test that means to pass a seed or a token sets it itself.
func init() {
	for _, name := range []string{"NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE", "NATS_DAEMON_NKEY_SEED", "NATS_DAEMON_NKEY_SEED_FILE", "NATS_DAEMON_SERVICE_TOKEN_FILE"} {
		os.Unsetenv(name)
	}
}

// Main runs the package's tests, then removes every NATS container a test started, shuts down the
// in-process pool and ends the reaper (container.go). It leaves an external server running and
// returns the exit code. A package whose tests use either pool calls it from TestMain:
// os.Exit(testnats.Main(m)).
func Main(m *testing.M) int {
	mainRuns = true
	code := m.Run()
	for _, s := range legacyPool.started {
		if s.container == nil {
			continue
		}
		if err := s.container.remove(); err != nil {
			fmt.Fprintf(os.Stderr, "remove one of the package's NATS containers: %v\n", err)
			if code == 0 {
				code = 1
			}
		}
	}
	for _, s := range inProcessPool.started {
		if err := s.stop(); err != nil {
			fmt.Fprintf(os.Stderr, "shut down one of the package's in-process NATS servers: %v\n", err)
			if code == 0 {
				code = 1
			}
		}
	}
	if err := endReaper(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

// URL returns a server of the package's pool (take) with no stream on it, so none of a previous
// test's streams, consumers or messages, and holds it for t until t ends. The pool is the external
// server LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL name when both are set (external),
// and otherwise the package's containers, each started on first use. The reset first refuses a
// server older than nats-server 2.15.3 or one whose version it cannot read (refuseOlderServer),
// and then waits for the server to report no client connection: a previous test that published
// without waiting for acks leaves messages the server still routes after the test ends, into a
// stream this test recreates.
// The reset then deletes each stream's consumers, purges it and deletes it, so a test creates its
// own there and finds it empty with CreateStream, and a durable it creates there starts where its
// own configuration says. A deleted stream's store can outlive the delete that answered; a purged
// one carries no message into the next test, though it does carry its sequence, and one whose
// consumers were deleted first carries no consumer's position. The purge and the consumer deletes
// in empty, the reset's one implementation, state the mechanism and name the source lines; the
// comments elsewhere in this package point to them rather than stating it again. Last, the reset
// arms the leak check (leakcheck.go), which fails t at its end for a client connection t left open
// on the server, and after that check leaveEmpty empties the server once more, so t leaves it as it
// was handed over.
func URL(t testing.TB) string {
	t.Helper()
	return reset(t, &legacyPool).url
}

// reset empties a server of pool for t, using the same drain, reset and leak check for both kinds.
func reset(t testing.TB, pool *serverPool) *server {
	t.Helper()
	if !mainRuns {
		t.Fatal("testnats: the package's TestMain must return testnats.Main(m), which removes the package's NATS containers and shuts down its in-process servers")
	}
	s := take(t, pool)
	if s.inProcess == nil {
		refuseOlderServer(t, s)
	}
	drained(t, s)
	fixtureOpenedNone(s)
	conn, js := connect(t, s)
	defer conn.Close()
	if err := empty(t.Context(), js); err != nil {
		t.Fatalf("%v", err)
	}
	// Registered before the leak check so that it runs after it, cleanups running last first: the
	// test's own cleanups, the leak check, this, and then take's release of the server.
	t.Cleanup(func() { leaveEmpty(t, s) })
	armLeakCheck(t, s)
	return s
}

// empty deletes every stream on the server js reaches, each one's consumers first, then its
// messages, then the stream, and reads the server's account afterwards, so a stream it could not
// delete is an error rather than a server handed on as empty. URL runs it before each test and
// leaveEmpty after it.
func empty(ctx context.Context, js jetstream.JetStream) error {
	names := js.StreamNames(ctx)
	var streams []string
	for name := range names.Name() {
		streams = append(streams, name)
	}
	if err := names.Err(); err != nil {
		return fmt.Errorf("list the NATS server's streams: %w", err)
	}
	for _, name := range streams {
		// Purge before the delete, so the store this delete leaves behind holds no message.
		//
		// nats-server does a stream delete's store work before it answers, and the work itself is
		// what can leave the store behind (v2.10.22: jetstream_api.go:2915-2921 answers only after
		// mset.delete(), which calls store.Delete() inline and ignores its error,
		// stream.go:5234-5237). fileStore.Delete closes the stream's message blocks without
		// removing them and renames streams/<name> to streams/.<name>
		// (filestore.go:7769-7773, 7793-7797); only the removal of that .<name> runs in a
		// goroutine (:7800-7817). So when an earlier delete of the same name is still removing
		// its .<name>, this delete's rename fails onto that directory, the error is dropped, and
		// streams/<name> stays where it is with its blocks, until the next create of that name
		// loads it again. The test that create belongs to is then handed a stream whose own
		// Created is new, holding the previous test's messages at their own stored times, with
		// the account read below reporting no stream in between, and it counts them as its own.
		//
		// A purged store's blocks hold no message, so the store that comes back after a failed
		// rename carries none. It carries its sequence: a purge sets FirstSeq to LastSeq+1 and
		// writes that state (filestore.go:6918, 6980-6991), so the next test's first message need
		// not be at sequence 1. Nothing asserts a sequence, and nothing should: the rename fails
		// just as often after the purge, so a sequence check would bring the random failures back
		// by another door.
		//
		// The purge is a lookup of the stream and one purge request per stream, and the server
		// answers the purge when the store is empty.
		stream, err := js.Stream(ctx, name)
		if err != nil {
			return fmt.Errorf("take the NATS server's stream %s to empty it: %w", name, err)
		}
		// Delete the stream's consumers before the purge and the delete, so the store the delete
		// can leave behind (the purge, above, says how) holds no consumer's state either.
		//
		// A durable on this one server writes its position to a state file in the stream's
		// directory when it is created, unless it or its stream asks for memory storage (v2.15.1:
		// consumer.go:6481-6488, SetStarting, under selectStartingSeqNo, for a consumer on one
		// replica; filestore.go:13513-13521), and a consumer deleted with its stream leaves that
		// file for the stream's own removal (filestore.go:14607-14612). When the rename that
		// removal starts with fails, the file stays in streams/<name>/obs/<consumer>, and a
		// durable of the same name created on the next stream of that name finds it: a consumer
		// whose store has a state file restores it rather than selecting its start
		// (consumer.go:1350-1353, the else of :1399-1402; filestore.go:13819-13828). It starts
		// where the earlier test's durable stood, which for one created on a stream that never
		// held a message is sequence 1, whatever deliver policy the test gave it, and delivers
		// every message the test published before creating it: the "1 messages of history
		// pending, want 0" of intake's TestAFreshConsumerStartsAtTheNextMessage, run after a test
		// that made the same durables. nats-server 2.10.29 does the same (consumer.go:962-965,
		// 4945-4947, 5280-5281), and v2.15.3, which Image runs, holds each function cited here
		// unchanged from v2.15.1, at other lines.
		//
		// A consumer delete removes the consumer's directory before it answers (jetstream_api.go:
		// 5835 answers after obs.delete(), which reaches consumer.go:6887's store.Delete(),
		// filestore.go:14582-14583, whose removal at :14607-14611 runs inline), so once these
		// deletes have answered, nothing of a consumer is left for the stream's delete to leave.
		// They come before the purge because a purge updates each consumer's position
		// (consumer.go:6691), which starts a write of its state file the delete would then race.
		// A consumer the server removed itself after the list, an ephemeral one past its
		// inactivity threshold, is gone or going already, and its generated name is not one a
		// later test's durable takes.
		var consumers []string
		listed := stream.ConsumerNames(ctx)
		for consumer := range listed.Name() {
			consumers = append(consumers, consumer)
		}
		if err := listed.Err(); err != nil {
			return fmt.Errorf("list the consumers of the NATS server's stream %s: %w", name, err)
		}
		for _, consumer := range consumers {
			if err := stream.DeleteConsumer(ctx, consumer); err != nil && !errors.Is(err, jetstream.ErrConsumerNotFound) {
				return fmt.Errorf("delete consumer %s of the NATS server's stream %s: %w", consumer, name, err)
			}
		}
		if err := stream.Purge(ctx); err != nil {
			return fmt.Errorf("purge the NATS server's stream %s: %w", name, err)
		}
		if err := js.DeleteStream(ctx, name); err != nil {
			return fmt.Errorf("empty the NATS server of stream %s: %w", name, err)
		}
	}
	info, err := js.AccountInfo(ctx)
	if err != nil {
		return fmt.Errorf("read the NATS server's account after emptying it: %w", err)
	}
	if info.Streams != 0 {
		return fmt.Errorf("the NATS server still holds %d streams after emptying it", info.Streams)
	}
	return nil
}

// leaveEmpty empties s, the server t holds, again once t's own cleanups and its leak check have
// run, so t leaves the server as URL handed it over: with no stream, consumer or message on it.
// On the package's containers no other program sees what a test leaves, since URL empties a
// server before each test and Main removes the containers. An external server outlives the test
// binary, and whatever runs on it next is handed what the last test left. t.Context is cancelled
// before cleanups run, so this one dials and empties on a context of its own, bounded by
// readinessTimeout, and reports a failure with t.Errorf, the other cleanups still to run.
func leaveEmpty(t testing.TB, s *server) {
	ctx, cancel := context.WithTimeout(context.Background(), readinessTimeout)
	defer cancel()
	conn, js, err := dialReady(ctx, s.url, t.Name())
	if err != nil {
		t.Errorf("connect to the NATS server to empty it at the end of %s: %v", t.Name(), err)
		return
	}
	defer conn.Close()
	if err := empty(ctx, js); err != nil {
		t.Errorf("empty the NATS server at the end of %s, so that it leaves no stream behind: %v", t.Name(), err)
	}
}

// external is the running server LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL name: its
// client URL and its monitoring endpoint's base URL, without a trailing slash, as the reset appends
// /varz and /connz to it. Neither set is no external server, both empty; one set without the other
// is an error naming both.
func external() (string, string, error) {
	server, monitoring := os.Getenv(externalURLEnv), os.Getenv(externalMonitorEnv)
	if (server == "") != (monitoring == "") {
		return "", "", fmt.Errorf("set both %s and %s to use a running NATS server, or neither to start a container (%s is %q, %s is %q)",
			externalURLEnv, externalMonitorEnv, externalURLEnv, server, externalMonitorEnv, monitoring)
	}
	return server, strings.TrimSuffix(monitoring, "/"), nil
}

// take holds a server of pool for t until t ends: the one freed last, or, when every server
// started is held and fewer are started (or starting) than capacity allows, a new one; otherwise
// it waits for a test to free one. The pools share holders, so a test already holding either kind,
// or one of its subtests, cannot wait for itself for the whole test binary's timeout.
func take(t testing.TB, pool *serverPool) *server {
	t.Helper()
	poolMu.Lock()
	if holding, ok := holderOf(t.Name()); ok {
		poolMu.Unlock()
		t.Fatalf("testnats: %s already holds a NATS server of the package, so %s would wait for itself: take it once per test, through URL, JetStream, InProcessURL or InProcessJetStream", holding, t.Name())
	}
	// Reserve the test's name before a start releases the lock, so concurrent takes by the same
	// test or a subtest cannot each start a server while neither has finished its first take.
	holders[t.Name()] = nil
	var s *server
	for s == nil {
		if n := len(pool.free); n > 0 {
			s, pool.free = pool.free[n-1], pool.free[:n-1]
			break
		}
		if len(pool.started)+pool.starting < capacity(pool) {
			pool.starting++
			poolMu.Unlock()
			made := false
			// An embedded start can fail t and end this goroutine. Give back its in-flight
			// capacity and wake waiting takes even when the start never returns.
			defer func() {
				if !made {
					poolMu.Lock()
					pool.starting--
					delete(holders, t.Name())
					poolFreed.Broadcast()
					poolMu.Unlock()
				}
			}()
			if pool == &inProcessPool {
				s = newInProcessServer(t)
			} else {
				var err error
				s, err = newServer()
				if err != nil {
					t.Fatalf("start NATS JetStream: %v", err)
				}
			}
			made = true
			poolMu.Lock()
			pool.starting--
			pool.started = append(pool.started, s)
			break
		}
		poolFreed.Wait()
	}
	holders[t.Name()] = s
	poolMu.Unlock()
	// Registered before the lock is taken, so a lock that fails t still frees the server.
	var unlock func()
	t.Cleanup(func() {
		if unlock != nil {
			unlock()
		}
		poolMu.Lock()
		delete(holders, t.Name())
		pool.free = append(pool.free, s)
		// A signal could wake only a take of the other kind, leaving this pool's waiter asleep.
		poolFreed.Broadcast()
		poolMu.Unlock()
	})
	if s.container == nil && s.inProcess == nil {
		unlock = lockExternal(t, s.url)
	}
	return s
}

// holderOf names the test holding a server whose name is test's or one of its ancestors', under
// poolMu.
func holderOf(test string) (string, bool) {
	for holding := range holders {
		if test == holding || strings.HasPrefix(test, holding+"/") {
			return holding, true
		}
	}
	return "", false
}

// heldBy is the server t holds, or one of its ancestors holds, and nil when none does.
func heldBy(t testing.TB) *server {
	poolMu.Lock()
	defer poolMu.Unlock()
	if holding, ok := holderOf(t.Name()); ok {
		return holders[holding]
	}
	return nil
}

// capacity is how many servers pool may hold: the external server alone for the legacy pool when
// one is named, and otherwise as many as the test binary runs tests at once, its -test.parallel
// (GOMAXPROCS unless the run sets it).
func capacity(pool *serverPool) int {
	if pool == &legacyPool {
		if url, _, _ := external(); url != "" {
			return 1
		}
	}
	if parallel := flag.Lookup("test.parallel"); parallel != nil {
		if n, err := strconv.Atoi(parallel.Value.String()); err == nil && n > 0 {
			return n
		}
	}
	return 1
}

// newServer is a server for the pool: the external one when LEGION_TEST_NATS_URL and
// LEGION_TEST_NATS_MONITOR_URL name it, and otherwise a container of Image (start).
func newServer() (*server, error) {
	url, monitoring, err := external()
	if err != nil {
		return nil, err
	}
	if url != "" {
		return &server{url: url, monitor: monitoring}, nil
	}
	container, err := start(Image, startOptions{})
	if err != nil {
		return nil, err
	}
	return &server{container: container, url: container.url, monitor: container.monitorURL}, nil
}

// drained waits, within readinessTimeout, for s's monitoring endpoint to report no client
// connection, and fails naming the connections left when it does not. Connections the last test's
// own leak check on s reported and could not close are not waited out at all: nothing will close
// them, so this test is failed at once, naming the test that left them (leakcheck.go).
func drained(t testing.TB, s *server) {
	t.Helper()
	deadline := time.Now().Add(readinessTimeout)
	for {
		connections, err := readConnections(s)
		if err == nil && len(connections) == 0 {
			return
		}
		if err == nil {
			if leaker, all := leftByTheLastTest(s, connections); all {
				t.Fatalf("the NATS server holds %d client connections %v, every one of them left open by %s, which could not close them",
					len(connections), connections, leaker)
			}
		}
		if time.Now().After(deadline) {
			if err != nil {
				t.Fatalf("read the NATS server's connections before emptying it: %v", err)
			}
			if leaker, _ := leftByTheLastTest(s, connections); leaker != "" {
				t.Fatalf("the NATS server still has %d client connections %v from a previous test after %s, and %s left connections of its own it could not close",
					len(connections), connections, readinessTimeout, leaker)
			}
			if s.container == nil && s.inProcess == nil {
				t.Fatalf("the NATS server still has %d client connections %v from a previous test after %s; that test may be of another binary sharing the external server, whose own leak check names it", len(connections), connections, readinessTimeout)
			}
			t.Fatalf("the NATS server still has %d client connections %v from a previous test after %s", len(connections), connections, readinessTimeout)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Connections is what the server t holds says its open client connections are, each by id and
// name, as the drain reads them; it fails t when t holds no server of the package or the
// monitoring endpoint cannot be read. A test of what a process leaves behind on its server reads
// the server's own account rather than the connections it can see from inside its own process,
// since a connection the process has forgotten is exactly what such a test is looking for.
func Connections(t testing.TB) []Connection {
	t.Helper()
	s := heldBy(t)
	if s == nil {
		t.Fatalf("testnats: %s holds no NATS server of the package: take one through URL, JetStream, InProcessURL or InProcessJetStream first", t.Name())
	}
	connections, err := readConnections(s)
	if err != nil {
		t.Fatalf("read the NATS server's connections: %v", err)
	}
	return connections
}

// Connection is one client connection the server holds: the id it gave it, and the name the
// client gave itself (nats.Name), empty for a client that gave none — a raw nats.Connect or a
// child process's, which is the connection this package's leak check exists to catch. The CID is
// what a check compares, since the server never reuses one within its run, and the String is what
// a report prints.
type Connection struct {
	CID  uint64
	Name string
}

func (c Connection) String() string { return fmt.Sprintf("%d %q", c.CID, c.Name) }

// readConnections is the one listing the drain, Connections and the leak check read. It uses the
// server's own Connz for an in-process server and the monitoring endpoint for a legacy server.
func readConnections(s *server) ([]Connection, error) {
	if s.inProcess != nil {
		return inProcessConnections(s.inProcess)
	}
	return connectionsAt(s.monitor)
}

// monitorClient bounds each monitoring request, so one the server never answers cannot outlast the
// drain's own bound.
var monitorClient = &http.Client{Timeout: 5 * time.Second}

// connectionsAt lists the open client connections of the server whose monitoring endpoint's base
// URL is monitor, each by id and name, by reading its /connz.
func connectionsAt(monitor string) ([]Connection, error) {
	response, err := monitorClient.Get(monitor + "/connz")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s/connz answered %s", monitor, response.Status)
	}
	var connz struct {
		Connections []struct {
			CID  uint64 `json:"cid"`
			Name string `json:"name"`
		} `json:"connections"`
	}
	if err := json.NewDecoder(response.Body).Decode(&connz); err != nil {
		return nil, fmt.Errorf("decode %s/connz: %w", monitor, err)
	}
	connections := make([]Connection, 0, len(connz.Connections))
	for _, c := range connz.Connections {
		connections = append(connections, Connection{CID: c.CID, Name: c.Name})
	}
	return connections, nil
}

// oldestServer is the oldest nats-server the pool hands out, Image's release. A stream delete on
// an older server can leave a removal of the account's directories running that a later create
// can race and lose its stream's directory to; CreateStream's doc names the source lines.
const oldestServer = "2.15.3"

// oldestRelease is oldestServer's major, minor and patch, read once with natsversion.Parse, which
// versionRefusal compares each server's release with.
var oldestRelease = func() [3]int {
	major, minor, patch, _, _ := natsversion.Parse(oldestServer)
	return [3]int{major, minor, patch}
}()

// refuseOlderServer fails t when s, the server t holds, is older than oldestServer or reports no
// version that can be read, naming what it read (versionRefusal), and when s's /varz cannot be
// read, naming the read's error. The verdict of the first read that answers with a /varz body stays
// on s for every test that takes s after it. A read that failed leaves nothing on s, so the next
// test that takes s reads /varz again.
// The read waits to testwait.Context's deadline, so a slow monitor does not fail t early.
func refuseOlderServer(t testing.TB, s *server) {
	t.Helper()
	if !s.versionKnown {
		refused, err := readVersionRefusal(testwait.Context(t), s.monitor)
		if err != nil {
			t.Fatalf("testnats: read the NATS server's version, which must be %s or later: %v", oldestServer, err)
		}
		s.versionKnown, s.refused = true, refused
	}
	if s.refused != nil {
		t.Fatalf("testnats: %v", s.refused)
	}
}

// readVersionRefusal reads the /varz of the server whose monitoring endpoint's base URL is monitor
// and answers versionRefusal's verdict on its body as refused, nil for a server the pool hands out,
// or, as err, the error of a read that failed, which gives no verdict. The read ends with ctx.
func readVersionRefusal(ctx context.Context, monitor string) (refused, err error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, monitor+"/varz", nil)
	if err != nil {
		return nil, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s/varz answered %s", monitor, response.Status)
	}
	varz, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("read %s/varz: %w", monitor, err)
	}
	if refusal := versionRefusal(varz); refusal != nil {
		return fmt.Errorf("GET %s/varz: %w", monitor, refusal), nil
	}
	return nil, nil
}

// versionRefusal answers nil for varz, a server's /varz body, when it reports nats-server
// oldestServer or later, and an error naming the version it reports for any other (releaseRefusal).
func versionRefusal(varz []byte) error {
	var reported struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(varz, &reported); err != nil {
		return fmt.Errorf("decode the NATS server's version from its /varz: %w; the package's tests need nats-server %s or later", err, oldestServer)
	}
	return releaseRefusal(reported.Version)
}

// releaseRefusal answers nil for version, the release a nats-server reports, when it is
// oldestServer or later, and an error naming it for any other: an older release, a prerelease of
// oldestServer (2.15.3-RC.1), which comes before that release, and a version that cannot be read,
// since a server whose version is unknown is not known to leave no removal of the account's
// directories for a create to race (CreateStream). It reads the version with envoy's
// natsversion.Parse, as the daemon reads a connection's server version.
func releaseRefusal(version string) error {
	major, minor, patch, prerelease, ok := natsversion.Parse(version)
	if !ok {
		return fmt.Errorf("the NATS server reports version %q, which cannot be read; the package's tests need nats-server %s or later, whose stream delete starts no cleanup of the account's directories after it answers", version, oldestServer)
	}
	release := [3]int{major, minor, patch}
	if order := slices.Compare(release[:], oldestRelease[:]); order > 0 || (order == 0 && !prerelease) {
		return nil
	}
	return fmt.Errorf("the NATS server is nats-server %s, older than %s: its stream delete can start a cleanup of the account's directories after it answers, and a create that comes before that cleanup has run can lose its stream's directory (CreateStream says how); run the package's tests on nats-server %s or later", version, oldestServer, oldestServer)
}

// JetStream returns a JetStream client of a server of the package's pool, as URL gives it to t.
func JetStream(t testing.TB) jetstream.JetStream {
	t.Helper()
	conn, js := connect(t, reset(t, &legacyPool))
	t.Cleanup(conn.Close)
	return js
}

// Connect is the client a test of a pooled server takes: it dials url, the URL that server gave t,
// named t.Name(), and closes it when t ends. A test takes its client from here rather
// than dialling itself because the name is what the leak check prints when a connection outlives
// the test that opened it, and because the fixture closes what it opened, so the test owes that
// close to nobody. The fixture gives the client its name and its close and leaves the dial's own
// budget to nats.go's two-second default or to a caller that passes one; a shorter timeout of the
// fixture's own would shorten that choice. The caller's own options come after the fixture's, so a
// caller wanting another name or a timeout passes one and wins.
func Connect(t testing.TB, url string, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(url, append([]nats.Option{nats.Name(t.Name())}, options...)...)
	if err != nil {
		t.Fatalf("connect to the NATS server at %s: %v", url, err)
	}
	t.Cleanup(conn.Close)
	if s := heldBy(t); s != nil && s.url == url {
		fixtureOpened(s, conn)
	}
	return conn
}

// Empty empties the server at url as URL empties a pool server before each test (empty): every
// stream's consumers, then its messages, then the stream. It is for a broker a live proof starts
// for itself, which no pool hands out, when the proof runs several cases on it: each case after
// the first calls it once the case before has stopped every client of its own. Like URL, it
// refuses a server older than oldestServer, on whose stream delete the next create can race.
func Empty(t testing.TB, url string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), readinessTimeout)
	defer cancel()
	conn, js, err := dialReady(ctx, url, t.Name())
	if err != nil {
		t.Fatalf("connect to the NATS server at %s to empty it: %v", url, err)
	}
	defer conn.Close()
	if err := releaseRefusal(conn.ConnectedServerVersion()); err != nil {
		t.Fatalf("testnats: %v", err)
	}
	if err := empty(ctx, js); err != nil {
		t.Fatalf("%v", err)
	}
}

// CreateStream creates the stream config describes on js, a client of the pooled server emptied
// for t, and returns it. On a legacy server it makes one create, and any error fails the test at
// once, so a test that fails reports the server's own answer. On an in-process pooled server it
// retries only the stream-store failure described below (retryStreamStoreFailure).
//
// A nats-server older than 2.15.3 can answer a stream delete with a removal of the account's
// directories still to run: v2.15.1's (*stream).stop starts a goroutine that removes the account's
// streams directory once it is empty, and then the account's directory
// (server/stream.go:8926-8931), and a create that comes before that goroutine has run can lose its
// directory to it and be answered "error creating store for stream", err_code 10049. v2.15.3's
// (*stream).stop does not remove the account's directories: it calls store.Delete(false)
// (server/stream.go:9022-9035), and fileStore.Delete renames the deleted store to streams/.<name>
// and removes that renamed store in the background (server/filestore.go:12284-12295). Image and
// every external server the pool takes is 2.15.3 or later (the reset refuses an older one,
// refuseOlderServer), so a create here does not race a removal of the account's directories. It
// can come while a renamed store's removal still runs, and the purge in empty accounts for what
// that removal can leave behind.
//
// The linked in-process server is v2.15.1 and still has that account-directory removal. Its
// create is retried on exactly error code 10049 and description "error creating store for stream",
// every 50 ms for up to createTimeout, as no API says when that removal has run. Every other error
// fails at once.
//
// The stream the create answers is read once and must be empty; the purge in empty says how a
// create can come back holding an earlier stream's store. A stream handed to a test holding an
// earlier test's messages makes that test count them as its own, so the failure names them here,
// instead of surfacing as a count the test reads later.
func CreateStream(t testing.TB, js jetstream.JetStream, config jetstream.StreamConfig) jetstream.Stream {
	t.Helper()
	var stream jetstream.Stream
	var err error
	if s := heldBy(t); s != nil && s.inProcess != nil {
		err = retryStreamStoreFailure(func() error {
			var createErr error
			stream, createErr = js.CreateStream(t.Context(), config)
			return createErr
		})
	} else {
		stream, err = js.CreateStream(t.Context(), config)
	}
	if err != nil {
		t.Fatalf("create stream %s: %v", config.Name, err)
	}
	assertCreatedEmpty(t, stream, config.Name)
	return stream
}

// namedInFailure bounds the messages assertCreatedEmpty names one by one; it counts the rest.
const namedInFailure = 10

// assertCreatedEmpty fails the test when the stream just created holds a message or a consumer,
// naming each message by subject, stream sequence and stored time and each consumer by name. It
// costs one STREAM.INFO round trip on a clean create, and reads nothing else unless the stream is
// not empty. The create's own answer carries that state too, but this read is a moment later, so
// it also catches a message that reached the stream after the create answered, which is the same
// contamination arriving by the other door.
func assertCreatedEmpty(t testing.TB, stream jetstream.Stream, name string) {
	t.Helper()
	info, err := stream.Info(t.Context())
	if err != nil {
		t.Fatalf("read stream %s after creating it: %v", name, err)
	}
	if info.State.Msgs == 0 && info.State.Consumers == 0 {
		return
	}
	var held []string
	var named uint64
	for seq := info.State.FirstSeq; named < info.State.Msgs && named < namedInFailure; {
		// Step by the first stored message at or after seq, so a run of deleted sequences costs
		// one read rather than one read each, and none of the namedInFailure messages this names
		// is spent on one.
		message, err := stream.GetMsg(t.Context(), seq, jetstream.WithGetMsgSubject(">"))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			break
		}
		if err != nil {
			held = append(held, fmt.Sprintf("read the first message at sequence %d or after it: %v", seq, err))
			break
		}
		held = append(held, fmt.Sprintf("message %d %s stored %s", message.Sequence, message.Subject, message.Time.Format(time.RFC3339Nano)))
		named++
		seq = message.Sequence + 1
	}
	if left := info.State.Msgs - named; left > 0 {
		held = append(held, fmt.Sprintf("and %d more", left))
	}
	consumers := stream.ConsumerNames(t.Context())
	for consumer := range consumers.Name() {
		held = append(held, "consumer "+consumer)
	}
	if err := consumers.Err(); err != nil {
		held = append(held, fmt.Sprintf("list its consumers: %v", err))
	}
	t.Fatalf("stream %s is not empty at its create, holding %s (most probably the store of a stream of this name that a delete left in place; the purge in empty says how that happens)",
		name, strings.Join(held, "; "))
}

// nats-server answers a stream create it could not make a file store for with streamStoreFailed,
// under the stream-create error code; an in-process pooled create retries it up to createTimeout.
const (
	streamStoreFailed     = "error creating store for stream"
	streamCreateErrorCode = jetstream.ErrorCode(10049)
	createTimeout         = 10 * time.Second
)

// retryStreamStoreFailure runs create again while it fails with the server's stream store
// failure, for up to createTimeout, and returns its last error.
func retryStreamStoreFailure(create func() error) error {
	deadline := time.Now().Add(createTimeout)
	for {
		err := create()
		var apiErr *jetstream.APIError
		storeFailed := errors.As(err, &apiErr) && apiErr.ErrorCode == streamCreateErrorCode && apiErr.Description == streamStoreFailed
		if !storeFailed || time.Now().After(deadline) {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// StartNkeyAuthorized runs a NATS container of its own, with JetStream, that accepts only clients
// authenticating as the nkey user whose public key is user, removed when t ends, and returns its
// client URL once the server answers there (answering).
func StartNkeyAuthorized(t testing.TB, user string) string {
	t.Helper()
	_, url := StartNkeyAuthorizedUsers(t, Image, NkeyUser{Public: user})
	return url
}

// NkeyUser is one nkey user a server admits: its public key, and the server's permissions block for
// it in the configuration's syntax (`{ subscribe: { deny: ["x.>"] } }`), "" granting everything.
type NkeyUser = testnatsinprocess.NkeyUser

// StartNkeyAuthorizedUsers is StartNkeyAuthorized for a server of image admitting users alone,
// each with its permissions. It returns the container, for a test that reads the server's log.
func StartNkeyAuthorizedUsers(t testing.TB, image string, users ...NkeyUser) (*Container, string) {
	t.Helper()
	entries := make([]string, 0, len(users))
	for _, user := range users {
		entry := fmt.Sprintf("{ nkey: %q", user.Public)
		if user.Permissions != "" {
			entry += ", permissions: " + user.Permissions
		}
		entries = append(entries, entry+" }")
	}
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ %s ]\n}\n", strings.Join(entries, ", "))
	container, err := start(image, startOptions{config: config})
	if err != nil {
		t.Fatalf("start nkey-authorized NATS: %v", err)
	}
	t.Cleanup(func() {
		if err := container.remove(); err != nil {
			t.Errorf("remove the nkey-authorized NATS container: %v", err)
		}
	})
	answering(t, container.url)
	armServerLeakCheck(t, func() ([]Connection, error) { return connectionsAt(container.monitorURL) })
	return container, container.url
}

// StartImage runs a NATS container of image of its own, with JetStream and no users (start's
// command), removed when t ends, and returns its client URL once its JetStream API answers. It is
// for a test of the server itself, such as one the daemon refuses (SkippingImage); every other test
// takes a server of the package's pool through URL.
func StartImage(t testing.TB, image string) string {
	t.Helper()
	container, err := start(image, startOptions{})
	if err != nil {
		t.Fatalf("start NATS of %s: %v", image, err)
	}
	t.Cleanup(func() {
		if err := container.remove(); err != nil {
			t.Errorf("remove the NATS container of %s: %v", image, err)
		}
	})
	url := container.url
	ctx, cancel := context.WithTimeout(t.Context(), readinessTimeout)
	defer cancel()
	for {
		conn, _, err := ready(ctx, url, t.Name())
		if err == nil {
			conn.Close()
			return url
		}
		select {
		case <-ctx.Done():
			t.Fatalf("wait for NATS at %s to answer within %s: %v", url, readinessTimeout, err)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// answering returns once the server at url refuses a connection with no credential with its own
// authorization violation: the proof it speaks the client protocol and enforces its nkey users. The
// log line the container's start waits for can come before a connection there is served, and until
// then a dial ends in EOF or a refusal that says nothing about the server's users. A server that
// admits the connection enforces no users, and every refusal a test expects would pass for the wrong
// reason, so that fails the test.
func answering(t testing.TB, url string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), readinessTimeout)
	defer cancel()
	for {
		conn, err := nats.Connect(url, nats.Timeout(time.Second), nats.NoReconnect())
		if err == nil {
			conn.Close()
			t.Fatalf("NATS at %s admitted a client with no credential: it enforces no nkey users", url)
		}
		if errors.Is(err, nats.ErrAuthorization) {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("wait for NATS at %s to answer within %s: %v", url, readinessTimeout, err)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// connect returns a connection to the server once its JetStream API answers. The connection
// carries t's name, as a test's own client does, and is the fixture's to close: the reset's
// client and a test's client are alike the fixture's (leakcheck.go).
func connect(t testing.TB, s *server) (*nats.Conn, jetstream.JetStream) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), readinessTimeout)
	defer cancel()
	conn, js, err := dialReady(ctx, s.url, t.Name())
	if err != nil {
		t.Fatalf("wait for NATS JetStream readiness: %v", err)
	}
	fixtureOpened(s, conn)
	return conn, js
}

// dialReady dials the server at url as name until its JetStream API answers, every 50 ms, and
// answers the last error once ctx ends.
func dialReady(ctx context.Context, url, name string) (*nats.Conn, jetstream.JetStream, error) {
	for {
		conn, js, err := ready(ctx, url, name)
		if err == nil {
			return conn, js, nil
		}
		select {
		case <-ctx.Done():
			return nil, nil, err
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func ready(ctx context.Context, url, name string) (*nats.Conn, jetstream.JetStream, error) {
	conn, err := nats.Connect(url, nats.Name(name), nats.Timeout(time.Second))
	if err != nil {
		return nil, nil, err
	}
	js, err := jetstream.New(conn)
	if err == nil {
		_, err = js.AccountInfo(ctx)
	}
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	return conn, js, nil
}
