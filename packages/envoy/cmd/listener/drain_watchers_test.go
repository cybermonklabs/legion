package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// listenerKVWatchers names every KV watcher the listener of these rows runs, as kvwatch names it in
// its lines: the interest registry's two, the session registry's and the known-session store's.
var listenerKVWatchers = []string{"interest registry", "role claims", "session registry", "known session store"}

// The listener's shutdown ends its KV watchers itself, before the connection drains: main adds the
// drain hooks that do it (endListenerKVWatchers, and the known-session store's EndWatch). Left to
// the connection's drain, a watcher's consumer delete races the drain and is refused, logged as an
// ERROR, or cut off by the close and logged nowhere, so a missing hook shows only some of the time.
// What shows it every time is the record kvwatch.Watcher.End writes of each watcher, which the
// listener reaches only from those hooks: `<name> watcher ended` once every stop it made has
// returned, or, on a connection lost before or during the end, `<name> watcher's consumer was left
// to the server`. Every row requires one of the two of every watcher, and no ERROR. The second is
// taken only where internal/bus, independently of the ends, recorded the main client's connection
// still lost at the drain: a disconnect carrying the error that ended it came after its last
// reconnect (mainConnection). A NATS that falls silent for a few seconds near the SIGTERM
// loses that connection in any row. Still lost at the drain, the ends can delete nothing, so such a
// run reads only that each said so. Made again before the drain, the connection makes every
// watcher again with it (the reconnect hook's rewatch): each end then must say `watcher ended`, and
// the buckets must carry none of the listener's consumers, as in any row, but the lost row's WARN,
// whose consumer the rewatch replaced, is not required.
//
// The rows differ in what End finds:
//   - With every consumer present it deletes them, and the buckets carry none afterwards.
//   - Consumers already gone: the interest and session watchers' consumers are deleted, as the
//     server loses an ordered consumer in a NATS restart, and held lost (testnats.HoldConsumerLost)
//     until the listener has exited, so however long the shutdown takes to reach the hooks, End
//     finds each gone and says so at WARN. Left alone, nats.go puts a new consumer in a lost one's
//     place once a heartbeat check passes in silence (5 s heartbeats, checked every 10 s, so
//     nominally 5 to 20 s on); the shutdown on a loaded machine took 18 s to reach the hooks, and a
//     row that did not hold the loss failed there for want of the WARN. The hold's heartbeats are
//     the test's own timers, so a stall of a process past a whole check can still let nats.go
//     replace a consumer; the hold's record of the server's creates (ConsumerHold.Replaced) says
//     whether it did, and the row requires the WARN only where it did not.
//   - Consumers replaced: the same consumers are deleted and the row waits for each one's
//     replacement before the SIGTERM (awaitReplacedConsumer says which replacements count), so End
//     meets them and warns of nothing. End deletes each, or,
//     if a replacement's create is still in flight in the listener (the server has made it, the
//     listener has not yet read the answer), deletes nothing, since nats.go has not yet named it to
//     the subscription. nats.go deletes that one once the answer comes and it finds the
//     subscription closed (nats.go v1.55.0 js.go, resetOrderedConsumer), but in a goroutine nothing
//     waits for, so a connection closed first leaves it for the server to remove once its interest
//     is gone. So that row requires no empty bucket, only that End met no consumer gone. Its time
//     is nats.go's: the replacement comes only from the activity check, which runs every hbcThresh
//     (2) × the ordered consumer's 5 s idle heartbeat (orderedHeartbeatsInterval, js.go:222-226,
//     2505-2550) and resets a consumer only once a whole check heard nothing, so 5 to 20 s after
//     the delete, 10 s in CI. Nothing shortens it: jetstream's KV Watch builds its subscribe
//     options itself and takes no heartbeat (nats.go v1.55.0 jetstream/kv.go:1335-1348), and the
//     reset a delivery out of sequence starts at once (js.go, checkOrderedDelivery) cannot be sent
//     by a client, since nats-server refuses a client's publish whose reply is a JetStream ack
//     subject ($JS.ACK., nats-server v2.15.1 server/client.go:4467-4471, isReservedReply), the one
//     reply nats.go reads a delivery's sequences from. So the row waits for the replacements
//     through testwait, beside the other rows.
//   - Connection reconnecting at the drain: the server stops answering until the listener's
//     connection reads as lost, which the main client's pings find 2 to 3 s into the freeze
//     (bus.WithSilentCutDetection), and is then stopped, so the drain runs its hooks on a context
//     already ended, and each end says its consumer was left to the server. The server is stopped
//     rather than left frozen because a frozen one accepts the reconnect's dial and never answers
//     it, and nats.go holds the connection through that handshake for the bus's 5 s connect
//     timeout, which the drain would wait out; the session-consumer and role lane connections,
//     which still read connected on a frozen server, would wait out their drains' bounds (2 s and
//     3 s) too. A stopped server refuses each dial at once and drops those connections, and the
//     SIGTERM waits until the listener has read each of them as lost: a drain the bus starts on a
//     connection it still reads as connected, whose end nats.go has not yet read, fails inside
//     nats.go's drain, which reports that failure as an async error (nats.go v1.55.0 nats.go,
//     drainConnection), an ERROR line, where the bus closes a connection it reads as reconnecting
//     at once. The row proves: the main connection, lost to the silence before the server
//     stopped, is still reconnecting when the shutdown drains it (its drain's error says so, and
//     mainConnection reads it lost at the drain), and every watcher's end ran from the drain's
//     hooks before the connection closed.
//
// A bucket "carries none" counts only consumers nats.go did not make itself in a lost one's place
// (consumersLeft): such a replacement, in flight when its watcher's end ran, may be left to the
// server to remove.
func TestTheListenerShutdownEndsItsKVWatchersBeforeTheDrain(t *testing.T) {
	t.Parallel()
	// instance is the listener's instance, which names its main client (mainConnection).
	const instance = "drain-watchers-pod"
	binary := cmdtest.Build(t, "envoy-listener")
	for _, test := range []struct {
		name string
		// lost deletes the interest and session watchers' consumers and holds them lost.
		lost bool
		// replaced deletes the interest and session watchers' consumers, then waits, still before
		// the SIGTERM, until a consumer stands in each one's place: nats.go's own, or the rewatch's
		// after a reconnect (awaitReplacedConsumer).
		replaced bool
		// frozen stops the server answering, waits, still before the SIGTERM, until the
		// listener's connection has gone stale, then stops the server and waits until the
		// listener has read its other connections lost too, so the drain finds every connection
		// reconnecting.
		frozen bool
	}{
		{name: "consumers present"},
		{name: "consumers already gone", lost: true},
		{name: "consumers replaced", replaced: true},
		{name: "connection reconnecting at the drain", frozen: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			srv, uri := testnats.Start(t)
			testnats.Connect(t, uri).Close()
			listener := startListenerProcess(t, binary, uri, "drain-watchers", "ENVOY_INSTANCE_ID="+instance)
			listener.waitHealthy(t)

			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			js, err := jetstream.New(admin, testnats.RequestTimeout(t))
			if err != nil {
				t.Fatalf("admin JetStream: %v", err)
			}
			buckets := []string{bus.InterestBucket, bus.SessionBucket}
			// The cache watcher of each bucket, named as its end names it.
			cacheWatcher := map[string]string{bus.InterestBucket: "interest registry", bus.SessionBucket: "session registry"}
			// holds is each held consumer's hold, by the watcher whose consumer it is.
			holds := map[string]*testnats.ConsumerHold{}
			// deleted is each bucket's watcher consumer the replaced row deleted, by bucket.
			deleted := map[string]string{}
			for _, bucket := range buckets {
				stream := "KV_" + bucket
				switch {
				case test.lost:
					holds[cacheWatcher[bucket]] = testnats.HoldConsumerLost(t, admin, stream, cacheWatcherConsumer(t, js, stream))
				case test.replaced:
					watcher := cacheWatcherConsumer(t, js, stream)
					deleted[bucket] = watcher
					if err := js.DeleteConsumer(t.Context(), stream, watcher); err != nil {
						t.Fatalf("delete %s's watcher consumer %s: %v", bucket, watcher, err)
					}
				}
			}
			// Each bucket's replacement is waited for once both are lost, so the waits overlap.
			if test.replaced {
				for _, bucket := range buckets {
					awaitReplacedConsumer(t, js, listener, instance, "KV_"+bucket, deleted[bucket])
				}
			}
			if test.frozen {
				thaw := srv.Freeze(t)
				t.Cleanup(thaw)
				// The client pings every second and calls the connection stale at the second
				// ping unanswered (bus/connect.go), and then reconnects, which a frozen server
				// never completes.
				testwait.Until(t, "the listener's main connection to read as lost under the frozen server", func() (string, bool) {
					output := listener.Output.String()
					lostAtDrain, _ := mainConnection(output, instance)
					return output, lostAtDrain
				})
				srv.Stop(t)
				thaw()
				testwait.Until(t, "the listener's session-consumer and role lane connections to read as lost once the server stopped", func() (string, bool) {
					output := listener.Output.String()
					for _, client := range []string{"envoy-session-consumers", "envoy-role-lane"} {
						if lost, _ := clientConnection(output, client); !lost {
							return output, false
						}
					}
					return output, true
				})
			}

			listener.Terminate(t)
			listener.WaitExit(t, "SIGTERM")
			output := listener.Output.String()
			if !strings.Contains(output, "envoy-listener shutdown complete") {
				t.Fatalf("the listener did not finish its ordered shutdown:\n%s", output)
			}
			for _, line := range strings.Split(output, "\n") {
				if errorLine.MatchString(line) {
					t.Fatalf("the shutdown logged an error: %s", line)
				}
			}
			everyRecord := func(map[string]any) bool { return true }
			lostAtDrain, remade := mainConnection(output, instance)
			leftToServer := 0
			for _, watcher := range listenerKVWatchers {
				ended := countRecords(listener, watcher+" watcher ended", everyRecord) > 0
				left := countRecords(listener, watcher+" watcher's consumer was left to the server: the connection was lost before its delete", everyRecord) > 0
				switch {
				case left && lostAtDrain:
					leftToServer++
				case ended && !left:
				default:
					t.Fatalf("the shutdown did not end the %s watcher itself (no line from its end):\n%s", watcher, output)
				}
			}
			if test.frozen {
				// The row reads the drain of a reconnecting connection only if the drain met one.
				reconnecting := countRecords(listener, "nats drain error", func(record map[string]any) bool {
					text, _ := record["error"].(string)
					return strings.HasSuffix(text, natsgo.ErrConnectionReconnecting.Error())
				})
				if reconnecting == 0 || leftToServer != len(listenerKVWatchers) {
					t.Fatalf("the drain did not find the connection reconnecting, or a watcher's end did not say its consumer was left to the server:\n%s", output)
				}
				return
			}
			if lostAtDrain {
				t.Logf("the listener's main connection was still lost at the drain, so the row reads only that each watcher's end said its consumer was left to the server")
				return
			}
			gone := func(watcher string) bool {
				return countRecords(listener, watcher+" watcher's consumer was already gone at its end", everyRecord) > 0
			}
			if test.replaced {
				// The row reads End against the replacements awaitReplacedConsumer waited for only if
				// End met them, and so found no consumer gone.
				if slices.ContainsFunc(listenerKVWatchers, gone) {
					t.Fatalf("a watcher's consumer was still gone at its end, so no replacement stood in its place:\n%s", output)
				}
				return
			}
			if test.lost && remade {
				t.Logf("the listener's main connection was lost and made again before the drain, which made every watcher again: the row does not require its consumers found gone")
			} else if test.lost {
				for _, bucket := range buckets {
					watcher := cacheWatcher[bucket]
					if holds[watcher].Replaced(t) {
						t.Logf("nats.go replaced the %s watcher's held consumer: the row reads that replacement's end", watcher)
						continue
					}
					if !gone(watcher) {
						t.Fatalf("the %s watcher's end did not find its consumer gone:\n%s", watcher, output)
					}
				}
			}
			for _, bucket := range buckets {
				if left := consumersLeft(t, js, "KV_"+bucket); len(left) != 0 {
					t.Fatalf("%s carries consumers %v after the shutdown, want none", bucket, left)
				}
			}
		})
	}
}

