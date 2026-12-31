package buckets

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// answerRelay relays a client's connections to a hub and acts on the client's requests on one
// subject. Each such request is counted, and dropRequest keeps it from the hub. Of a stream's
// snapshot, whatever the subject, it keeps the part that loses names from the client, and lost says
// that it did, and state, when set, changes the stream's state in the hub's answer to its request. Each
// hub answer to a request on the subject is held until hold is closed, when hold is set, before it is
// passed on, or kept from the client for ever when dropAnswer is set; holding, which startAnswerRelay
// makes, is closed when the relay first holds such an answer. Every publish the client sends is counted by its subject
// (sent). The client's side is read a protocol message at a time (CONNECT, SUB, UNSUB, PING, PONG
// and publishes, each publish followed by its bytes and a CRLF), and so is the hub's (INFO, MSG,
// HMSG, PING, PONG, +OK, -ERR, each message followed by its bytes and a CRLF).
type answerRelay struct {
	url         string
	subject     string
	hold        <-chan struct{}
	holding     chan struct{}
	holdingOnce sync.Once
	dropAnswer  bool
	dropRequest bool
	requests    atomic.Int32

	loses snapshotPart
	lost  atomic.Bool
	state func(*natsserver.StreamState)

	mu        sync.Mutex
	replies   map[string]bool
	snapshots map[string]bool
	published map[string]int
}

// snapshotPart is a part of a snapshot that reaches the client with no reply subject, so that the hub
// never learns that it was lost: its last piece, which is shorter than the others, or the empty
// message that ends it.
type snapshotPart string

const (
	lastPiece snapshotPart = "last piece"
	endMarker snapshotPart = "end marker"
)

// sent is how many publishes on subject the client sent.
func (r *answerRelay) sent(subject string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.published[subject]
}

func startAnswerRelay(t *testing.T, target string, r *answerRelay) *answerRelay {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the hub's URL %q: %v", target, err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the answer relay: %v", err)
	}
	r.url, r.replies, r.snapshots, r.published, r.holding = "nats://"+listener.Addr().String(), map[string]bool{}, map[string]bool{}, map[string]int{}, make(chan struct{})
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			hub, err := net.Dial("tcp", server.Host)
			if err != nil {
				_ = client.Close()
				continue
			}
			go r.requestsTo(hub, client)
			go r.answersTo(client, hub)
		}
	}()
	return r
}

// requestsTo passes what the client sends on to the hub, noting each request on subject by its
// reply subject, and keeping it from the hub when dropRequest is set.
func (r *answerRelay) requestsTo(hub, client net.Conn) {
	defer func() { _ = hub.Close(); _ = client.Close() }()
	reader := bufio.NewReader(client)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		publish := len(fields) >= 3 && (strings.EqualFold(fields[0], "PUB") || strings.EqualFold(fields[0], "HPUB"))
		if !publish {
			if _, err := io.WriteString(hub, line); err != nil {
				return
			}
			continue
		}
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil {
			return
		}
		body := make([]byte, size+2)
		if _, err := io.ReadFull(reader, body); err != nil {
			return
		}
		r.mu.Lock()
		r.published[fields[1]]++
		if strings.HasPrefix(fields[1], "$JS.API.STREAM.SNAPSHOT.") {
			r.snapshots[fields[2]] = true
		}
		r.mu.Unlock()
		if fields[1] == r.subject {
			r.requests.Add(1)
			headed := strings.EqualFold(fields[0], "HPUB")
			if (!headed && len(fields) == 4) || (headed && len(fields) == 5) {
				r.mu.Lock()
				r.replies[fields[2]] = true
				r.mu.Unlock()
			}
			if r.dropRequest {
				continue
			}
		}
		if _, err := io.WriteString(hub, line); err != nil {
			return
		}
		if _, err := hub.Write(body); err != nil {
			return
		}
	}
}

// answersTo passes what the hub sends on to the client, holding or keeping back each answer to a
// noted request.
func (r *answerRelay) answersTo(client, hub net.Conn) {
	defer func() { _ = hub.Close(); _ = client.Close() }()
	reader := bufio.NewReader(hub)
	var snapshot string
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		message := len(fields) >= 4 && (fields[0] == "MSG" || fields[0] == "HMSG")
		if !message {
			if _, err := io.WriteString(client, line); err != nil {
				return
			}
			continue
		}
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil {
			return
		}
		body := make([]byte, size+2)
		if _, err := io.ReadFull(reader, body); err != nil {
			return
		}
		r.mu.Lock()
		noted, answersSnapshot := r.replies[fields[1]], r.snapshots[fields[1]]
		r.mu.Unlock()
		if answersSnapshot && r.state != nil {
			var answer natsserver.JSApiStreamSnapshotResponse
			if err := json.Unmarshal(body, &answer); err != nil || answer.State == nil {
				return
			}
			r.state(answer.State)
			changed, err := json.Marshal(answer)
			if err != nil {
				return
			}
			fields[len(fields)-1] = strconv.Itoa(len(changed))
			line, body = strings.Join(fields, " ")+"\r\n", append(changed, "\r\n"...)
		}
		if len(fields) == 5 && strings.HasPrefix(fields[3], "$JS.SNAPSHOT.ACK.") {
			snapshot = fields[1]
		} else if fields[1] == snapshot {
			part := lastPiece
			if fields[0] == "HMSG" {
				part = endMarker
			}
			if part == r.loses {
				r.lost.Store(true)
				continue
			}
		}
		if noted {
			if r.dropAnswer {
				continue
			}
			if r.hold != nil {
				r.holdingOnce.Do(func() { close(r.holding) })
				<-r.hold
			}
		}
		if _, err := io.WriteString(client, line); err != nil {
			return
		}
		if _, err := client.Write(body); err != nil {
			return
		}
	}
}

