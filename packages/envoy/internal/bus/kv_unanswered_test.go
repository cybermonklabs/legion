package bus

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// unansweredBucket is the bucket the handle-open rows below open a jetstream handle on, created
// afresh by each of them on the package's shared server and removed when it ends.
const unansweredBucket = "envoy_unanswered_test"

// openSubject is the request a lookup of a bucket sends: the STREAM.INFO of the bucket's stream,
// which nats.go builds from the bucket's name for the legacy js.KeyValue (nats.go@v1.55.0
// kv.go:397-418, js.go:193-199) and for the jetstream handle wrapKeyValue opens on it.
func openSubject(bucket string) string { return "$JS.API.STREAM.INFO.KV_" + bucket }

// createSubject is the request a create of a bucket sends: the STREAM.CREATE of the bucket's
// stream, which a start's create sends through the start's JetStream context (createBucketStream's
// AddStream), as nats.go's js.CreateKeyValue does (nats.go@v1.55.0 kv.go:525, jsm.go:923).
func createSubject(bucket string) string { return "$JS.API.STREAM.CREATE.KV_" + bucket }

// updateSubject is the request an update of a bucket's stream sends, a raise or a new age: the
// STREAM.UPDATE of the bucket's stream (nats.go@v1.55.0 jsm.go's UpdateStream).
func updateSubject(bucket string) string { return "$JS.API.STREAM.UPDATE.KV_" + bucket }

// accountInfoSubject is the request a start's create sends before its STREAM.CREATE: the account's
// JetStream info, which createBucketStream asks for first through the start's JetStream context
// (AccountInfo), as nats.go's js.CreateKeyValue does (nats.go@v1.55.0 kv.go:432, jsm.go:409). It
// names no bucket, so a row that drops it drops the account info of whatever this connection asks
// the server for next, and only a row that makes one call may use it.
func accountInfoSubject() string { return "$JS.API.INFO" }

// unansweredRelay is a TCP relay between a client and a real NATS server that counts the requests
// the client sends on one subject and drops the first drops of them: the request never reaches the
// server, as a member of a metadata group younger than lostQuorumInterval, or one that has not
// yet seen its leader go, leaves one unanswered (sentAgain), so no answer is ever published and
// the caller's wait runs out with the deadline it held. Everything else both sides send is
// relayed untouched, so the connection is a real one on a real server and every other request is
// answered as it always is.
//
// The requests a start makes of a bucket go out from nats.go on the connection: the lookup inside
// js.KeyValue, the create's requests one at a time through the start's JetStream context
// (createBucketStream: AccountInfo, AddStream, and on "stream name already in use" StreamInfo and
// UpdateStream), and the open of the jetstream handle, which wrapKeyValue builds from the
// connection itself (jetstream.New(conn), which takes the concrete *nats.Conn). A JetStream
// context a test passes in could answer the lookup and the create's requests in place of the
// server, but no context reaches the handle open, and an answer made up in the test is not a
// request the server never saw: it skips nats.go's own wait. So the seam a row uses for all of
// them is the connection's own wire, which is this relay, where a dropped request is sent by
// nats.go, waited for by nats.go and never seen by the server. The bucket's own name is in
// openSubject and in createSubject, so a row dropping one of those touches only the requests about
// its own bucket; accountInfoSubject holds no bucket name, so only a row that makes one call may
// drop it. The sends a row's setup makes are counted apart from the sends of the call it is about
// (arm).
type unansweredRelay struct {
	subject  string
	url      string
	listener net.Listener
	mu       sync.Mutex
	pass     int
	drops    int
	sends    int
	// release, when not nil, holds the next send of the subject until it is closed (holdNext).
	release <-chan struct{}
	// writes orders what the relay writes to the server: a held send is written from a goroutine
	// of its own once released, beside the lines relayed after it.
	writes sync.Mutex
}

// startUnansweredRelayOn relays to the NATS server at target, a client URL such as testnats.URL
// returns, on a loopback port of its own until the test ends, counting and dropping the client's
// sends on subject: openSubject or createSubject of the row's bucket, or accountInfoSubject,
// which names no bucket and so is for a row that makes one call. Its own URL is that one with
// the host and port it listens on, credentials included, as testnats.StartProxy builds its own. It
// drops nothing until it is armed.
func startUnansweredRelayOn(t *testing.T, target, subject string) *unansweredRelay {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q the relay relays to: %v", target, err)
		return nil
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the relay: %v", err)
		return nil
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	relay := &unansweredRelay{
		subject:  subject,
		url:      relayed.String(),
		listener: listener,
	}
	t.Cleanup(func() { _ = listener.Close() })
	go relay.serve(server.Host)
	return relay
}

// arm has the relay drop the next drops sends of its subject and counts the sends from now, so a
// row counts the sends of the call it is about to make and not the ones that set it up.
func (r *unansweredRelay) arm(drops int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pass = 0
	r.drops = drops
	r.sends = 0
}

// passThenDrop lets the next pass sends of the subject through and drops the drops after them,
// counting the sends from now. A row that drives a whole start needs this where arm does not:
// EnsureKeyValue looks its bucket up with the same STREAM.INFO on the same subject as the handle
// open, so a relay armed to drop the first send would drop the lookup instead of the open.
func (r *unansweredRelay) passThenDrop(pass, drops int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pass = pass
	r.drops = drops
	r.sends = 0
}

