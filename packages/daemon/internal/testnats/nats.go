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

const readinessTimeout = 30 * time.Second

const (
	externalURLsEnv     = "LEGION_TEST_NATS_URLS"
	externalMonitorsEnv = "LEGION_TEST_NATS_MONITOR_URLS"
	externalURLEnv      = "LEGION_TEST_NATS_URL"
	externalMonitorEnv  = "LEGION_TEST_NATS_MONITOR_URL"
)

type server struct {
	inProcess *InProcessServer
	stop      func() error
	url       string
	monitor   string

	fixtureConns []*nats.Conn
	leftOpen     []Connection
	leftOpenBy   string

	versionKnown bool
	refused      error
}

type serverPool struct {
	free     []*server
	started  []*server
	starting int
}

var (
	poolMu        sync.Mutex
	poolFreed     = sync.NewCond(&poolMu)
	legacyPool    serverPool
	inProcessPool serverPool
	holders       = map[string]*server{}

	mainRuns bool
)

func init() {
	for _, name := range []string{"NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE", "NATS_DAEMON_NKEY_SEED", "NATS_DAEMON_NKEY_SEED_FILE", "NATS_DAEMON_SERVICE_TOKEN_FILE"} {
		os.Unsetenv(name)
	}
}

func Main(m *testing.M) int {
	mainRuns = true
	code := testwait.Run(m)
	failed := func(err error) {
		fmt.Fprintln(os.Stderr, err)
		if code == 0 {
			code = 1
		}
	}
	if err := endImageHelper(); err != nil {
		failed(err)
	}
	for _, s := range inProcessPool.started {
		if err := s.stop(); err != nil {
			failed(fmt.Errorf("shut down one of the package's in-process NATS servers: %w", err))
		}
	}
	return code
}

func URL(t testing.TB) string {
	t.Helper()
	return reset(t, &legacyPool).url
}