// busTextLine is one line internal/bus writes through Go's default logger, in the format
// TestListenerLogsFromOtherPackagesKeepTheirHandlers pins: the date and time, the level, then the
// message and its fields.
var busTextLine = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} (?:DEBUG|INFO|WARN|ERROR) (.*)$`)

// busRecords is the fields of every line internal/bus wrote in output whose message is one of msgs,
// in the order the lines were written, each with its message under "msg". A line is read as slog's
// default handler writes it: the message, then a space and key=value for each field, a value slog
// quoted read whole and unquoted (strconv.QuotedPrefix), an unquoted one up to the next space. A
// line whose text after the message is no such sequence is not one of them.
func busRecords(output string, msgs ...string) []map[string]string {
	var records []map[string]string
	for line := range strings.SplitSeq(output, "\n") {
		match := busTextLine.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		for _, msg := range msgs {
			rest, found := strings.CutPrefix(match[1], msg)
			if !found || (rest != "" && !strings.HasPrefix(rest, " ")) {
				continue
			}
			fields := map[string]string{}
			for rest = strings.TrimPrefix(rest, " "); rest != ""; {
				key, after, found := strings.Cut(rest, "=")
				if !found || key == "" || strings.ContainsAny(key, ` "`) {
					fields = nil
					break
				}
				value, next, _ := strings.Cut(after, " ")
				if strings.HasPrefix(after, `"`) {
					literal, err := strconv.QuotedPrefix(after)
					if err != nil {
						fields = nil
						break
					}
					value, _ = strconv.Unquote(literal)
					next = strings.TrimPrefix(after[len(literal):], " ")
				}
				fields[key], rest = value, next
			}
			if fields != nil {
				fields["msg"] = msg
				records = append(records, fields)
			}
			break
		}
	}
	return records
}