// holdNext has the relay hold the next send of its subject, relaying every line after it, and
// write the held send to the server once release is closed, counting the sends from now: a request
// that is answered, but only once the row has done what it does while the request waits.
func (r *unansweredRelay) holdNext(release <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pass = 0
	r.drops = 0
	r.sends = 0
	r.release = release
}

// sent is how many sends of its subject the client has made since the relay was armed.
func (r *unansweredRelay) sent() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sends
}

// awaitSent waits until the client has made at least n sends of the relay's subject since the
// relay was armed, what naming the send the row waits for.
func (r *unansweredRelay) awaitSent(t *testing.T, n int, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		sends := r.sent()
		return sends, sends >= n
	})
}

// send records one send of subject and reports whether it is dropped, while drops are left, each
// such send spending one, and the release a held send waits for (holdNext), nil for a send relayed
// now.
func (r *unansweredRelay) send(subject string) (dropped bool, release <-chan struct{}) {
	if subject != r.subject {
		return false, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sends++
	if r.pass > 0 {
		r.pass--
		return false, nil
	}
	if r.drops > 0 {
		r.drops--
		return true, nil
	}
	release, r.release = r.release, nil
	return false, release
}

// write relays line and payload, which may be empty, to server, under writes.
func (r *unansweredRelay) write(server net.Conn, line string, payload []byte) error {
	r.writes.Lock()
	defer r.writes.Unlock()
	if _, err := io.WriteString(server, line); err != nil {
		return err
	}
	_, err := server.Write(payload)
	return err
}

// serve joins each connection the relay accepts to the server until the listener closes.
func (r *unansweredRelay) serve(target string) {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", target)
		if err != nil {
			_ = client.Close()
			continue
		}
		go r.filter(server, client)
		go func() {
			_, _ = io.Copy(client, server)
			_ = client.Close()
			_ = server.Close()
		}()
	}
}

// filter relays what the client sends to the server, a protocol message at a time, leaving out the
// publishes the relay drops. A client sends only CONNECT, SUB, UNSUB, PING, PONG and publishes, so
// every line that is not a publish is passed on as it is, and a publish is passed on with the
// payload its header counts.
func (r *unansweredRelay) filter(server, client net.Conn) {
	defer func() {
		_ = client.Close()
		_ = server.Close()
	}()
	reader := bufio.NewReader(client)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		// `PUB <subject> [reply] <bytes>` and `HPUB <subject> [reply] <header bytes> <bytes>` are
		// each followed by that many bytes and a CRLF. A line with fewer than three fields is
		// neither, whatever its first word says.
		if len(fields) < 3 || (!strings.EqualFold(fields[0], "PUB") && !strings.EqualFold(fields[0], "HPUB")) {
			if err := r.write(server, line, nil); err != nil {
				return
			}
			continue
		}
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil {
			return
		}
		payload := make([]byte, size+2)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return
		}
		dropped, release := r.send(fields[1])
		if dropped {
			continue
		}
		if release != nil {
			go func() {
				<-release
				_ = r.write(server, line, payload)
			}()
			continue
		}
		if err := r.write(server, line, payload); err != nil {
			return
		}
	}
}

// relayedJetStream is a connection through relay and the JetStream context a start is given on
// it, so a request the relay drops runs the caller's wait out exactly as it does in a program, on
// fake, a clock that moves only where the row moves it. The connection is a client's whose own
// timers run on fake (WithClock): a start's read limits and hang guard, and the RequestTimeout of a
// handle's open. The start's create, raise and new age wait RequestTimeout, the MaxWait the listener
// and Dispatch open their contexts with, on fake too (resentWriteWait). Every other request of the
// client's context, a start's reads among them, waits to the test's give-up (answered), and a read is
// given up first at its read limit, on fake. So no wait of a start on this connection ends but where
// the row moves fake past it, and a request that is answered is never sent again. A single server
// answers every request the relay passes on, which is what lets a row leave fake where it stands
// until it moves it past the wait of the request the relay drops. options are the client's own,
// such as the seed lookup of a granted user (WithEnvironment).
//
// The connection is a client's, as every production caller of EnsureKeyValue hands it one, so each
// row runs the path that call takes in a program: clientOwning finds the client that owns the
// connection, and the dropped request is sent again only because that client recorded no refusal
// of it. The denied row holds the other half of that path, where the record names a refusal and
// the send is not made again (TestADeniedBucketLookupIsNotSentAgain). A connection no client owns
// returns refusedBy at its early exit, so a row on one would never reach the record at all.
func relayedJetStream(t *testing.T, relay *unansweredRelay, fake *clocktest.Fake, options ...ConnectOption) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	client := relayedClient(t, relay, append([]ConnectOption{WithClock(fake)}, options...)...)
	return client.Conn, client.JS()
}

