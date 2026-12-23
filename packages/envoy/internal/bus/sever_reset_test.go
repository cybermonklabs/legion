package bus

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func markerSubscriber(t *testing.T, uri, subject string) (*nats.Conn, chan *nats.Msg) {
	t.Helper()
	subscriber := testnats.Connect(t, uri)
	received := make(chan *nats.Msg, 16)
	if _, err := subscriber.ChanSubscribe(subject, received); err != nil {
		t.Fatalf("subscribe to the marker: %v", err)
	}
	if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the marker's subscription: %v", err)
	}
	return subscriber, received
}

func awaitWritten(t *testing.T, conn *nats.Conn, what string) {
	t.Helper()
	testwait.Until(t, what+" written into the socket", func() (int, bool) {
		buffered, err := conn.Buffered()
		if err != nil {
			t.Fatalf("read what nats.go holds of %s: %v", what, err)
		}
		return buffered, buffered == 0
	})
}

func stallWithMarker(t *testing.T, relay *testnats.StallRelay, conn *nats.Conn, subject string, marker []byte) {
	t.Helper()
	relay.Stall()
	if err := conn.Publish("testbus.stall.filler", make([]byte, 64<<10)); err != nil {
		t.Fatalf("publish the filler: %v", err)
	}
	awaitWritten(t, conn, "the filler")
	relay.AwaitParked(t)
	if err := conn.Publish(subject, marker); err != nil {
		t.Fatalf("publish the marker: %v", err)
	}
	awaitWritten(t, conn, "the marker")
	if bytes.Contains(relay.ReadByRelay(t), marker) {
		t.Fatal("control: the marker reached the relay before its window filled, so it left the socket")
	}
}

func receivedOnceSettled(t *testing.T, relay *testnats.StallRelay, subscriber *nats.Conn, received chan *nats.Msg, marker []byte) bool {
	t.Helper()
	relay.Move()
	relay.AwaitEnded(t)
	if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscriber: %v", err)
	}
	for {
		select {
		case msg := <-received:
			if bytes.Equal(msg.Data, marker) {
				return true
			}
		default:
			return false
		}
	}
}

func TestASocketIsResetAtCloseOnlyWhileItCarriesAnUnconfirmedWrite(t *testing.T) {
	t.Parallel()
	const subject = "testbus.reset.marker"
	marker := []byte("unconfirmed-marker")
	for _, marked := range []bool{false, true} {
		name := "no write marked"
		if marked {
			name = "the marker marked as unconfirmed"
		}
		t.Run(name, func(t *testing.T) {
			relay := testnats.StartStallRelay(t, testnats.URL(t))
			subscriber, received := markerSubscriber(t, testnats.URL(t), subject)
			client, err := ConnectOwningStream([]string{relay.URL()}, answered(t)...)
			if err != nil {
				t.Fatalf("connect through the relay: %v", err)
			}
			t.Cleanup(client.Close)
			conn := client.Connection()
			written := func() {}
			if marked {
				written = client.MarkUnconfirmed()
			}
			stallWithMarker(t, relay, conn, subject, marker)
			written()
			client.Close()
			got := receivedOnceSettled(t, relay, subscriber, received, marker)
			switch {
			case marked && got:
				t.Fatal("the marked socket's close sent the marker once the link moved: the close was not a reset")
			case !marked && !got:
				t.Fatal("control: the unmarked socket's close did not send the marker once the link moved, so the row cannot tell a normal close from a reset")
			}
		})
	}
}

func TestASocketWhoseWriteFailedSendsNothingMoreOnceTheLinkMoves(t *testing.T) {
	t.Parallel()
	const subject = "testbus.write-failed.marker"
	marker := []byte("write-failed-marker")
	server := unauthenticatedServer(t)
	relay := testnats.StartStallRelay(t, server)
	subscriber, received := markerSubscriber(t, server, subject)
	dialer := newSeverableDialer((&net.Dialer{}).DialContext)
	gaveUp := make(chan struct{}, 1)
	conn, err := nats.Connect(relay.URL(),
		nats.SetCustomDialer(dialer),
		nats.FlusherTimeout(500*time.Millisecond),
		nats.PingInterval(silentCutPingInterval),
		nats.MaxPingsOutstanding(silentCutMaxPingsOut),
		nats.ReconnectWait(time.Second),
		nats.MaxReconnects(-1),
		nats.Timeout(untilGiveUp(t)),
		nats.DisconnectErrHandler(func(*nats.Conn, error) {
			select {
			case gaveUp <- struct{}{}:
			default:
			}
		}),
	)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(conn.Close)
	stallWithMarker(t, relay, conn, subject, marker)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		payload := make([]byte, 64<<10)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := conn.Publish("testbus.stall.filler", payload); err != nil {
				return
			}
		}
	}()
	testwait.Until(t, "a write of the stalled socket to fail at its deadline", func() (bool, bool) {
		failed := writeFailedOn(dialer)
		return failed, failed
	})
	testwait.Receive(t, "control: nats.go to give the stalled connection up after its failed write", gaveUp)
	if receivedOnceSettled(t, relay, subscriber, received, marker) {
		t.Fatal("the socket whose write failed sent the marker once the link moved: its close was not a reset")
	}
}

func writeFailedOn(dialer *severableDialer) bool {
	dialer.mu.Lock()
	defer dialer.mu.Unlock()
	for _, ref := range dialer.open {
		if conn := ref.Value(); conn != nil {
			conn.mu.Lock()
			failed := conn.writeFailed
			conn.mu.Unlock()
			if failed {
				return true
			}
		}
	}
	return false
}