// mainConnection reads the connection of the main client of the listener running as instance from
// internal/bus's own records in output, in the order it wrote them. That client is named
// `envoy-listener <instance>` (connectListenerBus), and the bus writes in a line's name field the
// name its connection presents (bus.WithName): that name, followed by a space and the binary's
// build when the binary records one (connectionName). cmdtest builds the listener with none
// (-buildvcs=false, no stamped commit), so the field is `envoy-listener <instance>` alone, which
// slog quotes for its space. It is compared whole, since the listener's other clients write the
// same lines under names of their own: the role lane's `envoy-role-lane`, the session consumers'
// `envoy-session-consumers` and the relay sockets' `envoy-relay-sockets`. lostAtDrain: a
// disconnect carrying the error that ended the connection came after its last reconnect, so the
// connection was still lost when the shutdown drained it. A disconnect with no error is a close,
// which leaves a lost connection lost:
// nats.go's close reports one whenever the connection has a socket (nats.go v1.55.0 nats.go,
// close), and a reconnect to a frozen server has one, since the kernel still accepts the dial, so
// the drain's close of a connection still reconnecting can log one after the loss. remade: it
// reconnected at least once, which makes every KV watcher again (the reconnect hook's rewatch).
func mainConnection(output, instance string) (lostAtDrain, remade bool) {
	return clientConnection(output, "envoy-listener "+instance)
}