// relayedClient is a client connected through relay with options, closed when the row ends, whose
// JetStream requests wait to the test's give-up (answered) unless options set a wait of their own.
func relayedClient(t *testing.T, relay *unansweredRelay, options ...ConnectOption) *Client {
	t.Helper()
	client, err := Connect([]string{relay.url}, answered(t, options...)...)
	if err != nil {
		t.Fatalf("connect the client whose connection the start opens the bucket on: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

// fakeWait is the wait of one JetStream request on fake: a context that ends once fake has passed
// RequestTimeout from its present, or when rowEnded does, shown to nats.go as a deadline
// (clock.WithShownTimeout) and handed to the request as its own (nats.Context), with the function
// that releases it. A row that makes a JetStream call itself hands it this.
func fakeWait(rowEnded context.Context, fake *clocktest.Fake) (nats.JSOpt, context.CancelFunc) {
	ctx, cancel := clock.WithShownTimeout(fake, rowEnded, RequestTimeout)
	return nats.Context(ctx), cancel
}

// untilGiveUp is the wait of a nats.go request that no fake reaches, for a row in which no such
// wait may end: it runs to the moment the test's own waits give up (testwait.GiveUpAt), so a request
// that waited it out would end only once no wait of the row is left to see it end, and a request the
// row sees end ends on something else, an answer or a refusal. Under -timeout 0, whose waits have no
// end, it is a day in place of none, as heldKeeperStepGuard's is.
func untilGiveUp(t *testing.T) time.Duration {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return time.Until(end)
	}
	return 24 * time.Hour
}

// moveTo moves fake to at once a timer due then is armed on it (AwaitArmedAt), what naming that
// timer: a row moves its clock past a wait only once the code has armed the wait.
func moveTo(t *testing.T, fake *clocktest.Fake, at time.Time, what string) {
	t.Helper()
	fake.AwaitArmedAt(t, what, at)
	fake.Set(at)
}

// moveToEarliest moves fake to its earliest pending deadline and returns that deadline.
// If none is pending, it fails the test at once with what as the failure message.
// It does not wait for a timer to be armed, as moveTo does: at the comparison commit the earliest
// deadline of these rows is the start's hang guard, and the row fails at once on its verdict.
func moveToEarliest(t *testing.T, fake *clocktest.Fake, what string) time.Time {
	t.Helper()
	pending, moved := fake.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return time.Time{}, false
		}
		return armed[0], true
	})
	if !moved {
		t.Fatal(what)
	}
	return pending[0]
}

// running is a call made on a goroutine of its own (runCall), which the row reads while it moves
// the clock the call waits on: done closes once the call has returned value and err.
type running[T any] struct {
	done  chan struct{}
	value T
	err   error
}

// runCall makes call on a goroutine of its own.
func runCall[T any](call func() (T, error)) *running[T] {
	r := &running[T]{done: make(chan struct{})}
	go func() {
		defer close(r.done)
		r.value, r.err = call()
	}()
	return r
}

// ended reports whether the call has returned, read at once.
func (r *running[T]) ended() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// await waits for the call to return, what naming that end, and returns what it returned.
func (r *running[T]) await(t *testing.T, what string) (T, error) {
	t.Helper()
	testwait.Receive(t, what, r.done)
	return r.value, r.err
}

// untilOrEnded waits through testwait until holds reports true, or until ended does, and reports
// whether holds did: a wait on what the call under test does, which ends when the call does, so a
// call that ended early is judged at once rather than at the test binary's deadline.
func untilOrEnded(t *testing.T, what string, ended func() bool, holds func() bool) bool {
	t.Helper()
	return testwait.Until(t, what+" (or the call to end)", func() (bool, bool) {
		if holds() {
			return true, true
		}
		return false, ended()
	})
}

// moveToUnlessEnded is moveTo for a wait of a call that may end before the row moves fake, as one
// that took a refusal it did not earn does: it moves fake to at once a timer due then is armed on
// it, and moves nothing once ended reports the call over.
func moveToUnlessEnded(t *testing.T, fake *clocktest.Fake, at time.Time, what string, ended func() bool) {
	t.Helper()
	if untilOrEnded(t, what+" armed", ended, func() bool { return slices.ContainsFunc(fake.Armed(), at.Equal) }) {
		fake.Set(at)
	}
}

// retryReadsOnceServing waits for the stream group to serve because it can leave reads
// unanswered during its election. It advances fake once so the start retries any still
// pending reads. Reads sent while the group serves get answers without advancing fake again.
// The move fires every wait pending before the guard, including any resent write's wait.
// If a later change of leader loses a read, the start does not resend it and the row fails at the
// test's give-up.
func retryReadsOnceServing(t *testing.T, fake *clocktest.Fake, guard time.Time, ended func() bool, cluster *testnats.Cluster, stream string, want int) {
	t.Helper()
	ctx := testwait.Context(t)
	if !untilOrEnded(t, stream+" to serve with all copies current", ended, func() bool {
		for _, server := range cluster.Servers {
			if ended() {
				return false
			}
			serving, err := jszStreamServing(ctx, server, stream, want)
			if err != nil {
				t.Fatalf("read %s /jsz for %s: %v", server.MonitorURL(), stream, err)
			}
			if serving {
				return true
			}
		}
		return false
	}) {
		return
	}
	fake.SetWhen(func(_ time.Time, pending []time.Time) (time.Time, bool) {
		if !ended() {
			for _, at := range slices.Backward(pending) {
				if at.Before(guard) {
					return at, true
				}
			}
		}
		return time.Time{}, false
	})
}

