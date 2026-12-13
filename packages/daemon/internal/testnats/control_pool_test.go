package testnats

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The repair's reset, leak-check and stream-store retry cases of nats_test.go, with their
// assertions, retargeted to the opt-in in-process entries: InProcessURL, InProcessJetStream and
// take(t, &inProcessPool) where the repair called URL, JetStream and take(t). Each case that
// takes a pooled server runs on an in-process pool of its own (aPoolOfItsOwn). The two cases
// nats_test.go holds on main, and its TestMain, stay there unchanged. The repair's
// TestThisTestBinaryLinksNoTestcontainers is retired, not ported: this binary keeps the container
// route on purpose.

// A test's first create after the reset can meet nats-server still removing the account's
// streams directory, and is answered with the store failure; CreateStream tries it again on an
// in-process server. Every other answer is the test's own failure and is not retried.
func TestRetryStreamStoreFailureRetriesOnlyTheStoreFailure(t *testing.T) {
	storeFailure := &jetstream.APIError{Code: 500, ErrorCode: streamCreateErrorCode, Description: streamStoreFailed}
	t.Run("store failure", func(t *testing.T) {
		attempts := 0
		err := retryStreamStoreFailure(func() error {
			attempts++
			if attempts < 3 {
				return storeFailure
			}
			return nil
		})
		if err != nil || attempts != 3 {
			t.Fatalf("err = %v after %d attempts, want nil after 3", err, attempts)
		}
	})
	t.Run("any other error", func(t *testing.T) {
		other := &jetstream.APIError{Code: 500, ErrorCode: streamCreateErrorCode, Description: "insufficient storage resources available"}
		attempts := 0
		err := retryStreamStoreFailure(func() error {
			attempts++
			return other
		})
		if err != other || attempts != 1 {
			t.Fatalf("err = %v after %d attempts, want %v after 1", err, attempts, other)
		}
	})
}

// Each test gets the pool's server as a server just started would be: a stream, its consumer and
// its messages left by one test are gone when the next asks for it.
func TestEachTestGetsTheServerEmpty(t *testing.T) {
	aPoolOfItsOwn(t)
	t.Run("leaves a stream, a consumer and a message", func(t *testing.T) {
		js := InProcessJetStream(t)
		stream := CreateStream(t, js, jetstream.StreamConfig{Name: "LEFT_BEHIND", Subjects: []string{"left.>"}})
		if _, err := stream.CreateConsumer(t.Context(), jetstream.ConsumerConfig{Durable: "left-behind"}); err != nil {
			t.Fatalf("create consumer: %v", err)
		}
		if _, err := js.Publish(t.Context(), "left.one", []byte("x")); err != nil {
			t.Fatalf("publish: %v", err)
		}
	})
	t.Run("finds none of it", func(t *testing.T) {
		js := InProcessJetStream(t)
		names := js.StreamNames(t.Context())
		for name := range names.Name() {
			t.Errorf("stream %s from the previous test is still on the server", name)
		}
		if err := names.Err(); err != nil {
			t.Fatalf("list streams: %v", err)
		}
	})
}

// A test leaves the server as the pool handed it over: what the subtest made is gone once it ends,
// before any other test takes the server. The parent holds the server through take, not the reset,
// and reads the server's own count; the subtest's read with the stream there is the reader's
// positive control.
func TestATestLeavesTheServerEmpty(t *testing.T) {
	aPoolOfItsOwn(t)
	var made *server
	t.Run("makes the notification stream, a consumer and a message", func(t *testing.T) {
		js := InProcessJetStream(t)
		made = heldServer(t)
		stream := CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
		if _, err := stream.CreateConsumer(t.Context(), jetstream.ConsumerConfig{Durable: "left-behind"}); err != nil {
			t.Fatalf("create consumer: %v", err)
		}
		if _, err := js.Publish(t.Context(), "notifications.agent.left", []byte("x")); err != nil {
			t.Fatalf("publish: %v", err)
		}
		if held := jetStreamHeld(t, made); held != (jetStreamCounts{Streams: 1, Consumers: 1, Messages: 1}) {
			t.Fatalf("the server's monitoring endpoint reports %+v while the test holds its stream, want 1 stream, 1 consumer and 1 message: a reader that cannot see them proves nothing when it reads none", held)
		}
	})
	if made == nil {
		t.Fatal("the subtest that makes the stream held no server, so there is nothing to read")
	}
	if s := take(t, &inProcessPool); s != made {
		t.Fatal("the pool handed this test another NATS server than the one its subtest made the stream on, so its count would prove nothing")
	}
	if held := jetStreamHeld(t, made); held != (jetStreamCounts{}) {
		t.Errorf("the server holds %+v after the test that made them ended, want none: what reads the server before its next take is handed them", held)
	}
}