// clientConnection reads the connection of the listener's client named name as mainConnection
// reads the main client's: lost, a disconnect carrying the error that ended it came after its last
// reconnect, and remade, it reconnected at least once.
func clientConnection(output, name string) (lost, remade bool) {
	for _, fields := range busRecords(output, "envoy nats disconnected", "envoy nats reconnected") {
		switch {
		case fields["name"] != name:
		case fields["msg"] == "envoy nats reconnected":
			lost, remade = false, true
		case fields["error"] != "":
			lost = true
		}
	}
	return lost, remade
}

// mainConnection reads the main connection's state from the bus's records alone: the error a
// disconnect carries, the order of the lines and the client's name, not a line's text elsewhere.
// The name it reads is the listener's main client's whole name field, `envoy-listener <instance>`
// (mainConnection says why), which slog's text handler quotes for its space; the role lane's line,
// under a name of its own, is not read.
func TestTheShutdownTestReadsTheMainConnectionAtTheDrain(t *testing.T) {
	t.Parallel()
	const (
		instance   = "pod-a"
		mainLost   = `2026/11/18 07:00:01 INFO envoy nats disconnected name="envoy-listener pod-a" error="nats: stale connection"`
		mainClosed = `2026/11/18 07:00:02 INFO envoy nats disconnected name="envoy-listener pod-a"`
		mainBack   = `2026/11/18 07:00:03 INFO envoy nats reconnected name="envoy-listener pod-a" url=nats://127.0.0.1:4222`
		laneLost   = `2026/11/18 07:00:01 INFO envoy nats disconnected name=envoy-role-lane error="nats: stale connection"`
		jsonQuote  = `{"time":"2026-11-18T07:00:01Z","level":"INFO","msg":"envoy nats disconnected name=\"envoy-listener pod-a\" error=x"}`
	)
	for _, row := range []struct {
		name                string
		lines               []string
		lostAtDrain, remade bool
	}{
		{name: "closed by a drain", lines: []string{mainClosed}},
		{name: "only another client's connection lost", lines: []string{laneLost, mainClosed}},
		{name: "a JSON line quoting the text", lines: []string{jsonQuote}},
		{name: "lost, and the drain found it reconnecting", lines: []string{mainLost}, lostAtDrain: true},
		{name: "lost, then closed by the drain while still reconnecting", lines: []string{mainLost, mainClosed}, lostAtDrain: true},
		{name: "lost and made again before the drain", lines: []string{mainLost, mainBack, mainClosed}, remade: true},
		{name: "made again, then lost again at the drain", lines: []string{mainLost, mainBack, mainLost, mainClosed}, lostAtDrain: true, remade: true},
	} {
		lostAtDrain, remade := mainConnection(strings.Join(row.lines, "\n"), instance)
		if lostAtDrain != row.lostAtDrain || remade != row.remade {
			t.Errorf("%s: mainConnection = lost at the drain %t, remade %t; want %t, %t", row.name, lostAtDrain, remade, row.lostAtDrain, row.remade)
		}
	}
}