// relayedStream makes stream on a server of its own and connects through relay to it, answering
// the relay's connection and a direct one.
func relayedStream(t *testing.T, stream string, relay *answerRelay) (relayed, direct *natsgo.Conn) {
	t.Helper()
	_, uri := testnats.Start(t)
	direct = testnats.Connect(t, uri)
	t.Cleanup(direct.Close)
	js, err := direct.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"$KV." + strings.TrimPrefix(stream, "KV_") + ".>"}}); err != nil {
		t.Fatalf("make %s: %v", stream, err)
	}
	relay.subject = "$JS.API.STREAM.DELETE." + stream
	startAnswerRelay(t, uri, relay)
	relayed, err = natsgo.Connect(relay.url)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(relayed.Close)
	return relayed, direct
}

// streamThere reads stream on conn: true when the hub answers it, false when it answers it absent.
func streamThere(t *testing.T, conn *natsgo.Conn, stream string) bool {
	t.Helper()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.StreamInfo(stream)
	if errors.Is(err, natsgo.ErrStreamNotFound) {
		return false
	}
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	return true
}

// A restore's delete waits its own bound, the restore's request bound, for the hub's answer, not
// nats.go's 5 s default. With the default, at a load where the hub answers late, the delete of a
// cut run's leftover gets no answer within 5 s, and the restore stops instead of running again
// (TestHoldARestoreCutOnceCompletesOnItsRerun). Here the relay holds the hub's answer to the delete of the cut
// run's cleanup (deleteLeftover), and for 7 s from the moment it holds it, past the default and
// inside the bound, the cleanup neither returns nor reads the hub's stream names, which only a delete
// with no answer within its bound does. The answer is then let through, and the cleanup completes with
// the stream gone, having sent the delete once while the stream was there and never read the names.
// The control is the bound set on the JetStream context, which DeleteStream does not read (nats.go's
// getJSContextOpts): the delete gave up at 5 s and the names were read.
func TestTheRestoresDeleteWaitsPastFiveSecondsForItsAnswer(t *testing.T) {
	t.Parallel()
	stream := "KV_delete_bound"
	hold := make(chan struct{})
	var once sync.Once
	letThrough := func() { once.Do(func() { close(hold) }) }
	relay := &answerRelay{hold: hold}
	relayed, direct := relayedStream(t, stream, relay)
	t.Cleanup(letThrough)

	cleaned := make(chan error, 1)
	go func() { cleaned <- deleteLeftover(context.Background(), shortLeftover(), relayed, stream) }()
	testwait.Receive(t, "the hub's answer to the cleanup's delete, held at the relay", relay.holding)
	testwait.Span(t, 7*time.Second, "the bound under test is nats.go's own request timer, on the wall clock, over a "+
		"real socket to a real nats-server: no state of the code names the bound it waits, synctest cannot hold "+
		"the server's sockets, and no later action shows that a timer which has not fired will not; the span "+
		"outlasts the 5 s default by 2 s")
	if reads := relay.sent(natsserver.JSApiStreams); reads != 0 {
		t.Fatalf("the cleanup read the hub's stream names %d times while its delete's answer was held 7 s: a delete inside its bound was given up on", reads)
	}
	select {
	case err := <-cleaned:
		t.Fatalf("the cleanup returned %v while its delete's answer was held 7 s: it did not wait for the answer", err)
	default:
	}
	letThrough()
	if err := testwait.Receive(t, "the cleanup's return once its delete's answer was let through", cleaned); err != nil {
		t.Fatalf("the cleanup of a leftover whose delete is answered after 7 s = %v, want it done", err)
	}
	if reads := relay.sent(natsserver.JSApiStreams); reads != 0 {
		t.Fatalf("the cleanup read the hub's stream names %d times: a delete answered within its bound was given up on", reads)
	}
	if streamThere(t, direct, stream) {
		t.Fatalf("%s is still there after its cleanup", stream)
	}
}
