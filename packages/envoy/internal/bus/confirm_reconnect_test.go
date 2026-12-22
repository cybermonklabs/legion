package bus

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// denyThenDrop serves a NATS client: it answers the handshake, then answers the first publish's
// flush with the server's permissions violation for subject and the PONG, and closes the
// connection. That is what a server restarted just behind a denied publish looks like to the
// client. With reconnectable false it closes its listener too, so the client stays reconnecting;
// with it true it serves the client's next connection, so the reconnect completes.
func denyThenDrop(t *testing.T, subject string, reconnectable bool) string {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		serveFake(conn, subject)
		if !reconnectable {
			listener.Close()
			return
		}
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serveFake(conn, "")
		}
	}()
	return "nats://" + listener.Addr().String()
}

// serveFake speaks just enough of the NATS protocol to one client: INFO, then a PONG for every
// PING. When deny names a subject, the first publish's flush is answered with the permissions
// violation for it and the PONG, and the connection is closed.
func serveFake(conn net.Conn, deny string) {
	defer conn.Close()
	fmt.Fprintf(conn, "INFO {\"server_id\":\"fake\",\"version\":\"2.10.29\",\"proto\":1,\"headers\":true,\"max_payload\":1048576}\r\n")
	lines := bufio.NewReader(conn)
	published := false
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}
		switch {
		case strings.HasPrefix(line, "PUB "):
			if _, err := lines.ReadString('\n'); err != nil {
				return
			}
			published = true
		case strings.HasPrefix(line, "PING") && published && deny != "":
			fmt.Fprintf(conn, "-ERR 'Permissions Violation for Publish to %q'\r\nPONG\r\n", deny)
			return
		case strings.HasPrefix(line, "PING"):
			fmt.Fprint(conn, "PONG\r\n")
		}
	}
}

// A denied publish whose connection drops right behind the flush's PONG is not confirmed: the
// reconnect clears the recorded violation before it has counted itself, so the connection's last
// error and reconnect count read exactly as they did before the publish.
func TestConfirmPublishedRefusesADenialAReconnectCleared(t *testing.T) {
	t.Parallel()
	subject := "notifications.role.reviewer"
	var once sync.Once
	disconnected := make(chan struct{})
	conn, err := nats.Connect(denyThenDrop(t, subject, false),
		nats.ReconnectWait(time.Hour),
		nats.MaxReconnects(-1),
		nats.Timeout(untilGiveUp(t)),
		nats.DisconnectErrHandler(func(*nats.Conn, error) { once.Do(func() { close(disconnected) }) }),
	)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)

	before := observe(conn)
	if err := conn.Publish(subject, []byte("{}")); err != nil {
		t.Fatalf("publish: %v", err)
	}
	// No span of its own: the flush's answer can come late on a loaded machine with nothing wrong.
	// rowWait, since FlushWithContext refuses a context with no deadline (-timeout 0).
	if err := conn.FlushWithContext(rowWait(t)); err != nil {
		t.Fatalf("flush: %v", err)
	}
	// nats.go queues the disconnect callback after the reconnect has cleared the last error
	// (doReconnect), so once it runs the violation is gone and the reconnect has not counted.
	testwait.Receive(t, "the client to see the server drop the connection", disconnected)
	if err := confirmPublished(t.Context(), conn, subject, before); !errors.Is(err, ErrPublishUnconfirmed) {
		t.Fatalf("a denied publish read as %v, want unconfirmed: last error %v, reconnecting %t",
			err, conn.LastError(), conn.IsReconnecting())
	}
}

// A denied publish whose connection drops behind the flush's PONG and reconnects before the check
// is not confirmed either: the connection reads as connected again with no error, and only its
// reconnect count shows the violation may have gone with the old connection.
func TestConfirmPublishedRefusesADenialACompletedReconnectCleared(t *testing.T) {
	t.Parallel()
	subject := "notifications.role.reviewer"
	var once sync.Once
	reconnected := make(chan struct{})
	conn, err := nats.Connect(denyThenDrop(t, subject, true),
		nats.ReconnectWait(10*time.Millisecond),
		nats.MaxReconnects(-1),
		nats.Timeout(untilGiveUp(t)),
		nats.ReconnectHandler(func(*nats.Conn) { once.Do(func() { close(reconnected) }) }),
	)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)

	before := observe(conn)
	if err := conn.Publish(subject, []byte("{}")); err != nil {
		t.Fatalf("publish: %v", err)
	}
	// No span of its own: the flush's answer can come late on a loaded machine with nothing wrong.
	// rowWait, since FlushWithContext refuses a context with no deadline (-timeout 0).
	if err := conn.FlushWithContext(rowWait(t)); err != nil {
		t.Fatalf("flush: %v", err)
	}
	// nats.go queues the reconnect callback once the new connection is marked connected.
	testwait.Receive(t, "the client to reconnect", reconnected)
	if err := confirmPublished(t.Context(), conn, subject, before); !errors.Is(err, ErrPublishUnconfirmed) {
		t.Fatalf("a denied publish read as %v, want unconfirmed: before %+v, after %+v", err, before, observe(conn))
	}
}