func jszStreamServing(ctx context.Context, server *testnats.Server, stream string, want int) (bool, error) {
	// stream-leader-only selects the stream leader. leader-only selects the metadata leader.
	endpoint := server.MonitorURL() + "/jsz?acc=$G&accounts=true&streams=true&config=true&stream-leader-only=true"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false, fmt.Errorf("GET returned %s", response.Status)
	}
	var jsz struct {
		Accounts []struct {
			Streams []nats.StreamInfo `json:"stream_detail"`
		} `json:"account_details"`
	}
	if err := json.NewDecoder(response.Body).Decode(&jsz); err != nil {
		return false, fmt.Errorf("decode response: %w", err)
	}
	for _, account := range jsz.Accounts {
		for i := range account.Streams {
			info := &account.Streams[i]
			if info.Config.Name == stream {
				return copiesBehind(info, want) == "", nil
			}
		}
	}
	return false, nil
}

// lookupsUntilTheGuard moves fake, from start, through a start's lookups of a bucket that the relay
// drops every one of, until the start's hang guard (startHangGuard): each lookup is a read, given up
// at its read limit, firstReadLimit and twice that after each send left unanswered, up to
// RequestTimeout (readLimit.lost), and sent again. It moves fake to each limit once the relay has
// seen the lookup the limit bounds and the limit is armed, until the lookup whose limit would end at
// or past the guard, and then moves fake to the guard, the start still waiting just before it
// (endsOnlyAt). opened is the start, and it moves nothing more once the start has ended.
func lookupsUntilTheGuard(t *testing.T, fake *clocktest.Fake, relay *unansweredRelay, start time.Time, opened *running[KeyValue]) {
	t.Helper()
	guard := start.Add(startHangGuard)
	sentAt, limit := start, firstReadLimit
	for sends := 1; ; sends++ {
		end := sentAt.Add(limit)
		sent := untilOrEnded(t, fmt.Sprintf("lookup %d, which the relay drops, with its read limit armed %s after it was sent", sends, limit), opened.ended, func() bool {
			return relay.sent() >= sends && slices.ContainsFunc(fake.Armed(), end.Equal)
		})
		if !sent {
			return
		}
		if !end.Before(guard) {
			break
		}
		fake.Set(end)
		sentAt, limit = end, min(2*limit, RequestTimeout)
	}
	endsOnlyAt(t, fake, guard, "the start's hang guard", opened.done)
}

// startReads is ctx as a start hands it to its reads (ensureKeyValue), short of its hang guard:
// carrying a run of reads whose limits are armed on fake, the clock of the client that owns the
// row's connection (withWaitClock, withReadLimit).
func startReads(ctx context.Context, fake *clocktest.Fake) context.Context {
	return withReadLimit(withWaitClock(ctx, fake))
}

// A start whose lookup of a bucket draws no answer sends it again and goes on, rather than ending
// the program with "open envoy_unanswered_lookup KV bucket: KV_envoy_unanswered_lookup
// STREAM.INFO: context deadline exceeded", which is what it does today. The first lookup never
// reaches the server, so the bucket the start is given is the one the second lookup answered, and
// the handle on it reads and writes keys. The lost lookup is a read, given up at its read limit,
// firstReadLimit, on the client's clock: the row moves that clock there once the relay has seen the
// lookup, and nowhere else, so no read the server answers is given up and the count is the
// requests' own.
func TestAnUnansweredBucketLookupIsSentAgainAndTheStartGoesOn(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_unanswered_lookup"
	start := time.Now()
	fake := clocktest.New(start)
	relay := startUnansweredRelayOn(t, testnats.URL(t), openSubject(bucket))
	conn, js := relayedJetStream(t, relay, fake)
	// The bucket is there before the call, so the call under test takes the lookup path and not
	// the create path.
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the bucket the start looks up: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	relay.arm(1)
	// Replicas is left at one copy, so no raise is attempted and every send the relay counts from
	// here is a read of the bucket's stream this call made.
	opened := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	})
	relay.awaitSent(t, 1, "the start's first lookup, which the relay drops")
	moveTo(t, fake, start.Add(firstReadLimit), "the lost lookup's read limit")
	handle, err := opened.await(t, "the start to go on once the lost lookup's read limit passed")
	if err != nil {
		t.Fatalf("a start whose first bucket lookup drew no answer = %v, want it to go on", err)
	}

	if _, err := handle.Put("key", []byte("value")); err != nil {
		t.Fatalf("write a key through the handle the start was given: %v", err)
	}
	entry, err := handle.Get("key")
	if err != nil {
		t.Fatalf("read the key back through the handle the start was given: %v", err)
	}
	if got := string(entry.Value()); got != "value" {
		t.Fatalf("the key read back = %q, want %q", got, "value")
	}
	// Four reads ride this subject: the lookup whose send was lost, the lookup that answered, the
	// read of the found bucket's stream for its leader (a start at one copy can find a stream
	// another program has just raised), and the STREAM.INFO wrapKeyValue sends through its open
	// to build the bucket's jetstream handle, each the same request on the same subject.
	if sends := relay.sent(); sends != 4 {
		t.Fatalf("lookups sent = %d, want 4: the lost lookup, the one that answered, the stream read, and the handle open", sends)
	}
}