func reset(t testing.TB, pool *serverPool) *server {
	t.Helper()
	if !mainRuns {
		t.Fatal("testnats: the package's TestMain must return testnats.Main(m), which shuts down the package's in-process servers and ends the image helper, which stops the servers its tests left")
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
	t.Cleanup(func() { leaveEmpty(t, s) })
	armLeakCheck(t, s)
	return s
}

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
		stream, err := js.Stream(ctx, name)
		if err != nil {
			return fmt.Errorf("take the NATS server's stream %s to empty it: %w", name, err)
		}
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

type endpoint struct{ url, monitor string }

func externalServers() ([]endpoint, error) {
	urls, monitors := os.Getenv(externalURLsEnv), os.Getenv(externalMonitorsEnv)
	urlsEnv, monitorsEnv := externalURLsEnv, externalMonitorsEnv
	if urls == "" && monitors == "" {
		urls, monitors = os.Getenv(externalURLEnv), os.Getenv(externalMonitorEnv)
		urlsEnv, monitorsEnv = externalURLEnv, externalMonitorEnv
		if urls == "" && monitors == "" {
			return nil, fmt.Errorf("no NATS server for the pool: %s and %s are unset; name the nats_jetstream service in the test's target, or nats_jetstream_pool for tests that hold servers at once (services, bazel/go/services.bzl), or, for a go test outside Bazel, set %s and %s to a nats-server %s or later with JetStream", externalURLsEnv, externalURLEnv, externalURLEnv, externalMonitorEnv, oldestServer)
		}
	}
	urlList, monitorList := strings.Split(urls, ","), strings.Split(monitors, ",")
	if len(urlList) != len(monitorList) || slices.Contains(urlList, "") || slices.Contains(monitorList, "") {
		return nil, fmt.Errorf("%s and %s must name the same NATS servers in the same order, a client URL and a monitoring URL each (%s is %q, %s is %q)", urlsEnv, monitorsEnv, urlsEnv, urls, monitorsEnv, monitors)
	}
	servers := make([]endpoint, len(urlList))
	for i, url := range urlList {
		servers[i] = endpoint{url: url, monitor: strings.TrimSuffix(monitorList[i], "/")}
	}
	return servers, nil
}

func take(t testing.TB, pool *serverPool) *server {
	t.Helper()
	var named []endpoint
	if pool == &legacyPool {
		var err error
		if named, err = externalServers(); err != nil {
			t.Fatalf("testnats: %v", err)
		}
	}
	poolMu.Lock()
	if holding, ok := holderOf(t.Name()); ok {
		poolMu.Unlock()
		t.Fatalf("testnats: %s already holds a NATS server of the package, so %s would wait for itself: take it once per test, through URL, JetStream, InProcessURL or InProcessJetStream", holding, t.Name())
	}
	holders[t.Name()] = nil
	var s *server
	for s == nil {
		if n := len(pool.free); n > 0 {
			s, pool.free = pool.free[n-1], pool.free[:n-1]
			break
		}
		if pool == &legacyPool {
			if n := len(pool.started); n < len(named) {
				s = &server{url: named[n].url, monitor: named[n].monitor}
				pool.started = append(pool.started, s)
				break
			}
		} else if len(pool.started)+pool.starting < inProcessCapacity() {
			pool.starting++
			poolMu.Unlock()
			made := false
			defer func() {
				if !made {
					poolMu.Lock()
					pool.starting--
					delete(holders, t.Name())
					poolFreed.Broadcast()
					poolMu.Unlock()
				}
			}()
			s = newInProcessServer(t)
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
	var unlock func()
	t.Cleanup(func() {
		if unlock != nil {
			unlock()
		}
		poolMu.Lock()
		delete(holders, t.Name())
		pool.free = append(pool.free, s)
		poolFreed.Broadcast()
		poolMu.Unlock()
	})
	if s.inProcess == nil {
		unlock = lockExternal(t, s.url)
	}
	return s
}

func holderOf(test string) (string, bool) {
	for holding := range holders {
		if test == holding || strings.HasPrefix(test, holding+"/") {
			return holding, true
		}
	}
	return "", false
}

func heldBy(t testing.TB) *server {
	poolMu.Lock()
	defer poolMu.Unlock()
	if holding, ok := holderOf(t.Name()); ok {
		return holders[holding]
	}
	return nil
}

func inProcessCapacity() int {
	if parallel := flag.Lookup("test.parallel"); parallel != nil {
		if n, err := strconv.Atoi(parallel.Value.String()); err == nil && n > 0 {
			return n
		}
	}
	return 1
}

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
			if s.inProcess == nil {
				t.Fatalf("the NATS server still has %d client connections %v from a previous test after %s; that test may be of another binary sharing the external server, whose own leak check names it", len(connections), connections, readinessTimeout)
			}
			t.Fatalf("the NATS server still has %d client connections %v from a previous test after %s", len(connections), connections, readinessTimeout)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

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

type Connection struct {
	CID  uint64
	Name string
}

func (c Connection) String() string { return fmt.Sprintf("%d %q", c.CID, c.Name) }

func readConnections(s *server) ([]Connection, error) {
	if s.inProcess != nil {
		return inProcessConnections(s.inProcess)
	}
	return connectionsAt(s.monitor)
}

var monitorClient = &http.Client{Timeout: 5 * time.Second}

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

const oldestServer = "2.15.3"

var oldestRelease = func() [3]int {
	major, minor, patch, _, _ := natsversion.Parse(oldestServer)
	return [3]int{major, minor, patch}
}()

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

func readVersionRefusal(ctx context.Context, monitor string) (refused, err error) {
	varz, err := readVarz(ctx, monitor)
	if err != nil {
		return nil, err
	}
	if refusal := versionRefusal(varz); refusal != nil {
		return fmt.Errorf("GET %s/varz: %w", monitor, refusal), nil
	}
	return nil, nil
}

func readVarz(ctx context.Context, monitor string) ([]byte, error) {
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
	return varz, nil
}

func versionRefusal(varz []byte) error {
	var reported struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(varz, &reported); err != nil {
		return fmt.Errorf("decode the NATS server's version from its /varz: %w; the package's tests need nats-server %s or later", err, oldestServer)
	}
	return releaseRefusal(reported.Version)
}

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

func JetStream(t testing.TB) jetstream.JetStream {
	t.Helper()
	conn, js := connect(t, reset(t, &legacyPool))
	t.Cleanup(conn.Close)
	return js
}

func Connect(t testing.TB, url string, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(url, append([]nats.Option{nats.Name(t.Name())}, options...)...)
	if err != nil {
		t.Fatalf("connect to the NATS server at %s: %v", url, err)
	}

	if probeListingCleanup(t) {
		cid, err := conn.GetClientID()
		if err != nil {
			t.Fatalf("NATS listing cleanup probe cannot identify its client: %v", err)
		}
		t.Cleanup(func() {
			wait := testwait.Context(t)
			cutoff, _ := wait.Deadline()
			switch *listingCleanupProbe {
			case "after-cutoff", "leave-open":
				<-wait.Done()
			}
			started := time.Now()
			if *listingCleanupProbe != "leave-open" {
				conn.Close()
			}
			t.Logf("NATS listing client cid=%d action=%s started=%s finished=%s cutoff=%s locally_closed=%t", cid, *listingCleanupProbe,
				started.Format(time.RFC3339Nano), time.Now().Format(time.RFC3339Nano), cutoff.Format(time.RFC3339Nano), conn.IsClosed())
		})
	} else {
		t.Cleanup(conn.Close)
	}
	if s := heldBy(t); s != nil && s.url == url {
		fixtureOpened(s, conn)
	}
	return conn
}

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

func CreateStream(t testing.TB, js jetstream.JetStream, config jetstream.StreamConfig) jetstream.Stream {
	t.Helper()
	stream, err := js.CreateStream(t.Context(), config)
	if err != nil {
		t.Fatalf("create stream %s: %v", config.Name, err)
	}
	assertCreatedEmpty(t, stream, config.Name)
	return stream
}

// PublishRepeated stores count messages, awaiting each batch before sending the next.
func PublishRepeated(t testing.TB, ctx context.Context, js jetstream.JetStream, subject string, data []byte, count int) {
	t.Helper()
	const batchSize = 512
	var futures [batchSize]jetstream.PubAckFuture
	for first := 0; first < count; first += batchSize {
		batch := futures[:min(batchSize, count-first)]
		for i := range batch {
			future, err := js.PublishAsync(subject, data)
			if err != nil {
				t.Fatalf("publish %s message %d of %d: %v", subject, first+i+1, count, err)
			}
			batch[i] = future
		}
		for i, future := range batch {
			select {
			case <-future.Ok():
			case err := <-future.Err():
				t.Fatalf("acknowledge %s message %d of %d: %v", subject, first+i+1, count, err)
			case <-ctx.Done():
				t.Fatalf("wait for acknowledgement of %s message %d of %d: %v", subject, first+i+1, count, ctx.Err())
			}
		}
	}
}

const namedInFailure = 10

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

type NkeyUser = testnatsinprocess.NkeyUser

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