// The reset empties a server that something other than the fixture's clients left streams on.
// The second subtest holds the server through take and makes a stream on a client of its own, so
// no leaveEmpty runs at its end; the third fails by name when it is handed another server.
func TestAStreamLeftOutsideTheFixtureIsGoneAtTheNextTake(t *testing.T) {
	aPoolOfItsOwn(t)
	var left *server
	t.Run("starts the server", func(t *testing.T) { InProcessURL(t) })
	t.Run("leaves a stream that no test's end empties", func(t *testing.T) {
		left = take(t, &inProcessPool)
		ctx, cancel := context.WithTimeout(t.Context(), readinessTimeout)
		defer cancel()
		conn, js, err := dialReady(ctx, left.url, t.Name())
		if err != nil {
			t.Fatalf("connect to the NATS server: %v", err)
		}
		defer conn.Close()
		if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "LEFT_OUTSIDE", Subjects: []string{"outside.>"}}); err != nil {
			t.Fatalf("create stream: %v", err)
		}
		if held := jetStreamHeld(t, left); held.Streams != 1 {
			t.Fatalf("the server's monitoring endpoint reports %+v with the stream made, want 1 stream: a reader that cannot see it proves nothing when it reads none", held)
		}
	})
	t.Run("finds none of it", func(t *testing.T) {
		js := InProcessJetStream(t)
		if left == nil || heldServer(t) != left {
			t.Fatal("this subtest holds another NATS server of the pool than the one the earlier subtest left its stream on, so it would prove nothing")
		}
		names := js.StreamNames(t.Context())
		for name := range names.Name() {
			t.Errorf("stream %s, which no fixture's end emptied, is still on the server the next test is handed", name)
		}
		if err := names.Err(); err != nil {
			t.Fatalf("list streams: %v", err)
		}
	})
}

// jetStreamCounts is what a server's monitoring endpoint reports it holds across its accounts.
type jetStreamCounts struct {
	Streams   int    `json:"streams"`
	Consumers int    `json:"consumers"`
	Messages  uint64 `json:"messages"`
}

// jszClient bounds each read of a server's /jsz.
var jszClient = &http.Client{Timeout: 5 * time.Second}

// jetStreamHeld reads s's own count of its streams, consumers and messages from its /jsz.
func jetStreamHeld(t *testing.T, s *server) jetStreamCounts {
	t.Helper()
	response, err := jszClient.Get(s.monitor + "/jsz")
	if err != nil {
		t.Fatalf("read the NATS server's JetStream counts: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s/jsz answered %s", s.monitor, response.Status)
	}
	var counts jetStreamCounts
	if err := json.NewDecoder(response.Body).Decode(&counts); err != nil {
		t.Fatalf("decode %s/jsz: %v", s.monitor, err)
	}
	return counts
}

// A burst published without waiting for acks does not reach the next test: the reset waits for
// the previous test's connections to be gone first.
func TestABurstLeftInFlightDoesNotReachTheNextTest(t *testing.T) {
	aPoolOfItsOwn(t)
	const burst = 20000
	config := jetstream.StreamConfig{Name: "BURST", Subjects: []string{"burst.>"}}
	t.Run("publishes a burst and ends", func(t *testing.T) {
		js := InProcessJetStream(t)
		CreateStream(t, js, config)
		payload := []byte(strings.Repeat("x", 64))
		for i := range burst {
			if err := js.Conn().Publish(fmt.Sprintf("burst.%d", i%16), payload); err != nil {
				t.Fatalf("publish %d: %v", i, err)
			}
		}
	})
	t.Run("recreates the stream and finds none of it", func(t *testing.T) {
		js := InProcessJetStream(t)
		stream := CreateStream(t, js, config)
		time.Sleep(time.Second)
		info, err := stream.Info(t.Context())
		if err != nil {
			t.Fatalf("stream info: %v", err)
		}
		if info.State.Msgs != 0 {
			t.Errorf("the recreated stream holds %d of the previous test's %d messages", info.State.Msgs, burst)
		}
	})
}