// streamConsumerInfos is every consumer the stream name carries, as the server reports them, each
// once: bus.ListConsumers reads the consumer list until its pages add up, where nats.go's lister
// (jetstream.Stream.ListConsumers) answers a consumer twice when another closes while the server
// reads the page, as the consumer of the interest marker collector's scan does at the scan's end
// (store/interest_markers.go). A listing that fails fails the test, so one that read nothing is
// never taken for an empty stream.
func streamConsumerInfos(t *testing.T, js jetstream.JetStream, name string) []*jetstream.ConsumerInfo {
	t.Helper()
	infos, err := bus.ListConsumers(testwait.Context(t), js.Conn(), name)
	if err != nil {
		t.Fatalf("list %s's consumers: %v", name, err)
	}
	return infos
}

// streamConsumerInfos lists each consumer once though another closes while the list is read. A
// stand-in on a core server with no JetStream answers the stream's info and its consumer list as
// nats-server v2.15.1's single server does (server/jetstream_api.go:5514-5543): the stream holds
// A and B, and A closed between the server's listing and its info, so the page counts it in its
// total and names it in no field (server/consumer.go:3546-3548), at the first two lists; from the
// third on A is gone. nats.go's lister moves its offset on by the records a page answered alone
// (nats.go v1.55.0 jetstream/stream.go:812-837), so it asks again at 1, short of the total of 2,
// and that page answers B again: so cacheWatcherConsumer, listing while the interest marker
// collector's scan deleted its consumer, once found the cache watcher's consumer twice. The
// listing must ask for the page at 0 three times: twice its page names fewer consumers than its
// total and no consumer past its offset, so the read is made again, and the third adds up.
func TestTheShutdownTestListsAConsumerOnceThoughAnotherClosesWhileListed(t *testing.T) {
	t.Parallel()
	const (
		stream      = "KV_stand_in"
		maxRequests = 16
	)
	// The server has no JetStream, so the stand-in's answers are the only ones, and the connections
	// are made with ConnectSeed, which waits for no JetStream, where Connect waits for one.
	_, uri := testnats.StartConfig(t, "", nil, true)
	stand, err := testnats.ConnectSeed(t, uri, "", natsgo.Name(t.Name()+"-stand-in"))
	if err != nil {
		t.Fatalf("connect the stand-in: %v", err)
	}
	t.Cleanup(stand.Close)
	info, err := json.Marshal(struct {
		Type string `json:"type"`
		*jetstream.StreamInfo
	}{"io.nats.jetstream.api.v1.stream_info_response", &jetstream.StreamInfo{Config: jetstream.StreamConfig{Name: stream, Subjects: []string{"$KV.stand_in.>"}}, Created: time.Now().UTC()}})
	if err != nil {
		t.Fatalf("encode the stand-in stream's info: %v", err)
	}
	if _, err := stand.Subscribe("$JS.API.STREAM.INFO."+stream, func(msg *natsgo.Msg) {
		if err := msg.Respond(info); err != nil {
			t.Errorf("answer the stream info: %v", err)
		}
	}); err != nil {
		t.Fatalf("subscribe the stand-in stream info: %v", err)
	}
	var mu sync.Mutex
	var offsets []int
	if _, err := stand.Subscribe("$JS.API.CONSUMER.LIST."+stream, func(msg *natsgo.Msg) {
		var request struct {
			Offset int `json:"offset"`
		}
		if err := json.Unmarshal(msg.Data, &request); err != nil {
			t.Errorf("decode the list request %s: %v", msg.Data, err)
		}
		mu.Lock()
		offsets = append(offsets, request.Offset)
		asked := len(offsets)
		mu.Unlock()
		type page struct {
			Type      string                    `json:"type"`
			Error     *jetstream.APIError       `json:"error,omitempty"`
			Total     int                       `json:"total"`
			Offset    int                       `json:"offset"`
			Limit     int                       `json:"limit"`
			Consumers []*jetstream.ConsumerInfo `json:"consumers"`
		}
		answer := page{Type: "io.nats.jetstream.api.v1.consumer_list_response", Limit: 256, Consumers: []*jetstream.ConsumerInfo{}}
		// The stream's consumers as they stand at this request, and the one of them that closed.
		held, closed := []string{"A", "B"}, "A"
		if asked > 2 {
			held, closed = []string{"B"}, ""
		}
		if asked > maxRequests {
			answer.Error = &jetstream.APIError{Code: 500, Description: fmt.Sprintf("the stand-in list answers %d requests and no more", maxRequests)}
		} else {
			answer.Offset = min(max(request.Offset, 0), len(held))
			answer.Total = len(held)
			for _, name := range held[answer.Offset:] {
				if name != closed {
					answer.Consumers = append(answer.Consumers, &jetstream.ConsumerInfo{Stream: stream, Name: name, Config: jetstream.ConsumerConfig{Name: name}})
				}
			}
		}
		data, err := json.Marshal(answer)
		if err != nil {
			t.Errorf("encode the stand-in list's answer: %v", err)
			return
		}
		if err := msg.Respond(data); err != nil {
			t.Errorf("answer the list request: %v", err)
		}
	}); err != nil {
		t.Fatalf("subscribe the stand-in list: %v", err)
	}
	if err := stand.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the stand-in's subscriptions: %v", err)
	}
	admin, err := testnats.ConnectSeed(t, uri, "", natsgo.Name(t.Name()+"-lister"))
	if err != nil {
		t.Fatalf("connect the lister: %v", err)
	}
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("admin JetStream: %v", err)
	}
	var names []string
	for _, consumer := range streamConsumerInfos(t, js, stream) {
		names = append(names, consumer.Name)
	}
	mu.Lock()
	asked := slices.Clone(offsets)
	mu.Unlock()
	if !slices.Equal(names, []string{"B"}) || !slices.Equal(asked, []int{0, 0, 0}) {
		t.Fatalf("streamConsumerInfos listed %v from the lists asked at offsets %v; want B once, from lists asked at offsets [0 0 0]", names, asked)
	}
}