func stalledPeer(t *testing.T) (address string, accept func() net.Conn) {
	t.Helper()
	config := net.ListenConfig{Control: func(_, _ string, raw syscall.RawConn) error {
		var set error
		if err := raw.Control(func(fd uintptr) {
			set = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 1)
		}); err != nil {
			return err
		}
		return set
	}}
	listener, err := config.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the stalled peer: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener.Addr().String(), func() net.Conn {
		t.Helper()
		peer, err := listener.Accept()
		if err != nil {
			t.Fatalf("accept the dialer's socket: %v", err)
		}
		t.Cleanup(func() { _ = peer.Close() })
		return peer
	}
}

func queueMarker(t *testing.T, conn net.Conn, marker []byte) {
	t.Helper()
	deadline, _ := testwait.Context(t).Deadline()
	if err := conn.SetWriteDeadline(deadline); err != nil {
		t.Fatalf("set the write deadline: %v", err)
	}
	for _, write := range [][]byte{make([]byte, 64<<10), marker} {
		if _, err := conn.Write(write); err != nil {
			t.Fatalf("control: a write did not fit in the socket's send queue: %v", err)
		}
	}
}

func closeSendsMarker(t *testing.T, conn, peer net.Conn, marker []byte) bool {
	t.Helper()
	_ = conn.Close()
	deadline, _ := testwait.Context(t).Deadline()
	if err := peer.SetReadDeadline(deadline); err != nil {
		t.Fatalf("set the peer's read deadline: %v", err)
	}
	read, err := io.ReadAll(peer)
	if err != nil && !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("read the peer: %v", err)
	}
	return bytes.Contains(read, marker)
}

func TestASocketDialedWhileAWriteIsMarkedIsResetAtClose(t *testing.T) {
	t.Parallel()
	marker := []byte("dialed-while-marked")
	for _, marked := range []bool{false, true} {
		name := "nothing marked"
		if marked {
			name = "a write marked before the dial"
		}
		t.Run(name, func(t *testing.T) {
			address, accept := stalledPeer(t)
			dialer := newSeverableDialer((&net.Dialer{}).DialContext)
			if marked {
				dialer.mark()()
			}
			conn, err := dialer.Dial("tcp", address)
			if err != nil {
				t.Fatalf("dial the stalled peer: %v", err)
			}
			peer := accept()
			queueMarker(t, conn, marker)
			sent := closeSendsMarker(t, conn, peer, marker)
			switch {
			case marked && sent:
				t.Fatal("the socket dialed while a write was marked closed normally and sent the marker: the dial did not take the mark")
			case !marked && !sent:
				t.Fatal("control: the unmarked socket's close did not send the marker, so the row cannot tell a normal close from a reset")
			}
		})
	}
}

func TestAFlushConfirmsNoMarkMadeOrUnwrittenAsItBegan(t *testing.T) {
	t.Parallel()
	marker := []byte("confirmed-or-not")
	for _, tc := range []struct {
		name    string
		confirm func(*severableDialer) bool
		cleared bool
	}{
		{name: "nothing marked since the flush began", cleared: true, confirm: func(d *severableDialer) bool {
			d.mark()()
			return d.confirmMarks(d.markState())
		}},
		{name: "a write marked after the flush began", confirm: func(d *severableDialer) bool {
			d.mark()()
			before := d.markState()
			d.mark()()
			return d.confirmMarks(before)
		}},
		{name: "a marked write not yet written as the flush began", confirm: func(d *severableDialer) bool {
			written := d.mark()
			before := d.markState()
			written()
			return d.confirmMarks(before)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			address, accept := stalledPeer(t)
			dialer := newSeverableDialer((&net.Dialer{}).DialContext)
			conn, err := dialer.Dial("tcp", address)
			if err != nil {
				t.Fatalf("dial the stalled peer: %v", err)
			}
			peer := accept()
			queueMarker(t, conn, marker)
			if cleared := tc.confirm(dialer); cleared != tc.cleared {
				t.Errorf("confirmMarks reported the marks cleared=%t, want %t", cleared, tc.cleared)
			}
			sent := closeSendsMarker(t, conn, peer, marker)
			switch {
			case tc.cleared && !sent:
				t.Error("control: the socket whose marks the flush cleared did not send the marker at its close, so the row cannot tell a normal close from a reset")
			case !tc.cleared && sent:
				t.Error("the socket closed normally and sent the marker: the flush cleared a mark it had not confirmed")
			}
		})
	}
}

func TestConfirmMarkedConfirmsNoMarkedWriteNatsGoHasNotTaken(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t)...)
	if err != nil {
		t.Fatalf("connect to the test's server: %v", err)
	}
	t.Cleanup(client.Close)
	written := client.MarkUnconfirmed()
	flushed := false
	confirmed := client.ConfirmMarkedBy(func(conn *nats.Conn) error {
		err := conn.FlushWithContext(testnats.Context(t))
		flushed = err == nil
		return err
	})
	if !flushed {
		t.Error("the flush ConfirmMarked made while the marked write had not been taken was not answered, so its answer says nothing of the marks")
	}
	if confirmed {
		t.Error("ConfirmMarked reported every mark confirmed while the marked write had not been taken by nats.go")
	}
	if !client.CarriesUnconfirmed() {
		t.Error("the mark of a write nats.go had not taken was cleared")
	}
	written()
	if !client.ConfirmMarked(testwait.UntilGiveUp(t)) {
		t.Error("control: ConfirmMarked did not confirm once the marked write was taken and the flush answered")
	}
	if client.CarriesUnconfirmed() {
		t.Error("control: a mark is left after a flush that confirmed every marked write")
	}
}