// A durable an earlier test created does not reach the next test, even when a stream delete whose
// rename failed leaves the earlier stream's directory with each consumer's state file (the
// consumer deletes in empty say how). The first subtest plants the .<name> directory the next
// delete renames onto; the second checks the directory stayed and that new durables start at the
// next message.
func TestADurableOfAnEarlierTestDoesNotReachTheNextTest(t *testing.T) {
	aPoolOfItsOwn(t)
	config := jetstream.StreamConfig{Name: "LEFT_DURABLE_" + rand.Text(), Subjects: []string{"left.>"}, Storage: jetstream.FileStorage}
	var durables []jetstream.ConsumerConfig
	for _, name := range []string{"left-durable-1", "left-durable-2"} {
		durables = append(durables, jetstream.ConsumerConfig{Durable: name, AckPolicy: jetstream.AckExplicitPolicy, DeliverPolicy: jetstream.DeliverNewPolicy})
	}
	var streams, plant string
	var held *server
	t.Cleanup(func() {
		if plant != "" {
			onServersHost(t, "rm", "-rf", plant)
		}
	})
	leave := func(t *testing.T) {
		js := InProcessJetStream(t)
		stream := CreateStream(t, js, config)
		for _, durable := range durables {
			if _, err := stream.CreateConsumer(t.Context(), durable); err != nil {
				t.Fatalf("create durable %s: %v", durable.Durable, err)
			}
		}
		streams, held = streamsDirectory(t), heldBy(t)
		onServersHost(t, "test", "-d", filepath.Join(streams, config.Name))
		plant = filepath.Join(streams, "."+config.Name)
		onServersHost(t, "mkdir", "-p", filepath.Join(plant, "still-being-removed"))
	}
	if !t.Run("creates durables while an earlier delete of their stream is still being removed", leave) {
		return
	}
	t.Run("creates the durables again and finds them at the next message", func(t *testing.T) {
		if plant == "" && !t.Run("an earlier test leaves durables while their stream's removal is held", leave) {
			t.Fatal("the earlier test's durables and the held removal of their stream could not be laid, so this subtest would prove nothing")
		}
		if plant == "" {
			t.Fatal("no earlier test left durables and a held removal of their stream (-run filtered out both subtests that lay them), so this subtest would prove nothing")
		}
		js := InProcessJetStream(t)
		if heldBy(t) != held {
			t.Fatal("this subtest holds another NATS server of the pool than the one the earlier subtest left its durables on, so it would prove nothing")
		}
		t.Cleanup(func() {
			onServersHost(t, "rm", "-rf", plant)
			plant = ""
		})
		onServersHost(t, "test", "-d", filepath.Join(streams, config.Name))
		stream := CreateStream(t, js, config)
		published, err := js.Publish(t.Context(), "left.one", []byte("x"))
		if err != nil {
			t.Fatalf("publish: %v", err)
		}
		for _, durable := range durables {
			consumer, err := stream.CreateConsumer(t.Context(), durable)
			if err != nil {
				t.Fatalf("create durable %s: %v", durable.Durable, err)
			}
			info, err := consumer.Info(t.Context())
			if err != nil {
				t.Fatalf("read durable %s: %v", durable.Durable, err)
			}
			if info.NumPending != 0 {
				t.Errorf("durable %s was created delivering new after the message at stream sequence %d, with %d messages pending, want 0: it took up the earlier test's durable, delivered through stream sequence %d",
					durable.Durable, published.Sequence, info.NumPending, info.Delivered.Stream)
			}
		}
	})
}