// A start whose lookup the server never answers ends at the start's hang guard, with an error that
// names the lookup, the sends that drew no answer and the guard, rather than hanging the program's
// start for as long as the server stays silent. The guard is the start's own (startHangGuard), on
// the client's clock, and so is each lookup's read limit: each lookup is a read, waited for up to
// its read limit (firstReadLimit, then twice that after each send left unanswered, up to
// RequestTimeout) and sent again. The row moves the clock to each read limit once the relay has
// seen the lookup it bounds, and the guard passes during the send whose limit would end after it,
// and cuts it (Bounded).
func TestABucketLookupTheServerNeverAnswersEndsAtTheHangGuard(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_unanswered_never"
	start := time.Now()
	fake := clocktest.New(start)
	relay := startUnansweredRelayOn(t, testnats.URL(t), openSubject(bucket))
	conn, js := relayedJetStream(t, relay, fake)
	relay.arm(1 << 30)

	opened := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(context.Background(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	})
	lookupsUntilTheGuard(t, fake, relay, start, opened)
	_, err := opened.await(t, "the start to end at its hang guard")
	if !errors.Is(err, errHangGuard) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a start whose lookup the server never answers = %v, want the start's hang guard, with context.DeadlineExceeded", err)
	}
	for _, want := range []string{"KV_" + bucket + " STREAM.INFO", "sends drew no answer when the wait ended", "no answer within ", "hang guard passed after " + startHangGuard.String()} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("a start whose lookup the server never answers = %v, want it to name %q", err, want)
		}
	}
	if sends := relay.sent(); sends < 2 {
		t.Fatalf("lookups sent = %d, want the lookup sent again after its read limit", sends)
	}
}

// A start whose create of a bucket draws no answer sends it again and goes on, rather than ending
// the program with "open envoy_unanswered_create KV bucket: KV_envoy_unanswered_create create:
// context deadline exceeded", which is what it does today. The first create never reaches the
// server, so the bucket is the second create's, and the handle on it is usable. The lost create
// waits its own RequestTimeout on the row's clock (resentWriteWait), which the row moves there
// once the relay has seen the create.
func TestAnUnansweredBucketCreateIsSentAgainAndTheStartGoesOn(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_unanswered_create"
	start := time.Now()
	fake := clocktest.New(start)
	relay := startUnansweredRelayOn(t, testnats.URL(t), createSubject(bucket))
	conn, js := relayedJetStream(t, relay, fake)
	// The bucket is not there, so the call under test takes the create path. It is deleted however
	// the row ends, since a create whose send was lost leaves nothing behind but one that answered
	// does.
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	relay.arm(1)
	opened := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	})
	relay.awaitSent(t, 1, "the start's first create, which the relay drops")
	moveTo(t, fake, start.Add(RequestTimeout), "the lost create's wait")
	handle, err := opened.await(t, "the start to go on once the lost create's wait passed")
	if err != nil {
		t.Fatalf("a start whose first bucket create drew no answer = %v, want it to go on", err)
	}

	if _, err := js.KeyValue(bucket); err != nil {
		t.Fatalf("the bucket the start created is not on the server: %v", err)
	}
	if _, err := handle.ReadStreamState(context.Background()); err != nil {
		t.Fatalf("read the bucket's stream through the handle the start was given: %v", err)
	}
	// Two creates ride this subject: the one whose send was lost and the one that made the bucket.
	// The handle open rides the lookup's subject, which this relay passes on.
	if sends := relay.sent(); sends != 2 {
		t.Fatalf("creates sent = %d, want 2: the lost one and the one that made the bucket", sends)
	}
}

// A start whose raise of a bucket draws no answer sends the raise again and goes on, rather than
// failing at the raise's own ten second wait with "raise KV_envoy_unanswered_raise:
// ENVOY_NATS_REPLICAS=3: context deadline exceeded", which is what it did. nats-server drops an
// update with no answer when its metadata proposal fails (updateStream); here the first raise
// never reaches the server, so the stream, read again, still has one copy, and the raise is sent
// again from that read and lands. The start's clock is the row's: the lost raise waits its own
// RequestTimeout there (resentWriteWait), which the row moves once the relay has seen the raise;
// every other request of the client waits until the test's own waits give up (answered), since
// the row needs each answered. The read after the lost raise and the raise sent again go to a
// stream of one copy, which has no election to wait for, so the row waits until that raise is
// answered and its wait released: moving the clock past that wait would end the try before its
// answer, and the start would send the raise a third time. Then the row waits for the raised
// stream to serve and advances the clock once, before the guard, to retry any pending reads
// the group may have left unanswered during its election (retryReadsOnceServing).
// The move fires every wait pending before the guard, including any resent write's wait.
// The row requires exactly two raises, so it waits for the second raise's wait to be released
// before this move. If a later change of leader loses a read, the start does not resend it and
// the row fails at the test's give-up.
func TestAnUnansweredRaiseIsSentAgainAndTheStartGoesOn(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_unanswered_raise"
	start := time.Now()
	fake := clocktest.New(start)
	cluster := testnats.StartCluster(t, 3)
	relay := startUnansweredRelayOn(t, cluster.Servers[0].URL(), updateSubject(bucket))
	client := relayedClient(t, relay, WithClock(fake))
	js := client.JS()
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1}); err != nil {
		t.Fatalf("create the one-copy bucket the start raises: %v", err)
	}

	relay.arm(1)
	raised := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 3})
	})
	relay.awaitSent(t, 1, "the start's first raise, which the relay drops")
	moveTo(t, fake, start.Add(RequestTimeout), "the lost raise's wait")
	replyBy := start.Add(2 * RequestTimeout)
	untilOrEnded(t, "the second raise to be sent and its wait released", raised.ended, func() bool {
		return relay.sent() >= 2 && !slices.ContainsFunc(fake.Armed(), replyBy.Equal)
	})
	retryReadsOnceServing(t, fake, start.Add(startHangGuard), raised.ended, cluster, "KV_"+bucket, 3)
	if _, err := raised.await(t, "the start to go on once the lost raise's wait passed"); err != nil {
		t.Fatalf("a start whose first raise drew no answer = %v, want it to go on", err)
	}

	info, err := js.StreamInfo("KV_" + bucket)
	if err != nil {
		t.Fatalf("read the raised stream: %v", err)
	}
	if info.Config.Replicas != 3 {
		t.Fatalf("the raised stream has %d copies, want 3", info.Config.Replicas)
	}
	// Two raises ride this subject: the one whose send was lost and the one that landed.
	if sends := relay.sent(); sends != 2 {
		t.Fatalf("raises sent = %d, want 2: the lost one and the one that landed", sends)
	}
}