// replacedByNATS says whether consumer is one nats.go's ordered consumer made in the place of one
// the server lost: such a one starts at the lost one's next sequence
// (DeliverByStartSequencePolicy), where a watcher's own consumer, and a scan's, start at each
// key's last record.
func replacedByNATS(consumer *jetstream.ConsumerInfo) bool {
	return consumer.Config.DeliverPolicy == jetstream.DeliverByStartSequencePolicy
}

// cacheWatcherConsumer is the name of the consumer of the cache's own watcher on stream, read from
// the consumers' configurations rather than by waiting for the others to end: the watcher reads
// values, from each key's last record, where the interest marker collector's scan, which holds a
// consumer of its own on the interest bucket while it runs, reads metadata only
// (store/interest_markers.go, MetaOnly). It fails unless exactly one consumer reads that way.
func cacheWatcherConsumer(t *testing.T, js jetstream.JetStream, stream string) string {
	t.Helper()
	var watchers []string
	for _, consumer := range streamConsumerInfos(t, js, stream) {
		if !consumer.Config.HeadersOnly && consumer.Config.DeliverPolicy == jetstream.DeliverLastPerSubjectPolicy {
			watchers = append(watchers, consumer.Name)
		}
	}
	if len(watchers) != 1 {
		t.Fatalf("%s carries %d consumers that read values from each key's last record (%v), want its cache watcher's one", stream, len(watchers), watchers)
	}
	return watchers[0]
}