// streamsDirectory is the global account's streams directory of the server t holds, from the
// store directory its /jsz reports; a relative path fails t.
func streamsDirectory(t *testing.T) string {
	t.Helper()
	monitorURL := heldServer(t).monitor
	response, err := jszClient.Get(monitorURL + "/jsz")
	if err != nil {
		t.Fatalf("read the NATS server's JetStream configuration: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s/jsz answered %s", monitorURL, response.Status)
	}
	var jsz struct {
		Config struct {
			StoreDir string `json:"store_dir"`
		} `json:"config"`
	}
	if err := json.NewDecoder(response.Body).Decode(&jsz); err != nil {
		t.Fatalf("decode %s/jsz: %v", monitorURL, err)
	}
	if jsz.Config.StoreDir == "" {
		t.Fatalf("%s/jsz names no store directory", monitorURL)
	}
	if !filepath.IsAbs(jsz.Config.StoreDir) {
		t.Fatalf("%s/jsz names the store directory %q, a relative path this test cannot resolve", monitorURL, jsz.Config.StoreDir)
	}
	return filepath.Join(jsz.Config.StoreDir, "$G", "streams")
}

// heldServer is the server of either pool t holds, and fails t when it holds none.
func heldServer(t *testing.T) *server {
	t.Helper()
	s := heldBy(t)
	if s == nil {
		t.Fatalf("testnats: %s holds no NATS server of the package: take one through InProcessURL or InProcessJetStream first", t.Name())
	}
	return s
}

// onServersHost runs a command on this host, where every in-process server keeps its store.
func onServersHost(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s on this host, where the NATS server keeps its store: %v: %s", strings.Join(append([]string{name}, args...), " "), err, out)
	}
}

// A stream a test is handed must be empty: a create that comes back holding an earlier test's
// work fails, naming each message by subject, sequence and stored time and each consumer by name.
func TestCreateStreamRefusesAStreamThatIsNotEmpty(t *testing.T) {
	aPoolOfItsOwn(t)
	js := InProcessJetStream(t)
	for _, row := range []struct {
		name   string
		stream string
		leave  func(t *testing.T, stream jetstream.Stream)
		want   []string
		unwant []string
	}{
		{
			name:   "a message",
			stream: "ALREADY_FULL",
			leave: func(t *testing.T, _ jetstream.Stream) {
				if _, err := js.Publish(t.Context(), "full.one", []byte("x")); err != nil {
					t.Fatalf("publish: %v", err)
				}
			},
			want: []string{"ALREADY_FULL is not empty at its create", "message 1 full.one stored "},
		},
		{
			name:   "a consumer and no message",
			stream: "ALREADY_CONSUMED",
			leave: func(t *testing.T, stream jetstream.Stream) {
				if _, err := stream.CreateConsumer(t.Context(), jetstream.ConsumerConfig{Durable: "left-behind"}); err != nil {
					t.Fatalf("create consumer: %v", err)
				}
			},
			want:   []string{"ALREADY_CONSUMED is not empty at its create", "consumer left-behind"},
			unwant: []string{"message"},
		},
		{
			name:   "messages with a deleted sequence between them",
			stream: "ALREADY_GAPPED",
			leave: func(t *testing.T, stream jetstream.Stream) {
				for i := 1; i <= 12; i++ {
					if _, err := js.Publish(t.Context(), fmt.Sprintf("full.%d", i), []byte("x")); err != nil {
						t.Fatalf("publish full.%d: %v", i, err)
					}
				}
				if err := stream.DeleteMsg(t.Context(), 2); err != nil {
					t.Fatalf("delete the message at sequence 2: %v", err)
				}
			},
			want: []string{
				"ALREADY_GAPPED is not empty at its create",
				"message 1 full.1 stored ",
				"message 11 full.11 stored ",
				"and 1 more",
			},
			unwant: []string{"message 2", "not found"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			config := jetstream.StreamConfig{Name: row.stream, Subjects: []string{"full.>"}}
			stream := CreateStream(t, js, config)
			t.Cleanup(func() {
				if err := js.DeleteStream(context.Background(), row.stream); err != nil {
					t.Errorf("delete the stream: %v", err)
				}
			})
			row.leave(t, stream)
			again := &fatalRecorder{TB: t}
			done := make(chan struct{})
			go func() {
				defer close(done)
				CreateStream(again, js, config)
			}()
			<-done
			for _, want := range row.want {
				if !strings.Contains(again.message, want) {
					t.Errorf("CreateStream of a stream that is not empty failed with %q, want it to say %q", again.message, want)
				}
			}
			for _, unwant := range row.unwant {
				if strings.Contains(again.message, unwant) {
					t.Errorf("CreateStream of a stream that is not empty failed with %q, want it to say no %q", again.message, unwant)
				}
			}
		})
	}
}

