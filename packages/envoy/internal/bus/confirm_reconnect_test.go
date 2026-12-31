package bus

import (
	"bufio"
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

func TestConfirmPublishedRefusesADenialAReconnectCleared(t *testing.T) {
	t.Parallel()
	subject := "notifications.role.reviewer"
	var once sync.Once
	disconnected := make(chan struct{})
	conn, err := nats.Connect(denyThenDrop(t, subject, false),
		nats.ReconnectWait(time.Hour),
		nats.MaxReconnects(-1),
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
	if err := conn.FlushWithContext(rowWait(t)); err != nil {
		t.Fatalf("flush: %v", err)
	}
	testwait.Receive(t, "the client to see the server drop the connection", disconnected)
	if err := confirmPublished(t.Context(), conn, subject, before); !errors.Is(err, ErrPublishUnconfirmed) {
		t.Fatalf("a denied publish read as %v, want unconfirmed: last error %v, reconnecting %t",
			err, conn.LastError(), conn.IsReconnecting())
	}
}

func TestConfirmPublishedRefusesADenialACompletedReconnectCleared(t *testing.T) {
	t.Parallel()
	subject := "notifications.role.reviewer"
	var once sync.Once
	reconnected := make(chan struct{})
	conn, err := nats.Connect(denyThenDrop(t, subject, true),
		nats.ReconnectWait(10*time.Millisecond),
		nats.MaxReconnects(-1),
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
	if err := conn.FlushWithContext(rowWait(t)); err != nil {
		t.Fatalf("flush: %v", err)
	}
	testwait.Receive(t, "the client to reconnect", reconnected)
	if err := confirmPublished(t.Context(), conn, subject, before); !errors.Is(err, ErrPublishUnconfirmed) {
		t.Fatalf("a denied publish read as %v, want unconfirmed: before %+v, after %+v", err, before, observe(conn))
	}
}

type sliceError struct{ cause any }

func (sliceError) Error() string { return "slice error" }

// SameError never panics on a value that cannot be compared, and counts it as a change.
func TestSameErrorTreatsAValueThatCannotBeComparedAsChanged(t *testing.T) {
	t.Parallel()
	if SameError(sliceError{[]int{1}}, sliceError{[]int{1}}) {
		t.Fatal("two incomparable error values read as the same error")
	}
	shared := errors.New("shared")
	if !SameError(shared, shared) {
		t.Fatal("one error value read as a change")
	}
}

func forwardingClient(conn *nats.Conn) *Client {
	client := &Client{Conn: conn}
	conn.SetErrorHandler(func(nc *nats.Conn, _ *nats.Subscription, err error) { client.onAsyncError(nc, err) })
	return client
}

func answeringServer(t *testing.T, deny string, ack string, moreDenied ...string) *nats.Conn {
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
				for _, subject := range append([]string{deny}, moreDenied...) {
					if subject != "" {
						fmt.Fprintf(conn, "-ERR 'Permissions Violation for Publish to %q'\r\n", subject)
					}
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
	conn, err := nats.Connect("nats://"+listener.Addr().String(), nats.MaxReconnects(0))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func TestPublishConfirmedReadsTheStateBeforeThePublish(t *testing.T) {
	t.Parallel()
	subject := "notifications.role.reviewer"
	conn := answeringServer(t, subject, "")
	client := forwardingClient(conn)
	answered := func(msg *nats.Msg) error {
		if err := conn.PublishMsg(msg); err != nil {
			return err
		}
		return conn.FlushWithContext(testnats.Context(t))
	}

	ctx := rowWait(t)
	err := client.publishConfirmed(ctx, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, answered)
	if !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("a publish the server denied while it ran returned %v, want ErrPublishDenied", err)
	}
}

func TestAnUnconfirmedForwardTheStreamStoredIsDelivered(t *testing.T) {
	t.Parallel()
	conn := answeringServer(t, "notifications.other", storedAck)
	client := forwardingClient(conn)

	forward, err := client.StartRequestStoredTo("notifications.agent.holder", contracts.Envelope{EventID: "e", Topic: "notifications.role.r"}, ForwardMsgID("e", "notifications.agent.holder"), 2*time.Second, Keep{})
	if err != nil {
		t.Fatalf("an unconfirmed forward was refused outright: %v", err)
	}
	if _, err := forward.Wait(); err != nil {
		t.Fatalf("an unconfirmed forward the stream acknowledged returned %v, want nil", err)
	}
}

func TestAnUnconfirmedForwardWithoutTheStreamsAcknowledgementIsNotStored(t *testing.T) {
	t.Parallel()
	conn := answeringServer(t, "notifications.other", "")
	client := forwardingClient(conn)

	forward, err := client.StartRequestStoredTo("notifications.agent.holder", contracts.Envelope{EventID: "e", Topic: "notifications.role.r"}, ForwardMsgID("e", "notifications.agent.holder"), 300*time.Millisecond, Keep{})
	if err != nil {
		t.Fatalf("an unconfirmed forward was refused outright: %v", err)
	}
	_, err = forward.Wait()
	if !errors.Is(err, ErrPublishUnconfirmed) || !errors.Is(err, ErrForwardNotStored) {
		t.Fatalf("an unconfirmed forward with no acknowledgement returned %v, want the unconfirmed error wrapped by ErrForwardNotStored", err)
	}
}

const storedAck = `{"stream":"ENVOY_NOTIFICATIONS","seq":1}`

func TestAForwardsWaitReturnsTheStreamsVerdict(t *testing.T) {
	t.Parallel()
	const window = 30 * time.Second
	forward := func(t *testing.T, ack string) (StoredAck, bool, error) {
		t.Helper()
		client := forwardingClient(answeringServer(t, "", ack))
		pending, err := client.StartRequestStoredTo("notifications.agent.holder", contracts.Envelope{EventID: "e", Topic: "notifications.role.r"}, ForwardMsgID("e", "notifications.agent.holder"), window, Keep{})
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
		t.Fatalf("the wait for a duplicate with no sequence ended at its %s window's deadline, want it to end on that answer", window)
	}
	got, _, err = forward(t, `{"stream":"","seq":7,"duplicate":true}`+"\n"+`{"seq":0,"duplicate":true}`+"\n"+`{"stream":"ENVOY_NOTIFICATIONS","seq":7,"duplicate":true}`)
	if err != nil || got != (StoredAck{Sequence: 7, Duplicate: true}) {
		t.Fatalf("a duplicate forward's wait behind a reply that names no stream = %+v (%v), want the stream's sequence 7 and Duplicate", got, err)
	}
}