// awaitReplacedConsumer waits until a consumer stands on stream in the place of the watcher
// consumer deleted from it: one nats.go made itself (replacedByNATS), or, ONLY once the listener's
// main connection was lost and made again (mainConnection), one the listener's watcher made again,
// reading values from each key's last record as cacheWatcherConsumer's does, under any name but the
// deleted one. The second is the reconnect hook's rewatch. When the server falls silent for a few
// seconds, the connection goes stale at its second unanswered ping (internal/bus/connect.go) and
// reconnects, and the reconnect hook rewatches every cache: each watch is made again with a consumer
// of its own, and the previous watcher is stopped (internal/kvwatch/kvwatch.go, Watcher.watch, "if
// previous != nil"). nats.go's heartbeat check then finds the previous watcher's subscription closed and
// returns (nats.go v1.55.0 js.go:2508, activityCheck), so nats.go replaces nothing; and while the
// connection is not CONNECTED its check resets nothing either, only reporting ErrConsumerNotActive
// (js.go:2520). Such a run cannot judge nats.go's reset. Without a reconnect only nats.go's consumer
// counts, so a broken ordered reset still fails the row. It logs, under -v, which consumer replaced
// the deleted one.
func awaitReplacedConsumer(t *testing.T, js jetstream.JetStream, listener *listenerProcess, instance, stream, deleted string) {
	t.Helper()
	by := testwait.Until(t, "a consumer on "+stream+" in the place of the watcher consumer "+deleted+" deleted from it: one of nats.go's, or the watcher's own under a new name once the listener's main connection was made again", func() (string, bool) {
		_, remade := mainConnection(listener.Output.String(), instance)
		for _, consumer := range streamConsumerInfos(t, js, stream) {
			switch {
			case replacedByNATS(consumer):
				return "nats.go's ordered consumer " + consumer.Name, true
			case remade && consumer.Name != deleted && !consumer.Config.HeadersOnly && consumer.Config.DeliverPolicy == jetstream.DeliverLastPerSubjectPolicy:
				return "the watcher's own consumer " + consumer.Name + ", made again by the rewatch after the main connection was lost and made again, so this run does not judge nats.go's reset", true
			}
		}
		return "none of nats.go's, and none of the watcher's own under a new name; the listener's main connection was made again: " + strconv.FormatBool(remade), false
	})
	t.Logf("%s: the deleted watcher consumer %s was replaced by %s", stream, deleted, by)
}

// consumersLeft names the consumers stream carries other than those nats.go made itself in the
// place of a lost one (replacedByNATS). Such a replacement can be in flight when the shutdown
// ends its watcher, which then deletes nothing, and nats.go's own delete of it once the create
// answers can come after the connection's close, which leaves it to the server; any other consumer
// left is one the shutdown did not end.
func consumersLeft(t *testing.T, js jetstream.JetStream, stream string) []string {
	t.Helper()
	var left []string
	for _, consumer := range streamConsumerInfos(t, js, stream) {
		if !replacedByNATS(consumer) {
			left = append(left, consumer.Name)
		}
	}
	return left
}