// Fatal records as nats_test.go's fatalRecorder.Fatalf does, for the repair's rows that call it.
func (f *fatalRecorder) Fatal(args ...any) {
	f.message = fmt.Sprint(args...)
	runtime.Goexit()
}

// leakRecorder is t with Errorf and Fatalf recorded rather than failing the running test, and a
// name of its own when one is set.
type leakRecorder struct {
	testing.TB
	name     string
	messages []string
}

func (r *leakRecorder) Name() string {
	if r.name != "" {
		return r.name
	}
	return r.TB.Name()
}

func (r *leakRecorder) Errorf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

func (r *leakRecorder) Fatalf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
	runtime.Goexit()
}

// only is the one failure the recorder holds.
func (r *leakRecorder) only(t *testing.T) string {
	t.Helper()
	if len(r.messages) != 1 {
		t.Fatalf("the leak check reported %d failures %q, want exactly one", len(r.messages), r.messages)
	}
	return r.messages[0]
}

// cleanupDropped is t with Cleanup dropped, so the leak check's own close is what closes a client.
type cleanupDropped struct{ testing.TB }

func (cleanupDropped) Cleanup(func()) {}

// leakWaitsEndAtOnce has each wait of the leak check read the server once and end when open
// reports true as that wait begins (the leakGiveUp seam the scratch commit adds back).
func leakWaitsEndAtOnce(t *testing.T, open func() bool) {
	real := leakGiveUp
	t.Cleanup(func() { leakGiveUp = real })
	leakGiveUp = func(t testing.TB) context.Context {
		if !open() {
			return real(t)
		}
		passed := testwait.NewPassedDeadline()
		passed.Pass()
		return passed
	}
}

// A test that takes a server twice is refused at once, naming itself.
func TestASecondTakeByTheSameTestFailsAtOnce(t *testing.T) {
	aPoolOfItsOwn(t)
	InProcessURL(t)
	again := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		InProcessJetStream(again)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a second take by the same test waited on itself")
	}
	if !strings.Contains(again.message, "already holds a NATS server of the package") {
		t.Errorf("a second take by the same test failed with %q, not the re-entry refusal", again.message)
	}
}

// The leak check fails the test that left a fixture client open, naming the test and each
// connection by the server's id and the client's name.
func TestAFixtureClientLeftOpenFailsTheCheckNamingIt(t *testing.T) {
	aPoolOfItsOwn(t)
	ownName := "a-client-named-by-its-caller-" + rand.Text()
	recorder, listed := clientsLeftOpen(t, ownName)
	if len(recorder.messages) != 1 {
		t.Fatalf("the leak check reported %d failures %q for connections %v left open, want exactly one", len(recorder.messages), recorder.messages, listed)
	}
	report := recorder.messages[0]
	if !strings.Contains(report, t.Name()) {
		t.Errorf("the leak check reported %q, which does not name the test that left the connections open", report)
	}
	for _, name := range []string{t.Name(), ownName} {
		if !strings.Contains(report, listed[name].String()) {
			t.Errorf("the leak check reported %q, which does not name connection %s by its id and its name", report, listed[name])
		}
	}
}