// A start whose raise the server never answers sends it again until the start's hang guard
// passes, and ends with an error that names the raise and the guard and no setting: a server that
// answered nothing refused none (refusedSettings). It once ended at the first raise's own ten
// second wait with "raise KV_envoy_unanswered_raise_never: ENVOY_NATS_REPLICAS=3: context
// deadline exceeded", which named a setting the server never saw. The guard is the start's own
// (startHangGuard), on the client's clock, and each raise waits its own RequestTimeout on the same
// clock (resentWriteWait), read again after it and sent again: the row moves the clock to the end
// of each raise's wait once the relay has seen that raise, so raises go at 0, 10, 20 and 30 s, and
// the guard passes during the fourth. Every raise is dropped, so a single server serves: no raise
// reaches it.
func TestARaiseTheServerNeverAnswersEndsAtTheHangGuardNamingNoSetting(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_unanswered_raise_never"
	start := time.Now()
	fake := clocktest.New(start)
	relay := startUnansweredRelayOn(t, testnats.URL(t), updateSubject(bucket))
	conn, js := relayedJetStream(t, relay, fake)
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the one-copy bucket the start raises: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	relay.arm(1 << 30)
	raised := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(context.Background(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Replicas: 3})
	})
	guard := start.Add(startHangGuard)
	for sends := 1; ; sends++ {
		relay.awaitSent(t, sends, fmt.Sprintf("raise %d, which the relay drops", sends))
		end := start.Add(time.Duration(sends) * RequestTimeout)
		fake.AwaitArmedAt(t, fmt.Sprintf("the wait of raise %d", sends), end)
		if !end.Before(guard) {
			break
		}
		fake.Set(end)
	}
	endsOnlyAt(t, fake, guard, "the start's hang guard", raised.done)
	_, err := raised.await(t, "the start to end at its hang guard")
	if !errors.Is(err, errHangGuard) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a start whose raise the server never answers = %v, want the start's hang guard, with context.DeadlineExceeded", err)
	}
	if want := "raise KV_" + bucket + ": the update drew no answer when the wait ended"; !strings.Contains(err.Error(), want) {
		t.Fatalf("a start whose raise the server never answers = %v, want it to name %q", err, want)
	}
	if strings.Contains(err.Error(), ReplicasEnvVar) {
		t.Fatalf("a start whose raise the server never answers = %v, want no setting named: the server refused nothing", err)
	}
	// One raise per RequestTimeout that ends before the guard, and the one the guard passes during.
	if sends, want := relay.sent(), int(startHangGuard/RequestTimeout)+1; sends != want {
		t.Fatalf("raises sent = %d, want %d: the raise sent again after each of its own waits, and the guard passing during the last", sends, want)
	}
}

// A setting of a bucket's age whose update draws no answer sends the update again and lands,
// rather than failing the session registry's start at the update's own ten second wait with "set
// KV_envoy_unanswered_age max age: context deadline exceeded", which is what it did. The lost update
// waits its own RequestTimeout on the row's clock (resentWriteWait), which the row moves there
// once the relay has seen the update.
func TestAnUnansweredMaxAgeUpdateIsSentAgain(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_unanswered_age"
	start := time.Now()
	fake := clocktest.New(start)
	relay := startUnansweredRelayOn(t, testnats.URL(t), updateSubject(bucket))
	conn, js := relayedJetStream(t, relay, fake)
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the bucket whose age is set: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	relay.arm(1)
	set := runCall(func() (time.Duration, error) { return SetKeyValueMaxAge(t.Context(), conn, js, bucket, time.Hour) })
	relay.awaitSent(t, 1, "the first update of the age, which the relay drops")
	moveTo(t, fake, start.Add(RequestTimeout), "the lost update's wait")
	age, err := set.await(t, "the setting of the age to land once the lost update's wait passed")
	if err != nil || age != time.Hour {
		t.Fatalf("a setting of the age whose first update drew no answer = %s, %v, want 1h and nil", age, err)
	}
	info, err := js.StreamInfo("KV_" + bucket)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	if info.Config.MaxAge != time.Hour {
		t.Fatalf("the bucket's age = %s, want 1h", info.Config.MaxAge)
	}
	if sends := relay.sent(); sends != 2 {
		t.Fatalf("updates sent = %d, want 2: the lost one and the one that landed", sends)
	}
}