// sliceError is an error whose value cannot be compared: its interface field holds a slice, though
// its type reads as comparable.
type sliceError struct{ cause any }

func (sliceError) Error() string { return "slice error" }

// sameError never panics on a value that cannot be compared, and counts it as a change.
func TestSameErrorTreatsAValueThatCannotBeComparedAsChanged(t *testing.T) {
	t.Parallel()
	if sameError(sliceError{[]int{1}}, sliceError{[]int{1}}) {
		t.Fatal("two incomparable error values read as the same error")
	}
	shared := errors.New("shared")
	if !sameError(shared, shared) {
		t.Fatal("one error value read as a change")
	}
}

// answeringServer serves one NATS client and stays up: it answers every flush that follows a
// publish with the permissions violation for deny, when deny is not empty, and then the PONG,
// and, when ack is not empty, then sends each line of ack, in order, to the publish's reply
// subject as a reply of its own, as the notification stream's acknowledgement of a captured agent
// subject answers a forward (storedAck is a stored copy's). A publish with headers (HPUB, as a
// forward with its Nats-Msg-Id is) is read whole by its length, since its header block spans
// lines.
func answeringServer(t *testing.T, deny string, ack string) *nats.Conn {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		fmt.Fprintf(conn, "INFO {\"server_id\":\"fake\",\"version\":\"2.10.29\",\"proto\":1,\"headers\":true,\"max_payload\":1048576}\r\n")
		lines := bufio.NewReader(conn)
		sids := map[string]string{}
		published, reply := false, ""
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			fields := strings.Fields(line)
			switch {
			case len(fields) == 3 && fields[0] == "SUB":
				sids[fields[1]] = fields[2]
			case len(fields) >= 3 && fields[0] == "PUB":
				if _, err := lines.ReadString('\n'); err != nil {
					return
				}
				published, reply = true, ""
				if len(fields) == 4 {
					reply = fields[2]
				}
			case len(fields) >= 4 && fields[0] == "HPUB":
				total, err := strconv.Atoi(fields[len(fields)-1])
				if err != nil {
					return
				}
				if _, err := io.ReadFull(lines, make([]byte, total+len("\r\n"))); err != nil {
					return
				}
				published, reply = true, ""
				if len(fields) == 5 {
					reply = fields[2]
				}
			case len(fields) == 1 && fields[0] == "PING" && published:
				if deny != "" {
					fmt.Fprintf(conn, "-ERR 'Permissions Violation for Publish to %q'\r\n", deny)
				}
				fmt.Fprint(conn, "PONG\r\n")
				if sid, ok := sids[reply]; ok && ack != "" {
					for _, frame := range strings.Split(ack, "\n") {
						fmt.Fprintf(conn, "MSG %s %s %d\r\n%s\r\n", reply, sid, len(frame), frame)
					}
				}
				published = false
			case len(fields) == 1 && fields[0] == "PING":
				fmt.Fprint(conn, "PONG\r\n")
			}
		}
	}()
	conn, err := nats.Connect("nats://"+listener.Addr().String(), nats.MaxReconnects(0), nats.Timeout(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// The state a publish is judged against is read before the publish: a violation the server reports
// while the publish call is still running is this publish's denial, not a state it started from.
func TestPublishConfirmedReadsTheStateBeforeThePublish(t *testing.T) {
	t.Parallel()
	subject := "notifications.role.reviewer"
	conn := answeringServer(t, subject, "")
	client := &Client{Conn: conn}
	// A publish whose own flush has the server's violation recorded before it returns.
	answered := func(msg *nats.Msg) error {
		if err := conn.PublishMsg(msg); err != nil {
			return err
		}
		return conn.FlushWithContext(testnats.Context(t))
	}

	// No span of its own: an answer can come late on a loaded machine with nothing wrong. rowWait,
	// since publishConfirmed reads a context with no deadline (-timeout 0) as a spent window.
	ctx := rowWait(t)
	err := client.publishConfirmed(ctx, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, answered)
	if !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("a publish the server denied while it ran returned %v, want ErrPublishDenied", err)
	}
}

// A forward publishConfirmed cannot confirm - the server reported another subject's violation
// during it - still counts as delivered when the stream's acknowledgement arrives, since it
// proves the forward reached the stream. The forward's window runs to the give-up, so only that
// acknowledgement ends its wait.
func TestAnUnconfirmedForwardTheStreamStoredIsDelivered(t *testing.T) {
	t.Parallel()
	conn := answeringServer(t, "notifications.other", storedAck)
	client := &Client{Conn: conn}

	forward, err := client.StartRequestStoredTo("notifications.agent.holder", contracts.Envelope{EventID: "e", Topic: "notifications.role.r"}, ForwardMsgID("e", "notifications.agent.holder"), testwait.UntilGiveUp(t), Keep{})
	if err != nil {
		t.Fatalf("an unconfirmed forward was refused outright: %v", err)
	}
	if _, err := forward.Wait(); err != nil {
		t.Fatalf("an unconfirmed forward the stream acknowledged returned %v, want nil", err)
	}
}

// An unconfirmed forward the stream never acknowledged is not stored, and says why it is
// unconfirmed: the listener reports it delivery_failed rather than delivered. The forward's window
// is a context of the row's own (StartRequestStoredWithin) with the give-up's deadline, so the
// start's read of the connection and its flush wait for their answers, and the row ends that window
// once the start has returned: the server sends no acknowledgement (answeringServer), so a Wait
// left to the window's end would only take longer to read the same nothing.
func TestAnUnconfirmedForwardWithoutTheStreamsAcknowledgementIsNotStored(t *testing.T) {
	t.Parallel()
	conn := answeringServer(t, "notifications.other", "")
	client := &Client{Conn: conn}

	window, endWindow := context.WithCancel(rowWait(t))
	defer endWindow()
	forward, err := client.StartRequestStoredWithin(window, "notifications.agent.holder", contracts.Envelope{EventID: "e", Topic: "notifications.role.r"}, ForwardMsgID("e", "notifications.agent.holder"), Keep{})
	if err != nil {
		t.Fatalf("an unconfirmed forward was refused outright: %v", err)
	}
	endWindow()
	_, err = forward.Wait()
	if !errors.Is(err, ErrPublishUnconfirmed) || !errors.Is(err, ErrForwardNotStored) {
		t.Fatalf("an unconfirmed forward with no acknowledgement returned %v, want the unconfirmed error wrapped by ErrForwardNotStored", err)
	}
}

// storedAck is the notification stream's acknowledgement of a copy it stored at sequence 1.
const storedAck = `{"stream":"ENVOY_NOTIFICATIONS","seq":1}`

// A forward's Wait returns the stream's acknowledgement: a duplicate's sequence and verdict, which
// a role send answers the stored forward by. A stream's duplicate that names no sequence is no
// stored forward: Wait says so at once, as ErrForwardNotStored wrapping
// ErrDuplicateWithoutSequence, rather than wait out the forward's window for an answer that does
// not come; the check is that Wait returned before the forward's own deadline, which a wait for
// the window's end cannot. A reply that names no stream is no acknowledgement, whatever else it
// says, and Wait passes it over for the stream's acknowledgement after it. Each forward's window
// runs to the give-up, so only a wait that does not end on the answer reaches it.
func TestAForwardsWaitReturnsTheStreamsVerdict(t *testing.T) {
	t.Parallel()
	forward := func(t *testing.T, ack string) (StoredAck, bool, error) {
		t.Helper()
		client := &Client{Conn: answeringServer(t, "", ack)}
		pending, err := client.StartRequestStoredTo("notifications.agent.holder", contracts.Envelope{EventID: "e", Topic: "notifications.role.r"}, ForwardMsgID("e", "notifications.agent.holder"), testwait.UntilGiveUp(t), Keep{})
		if err != nil {
			t.Fatalf("the forward was refused outright: %v", err)
		}
		got, err := pending.Wait()
		return got, time.Now().Before(pending.deadline), err
	}
	if got, _, err := forward(t, `{"stream":"ENVOY_NOTIFICATIONS","seq":7,"duplicate":true}`); err != nil || got != (StoredAck{Sequence: 7, Duplicate: true}) {
		t.Fatalf("a duplicate forward's wait = %+v (%v), want sequence 7 and Duplicate", got, err)
	}
	got, beforeDeadline, err := forward(t, `{"stream":"ENVOY_NOTIFICATIONS","seq":0,"duplicate":true}`)
	if !errors.Is(err, ErrForwardNotStored) || !errors.Is(err, ErrDuplicateWithoutSequence) || got != (StoredAck{}) {
		t.Fatalf("a duplicate with no sequence = %+v (%v), want ErrForwardNotStored wrapping ErrDuplicateWithoutSequence", got, err)
	}
	if !beforeDeadline {
		t.Fatal("the wait for a duplicate with no sequence ended at its window's deadline, the give-up, want it to end on that answer")
	}
	got, _, err = forward(t, `{"stream":"","seq":7,"duplicate":true}`+"\n"+`{"seq":0,"duplicate":true}`+"\n"+`{"stream":"ENVOY_NOTIFICATIONS","seq":7,"duplicate":true}`)
	if err != nil || got != (StoredAck{Sequence: 7, Duplicate: true}) {
		t.Fatalf("a duplicate forward's wait behind a reply that names no stream = %+v (%v), want the stream's sequence 7 and Duplicate", got, err)
	}
}