// The check closes the fixture clients it reported, so the next test's drain finds none.
func TestTheCheckClosesTheFixtureClientsItReported(t *testing.T) {
	aPoolOfItsOwn(t)
	ownName := "a-client-named-by-its-caller-" + rand.Text()
	recorder, listed := clientsLeftOpen(t, ownName)
	if len(recorder.messages) == 0 {
		t.Fatalf("the leak check reported nothing for the %d connections %v left open, so this row proves nothing about the closes", len(listed), listed)
	}
	open, err := readConnections(heldBy(t))
	if err != nil {
		t.Fatalf("read the NATS server's connections after the leak check: %v", err)
	}
	for _, left := range listed {
		if slices.ContainsFunc(open, func(c Connection) bool { return c.CID == left.CID }) {
			t.Errorf("the leak check reported connection %s and left it open: the server still lists %v", left, open)
		}
	}
	next := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		drained(next, heldBy(t))
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the next test's drain is still waiting for connections the leak check reported it had closed")
	}
	if next.message != "" {
		t.Errorf("the next test's drain failed with %q after the leak check closed the fixture's clients", next.message)
	}
}

// A connection the fixture never opened is recorded under the leaking test's name, and the next
// take fails at once naming it.
func TestAConnectionTheFixtureDidNotOpenFailsTheNextTakeAtOnce(t *testing.T) {
	aPoolOfItsOwn(t)
	uri := InProcessURL(t)
	armed := armedNow(t)
	ownName := "a-client-the-fixture-did-not-open-" + rand.Text()
	raw, err := nats.Connect(uri, nats.Name(ownName), nats.Timeout(time.Second))
	if err != nil {
		t.Fatalf("dial the NATS server at %s without the fixture: %v", uri, err)
	}
	defer raw.Close()
	listed := openedSince(t, armed, ownName)
	leakWaitsEndAtOnce(t, func() bool { return !raw.IsClosed() })
	recorder := &leakRecorder{TB: t}
	leakCheck(recorder, heldBy(t), armed)
	report := recorder.only(t)
	if !strings.Contains(report, listed[ownName].String()) {
		t.Errorf("the leak check reported %q, which does not name connection %s by its id and its name", report, listed[ownName])
	}
	next := &fatalRecorder{TB: t}
	done := make(chan struct{})
	started := time.Now()
	go func() {
		defer close(done)
		drained(next, heldBy(t))
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the next test's drain is waiting out a connection nothing will close")
	}
	if took := time.Since(started); took > time.Second {
		t.Errorf("the next test's drain took %s to fail on a recorded connection, want it refused at once rather than after %s", took, readinessTimeout)
	}
	if !strings.Contains(next.message, t.Name()) {
		t.Errorf("the next test's drain failed with %q, which does not name %s, the test that left the connection", next.message, t.Name())
	}
	raw.Close()
	recordLeft(heldBy(t), t.Name(), nil)
}

// A read that fails after the check closed the fixture's clients leaves the earlier record standing.
func TestAFailedReadAfterTheCloseKeepsTheRecord(t *testing.T) {
	aPoolOfItsOwn(t)
	uri := InProcessURL(t)
	armed := armedNow(t)
	conn := Connect(cleanupDropped{TB: t}, uri)
	listed := openedSince(t, armed, t.Name())
	leakWaitsEndAtOnce(t, func() bool { return true })
	real := readConnections
	t.Cleanup(func() { readConnections = real })
	readConnections = func(s *server) ([]Connection, error) {
		if conn.IsClosed() {
			return nil, errors.New("the monitoring endpoint cannot be read")
		}
		return real(s)
	}
	recorder := &leakRecorder{TB: t}
	leakCheck(recorder, heldBy(t), armed)
	report := strings.Join(recorder.messages, "\n")
	if !strings.Contains(report, listed[t.Name()].String()) {
		t.Errorf("the leak check reported %q, which does not name connection %s, the one the read before the close found", report, listed[t.Name()])
	}
	leaker, all := leftByTheLastTest(heldBy(t), []Connection{listed[t.Name()]})
	if leaker != t.Name() || !all {
		t.Errorf("after a read that failed once the fixture's clients were closed, the record answers (%q, %t) for connection %s, want (%q, true)", leaker, all, listed[t.Name()], t.Name())
	}
	recordLeft(heldBy(t), t.Name(), nil)
}

