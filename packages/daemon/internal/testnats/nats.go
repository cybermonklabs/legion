// Package testnats serves daemon tests a pool of JetStream servers per test binary, each started on
// first use and all shut down by Main. A test takes one server from URL and holds it to itself
// until it ends; it gets the server empty, and a test that leaves a client connected to it is the
// test that fails, at its own cleanup (leakcheck.go). A test takes its own client from Connect,
// which names it after the test and closes it when the test ends.
//
// Every server runs inside the test process: the nats-server the module links, v2.15.1, the
// version the VM hub runs, started through packages/envoy/testnatsinprocess, which exports Envoy's
// in-process server. Each listens on a random port of a loopback address of its own in
// 127.0.0.0/8, reached through a relay that holds that port for the server's life, and keeps its
// store under the test's TEST_TMPDIR when Bazel sets one. So a test binary reaches no server
// outside itself, and needs no container runtime. A test of another release runs in the process
// too: one whose subject is only the version a server reports takes StartAnnouncing, whose relay
// announces that version, and one whose subject is how that release behaves runs in a target of
// packages/envoy/scripts/forced-order.sh, which builds the test binary against that release.
//
// The pool holds as many servers as the binary runs tests at once (-test.parallel), each started
// only when every server already started is held: a binary whose tests run one at a time starts
// one and hands it from each test to the next, and one whose tests call t.Parallel starts one for
// each test that holds one at the same moment, rather than queueing them all on one server. A
// server freed by a test goes to the next test that asks, newest freed first, so a run one test at
// a time takes the same server throughout.
//
// A server per slot, not per test: a sequential run starts one server rather than one per test,
// while a parallel run starts no more servers than it has simultaneous holders. Each returned
// server is drained, reset and leak-checked before another test takes it, so reuse shares no
// streams, consumers, messages or connections. Main owns the pool's servers and shuts them down at
// the end of the binary; a test-owned server (StartNkeyAuthorized, StartNkeyAuthorizedUsers,
// StartInProcess, StartAnnouncing) is shut down at that test's end. On each server each test also
// empties it again when it ends (leaveEmpty). The reset holds a server for one test at a time,
// waits for every client connection to it to end, and deletes each stream's consumers and empties
// the stream before it deletes it. The leak check at the end of each test depends on that hold:
// with one test on a server, one that appeared while a test held the server is that test's own.
package testnats

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/testnatsinprocess"
)

// readinessTimeout bounds each wait of the fixture on a server's own fact: its JetStream API
// answering, its client connections draining, and its emptying at a test's end.
const readinessTimeout = 30 * time.Second

// server is one server of the package's pool: the in-process server, the func that shuts it down
// (Main runs it), its client URL and its monitoring endpoint's base URL, and the leak check's
// record of it (leakcheck.go), which leakMu guards.
type server struct {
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
}

var (
	// poolMu guards the pool: free holds the servers no test holds, newest freed last; started
	// every server started, which Main shuts down; starting how many starts are under way; and holders
	// the server each test holds, by the test's name, so that a second take by it or by one of its
	// subtests, which would wait on itself, fails instead. poolFreed wakes a take waiting for a
	// server once one is freed or a start ends.
	poolMu    sync.Mutex
	poolFreed = sync.NewCond(&poolMu)
	free      []*server
	started   []*server
	starting  int
	holders   = map[string]*server{}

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

// Main runs the package's tests, then shuts down every server of the package's pool, and returns
// the exit code. A package whose tests use URL or JetStream calls it from TestMain:
// os.Exit(testnats.Main(m)).
func Main(m *testing.M) int {
	mainRuns = true
	code := m.Run()
	for _, s := range started {
		if err := s.stop(); err != nil {
			fmt.Fprintf(os.Stderr, "shut down one of the package's NATS servers: %v\n", err)
			if code == 0 {
				code = 1
			}
		}
	}
	return code
}

// URL returns a server of the package's pool (take) with no stream on it, so none of a previous
// test's streams, consumers or messages, and holds it for t until t ends. The pool's servers run in
// this process, each started on first use (newServer). The reset waits for the server
// to report no client connection first: a previous test that published without waiting for acks
// leaves messages the server still routes after the test ends, into a stream this test recreates.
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
	return reset(t).url
}