// A start whose account info draws no answer sends the create step again and goes on, rather than
// ending the program with "open envoy_unanswered_info KV bucket: KV_envoy_unanswered_info create:
// context deadline exceeded" with no bucket made. That request is the first of the create step,
// which createBucketStream sends through the start's JetStream context before the STREAM.CREATE,
// as nats.go's js.CreateKeyValue does (nats.go@v1.55.0 kv.go:432), and a member that is not the
// metadata leader leaves it unanswered behind the same gate it leaves the create behind
// (sentAgain). The first account info never reaches the server, so the bucket is the second
// send's, and the handle on it is usable. The lost account info waits its own RequestTimeout on the
// row's clock (resentWriteWait), which the row moves there once the relay has seen it.
func TestAnUnansweredAccountInfoIsSentAgainAndTheStartGoesOn(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_unanswered_info"
	start := time.Now()
	fake := clocktest.New(start)
	relay := startUnansweredRelayOn(t, testnats.URL(t), accountInfoSubject())
	conn, js := relayedJetStream(t, relay, fake)
	// The bucket is not there, so the call under test takes the create path, the only path that
	// asks for the account's info. It is deleted however the row ends, since a create whose
	// account info was lost leaves nothing behind but one that answered does.
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	relay.arm(1)
	opened := runCall(func() (KeyValue, error) {
		return EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	})
	relay.awaitSent(t, 1, "the start's first account info, which the relay drops")
	moveTo(t, fake, start.Add(RequestTimeout), "the lost account info's wait")
	handle, err := opened.await(t, "the start to go on once the lost account info's wait passed")
	if err != nil {
		t.Fatalf("a start whose first account info drew no answer = %v, want it to go on", err)
	}

	if _, err := js.KeyValue(bucket); err != nil {
		t.Fatalf("the bucket the start created is not on the server: %v", err)
	}
	if _, err := handle.ReadStreamState(context.Background()); err != nil {
		t.Fatalf("read the bucket's stream through the handle the start was given: %v", err)
	}
	// Two account infos ride this subject: the one whose send was lost and the one of the send
	// that made the bucket. One rides each send of the create step and nothing else does: the
	// lookup is a STREAM.INFO, the handle open is another, and the STREAM.CREATE of the first
	// send was never reached, since createBucketStream returns the moment the account info draws
	// no answer. Each of those rides a subject of its own, which this relay passes on.
	if sends := relay.sent(); sends != 2 {
		t.Fatalf("account infos sent = %d, want 2: the lost one and the one of the send that made the bucket", sends)
	}
}

// unansweredKeyValue creates the bucket on a connection through relay, a client's whose clock is
// fake (relayedJetStream), and returns that connection with the legacy handle a start holds when it
// comes to open the jetstream handle of it. The connection is a client's, so a row that drives the
// whole of EnsureKeyValue on it reads the refusal record that call reads (refusedBy, clientOwning)
// rather than the early exit a connection no client owns takes.
func unansweredKeyValue(t *testing.T, relay *unansweredRelay, fake *clocktest.Fake) (*nats.Conn, nats.JetStreamContext, nats.KeyValue) {
	t.Helper()
	conn, js := relayedJetStream(t, relay, fake)
	kv, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: unansweredBucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(unansweredBucket) })
	return conn, js, kv
}

// A start whose open of a bucket's jetstream handle draws no answer sends it again and goes on,
// rather than ending the program with "open the jetstream handle of KV bucket <name>: context
// deadline exceeded". The first open never reaches the server, so the handle the start is given
// is the second one's, and it reads the bucket's stream. This is the start that created the
// bucket. The open is a read of the start's run of reads (startReads), given up at its read limit,
// firstReadLimit, on the client's clock, which the row moves there once the relay has seen the open.
func TestAnUnansweredHandleOpenIsSentAgainAndTheStartGoesOn(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	relay := startUnansweredRelayOn(t, testnats.URL(t), openSubject(unansweredBucket))
	conn, _, kv := unansweredKeyValue(t, relay, fake)

	relay.arm(1)
	opened := runCall(func() (KeyValue, error) {
		return wrapKeyValue(startReads(context.Background(), fake), conn, kv, true, startSendsAgain)
	})
	relay.awaitSent(t, 1, "the first handle open, which the relay drops")
	moveTo(t, fake, start.Add(firstReadLimit), "the lost open's read limit")
	handle, err := opened.await(t, "the open to go on once the lost open's read limit passed")
	if err != nil {
		t.Fatalf("a start whose first handle open drew no answer = %v, want it to go on", err)
	}

	if sends := relay.sent(); sends != 2 {
		t.Fatalf("handle opens sent = %d, want 2: the lost one and the one that answered", sends)
	}
	if handle.Bucket() != unansweredBucket {
		t.Fatalf("the handle is on bucket %q, want %q", handle.Bucket(), unansweredBucket)
	}
	if _, err := handle.ReadStreamState(context.Background()); err != nil {
		t.Fatalf("read the bucket's stream through the handle the start was given: %v", err)
	}
}