// A check whose every read fails leaves no earlier test's name in the record.
func TestACheckWhoseEveryReadFailsLeavesNoEarlierTestsName(t *testing.T) {
	aPoolOfItsOwn(t)
	InProcessURL(t)
	armed := armedNow(t)
	earlier := "TestATestThatRanBeforeThisOne" + rand.Text()
	recorded := []Connection{{CID: math.MaxUint64, Name: earlier}}
	recordLeft(heldBy(t), earlier, recorded)
	leakWaitsEndAtOnce(t, func() bool { return true })
	real := readConnections
	t.Cleanup(func() { readConnections = real })
	readConnections = func(*server) ([]Connection, error) {
		return nil, errors.New("the monitoring endpoint cannot be read")
	}
	recorder := &leakRecorder{TB: t}
	leakCheck(recorder, heldBy(t), armed)
	if len(recorder.messages) == 0 {
		t.Fatalf("the leak check reported nothing although every read of the server failed, so this row drove neither of its reads")
	}
	if leaker, _ := leftByTheLastTest(heldBy(t), recorded); leaker != "" {
		t.Errorf("after a check whose every read of the server failed, the record still names %q, the test before it", leaker)
	}
}

// The check refuses to arm unless it can see the reset's own client.
func TestTheCheckRefusesToArmWhenItCannotSeeItsOwnClient(t *testing.T) {
	aPoolOfItsOwn(t)
	InProcessURL(t)
	blind := &leakRecorder{TB: t, name: "TestNoConnectionOnTheServerCarriesThisName" + rand.Text()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		armLeakCheck(blind, heldBy(t))
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("arming the leak check for a test with no connection of its own is still running")
	}
	refusal := blind.only(t)
	if !strings.Contains(refusal, blind.Name()) {
		t.Errorf("the arm refused with %q, want it to name the client %q it looked for", refusal, blind.Name())
	}
}

// A client the fixture hands a test is listed on the server under the test's name.
func TestTheFixtureNamesItsClientAfterTheTest(t *testing.T) {
	aPoolOfItsOwn(t)
	Connect(t, InProcessURL(t))
	var open []Connection
	var err error
	if !testwait.Holds(testwait.Remaining(t), leakPoll, func() bool {
		open, err = readConnections(heldBy(t))
		return err == nil && slices.ContainsFunc(open, func(c Connection) bool { return c.Name == t.Name() })
	}) {
		t.Fatalf("the NATS server lists %v (%v), none of them named %s", open, err, t.Name())
	}
}

// clientsLeftOpen takes an in-process pool server for t, leaves two fixture clients open and runs
// the leak check as the end of t would.
func clientsLeftOpen(t *testing.T, ownName string) (*leakRecorder, map[string]Connection) {
	t.Helper()
	uri := InProcessURL(t)
	armed := armedNow(t)
	named := Connect(t, uri)
	own := Connect(t, uri, nats.Name(ownName))
	listed := openedSince(t, armed, t.Name(), ownName)
	leakWaitsEndAtOnce(t, func() bool { return !named.IsClosed() || !own.IsClosed() })
	recorder := &leakRecorder{TB: t}
	leakCheck(recorder, heldBy(t), armed)
	return recorder, listed
}

// armedNow is what the server holds now, in the shape armLeakCheck records it.
func armedNow(t *testing.T) map[uint64]bool {
	t.Helper()
	open, err := readConnections(heldBy(t))
	if err != nil {
		t.Fatalf("read the NATS server's connections to arm the leak check: %v", err)
	}
	return cids(open)
}

// openedSince waits for the server to list exactly the connections named want beyond armed.
func openedSince(t *testing.T, armed map[uint64]bool, want ...string) map[string]Connection {
	t.Helper()
	var found []Connection
	var err error
	byName := func() map[string]Connection {
		listed := make(map[string]Connection, len(found))
		for _, c := range found {
			listed[c.Name] = c
		}
		return listed
	}
	if !testwait.Holds(testwait.Remaining(t), leakPoll, func() bool {
		found, err = opened(func() ([]Connection, error) { return readConnections(heldBy(t)) }, armed)
		if err != nil || len(found) != len(want) {
			return false
		}
		listed := byName()
		for _, name := range want {
			if _, open := listed[name]; !open {
				return false
			}
		}
		return true
	}) {
		t.Fatalf("the NATS server lists %v (%v) beyond the %d connections open before, want the %d just opened, named %v", found, err, len(armed), len(want), want)
	}
	return byName()
}