// reset is URL's work, answering the server it emptied for t.
func reset(t testing.TB) *server {
	t.Helper()
	if !mainRuns {
		t.Fatal("testnats: the package's TestMain must return testnats.Main(m), which shuts the package's NATS servers down")
	}
	s := take(t)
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
		// Measured in an issue pod on 2026-11-10 (dispatch://INFRA-2583), against nats-server
		// 2.10.22, of the 2.10 line this package's image is (the image reports v2.10.29 now), one
		// round being create, publish 12, delete, create again, read. Under a load of four busy
		// loops on its two CPUs, 9 of 10,000 rounds of delete-then-create came back holding all 12
		// messages, and 0 of 10,000 rounds that purged first did. A run that also read the store
		// directory immediately before each delete found the rename collision itself: of 6,000
		// rounds, 28 met a .<name> the previous delete had not finished removing, and all 19 of the
		// rounds that recovered anything were among those 28. The purge is a lookup of the stream
		// and one purge request per stream, and the server answers the purge when the store is
		// empty.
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
		// 4945-4947, 5280-5281), and v2.15.3, which the clustered hub runs, holds each function cited here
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
// URL empties a server before each test too, and Main shuts the servers down; the second emptying
// is for a program that reads a server after the test that held it. When a pod ran its Bun tests
// after its Go tests on one external server, a stream ENVOY_NOTIFICATIONS on `notifications.>`
// that a daemon test made answered each relay frame of pi-legion's relay row with its publish ack,
// and the row failed in 12 ms. t.Context is cancelled before cleanups run, so this one dials and
// empties on a context of its own, bounded by readinessTimeout, and reports a failure with
// t.Errorf, the other cleanups still to run.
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

// take holds a server of the pool for t until t ends: the one freed last, or, when every server
// started is held and fewer are started (or starting) than the binary runs tests at once
// (capacity), a new one (newServer); otherwise it waits for a test to free one. It refuses a take
// by a test already holding a server, or by one of its subtests, which would wait for itself for
// the whole test binary's timeout.
func take(t testing.TB) *server {
	t.Helper()
	poolMu.Lock()
	if holding, ok := holderOf(t.Name()); ok {
		poolMu.Unlock()
		t.Fatalf("testnats: %s already holds a NATS server of the package, so %s would wait for itself: take it once per test, through URL or JetStream", holding, t.Name())
	}
	var s *server
	for s == nil {
		if n := len(free); n > 0 {
			s, free = free[n-1], free[:n-1]
			break
		}
		if len(started)+starting < capacity() {
			starting++
			poolMu.Unlock()
			made := false
			// A start that fails fails t inside newServer, which ends this goroutine: the start is
			// given back first, and a take waiting for it woken.
			defer func() {
				if !made {
					poolMu.Lock()
					starting--
					poolFreed.Broadcast()
					poolMu.Unlock()
				}
			}()
			s = newServer(t)
			made = true
			poolMu.Lock()
			starting--
			started = append(started, s)
			break
		}
		poolFreed.Wait()
	}
	holders[t.Name()] = s
	poolMu.Unlock()
	t.Cleanup(func() {
		poolMu.Lock()
		delete(holders, t.Name())
		free = append(free, s)
		poolFreed.Signal()
		poolMu.Unlock()
	})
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

// capacity is how many servers the pool may hold: as many as the test binary runs tests at once,
// its -test.parallel (GOMAXPROCS unless the run sets it).
func capacity() int {
	if parallel := flag.Lookup("test.parallel"); parallel != nil {
		if n, err := strconv.Atoi(parallel.Value.String()); err == nil && n > 0 {
			return n
		}
	}
	return 1
}

// newServer starts a server for the pool in this process (testnatsinprocess.StartUnbound): it
// outlives t, the test whose take started it, and Main shuts it down. A start that fails fails t
// with the server's own reason.
func newServer(t testing.TB) *server {
	t.Helper()
	srv, stop := testnatsinprocess.StartUnbound(t)
	return &server{inProcess: srv, stop: stop, url: srv.URL(), monitor: srv.MonitorURL()}
}

// drained waits, within readinessTimeout, for s to report no client connection, and fails naming
// the connections left when it does not. Connections the last test's own leak check on s reported
// and could not close are not waited out at all: nothing will close them, so this test is failed at
// once, naming the test that left them (leakcheck.go).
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
			t.Fatalf("the NATS server still has %d client connections %v from a previous test after %s", len(connections), connections, readinessTimeout)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Connections is what the server t holds says its open client connections are, each by id and
// name, as the drain reads them; it fails t when t holds no server of the package or the server's
// listing cannot be read. A test of what a process leaves behind on its server reads the server's
// own account rather than the connections it can see from inside its own process, since a
// connection the process has forgotten is exactly what such a test is looking for.
func Connections(t testing.TB) []Connection {
	t.Helper()
	s := heldBy(t)
	if s == nil {
		t.Fatalf("testnats: %s holds no NATS server of the package: take one through URL or JetStream first", t.Name())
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

// readConnections is the one question this fixture asks a server of its pool — which clients it
// holds — and every caller inside the package asks it here: the drain, Connections and the leak
// check's arm and settle. clientConnections, reading the server's own listing, is its one
// implementation here. Two rows of this package's own tests replace it with a reader that fails,
// which is how a failing read is driven without waiting on anything:
// TestAFailedReadAfterTheCloseKeepsTheRecord, where the read fails only once the leak check has
// closed the fixture's clients, and TestACheckWhoseEveryReadFailsLeavesNoEarlierTestsName, where
// every read fails.
var readConnections = clientConnections

// clientConnections lists s's open client connections (inProcessConnections). It is
// readConnections' one implementation here.
func clientConnections(s *server) ([]Connection, error) { return inProcessConnections(s.inProcess) }

// inProcessConnections lists the open client connections of srv, a server running in this
// process, each by id and name, from the server's own listing (Server.Connz), which is what its
// monitoring endpoint's /connz answers, read with no HTTP request: a pooled server's
// (clientConnections) or a test's own (StartNkeyAuthorizedUsers).
func inProcessConnections(srv *InProcessServer) ([]Connection, error) {
	connz, err := srv.Connz()
	if err != nil {
		return nil, err
	}
	connections := make([]Connection, 0, len(connz.Conns))
	for _, c := range connz.Conns {
		connections = append(connections, Connection{CID: c.Cid, Name: c.Name})
	}
	return connections, nil
}

// JetStream returns a JetStream client of a server of the package's pool, as URL gives it to t.
func JetStream(t testing.TB) jetstream.JetStream {
	t.Helper()
	conn, js := connect(t, reset(t))
	t.Cleanup(conn.Close)
	return js
}

// Connect is the client a test of a pooled server takes: it dials url, the URL that server gave t,
// named t.Name(), and closes it when t ends. A test takes its client from here rather
// than dialling itself because the name is what the leak check prints when a connection outlives
// the test that opened it, and because the fixture closes what it opened, so the test owes that
// close to nobody. The fixture gives the client its name and its close and leaves the dial's own
// budget to nats.go's default or to a caller that passes one: of the fifteen sites that moved to
// this helper ten dialled with nats.Timeout(time.Second) and five dialled with no timeout at all,
// which is nats.go's two-second default, so a second of the fixture's own would shorten those
// five. The caller's own options come after the fixture's, so a caller wanting another name or a
// timeout passes one and wins.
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

// nats-server answers a stream create it could not make a file store for with streamStoreFailed,
// under the stream-create error code; CreateStream retries that answer for up to createTimeout.
const (
	streamStoreFailed     = "error creating store for stream"
	streamCreateErrorCode = jetstream.ErrorCode(10049)
	createTimeout         = 10 * time.Second
)

// CreateStream creates the stream config describes on js, a client of the server URL has emptied
// for t, and returns it.
//
// nats-server answers a stream delete before it is done with the account's directories: a
// goroutine of its own then removes the account's streams directory, which it can only do once
// that directory is empty, so only when the deleted stream was the account's last (stream.go,
// stop, v2.10 through v2.15). The reset (empty) deletes every stream, at the end of the test
// before and at the start of this one, so its last delete always empties the account, and the
// test's first create can arrive before that goroutine has run. Such a create
// can lose the directory between making it and making its stream's own inside it: the server logs
// "could not create storage directory - mkdir .../streams/<stream>: no such file or directory" and
// answers the create "error creating store for stream". No API says when the goroutine has run, so
// the create is retried on exactly that answer, every 50 ms; any other error fails the test at
// once.
//
// The stream the create answers is read once and must be empty; the purge in empty says how a
// create can come back holding an earlier stream's store. A stream handed to a test holding an
// earlier test's messages makes that test count them as its own, so the failure names them here,
// instead of surfacing as a count the test reads later: in the failure this guard was written
// for, the row took its stream at consumer_lag_test.go:30 and read the count at :50.
func CreateStream(t testing.TB, js jetstream.JetStream, config jetstream.StreamConfig) jetstream.Stream {
	t.Helper()
	var stream jetstream.Stream
	err := retryStreamStoreFailure(func() error {
		var err error
		stream, err = js.CreateStream(t.Context(), config)
		return err
	})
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

// StartNkeyAuthorized runs a NATS server of its own in this process, with JetStream, that accepts
// only clients authenticating as the nkey user whose public key is user, shut down when t ends,
// and returns its client URL once the server refuses a client with no credential
// (StartNkeyAuthorizedUsers).
func StartNkeyAuthorized(t testing.TB, user string) string {
	t.Helper()
	_, url := StartNkeyAuthorizedUsers(t, NkeyUser{Public: user})
	return url
}

// NkeyUser is one nkey user a server admits: its public key, and the server's permissions block for
// it in the configuration's syntax (`{ subscribe: { deny: ["x.>"] } }`), "" granting everything.
type NkeyUser = testnatsinprocess.NkeyUser

// StartNkeyAuthorizedUsers is StartNkeyAuthorized for a server admitting users alone, each with
// its permissions (testnatsinprocess.StartNkeyUsers): its configuration is `jetstream {}` and an
// authorization block of those users, and its log holds the debug and protocol trace. It returns
// once the server refuses a client with no credential with its authorization violation, the start
// failing t when the server admits one, and arms the leak check on the server
// (armServerLeakCheck). It returns the server, for a test that reads the server's log
// (InProcessServer.Log).
func StartNkeyAuthorizedUsers(t testing.TB, users ...NkeyUser) (*InProcessServer, string) {
	t.Helper()
	srv, url := testnatsinprocess.StartNkeyUsers(t, users...)
	armServerLeakCheck(t, func() ([]Connection, error) { return inProcessConnections(srv) })
	return srv, url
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