// A start that found its bucket rather than creating it sends the open again too. This is the
// ordinary start, a restart of a deployment whose buckets are already there, and it was the one
// the resend missed while the create and not the caller chose it: EnsureKeyValue leaves created
// false on that path, so one lost answer still ended the program.
func TestAnUnansweredHandleOpenOfAFoundBucketIsSentAgainAndTheStartGoesOn(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	relay := startUnansweredRelayOn(t, testnats.URL(t), openSubject(unansweredBucket))
	conn, _, kv := unansweredKeyValue(t, relay, fake)

	relay.arm(1)
	opened := runCall(func() (KeyValue, error) {
		return wrapKeyValue(startReads(context.Background(), fake), conn, kv, false, startSendsAgain)
	})
	relay.awaitSent(t, 1, "the first handle open, which the relay drops")
	moveTo(t, fake, start.Add(firstReadLimit), "the lost open's read limit")
	handle, err := opened.await(t, "the open to go on once the lost open's read limit passed")
	if err != nil {
		t.Fatalf("a start that found its bucket and lost its first handle open = %v, want it to go on", err)
	}

	if sends := relay.sent(); sends != 2 {
		t.Fatalf("handle opens sent = %d, want 2: the lost one and the one that answered", sends)
	}
	if _, err := handle.ReadStreamState(context.Background()); err != nil {
		t.Fatalf("read the bucket's stream through the handle the start was given: %v", err)
	}
}

// An answer the server gives ends the sending: a start sends the open once and is done, so
// nothing a server answers is ever asked twice.
func TestAnAnsweredHandleOpenIsSentOnce(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	relay := startUnansweredRelayOn(t, testnats.URL(t), openSubject(unansweredBucket))
	conn, _, kv := unansweredKeyValue(t, relay, fake)

	relay.arm(0)
	if _, err := wrapKeyValue(startReads(context.Background(), fake), conn, kv, true, startSendsAgain); err != nil {
		t.Fatalf("a start whose handle open the server answered = %v, want it to go on", err)
	}

	if sends := relay.sent(); sends != 1 {
		t.Fatalf("handle opens sent = %d, want 1: an answer is the server's and is not sent again", sends)
	}
}

// A caller that is no start sends the open once, whatever the server does with it.
// roles.Buckets.bucket reaches WrapKeyValue through OpenKeyValue for a read whose caller waits two
// seconds for it, so an open that kept sending would leave that read and every one after it
// unanswered instead of saving a start. The open's bound is RequestTimeout on the clock of the
// client that owns the connection: the open the relay drops ends once the row moves that clock
// there, and not before.
func TestAnUnansweredHandleOpenOffAStartIsSentOnce(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	relay := startUnansweredRelayOn(t, testnats.URL(t), openSubject(unansweredBucket))
	conn, _, kv := unansweredKeyValue(t, relay, fake)

	relay.arm(1)
	opened := runCall(func() (KeyValue, error) { return WrapKeyValue(conn, kv) })
	relay.awaitSent(t, 1, "the handle open, which the relay drops")
	endsOnlyAt(t, fake, start.Add(RequestTimeout), "the open's RequestTimeout", opened.done)
	_, err := opened.await(t, "the open to end at its RequestTimeout")

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an open the server left unanswered off a start = %v, want %v", err, context.DeadlineExceeded)
	}
	if sends := relay.sent(); sends != 1 {
		t.Fatalf("handle opens sent = %d, want 1: this path is a request's, not a start's", sends)
	}
}

// A start that opens its bucket the way every start of this deployment does, through
// EnsureKeyValue, sends the handle open again when the server leaves it unanswered.
//
// The rows above hold wrapKeyValue with the choice already handed to it, and the choice is the
// half that was wrong: while created made it, a start that found its bucket sent the open once
// and one lost answer ended the program with "open the jetstream handle of KV bucket <name>:
// context deadline exceeded". Nothing held EnsureKeyValue's own choice - with it handing oneSend
// the whole of internal/bus passes and go vet is clean - so this row drives the entry point a
// start calls and reads the sends off the wire.
//
// How many requests a clean start sends on this subject is read rather than counted here: the
// lookup EnsureKeyValue makes is the same STREAM.INFO on the same subject as the open that
// follows it, so the drop is placed behind what a clean start sends, and a step added to the
// found-bucket path moves it along rather than landing it on another request. The clock of the
// client that owns the connection moves only at the lost open's read limit, firstReadLimit, so no
// read the server answers is given up and both counts are the requests' own.
func TestAStartThatOpensAFoundBucketThroughEnsureKeyValueSendsTheOpenAgain(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	relay := startUnansweredRelayOn(t, testnats.URL(t), openSubject(unansweredBucket))
	conn, js, _ := unansweredKeyValue(t, relay, fake)
	config := &nats.KeyValueConfig{Bucket: unansweredBucket, Storage: nats.MemoryStorage}

	relay.arm(0)
	if _, err := EnsureKeyValue(t.Context(), conn, js, config); err != nil {
		t.Fatalf("a start whose every request the server answered = %v, want it to go on", err)
	}
	answered := relay.sent()
	if answered < 1 {
		t.Fatalf("a clean start sent %d requests on the bucket's stream, want at least the handle open itself", answered)
	}

	relay.passThenDrop(answered-1, 1)
	opened := runCall(func() (KeyValue, error) { return EnsureKeyValue(t.Context(), conn, js, config) })
	relay.awaitSent(t, answered, "the start's handle open, which the relay drops")
	moveTo(t, fake, start.Add(firstReadLimit), "the lost open's read limit")
	if _, err := opened.await(t, "the start to go on once the lost open's read limit passed"); err != nil {
		t.Fatalf("a start that found its bucket and lost its handle open = %v, want it to go on", err)
	}
	if sends := relay.sent(); sends != answered+1 {
		t.Fatalf("the start sent %d requests on the bucket's stream, want %d: a clean start's %d with the lost open sent again",
			sends, answered+1, answered)
	}
}
